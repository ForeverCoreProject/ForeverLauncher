// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: GPL-2.0-or-later

// Package games is the games this server offers, served to the launcher at /api/games.
//
// A deployment lists them in a JSON file (GAMES_FILE, default /games/games.json), for example WoW Forever and a
// Cataclysm Classic realm. Each entry names the game's realms and how the launcher finds its client: the Battle.net
// product rows of .build.info, the game folders, the executables, the macOS app and the portal. Malformed entries are
// dropped; a missing or unreadable file gives the built-in list, WoW Forever alone, so a server that never wrote one
// serves exactly what the launcher assumed before. The launcher keeps only the enabled games.
package games

import (
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"math/big"
	"os"
	"strings"

	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/py"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/pyjson"
)

func strs(s ...string) []any {
	out := make([]any, len(s))
	for i, v := range s {
		out[i] = v
	}
	return out
}

// Default is the built-in list: WoW Forever alone.
func Default() []any {
	return []any{pyjson.Obj(
		"id", "forever",
		"name", "WoW Forever",
		"flavor", "forever",
		"enabled", true,
		"realms", strs("forever"),
		"client", pyjson.Obj(
			"products", strs("wowf", "wow_classic_beta"),
			"gameDirs", strs("_forever_", "_classic_beta_"),
			"exes", strs("Wow.exe", "Wow-ARM64.exe", "WowB.exe"),
			"portal", "trinity.actual.battle.net",
		),
	)}
}

func text(v any) bool {
	s, ok := v.(string)
	return ok && py.Strip(s) != ""
}

func texts(v any) bool {
	list, ok := v.([]any)
	if !ok || len(list) == 0 {
		return false
	}
	for _, e := range list {
		if !text(e) {
			return false
		}
	}
	return true
}

// plainName is a file or folder name the launcher joins to a path: no separators, no parent references.
func plainName(s string) bool {
	return !strings.ContainsAny(s, `/\`) && s != "." && s != ".."
}

func get(o *pyjson.Object, key string, def any) any {
	if v, ok := o.Get(key); ok {
		return v
	}
	return def
}

// positiveInt is Python's isinstance(build, int) and not bool and build > 0.
func positiveInt(v any) bool {
	n, ok := v.(json.Number)
	if !ok || !pyjson.IsInt(n) {
		return false
	}
	i, ok := new(big.Int).SetString(string(n), 10)
	return ok && i.Sign() > 0
}

// Clean is the entry as the launcher gets it, or nil when it is malformed. Unknown keys are dropped.
func Clean(entry any) *pyjson.Object {
	e, ok := entry.(*pyjson.Object)
	if !ok {
		return nil
	}
	client, ok := pyjson.Get(e, "client").(*pyjson.Object)
	if !text(pyjson.Get(e, "id")) || !text(pyjson.Get(e, "name")) || !ok {
		return nil
	}
	if _, ok := get(e, "enabled", false).(bool); !ok || !texts(get(e, "realms", strs("x"))) {
		return nil
	}
	for _, k := range []string{"products", "gameDirs", "exes"} {
		if !texts(pyjson.Get(client, k)) {
			return nil
		}
	}
	if !text(pyjson.Get(client, "portal")) {
		return nil
	}
	names := append(
		append([]any{}, pyjson.As[[]any](pyjson.Get(client, "gameDirs"))...),
		pyjson.As[[]any](pyjson.Get(client, "exes"))...,
	)
	if pyjson.Has(client, "macApp") {
		if !text(pyjson.Get(client, "macApp")) {
			return nil
		}
		names = append(names, pyjson.Get(client, "macApp"))
	}
	for _, n := range names {
		if !plainName(pyjson.As[string](n)) {
			return nil
		}
	}
	if build, ok := client.Get("build"); ok && build != nil && !positiveInt(build) {
		return nil
	}
	outClient := pyjson.NewObject()
	for _, k := range []string{"products", "gameDirs", "exes", "macApp", "build", "portal"} {
		if v, ok := client.Get(k); ok {
			outClient.Set(k, v)
		}
	}
	flavor := pyjson.Get(e, "id")
	if text(pyjson.Get(e, "flavor")) {
		flavor = pyjson.Get(e, "flavor")
	}
	realms := pyjson.As[[]any](get(e, "realms", []any{}))
	return pyjson.Obj(
		"id", pyjson.Get(e, "id"),
		"name", pyjson.Get(e, "name"),
		"flavor", flavor,
		"enabled", get(e, "enabled", false),
		"realms", append([]any{}, realms...),
		"client", outClient,
	)
}

// Load is the valid entries of the file (duplicates of an id keep the first), or the built-in list when the file is
// missing, unreadable or has no valid entry. It is read on every call, so an edit shows without a restart.
func Load(path string) []any {
	data, err := os.ReadFile(path) //nolint:gosec // the operator's GAMES_FILE
	if errors.Is(err, fs.ErrNotExist) {
		return Default()
	}
	var raw any
	if err == nil {
		text, ok := py.ReadText(data)
		if !ok {
			err = errors.New("not UTF-8")
		} else {
			raw, err = pyjson.Decode([]byte(text))
		}
	}
	if err != nil {
		slog.Warn("games file unreadable: serving the built-in list", "path", path, "error", err)
		return Default()
	}
	list, ok := raw.([]any)
	if !ok {
		slog.Warn("games file is not a JSON list: serving the built-in list", "path", path)
		return Default()
	}
	var games []any
	seen := map[string]bool{}
	for _, entry := range list {
		game := Clean(entry)
		if game == nil {
			slog.Warn("games file: dropped a malformed entry", "path", path)
			continue
		}
		id := pyjson.Str(pyjson.Get(game, "id"))
		if seen[id] {
			continue
		}
		seen[id] = true
		games = append(games, game)
	}
	if len(games) == 0 {
		slog.Warn("games file has no valid entry: serving the built-in list", "path", path)
		return Default()
	}
	return games
}
