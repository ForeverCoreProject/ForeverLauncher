// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: GPL-2.0-or-later

package community

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/fakehttp"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/gallery"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/pyjson"
)

// test_community.py, against a stand-in GitHub shaped like the real one: releases/latest with assets carrying a
// digest, the BigWigs packager's release.json, and the zips. Also test_gallery.py's CommunityReadmeTest.

func makeZip(folder, interfaces string, extra map[string]string) []byte {
	if folder == "" {
		folder = "BugSack"
	}
	if interfaces == "" {
		interfaces = "11509, 16001, 120107"
	}
	var buf bytes.Buffer
	z := zip.NewWriter(&buf)
	add := func(name, body string) {
		w, _ := z.Create(name)
		_, _ = w.Write([]byte(body))
	}
	add(
		folder+"/"+folder+".toc",
		fmt.Sprintf(
			"## Interface: %s\n## Title: %s\n## Notes: Shows errors\n## Author: Funkydude\n## Version: v12.1.12\n",
			interfaces,
			folder,
		),
	)
	add(folder+"/core.lua", "-- code")
	for n, b := range extra {
		add(n, b)
	}
	_ = z.Close()
	return buf.Bytes()
}

type repoFake struct {
	releaseJSON any
	digests     map[string]string
	assets      [][2]any
}

type fakeGitHub struct {
	repos map[string]*repoFake
	seen  []string
}

func newFake() *fakeGitHub { return &fakeGitHub{repos: map[string]*repoFake{}} }

func (g *fakeGitHub) add(repo string, assets [][2]any, releaseJSON any, digests map[string]string) {
	g.repos[repo] = &repoFake{assets: assets, releaseJSON: releaseJSON, digests: digests}
}

func dl(repo, name string) string {
	return "https://github.com/" + repo + "/releases/download/v1/" + name
}

func hexsum(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }

func (g *fakeGitHub) serve(r *http.Request) *http.Response {
	u := r.URL.String()
	g.seen = append(g.seen, u)
	for repo, rf := range g.repos {
		if u == "https://api.github.com/repos/"+repo+"/releases/latest" ||
			u == "https://api.github.com/repos/"+repo+"/releases/tags/v1" {
			assets := make([]any, 0, len(rf.assets))
			for _, a := range rf.assets {
				name, data := pyjson.As[string](a[0]), pyjson.As[[]byte](a[1])
				digest, ok := rf.digests[name]
				if !ok {
					digest = "sha256:" + hexsum(data)
				}
				assets = append(
					assets,
					map[string]any{"name": name, "size": len(data), "digest": digest, "browser_download_url": dl(repo, name)},
				)
			}
			if rf.releaseJSON != nil {
				data, _ := json.Marshal(rf.releaseJSON)
				assets = append(
					assets,
					map[string]any{
						"name":                 "release.json",
						"size":                 len(data),
						"digest":               "sha256:" + hexsum(data),
						"browser_download_url": dl(repo, "release.json"),
					},
				)
			}
			return fakehttp.JSON(
				200,
				map[string]any{
					"tag_name":     "v1",
					"published_at": "2026-12-11T10:00:00Z",
					"body":         "## Changes\n- fixed things",
					"assets":       assets,
				},
			)
		}
		if u == "https://api.github.com/repos/"+repo {
			return fakehttp.JSON(200, map[string]any{
				"html_url":    "https://github.com/" + repo,
				"description": "A repo description",
				"owner": map[string]any{
					"login":      strings.Split(repo, "/")[0],
					"avatar_url": "https://avatars.githubusercontent.com/u/1",
				},
			})
		}
		if u == dl(repo, "release.json") {
			return fakehttp.JSON(200, rf.releaseJSON)
		}
		for _, a := range rf.assets {
			if u == dl(repo, pyjson.As[string](a[0])) {
				return fakehttp.Bytes(200, pyjson.As[[]byte](a[1]))
			}
		}
	}
	return fakehttp.JSON(404, map[string]any{"message": "Not Found"})
}

func packager(filename string, flavors [][2]any) any {
	if flavors == nil {
		flavors = [][2]any{{"classic", 11509}, {"forever", 16001}}
	}
	meta := make([]any, 0, len(flavors))
	for _, f := range flavors {
		meta = append(meta, map[string]any{"flavor": f[0], "interface": f[1]})
	}
	return map[string]any{
		"releases": []any{
			map[string]any{"name": "X", "version": "v1", "filename": filename, "nolib": false, "metadata": meta},
		},
	}
}

type env struct {
	gh     *fakeGitHub
	github *GitHub
}

func setup() *env {
	gh := newFake()
	g := NewGitHub("-")
	g.Token = ""
	g.HTTP = fakehttp.Client(gh.serve)
	return &env{gh, g}
}

var ctx = context.Background()

func (e *env) entry(t *testing.T, repo string, extra ...any) (*pyjson.Object, string) {
	t.Helper()
	src := pyjson.Obj(append([]any{"repo", repo}, extra...)...)
	got, why, err := e.github.Entry(ctx, src)
	if err != nil {
		t.Fatal(err)
	}
	return got, why
}

func get(e *pyjson.Object, k string) any { return pyjson.Get(e, k) }

func TestReleaseJSONForeverZip(t *testing.T) {
	e := setup()
	z := makeZip("", "", nil)
	e.gh.add("funkydude/BugSack", [][2]any{{"BugSack-v12.1.12.zip", z}}, packager("BugSack-v12.1.12.zip", nil), nil)
	got, why := e.entry(t, "funkydude/BugSack", "tags", []any{"Debug"}, "featured", true)
	if why != "ok" {
		t.Fatal(why)
	}
	check := [][2]any{
		{get(got, "id"), "BugSack"},
		{get(got, "source"), "github"},
		{get(got, "name"), "BugSack"},
		{get(got, "author"), "Funkydude"},
		{get(got, "version"), "1"},
		{get(got, "repo"), "funkydude/BugSack"},
		{get(got, "asset"), ""},
		{get(got, "sha256"), hexsum(z)},
		{get(got, "download"), "https://github.com/funkydude/BugSack/releases/download/v1/BugSack-v12.1.12.zip"},
		{get(got, "folders"), []any{"BugSack"}},
		{get(got, "tags"), []any{"Debug"}},
		{get(got, "featured"), true},
		{get(got, "updated"), "2026-12-11"},
		{get(got, "homepage"), "https://github.com/funkydude/BugSack"},
	}
	for i, c := range check {
		if !reflect.DeepEqual(c[0], c[1]) {
			t.Errorf("%d: %v, want %v", i, c[0], c[1])
		}
	}
	if !strings.Contains(pyjson.Text(get(got, "changelog")), "- fixed things") {
		t.Error("changelog")
	}
}

func TestTagPinsTheRelease(t *testing.T) {
	e := setup()
	e.gh.add(
		"funkydude/BugSack",
		[][2]any{{"BugSack-v12.1.12.zip", makeZip("", "", nil)}},
		packager("BugSack-v12.1.12.zip", nil),
		nil,
	)
	got, why := e.entry(t, "funkydude/BugSack", "tag", "v1")
	if why != "ok" || get(got, "version") != "1" || get(got, "pinned") != true {
		t.Errorf("%s %v", why, got)
	}
	if !slices.Contains(e.gh.seen, "https://api.github.com/repos/funkydude/BugSack/releases/tags/v1") ||
		slices.Contains(e.gh.seen, "https://api.github.com/repos/funkydude/BugSack/releases/latest") {
		t.Errorf("seen %v", e.gh.seen)
	}
}

func TestWithoutTagTheLatestRelease(t *testing.T) {
	e := setup()
	e.gh.add(
		"funkydude/BugSack",
		[][2]any{{"BugSack-v12.1.12.zip", makeZip("", "", nil)}},
		packager("BugSack-v12.1.12.zip", nil),
		nil,
	)
	got, _ := e.entry(t, "funkydude/BugSack", "tag", "  ")
	if get(got, "pinned") != false ||
		!slices.Contains(e.gh.seen, "https://api.github.com/repos/funkydude/BugSack/releases/latest") {
		t.Error("not the latest")
	}
	for _, u := range e.gh.seen {
		if strings.Contains(u, "/releases/tags/") {
			t.Error(u)
		}
	}
}

func TestAPinnedTagThatDoesNotExistIsSkipped(t *testing.T) {
	e := setup()
	e.gh.add(
		"funkydude/BugSack",
		[][2]any{{"BugSack-v12.1.12.zip", makeZip("", "", nil)}},
		packager("BugSack-v12.1.12.zip", nil),
		nil,
	)
	got, why := e.entry(t, "funkydude/BugSack", "tag", "v9")
	if got != nil || why != "no release v9 (404)" {
		t.Errorf("%v %q", got, why)
	}
}

func TestTagIsQuotedIntoOnePathSegment(t *testing.T) {
	if got := ReleaseURL(
		pyjson.Obj("repo", "o/r", "tag", "../../x y"),
	); got != "https://api.github.com/repos/o/r/releases/tags/..%2F..%2Fx%20y" {
		t.Error(got)
	}
}

func TestReleaseJSONWithoutForeverIsSkipped(t *testing.T) {
	e := setup()
	e.gh.add(
		"a/b",
		[][2]any{{"X.zip", makeZip("X", "", nil)}},
		packager("X.zip", [][2]any{{"classic", 11509}, {"mainline", 120107}}),
		nil,
	)
	got, why := e.entry(t, "a/b")
	if got != nil || !strings.Contains(why, "no WoW Forever zip") {
		t.Errorf("%v %q", got, why)
	}
}

func TestNolibZipNotChosen(t *testing.T) {
	e := setup()
	rj := map[string]any{"releases": []any{
		map[string]any{
			"filename": "X-nolib.zip",
			"nolib":    true,
			"metadata": []any{map[string]any{"flavor": "forever", "interface": 16001}},
		},
		map[string]any{
			"filename": "X.zip",
			"nolib":    false,
			"metadata": []any{map[string]any{"flavor": "forever", "interface": 16001}},
		},
	}}
	e.gh.add("a/b", [][2]any{{"X-nolib.zip", makeZip("X", "", nil)}, {"X.zip", makeZip("X", "", nil)}}, rj, nil)
	got, _ := e.entry(t, "a/b")
	if !strings.HasSuffix(pyjson.Text(get(got, "download")), "/X.zip") {
		t.Error(get(got, "download"))
	}
}

func TestNoReleaseJSONReadsTheTOC(t *testing.T) {
	e := setup()
	e.gh.add("a/yes", [][2]any{{"Yes.zip", makeZip("Yes", "11509, 16001", nil)}}, nil, nil)
	e.gh.add("a/no", [][2]any{{"No.zip", makeZip("No", "11509, 120107", nil)}}, nil, nil)
	if _, why := e.entry(t, "a/yes"); why != "ok" {
		t.Error(why)
	}
	if got, why := e.entry(t, "a/no"); got != nil || !strings.Contains(why, "no zip for WoW Forever") {
		t.Errorf("%v %q", got, why)
	}
}

func TestDigestMismatchRefused(t *testing.T) {
	e := setup()
	e.gh.add(
		"a/b",
		[][2]any{{"X.zip", makeZip("X", "", nil)}},
		packager("X.zip", nil),
		map[string]string{"X.zip": "sha256:" + strings.Repeat("0", 64)},
	)
	if got, _ := e.entry(t, "a/b"); got != nil {
		t.Error("a zip that doesn't match GitHub's published digest is never offered")
	}
}

func TestNoDigestNotOffered(t *testing.T) {
	e := setup()
	e.gh.add(
		"a/b",
		[][2]any{{"X.zip", makeZip("X", "", nil)}},
		packager("X.zip", nil),
		map[string]string{"X.zip": ""},
	)
	if got, _ := e.entry(t, "a/b"); got != nil {
		t.Error(got)
	}
}

func TestUnsafeZipRefused(t *testing.T) {
	e := setup()
	e.gh.add(
		"a/b",
		[][2]any{{"X.zip", makeZip("X", "", map[string]string{"../escape.lua": "x"})}},
		packager("X.zip", nil),
		nil,
	)
	if got, _ := e.entry(t, "a/b"); got != nil {
		t.Error(got)
	}
}

func TestZipDownloadedOncePerVersion(t *testing.T) {
	e := setup()
	e.gh.add("funkydude/BugSack", [][2]any{{"B.zip", makeZip("", "", nil)}}, packager("B.zip", nil), nil)
	e.entry(t, "funkydude/BugSack")
	e.entry(t, "funkydude/BugSack")
	n := 0
	for _, u := range e.gh.seen {
		if strings.HasSuffix(u, "/B.zip") {
			n++
		}
	}
	if n != 1 {
		t.Errorf("downloaded %d times", n)
	}
}

func TestAssetPrefixPicksOneAddonOfAPack(t *testing.T) {
	e := setup()
	e.gh.add(
		"me/Pack",
		[][2]any{
			{"ForeverDots-1.2.1.zip", makeZip("ForeverDots", "16001", nil)},
			{"ForeverBots-1.0.1.zip", makeZip("ForeverBots", "16001", nil)},
		},
		nil,
		nil,
	)
	got, why := e.entry(t, "me/Pack", "asset", "ForeverBots-")
	if why != "ok" || get(got, "id") != "ForeverBots" || !reflect.DeepEqual(get(got, "folders"), []any{"ForeverBots"}) ||
		get(
			got,
			"repo",
		) != "me/Pack" || get(got, "asset") != "ForeverBots-" || !strings.HasSuffix(pyjson.Text(get(got, "download")), "/ForeverBots-1.0.1.zip") {
		t.Errorf("%q %v", why, got)
	}
	if other, _ := e.entry(t, "me/Pack", "asset", "ForeverDots-"); get(other, "id") != "ForeverDots" {
		t.Error(other)
	}
}

func TestAssetPrefixMatchingNothingIsSkipped(t *testing.T) {
	e := setup()
	e.gh.add("me/Pack", [][2]any{{"ForeverDots-1.2.1.zip", makeZip("ForeverDots", "16001", nil)}}, nil, nil)
	if got, why := e.entry(
		t,
		"me/Pack",
		"asset",
		"Missing-",
	); got != nil ||
		!strings.Contains(why, "no zip for WoW Forever") {
		t.Errorf("%v %q", got, why)
	}
}

func ids(entries []any) []any {
	out := make([]any, 0, len(entries))
	for _, e := range entries {
		out = append(out, pyjson.Get(e, "id"))
	}
	return out
}

func TestOneRepoManyEntriesInSync(t *testing.T) {
	e := setup()
	folder, cache := t.TempDir(), filepath.Join(t.TempDir(), "c.json")
	_ = os.WriteFile(
		filepath.Join(folder, "sources.json"),
		[]byte(`[{"repo": "me/Pack", "asset": "A-"}, {"repo": "me/Pack", "asset": "B-"}]`),
		0o600,
	)
	e.gh.add(
		"me/Pack",
		[][2]any{{"A-1.zip", makeZip("A", "16001", nil)}, {"B-1.zip", makeZip("B", "16001", nil)}},
		nil,
		nil,
	)
	if got := ids(New(folder, cache, e.github).Sync(ctx)); !reflect.DeepEqual(got, []any{"A", "B"}) {
		t.Error(got)
	}
}

func TestSyncCacheAndMerge(t *testing.T) {
	e := setup()
	folder, cache := t.TempDir(), filepath.Join(t.TempDir(), "c.json")
	_ = os.WriteFile(
		filepath.Join(folder, "sources.json"),
		[]byte(`[{"repo": "funkydude/BugSack"}, {"repo": "a/missing"}, {"repo": "bad repo name"}]`),
		0o600,
	)
	e.gh.add("funkydude/BugSack", [][2]any{{"B.zip", makeZip("", "", nil)}}, packager("B.zip", nil), nil)
	c := New(folder, cache, e.github)
	out := c.Sync(ctx)
	if !reflect.DeepEqual(ids(out), []any{"BugSack"}) {
		t.Error(ids(out))
	}
	if _, ok := c.Skipped().Get("a/missing"); !ok {
		t.Error("a/missing not skipped")
	}
	if _, ok := c.Skipped().Get("bad repo name"); ok {
		t.Error("a malformed repo name is ignored outright")
	}
	if got := ids(New(folder, cache, e.github).Entries()); !reflect.DeepEqual(got, []any{"BugSack"}) {
		t.Error("the cache survives a restart", got)
	}
	own := []any{
		pyjson.Obj("id", "BugSack", "folders", []any{"BugSack"}, "source", "server"),
		pyjson.Obj("id", "Overseer", "folders", []any{"Overseer"}),
	}
	merged, err := Merged(own, out)
	if err != nil {
		t.Fatal(err)
	}
	sources := make([]any, 0, len(merged))
	for _, m := range merged {
		sources = append(sources, pyjson.Get(m, "source"))
	}
	if !reflect.DeepEqual(sources, []any{"server", nil}) {
		t.Error("the server's own copy wins", sources)
	}
	if m, _ := Merged([]any{}, out); len(m) != 1 {
		t.Error(m)
	}
}

func TestReadmeImagesResolvedAgainstTheReadmeFolder(t *testing.T) {
	readme := base64.StdEncoding.EncodeToString([]byte("![Main](img/main.png)\n![b](https://img.shields.io/x)"))
	g := NewGitHub("-")
	g.HTTP = fakehttp.Client(func(r *http.Request) *http.Response {
		if r.URL.Path == "/repos/o/Addon/readme" {
			return fakehttp.JSON(
				200,
				map[string]any{"content": readme, "download_url": "https://raw.githubusercontent.com/o/Addon/main/README.md"},
			)
		}
		return fakehttp.JSON(404, map[string]any{})
	})
	want := []gallery.Shot{{URL: "https://raw.githubusercontent.com/o/Addon/main/img/main.png", Title: "Main"}}
	if got := g.ReadmeShots(ctx, "o/Addon"); !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v", got)
	}
}

func TestNoReadmeNoScreenshots(t *testing.T) {
	g := NewGitHub("-")
	g.HTTP = fakehttp.Client(func(*http.Request) *http.Response { return fakehttp.JSON(404, map[string]any{}) })
	if got := g.ReadmeShots(ctx, "o/Addon"); len(got) != 0 {
		t.Error(got)
	}
}

// test_validators.py: the allowlist refuses a trailing newline.
func TestRepoRefusesATrailingNewline(t *testing.T) {
	if !Repo.MatchString("funkydude/BugSack") || Repo.MatchString("funkydude/BugSack\n") ||
		Repo.MatchString("funkydude/BugSack\r\n") {
		t.Error("Repo")
	}
}

func TestLimitWait(t *testing.T) {
	now := time.Unix(1000, 0)
	type answer struct {
		header http.Header
		status int
	}
	resp := func(status int, h ...string) answer {
		a := answer{status: status, header: http.Header{}}
		for i := 0; i < len(h); i += 2 {
			a.header.Set(h[i], h[i+1])
		}
		return a
	}
	cases := []struct {
		r    answer
		want time.Duration
	}{
		{resp(200, "X-RateLimit-Remaining", "0", "X-RateLimit-Reset", "1060"), 0},
		{resp(403), 0}, // forbidden, not limited
		{resp(403, "X-RateLimit-Remaining", "0", "X-RateLimit-Reset", "1060"), 61 * time.Second},
		{resp(429, "Retry-After", "30"), 31 * time.Second},
		{resp(403, "X-RateLimit-Remaining", "0", "X-RateLimit-Reset", "999999"), maxLimitWait},
	}
	for i, c := range cases {
		if got := limitWait(c.r.status, c.r.header, now); got != c.want {
			t.Errorf("case %d: %v, want %v", i, got, c.want)
		}
	}
}

func TestZipCacheCarriesToTheNextRun(t *testing.T) {
	e := setup()
	data := makeZip("", "", nil)
	e.gh.add("funkydude/BugSack", [][2]any{{"BugSack-v1.zip", data}}, nil, nil)
	if got, _ := e.entry(t, "funkydude/BugSack"); got == nil {
		t.Fatal("no entry")
	}
	cache, err := e.github.ZipCache()
	if err != nil {
		t.Fatal(err)
	}
	next := setup()
	next.gh.add("funkydude/BugSack", [][2]any{{"BugSack-v1.zip", data}}, nil, nil)
	if err := next.github.SeedZips(cache); err != nil {
		t.Fatal(err)
	}
	if got, _ := next.entry(t, "funkydude/BugSack"); got == nil {
		t.Fatal("no entry from the cache")
	}
	if n := next.gh.downloads(); n != 0 {
		t.Fatalf("downloaded %d zips again", n)
	}
	if err := next.github.SeedZips([]byte(`{"short": null}`)); err != nil {
		t.Fatal(err)
	}
	if next.github.SeedZips([]byte("not json")) == nil {
		t.Fatal("a malformed cache was taken")
	}
}

// downloads is how many release zips were downloaded.
func (g *fakeGitHub) downloads() int {
	n := 0
	for _, u := range g.seen {
		if strings.HasPrefix(u, "https://github.com/") && strings.HasSuffix(u, ".zip") {
			n++
		}
	}
	return n
}
