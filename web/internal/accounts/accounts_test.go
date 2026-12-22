// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: GPL-2.0-or-later

package accounts

import (
	"context"
	"database/sql/driver"
	"encoding/json"
	"strings"
	"testing"

	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/fakesql"
)

// test_accounts.py's data tests; its route tests belong with the admin API's port.

func TestLikeTakesWildcardsLiterally(t *testing.T) {
	if got := Like(`50%_a\b`); got != `%50\%\_a\\b%` {
		t.Error(got)
	}
}

func TestRowsBecomeAccounts(t *testing.T) {
	answers := [][][]driver.Value{
		{{int64(7), "P@E.COM", nil, int64(2)}, {int64(8), "Q@E.COM", "Jaina#1", int64(0)}},
		{
			{int64(7), int64(9), "7#1", int64(-1), int64(2)},
			{int64(7), int64(10), "7#2", int64(70), int64(1)},
			{int64(7), int64(10), "7#2", int64(74), int64(3)},
			{int64(8), int64(11), "8#1", nil, nil},
		},
	}
	f := &fakesql.DB{}
	f.Answer = func(q string, args []driver.Value) fakesql.Answer {
		if strings.Count(q, "?") != len(args) {
			t.Errorf("every ? needs its parameter: %q %v", q, args)
		}
		rows := answers[0]
		answers = answers[1:]
		return fakesql.Answer{Rows: rows}
	}
	db := f.Open()
	defer db.Close()
	found, more, err := Find(context.Background(), db, "e")
	if err != nil || more {
		t.Fatal(err, more)
	}
	got, _ := json.Marshal(found)
	want := `[{"id":7,"email":"P@E.COM","battleTag":"","gameAccounts":[{"id":9,"name":"WoW1","levels":[{"realm":-1,"security":2}]},` +
		`{"id":10,"name":"WoW2","levels":[{"realm":70,"security":1},{"realm":74,"security":3}]}]},` +
		`{"id":8,"email":"Q@E.COM","battleTag":"Jaina#1","gameAccounts":[{"id":11,"name":"WoW1","levels":[]}]}]`
	if string(got) != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
}

func TestUsernameRefusesATrailingNewline(t *testing.T) {
	if !Username.MatchString("42#1") || Username.MatchString("42#1\n") {
		t.Error("Username")
	}
}

// Ported from test_admin.py's test_display_name.
func TestDisplayName(t *testing.T) {
	if got := DisplayName("12#3"); got != "WoW3" {
		t.Error(got)
	}
	if got := DisplayName("FOREVERWEB"); got != "FOREVERWEB" {
		t.Error(got)
	}
}
