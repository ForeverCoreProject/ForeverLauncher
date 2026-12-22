// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: GPL-2.0-or-later

package games

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/pyjson"
)

// test_games.py LoadTest; ApiTest is in the site package.

const (
	Forever = `{"id": "forever", "name": "WoW Forever", "flavor": "forever", "enabled": true, "realms": ["forever"],
	  "client": {"products": ["wowf", "wow_classic_beta"], "gameDirs": ["_forever_", "_classic_beta_"],
	             "exes": ["Wow.exe", "Wow-ARM64.exe", "WowB.exe"], "portal": "trinity.actual.battle.net"}}`
	Cata = `{"id": "cata-classic", "name": "Cataclysm Classic", "flavor": "cata-classic", "enabled": false,
	  "realms": ["classic"],
	  "client": {"products": ["wow_classic"], "gameDirs": ["_classic_"], "exes": ["WowClassic.exe"],
	             "macApp": "World of Warcraft Classic.app", "build": 60895, "portal": "trinity.actual.battle.net"}}`
)

// JSON is v written as the website writes it; a string is read as JSON first, so expectations can be literals.
func JSON(t *testing.T, v any) string {
	t.Helper()
	if s, ok := v.(string); ok {
		var err error
		if v, err = pyjson.Decode([]byte(s)); err != nil {
			t.Fatalf("bad JSON %q: %v", s, err)
		}
	}
	b, err := pyjson.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func file(t *testing.T) string {
	t.Helper()
	return filepath.Join(t.TempDir(), "games.json")
}

func write(t *testing.T, path, data string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
}

func same(t *testing.T, got any, want string) {
	t.Helper()
	if g, w := JSON(t, got), JSON(t, want); g != w {
		t.Errorf("got  %s\nwant %s", g, w)
	}
}

func TestTheBuiltInListIsTheDeployReposForeverEntry(t *testing.T) {
	same(t, Default(), "["+Forever+"]")
}

func TestNoFileGivesForeverAlone(t *testing.T) { same(t, Load(file(t)), "["+Forever+"]") }

func TestTheDeployReposFileComesBackAsWritten(t *testing.T) {
	p := file(t)
	write(t, p, "["+Forever+","+Cata+"]")
	same(t, Load(p), "["+Forever+","+Cata+"]")
}

func TestBrokenJSONOrNotAListGivesForeverAlone(t *testing.T) {
	p := file(t)
	for _, text := range []string{"[{", `{"id": "forever"}`, `"forever"`, ""} {
		write(t, p, text)
		same(t, Load(p), "["+Forever+"]")
	}
}

// broken is CATA with one change: a key, or client_<key> for a key of its client.
func broken(t *testing.T, key, value string) string {
	t.Helper()
	e, _ := pyjson.Decode([]byte(Cata))
	o := pyjson.As[*pyjson.Object](e)
	v, err := pyjson.Decode([]byte(value))
	if err != nil {
		t.Fatal(err)
	}
	if k, ok := strings.CutPrefix(key, "client_"); ok {
		c, _ := o.Get("client")
		pyjson.As[*pyjson.Object](c).Set(k, v)
	} else {
		o.Set(key, v)
	}
	return JSON(t, o)
}

func TestMalformedEntriesAreDroppedAndTheRestKept(t *testing.T) {
	bad := []string{
		`"cata"`, "null", "[]", "{}",
		broken(t, "id", `""`), broken(t, "id", "7"), broken(t, "name", "null"), broken(t, "client", `"x"`),
		broken(t, "enabled", `"yes"`),
		broken(t, "realms", "[]"), broken(t, "realms", `"classic"`),
		broken(t, "client_products", "[]"), broken(t, "client_products", `["ok", ""]`),
		broken(t, "client_gameDirs", `"_classic_"`),
		broken(t, "client_exes", "[3]"), broken(t, "client_portal", `""`), broken(t, "client_macApp", `""`),
		broken(t, "client_build", `"60895"`),
		broken(t, "client_build", "-1"), broken(t, "client_build", "true"),
		// names the launcher joins to a path must stay names
		broken(t, "client_gameDirs", `["../elsewhere"]`), broken(t, "client_exes", `["bin/Wow.exe"]`),
		broken(t, "client_exes", `["..\\Wow.exe"]`), broken(t, "client_macApp", `".."`),
	}
	p := file(t)
	write(t, p, "["+strings.Join(bad, ",")+","+Cata+","+Forever+"]")
	same(t, Load(p), "["+Cata+","+Forever+"]")
}

func TestAFileWithNoValidEntryGivesForeverAlone(t *testing.T) {
	p := file(t)
	write(t, p, `[{"id": "x"}]`)
	same(t, Load(p), "["+Forever+"]")
	write(t, p, "[]")
	same(t, Load(p), "["+Forever+"]")
}

func TestOptionalKeysDefaultAndUnknownKeysAreDropped(t *testing.T) {
	p := file(t)
	write(t, p, `[{"id": "x", "name": "X", "extra": 1,
	  "client": {"products": ["p"], "gameDirs": ["_x_"], "exes": ["X.exe"], "portal": "h", "junk": 2}}]`)
	same(t, Load(p), `[{"id": "x", "name": "X", "flavor": "x", "enabled": false, "realms": [],
	  "client": {"products": ["p"], "gameDirs": ["_x_"], "exes": ["X.exe"], "portal": "h"}}]`)
}

func TestARepeatedIDKeepsTheFirst(t *testing.T) {
	p := file(t)
	second := strings.Replace(Forever, `"WoW Forever"`, `"Another"`, 1)
	write(t, p, "["+Forever+","+second+"]")
	same(t, Load(p), "["+Forever+"]")
}
