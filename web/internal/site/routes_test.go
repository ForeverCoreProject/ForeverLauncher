// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: GPL-2.0-or-later

package site

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// The route halves of test_breakingnews.py, test_games.py and test_launchernews.py.

func writeFile(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

// The client's download path, answered from NEWS_DIR and never cached.
func TestServicePathServesTheNews(t *testing.T) {
	s := testSite(t)
	const target = "/service/wow_forever/public/us/enUS"
	if empty := s.get(target, nil); empty.code != 200 || empty.body != "" {
		t.Fatalf("%d %q", empty.code, empty.body)
	}
	writeFile(t, filepath.Join(s.cfg.NewsDir, "breaking_news.txt"), "Up")
	a := s.get(target, nil)
	if a.code != 200 || a.body != "SERVERALERT:\n<html><body><p>Up</p></body></html>" {
		t.Errorf("%d %q", a.code, a.body)
	}
	if a.header.Get("Cache-Control") != "no-store" || a.header.Get("Content-Type") != "text/html; charset=UTF-8" {
		t.Error(a.header)
	}
}

var (
	forever = map[string]any{
		"id": "forever", "name": "WoW Forever", "flavor": "forever", "enabled": true, "realms": []any{"forever"},
		"client": map[string]any{
			"products": []any{"wowf", "wow_classic_beta"}, "gameDirs": []any{"_forever_", "_classic_beta_"},
			"exes": []any{"Wow.exe", "Wow-ARM64.exe", "WowB.exe"}, "portal": "trinity.actual.battle.net",
		},
	}
	cata = map[string]any{
		"id": "cata-classic", "name": "Cataclysm Classic", "flavor": "cata-classic", "enabled": false,
		"realms": []any{"classic"},
		"client": map[string]any{
			"products": []any{"wow_classic"}, "gameDirs": []any{"_classic_"}, "exes": []any{"WowClassic.exe"},
			"macApp": "World of Warcraft Classic.app", "build": float64(60895), "portal": "trinity.actual.battle.net",
		},
	}
)

func TestWithoutTheFileTheAPIServesForeverAlone(t *testing.T) {
	s := testSite(t)
	a := s.get("/api/games", nil)
	if a.code != 200 || !reflect.DeepEqual(decode(t, a), []any{forever}) || a.header.Get("Cache-Control") != "no-store" {
		t.Errorf("%d %s", a.code, a.body)
	}
}

func TestTheAPIServesTheFilesValidEntriesAndFollowsEdits(t *testing.T) {
	s := testSite(t)
	data, _ := json.Marshal([]any{forever, cata, map[string]any{"id": "broken"}})
	writeFile(t, s.cfg.GamesFile, string(data))
	if got := decode(t, s.get("/api/games", nil)); !reflect.DeepEqual(got, []any{forever, cata}) {
		t.Error(got)
	}
	data, _ = json.Marshal([]any{cata})
	writeFile(t, s.cfg.GamesFile, string(data))
	if got := decode(t, s.get("/api/games", nil)); !reflect.DeepEqual(got, []any{cata}) {
		t.Error(got)
	}
}

const posts = `[{"tag": "Server", "title": "Welcome <b>all</b>", "body": "Raids open", "url": "https://play.example.com/blog/1",
 "image": "/static/img/post.png", "date": "2026-12-13", "locales": {"fr": {"tag": "Serveur", "title": "Bienvenue"}}},
 {"title": "Launcher 1.5", "url": "javascript:alert(1)", "image": "//evil.example.com/x.png"}]`

func newsSite(t *testing.T) *Site {
	t.Helper()
	s := testSite(t)
	s.WorldOnline = func(context.Context) bool { return true }
	s.Players = func(context.Context) (int, bool) { return 0, true }
	return s
}

func TestAPINewsIsEmptyWithoutAFile(t *testing.T) {
	s := newsSite(t)
	if a := s.get("/api/news", nil); a.code != 200 || a.body != "[]" {
		t.Errorf("%d %s", a.code, a.body)
	}
	writeFile(t, filepath.Join(s.cfg.NewsDir, "launcher_news.json"), "{broken")
	if a := s.get("/api/news", nil); a.body != "[]" {
		t.Error(a.body)
	}
}

func TestAPINewsServesTheFileInTheAskedLanguage(t *testing.T) {
	s := newsSite(t)
	writeFile(t, filepath.Join(s.cfg.NewsDir, "launcher_news.json"), posts)
	var got []map[string]any
	_ = json.Unmarshal([]byte(s.get("/api/news", nil).body), &got)
	if len(got) != 2 || got[0]["title"] != "Welcome <b>all</b>" || got[1]["title"] != "Launcher 1.5" {
		t.Error(got)
	}
	_ = json.Unmarshal([]byte(s.get("/api/news?lang=fr", nil).body), &got)
	if got[0]["title"] != "Bienvenue" {
		t.Error(got)
	}
	_ = json.Unmarshal([]byte(s.get("/api/news", map[string]string{"Accept-Language": "fr-FR"}).body), &got)
	if got[0]["tag"] != "Serveur" {
		t.Error(got)
	}
}

func TestPageFallsBackToTheBuiltInCards(t *testing.T) {
	s := newsSite(t)
	const card = "New launcher: automatic login, Linux, Windows and Mac"
	if !strings.Contains(s.get("/?lang=en", nil).body, card) {
		t.Error("no built-in card")
	}
	writeFile(t, filepath.Join(s.cfg.NewsDir, "launcher_news.json"), "not json")
	if !strings.Contains(s.get("/?lang=en", nil).body, card) {
		t.Error("no built-in card with a broken file")
	}
}

func TestPageShowsTheFileEscaped(t *testing.T) {
	s := newsSite(t)
	writeFile(t, filepath.Join(s.cfg.NewsDir, "launcher_news.json"), posts)
	page := s.get("/?lang=en", nil).body
	if strings.Contains(page, "New launcher: automatic login") ||
		!strings.Contains(page, "Welcome &lt;b&gt;all&lt;/b&gt;") ||
		!strings.Contains(page, `href="https://play.example.com/blog/1"`) ||
		strings.Contains(page, "javascript:") {
		t.Error(page)
	}
	if !strings.Contains(s.get("/?lang=fr", nil).body, "Bienvenue") {
		t.Error("French")
	}
}

func TestTheStatusPill(t *testing.T) {
	s := newsSite(t)
	for _, c := range []struct {
		want    string
		players int
		counted bool
	}{{"Online · 1 player\n", 1, true}, {"Online · 2 players\n", 2, true}, {`data-online="yes"`, 0, false}} {
		s.Players = func(context.Context) (int, bool) { return c.players, c.counted }
		if page := s.get("/?lang=en", nil).body; !strings.Contains(page, c.want) {
			t.Errorf("no %q", c.want)
		}
	}
}

func TestDownloadsFromTheDownloadsFolder(t *testing.T) {
	s := testSite(t)
	writeFile(t, filepath.Join(s.cfg.DownloadsDir, "Forever_1.0_x64-setup.exe"), "exe")
	writeFile(t, filepath.Join(s.cfg.DownloadsDir, "Forever_1.1_x64-setup.exe"), "newer")
	a := s.get("/download/windows", nil)
	if a.code != 200 || a.body != "newer" ||
		a.header.Get("Content-Disposition") != `attachment; filename="Forever_1.1_x64-setup.exe"` ||
		a.header.Get("Content-Type") != "application/octet-stream" {
		t.Errorf("%d %v", a.code, a.header)
	}
	if page := s.get(
		"/?lang=en",
		nil,
	).body; !strings.Contains(page, `href="/download/windows"`) ||
		strings.Contains(page, `href="/download/linux"`) {
		t.Error("the buttons")
	}
	s.cfg.LauncherLinuxURL = "https://example.com/a b.AppImage"
	if a := s.get(
		"/download/linux",
		nil,
	); a.code != 307 ||
		a.header.Get("Location") != "https://example.com/a%20b.AppImage" {
		t.Errorf("%d %v", a.code, a.header)
	}
}
