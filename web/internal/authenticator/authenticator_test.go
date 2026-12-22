// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: GPL-2.0-or-later

package authenticator

import (
	"bytes"
	"context"
	"database/sql/driver"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/fakesql"
)

// account is one row of the SELECT: id, has an authenticator, highest level on every realm.
type account struct {
	id, hasOne, level int64
}

func run(t *testing.T, accounts map[string]account, unchanged bool, question string) (string, []fakesql.Call, error) {
	t.Helper()
	db := &fakesql.DB{Answer: func(query string, args []driver.Value) fakesql.Answer {
		if strings.HasPrefix(query, "UPDATE") {
			return fakesql.Answer{Unchanged: unchanged}
		}
		email, _ := args[0].(string)
		a, ok := accounts[email]
		if !ok {
			return fakesql.Answer{Columns: []string{"id", "has", "level"}}
		}
		return fakesql.Answer{Columns: []string{"id", "has", "level"}, Rows: [][]driver.Value{{a.id, a.hasOne, a.level}}}
	}}
	sqlDB := db.Open()
	t.Cleanup(func() { _ = sqlDB.Close() })
	var out bytes.Buffer
	err := Run(context.Background(), sqlDB, strings.NewReader(question), &out)
	return out.String(), db.Queries(), err
}

var accounts = map[string]account{
	"ADMIN@EXAMPLE.COM":  {1, 0, 3},
	"PLAYER@EXAMPLE.COM": {2, 0, 2},
	"HAS@EXAMPLE.COM":    {3, 1, 3},
}

func TestChecking(t *testing.T) {
	for email, want := range map[string]string{
		"ADMIN@EXAMPLE.COM": "ok", "PLAYER@EXAMPLE.COM": "not-admin", "HAS@EXAMPLE.COM": "has-one", "NOBODY@X.CO": "missing",
	} {
		for _, q := range []string{`{"email": "` + email + `"}`, `{"email": "` + email + `", "secret": ""}`, `{"email": "` + email + `", "secret": null}`} {
			out, calls, err := run(t, accounts, false, q)
			if err != nil || out != "RESULT "+want+"\n" || len(calls) != 1 {
				t.Errorf("%s: %q, %v, %d statements", q, out, err, len(calls))
			}
		}
	}
}

func TestTheLevelIsTheOneOnEveryRealm(t *testing.T) {
	_, calls, _ := run(t, accounts, false, `{"email": "ADMIN@EXAMPLE.COM"}`)
	if !strings.Contains(calls[0].Query, "aa.RealmID = -1") ||
		!reflect.DeepEqual(calls[0].Args, []driver.Value{"ADMIN@EXAMPLE.COM"}) {
		t.Errorf("%+v", calls[0])
	}
}

func TestSaving(t *testing.T) {
	out, calls, err := run(t, accounts, false, `{"email": "ADMIN@EXAMPLE.COM", "secret": "JBSWY3DPEHPK3PXP"}`)
	if err != nil || out != "RESULT saved\n" || len(calls) != 2 ||
		!reflect.DeepEqual(calls[1].Args, []driver.Value{"JBSWY3DPEHPK3PXP", int64(1)}) ||
		!strings.Contains(calls[1].Query, "authenticator_secret IS NULL OR authenticator_secret = ''") {
		t.Errorf("%q, %v, %+v", out, err, calls)
	}
	// someone saved one in between: the UPDATE matched nothing
	if out, _, _ := run(
		t,
		accounts,
		true,
		`{"email": "ADMIN@EXAMPLE.COM", "secret": "JBSWY3DPEHPK3PXP"}`,
	); out != "RESULT has-one\n" {
		t.Errorf("%q", out)
	}
	// never saved on an account that is not an administrator, or already has one
	for _, email := range []string{"PLAYER@EXAMPLE.COM", "HAS@EXAMPLE.COM", "NOBODY@X.CO"} {
		if _, calls, _ := run(t, accounts, false, `{"email": "`+email+`", "secret": "S"}`); len(calls) != 1 {
			t.Errorf("%s: %+v", email, calls)
		}
	}
}

func TestTheSecretIsNeverPrinted(t *testing.T) {
	out, _, _ := run(t, accounts, false, `{"email": "ADMIN@EXAMPLE.COM", "secret": "JBSWY3DPEHPK3PXP"}`)
	if strings.Contains(out, "JBSWY3DPEHPK3PXP") {
		t.Error(out)
	}
}

func TestBadQuestions(t *testing.T) {
	for _, q := range []string{"", "nope", "[]", `{"secret": "x"}`, `{"email": ["a"]}`, `{"email": {}}`} {
		if out, calls, err := run(t, accounts, false, q); err == nil || out != "" || len(calls) != 0 {
			t.Errorf("%q: %q, %v, %+v", q, out, err, calls)
		}
	}
}

func TestDatabaseErrorsAreErrors(t *testing.T) {
	db := &fakesql.DB{
		Answer: func(string, []driver.Value) fakesql.Answer { return fakesql.Answer{Err: errors.New("gone")} },
	}
	sqlDB := db.Open()
	defer func() { _ = sqlDB.Close() }()
	var out bytes.Buffer
	if err := Run(context.Background(), sqlDB, strings.NewReader(`{"email": "a"}`), &out); err == nil || out.Len() != 0 {
		t.Errorf("%v, %q", err, out.String())
	}
}
