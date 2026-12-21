// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: GPL-2.0-or-later

package launchernews

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

// test_launchernews.py LoadTest; the route tests are in the site package.

// Posts is test_launchernews.py's POSTS.
const Posts = `[
 {"tag": "Server", "title": "Welcome <b>all</b>", "body": "Raids open", "url": "https://play.example.com/blog/1",
  "image": "/static/img/post.png", "date": "2026-12-13", "locales": {"fr": {"tag": "Serveur", "title": "Bienvenue"}}},
 {"title": "Launcher 1.5", "url": "javascript:alert(1)", "image": "//evil.example.com/x.png"}
]`

func write(t *testing.T, dir, text string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, File), []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestAbsentFileMeansBuiltIn(t *testing.T) {
	dir := t.TempDir()
	if Load(dir, "en") != nil || Load(filepath.Join(dir, "absent"), "en") != nil {
		t.Error("want nil without a file")
	}
}

func TestMalformedFilesMeanBuiltIn(t *testing.T) {
	dir := t.TempDir()
	for _, bad := range []string{"{not json", `{"title": "an object, not a list"}`, "[]", `[{"tag": "no title"}, 3, "x"]`, ""} {
		write(t, dir, bad)
		if got := Load(dir, "en"); got != nil {
			t.Errorf("%q: got %v, want nil", bad, got)
		}
	}
}

func TestPostsAndTheirLocale(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, Posts)
	en := Load(dir, "en")
	want := Post{
		"Server",
		"Welcome <b>all</b>",
		"Raids open",
		"https://play.example.com/blog/1",
		"/static/img/post.png",
		"2026-12-13",
	}
	if !reflect.DeepEqual(en[0], want) {
		t.Errorf("en[0] = %+v", en[0])
	}
	fr := Load(dir, "fr")
	if fr[0].Tag != "Serveur" || fr[0].Title != "Bienvenue" || fr[0].Body != "Raids open" {
		t.Errorf("fr[0] = %+v", fr[0])
	}
}

func TestUnsafeLinksAreDropped(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, Posts)
	second := Load(dir, "en")[1]
	if second != (Post{Title: "Launcher 1.5"}) {
		t.Errorf("second = %+v", second)
	}
}

func TestEditsShowWithoutRestart(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, `[{"title": "first"}]`)
	if Load(dir, "en")[0].Title != "first" {
		t.Error("first")
	}
	write(t, dir, `[{"title": "second"}]`)
	if Load(dir, "en")[0].Title != "second" {
		t.Error("second")
	}
}
