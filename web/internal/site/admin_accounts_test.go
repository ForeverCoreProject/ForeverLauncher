// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: GPL-2.0-or-later

package site

import (
	"database/sql/driver"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/fakesql"
)

// Ported from web/tests/test_accounts.py (its data-layer tests are in package accounts).

const (
	foundJSON  = `[{"id": 7, "email": "PLAYER@EXAMPLE.COM", "battleTag": "Arthas#4821", "gameAccounts": [{"id": 9, "name": "WoW1", "levels": [{"realm": -1, "security": 2}]}]}]`
	realmsJSON = `[{"id": 70, "name": "Forever"}, {"id": 74, "name": "PTR"}]`
)

// accountsWorld is the world with the accounts' tables: one player found, two realms, three game accounts.
func accountsWorld(t *testing.T) *world {
	t.Helper()
	w := newWorld(t)
	games := map[int64][2]any{2: {"1#1", int64(1)}, 9: {"7#1", int64(7)}, 5: {"LEGACY NAME", int64(0)}}
	w.answers = func(query string, args []driver.Value) (fakesql.Answer, bool) {
		switch {
		case strings.Contains(query, "FROM auth.battlenet_accounts ba LEFT JOIN"):
			return rows(4, []driver.Value{int64(7), "PLAYER@EXAMPLE.COM", "Arthas#4821", int64(2)}), true
		case strings.HasPrefix(query, "SELECT a.battlenet_account, a.id, a.username"):
			return rows(5, []driver.Value{int64(7), int64(9), "7#1", int64(-1), int64(2)}), true
		case query == "SELECT id, name FROM auth.realmlist ORDER BY id":
			return rows(2, []driver.Value{int64(70), "Forever"}, []driver.Value{int64(74), "PTR"}), true
		case strings.HasPrefix(query, "SELECT username, battlenet_account FROM auth.account"):
			id, _ := args[0].(int64)
			if g, ok := games[id]; ok {
				return rows(2, []driver.Value{g[0], g[1]}), true
			}
			return rows(2), true
		}
		return fakesql.Answer{}, false
	}
	w.soap.answers[""] = "ok"
	return w
}

func putLevel(w *world, body any, account string, headers map[string]string) answer {
	if headers == nil {
		headers = auth(adminToken)
	}
	return w.call(http.MethodPut, "/api/admin/accounts/"+account+"/level", body, headers)
}

func TestSearch(t *testing.T) {
	w := accountsWorld(t)
	expect(t, w.get("/api/admin/accounts?q=+arthas+", auth(adminToken)), http.StatusOK,
		`{"accounts": `+foundJSON+`, "more": false, "realms": `+realmsJSON+`}`)
	var asked []driver.Value
	for _, q := range w.db.Queries() {
		if strings.Contains(q.Query, "FROM auth.battlenet_accounts ba LEFT JOIN") {
			asked = q.Args
		}
	}
	if len(asked) < 3 || asked[1] != "%arthas%" || asked[2] != "%arthas%" {
		t.Errorf("searched with %v", asked)
	}
}

func TestSearchSaysThereAreMore(t *testing.T) {
	w := accountsWorld(t)
	inner := w.answers
	w.answers = func(query string, args []driver.Value) (fakesql.Answer, bool) {
		if strings.Contains(query, "FROM auth.battlenet_accounts ba LEFT JOIN") {
			out := make([][]driver.Value, 0, 51)
			for i := range 51 {
				out = append(out, []driver.Value{int64(100 + i), fmt.Sprintf("P%d@E.COM", i), nil, int64(0)})
			}
			return rows(4, out...), true
		}
		return inner(query, args)
	}
	a := w.get("/api/admin/accounts", auth(adminToken))
	list, _ := field(t, a, "accounts").([]any)
	if len(list) != 50 || field(t, a, "more") != true {
		t.Errorf("%d accounts, more %v", len(list), field(t, a, "more"))
	}
}

func TestBothNeedAnAdministrator(t *testing.T) {
	w := accountsWorld(t)
	expect(t, w.get("/api/admin/accounts", auth(playerToken)), http.StatusForbidden, "")
	expect(t, putLevel(w, map[string]any{"security": 3, "realm": -1}, "9", auth(playerToken)), http.StatusForbidden, "")
	expect(t, w.get("/api/admin/accounts", nil), http.StatusUnauthorized, "")
	if len(w.soap.commands()) != 0 {
		t.Errorf("sent %q", w.soap.commands())
	}
}

func TestALongQueryIsRefused(t *testing.T) {
	w := accountsWorld(t)
	expect(t, w.get("/api/admin/accounts?q="+strings.Repeat("a", 101), auth(adminToken)), http.StatusBadRequest,
		`{"error": "bad_request"}`)
	// counted in characters, after stripping, as Python's len()
	expect(t, w.get("/api/admin/accounts?q="+strings.Repeat("%C3%A9", 100)+"++", auth(adminToken)), http.StatusOK, "")
}

func TestAccountsDatabaseDownIs503(t *testing.T) {
	w := accountsWorld(t)
	inner := w.answers
	w.answers = func(query string, args []driver.Value) (fakesql.Answer, bool) {
		if query == "SELECT id, name FROM auth.realmlist ORDER BY id" {
			return fakesql.Answer{Err: errors.New("down")}, true
		}
		return inner(query, args)
	}
	expect(t, w.get("/api/admin/accounts", auth(adminToken)), http.StatusServiceUnavailable, "")
	expect(t, putLevel(w, map[string]any{"security": 1, "realm": -1}, "9", nil), http.StatusServiceUnavailable, "")
}

func TestSetLevel(t *testing.T) {
	for _, realm := range []int{-1, 74} {
		w := accountsWorld(t)
		expect(t, putLevel(w, map[string]any{"security": 2, "realm": realm}, "9", nil), http.StatusOK, `{"ok": true}`)
		if want := []string{fmt.Sprintf("account set gmlevel 7#1 2 %d", realm)}; !reflect.DeepEqual(w.soap.commands(), want) {
			t.Errorf("sent %q", w.soap.commands())
		}
	}
}

func TestBadLevelsAreNotSent(t *testing.T) {
	for _, c := range []struct {
		body any
		code string
	}{
		{map[string]any{"security": 4, "realm": -1}, "invalid_security"},
		{map[string]any{"security": -1, "realm": -1}, "invalid_security"},
		{map[string]any{"security": true, "realm": -1}, "invalid_security"},
		{map[string]any{"realm": -1}, "invalid_security"},
		{map[string]any{"security": 1}, "invalid_realm"},
		{map[string]any{"security": 1, "realm": 99}, "invalid_realm"},
		{map[string]any{"security": 1, "realm": "-1"}, "invalid_realm"},
		{map[string]any{"security": 1, "realm": false}, "invalid_realm"},
		{`{"security": 1, "realm": -1.0}`, "invalid_realm"},
	} {
		w := accountsWorld(t)
		expect(t, putLevel(w, c.body, "9", nil), http.StatusBadRequest, `{"error": "`+c.code+`"}`)
		if len(w.soap.commands()) != 0 {
			t.Errorf("%v: sent %q", c.body, w.soap.commands())
		}
	}
}

func TestOwnAccountIsRefused(t *testing.T) {
	w := accountsWorld(t)
	expect(t, putLevel(w, map[string]any{"security": 0, "realm": -1}, "2", nil), http.StatusConflict,
		`{"error": "own_account"}`)
	if len(w.soap.commands()) != 0 {
		t.Errorf("sent %q", w.soap.commands())
	}
}

func TestUnknownOrOddAccountIs404(t *testing.T) {
	for _, account := range []string{"404", "5", "99999999999999999999999"} {
		w := accountsWorld(t)
		expect(t, putLevel(w, map[string]any{"security": 1, "realm": -1}, account, nil), http.StatusNotFound,
			`{"error": "account_not_found"}`)
		if len(w.soap.commands()) != 0 {
			t.Errorf("sent %q", w.soap.commands())
		}
	}
}

// The account's id is a path integer: anything else is FastAPI's 422, before any authentication.
func TestANonIntegerAccountIs422(t *testing.T) {
	w := accountsWorld(t)
	expect(t, putLevel(w, map[string]any{"security": 1, "realm": -1}, "abc", map[string]string{}),
		http.StatusUnprocessableEntity, `{"detail": [{"type": "int_parsing", "loc": ["path", "account_id"],
		"msg": "Input should be a valid integer, unable to parse string as an integer", "input": "abc"}]}`)
}

func TestTheServersRefusalIsPassedOn(t *testing.T) {
	w := accountsWorld(t)
	w.soap.answers = map[string]any{"": soapError("Your security level is too low")}
	expect(t, putLevel(w, map[string]any{"security": 1, "realm": -1}, "9", nil), http.StatusBadRequest,
		`{"error": "Your security level is too low"}`)
}
