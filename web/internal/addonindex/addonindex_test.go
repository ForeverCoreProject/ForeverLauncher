// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: GPL-2.0-or-later

package addonindex

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/community"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/fakehttp"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/pyjson"
)

func addonZip(folder, iface string) []byte {
	var buf bytes.Buffer
	z := zip.NewWriter(&buf)
	w, _ := z.Create(folder + "/" + folder + ".toc")
	_, _ = w.Write([]byte("## Interface: " + iface + "\n## Title: " + folder + "\n## Author: someone\n"))
	w, _ = z.Create(folder + "/core.lua")
	_, _ = w.Write([]byte("-- code"))
	_ = z.Close()
	return buf.Bytes()
}

// fakeGitHub answers the searches and, for each repository in zips, a latest release with one zip.
type fakeGitHub struct {
	zips      map[string][]byte
	repoHits  []any
	codeHits  []any
	requests  []string
	codeFails bool
}

func (f *fakeGitHub) serve(r *http.Request) *http.Response {
	f.requests = append(f.requests, r.URL.String())
	p := r.URL.Path
	switch {
	case p == "/search/repositories":
		if strings.Contains(r.URL.Query().Get("q"), "wow-forever-addon") {
			return fakehttp.JSON(200, map[string]any{"items": f.repoHits})
		}
		return fakehttp.JSON(200, map[string]any{"items": []any{}})
	case p == "/search/code":
		if f.codeFails {
			return fakehttp.JSON(403, map[string]any{"message": "Requires authentication"})
		}
		return fakehttp.JSON(200, map[string]any{"items": f.codeHits})
	case strings.HasSuffix(p, "/releases/latest"):
		repo := strings.TrimSuffix(strings.TrimPrefix(p, "/repos/"), "/releases/latest")
		data, ok := f.zips[repo]
		if !ok {
			return fakehttp.JSON(404, map[string]any{"message": "Not Found"})
		}
		sum := sha256.Sum256(data)
		return fakehttp.JSON(200, map[string]any{"tag_name": "v1.0.0", "assets": []any{map[string]any{
			"name": "a.zip", "size": len(data), "digest": "sha256:" + hex.EncodeToString(sum[:]),
			"browser_download_url": "https://github.com/" + repo + "/releases/download/v1.0.0/a.zip",
		}}})
	case strings.HasSuffix(p, "/readme"):
		return fakehttp.JSON(404, map[string]any{})
	case strings.HasPrefix(p, "/repos/"):
		return fakehttp.JSON(200, map[string]any{
			"description": "d", "owner": map[string]any{"login": "o"},
			"topics": []any{"wow-forever", "Bags", "unknown-topic"},
		})
	case r.URL.Host == "github.com":
		repo := strings.Join(strings.Split(strings.TrimPrefix(p, "/"), "/")[:2], "/")
		return fakehttp.Bytes(200, f.zips[repo])
	}
	return fakehttp.JSON(404, map[string]any{})
}

func newFake() (*fakeGitHub, *community.GitHub) {
	f := &fakeGitHub{zips: map[string][]byte{}}
	g := community.NewGitHub("t")
	g.HTTP = fakehttp.Client(f.serve)
	CodePause = 0
	return f, g
}

func repoHit(name string, stars int, topics ...any) any {
	return map[string]any{"full_name": name, "stargazers_count": stars, "topics": topics}
}

func codeHit(name string) any { return map[string]any{"repository": map[string]any{"full_name": name}} }

func repos(entries []any) []string {
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		out = append(out, pyjson.Str(pyjson.Get(e, "repo")))
	}
	return out
}

func TestDiscoverOrdersByStarsThenCodeSearchEachOnce(t *testing.T) {
	f, g := newFake()
	f.repoHits = []any{repoHit("a/few", 2), repoHit("b/many", 90), repoHit("bad name/x", 5)}
	f.codeHits = []any{codeHit("c/code"), codeHit("B/Many"), codeHit("c/code")}
	found, failed := Discover(context.Background(), g, true)
	got := make([]string, 0, len(found))
	for _, c := range found {
		got = append(got, c.Repo)
	}
	if want := []string{"b/many", "a/few", "c/code"}; !reflect.DeepEqual(got, want) || len(failed) != 0 {
		t.Fatalf("found %v failed %v, want %v", got, failed, want)
	}
	if !found[2].Code || found[0].Stars != 90 {
		t.Fatalf("candidates %+v", found)
	}
}

func TestDiscoverWithoutCodeSearchNeverAsksIt(t *testing.T) {
	f, g := newFake()
	Discover(context.Background(), g, false)
	for _, u := range f.requests {
		if strings.Contains(u, "/search/code") {
			t.Fatalf("asked code search: %s", u)
		}
	}
}

func TestAFailedSearchIsReportedAndTheOthersStillCount(t *testing.T) {
	f, g := newFake()
	f.codeFails = true
	f.repoHits = []any{repoHit("a/x", 1)}
	found, failed := Discover(context.Background(), g, true)
	if len(found) != 1 || !strings.Contains(failed[CodeQueries[0]], "403") {
		t.Fatalf("found %v failed %v", found, failed)
	}
}

func TestBuildIndexesCuratedFirstSkipsAndOneEntryPerFolder(t *testing.T) {
	f, g := newFake()
	f.zips["me/Mine"] = addonZip("Mine", "16001")
	f.zips["big/Copy"] = addonZip("Mine", "16001") // the same folder as the curated one: left out
	f.zips["other/Real"] = addonZip("Real", "11509, 16001")
	f.zips["old/Classic"] = addonZip("Classic", "11509") // not for Forever
	f.zips["no/Thanks"] = addonZip("Thanks", "16001")    // skipped by the curated list
	f.repoHits = []any{
		repoHit("big/Copy", 500), repoHit("other/Real", 10), repoHit("old/Classic", 9),
		repoHit("no/Thanks", 8), repoHit("me/Mine", 1), repoHit("none/Release", 1),
	}
	index := Build(context.Background(), g, Options{Sources: []*pyjson.Object{
		pyjson.Obj("repo", "me/Mine", "tags", []any{"Utility"}),
		pyjson.Obj("repo", "No/Thanks", "skip", true),
	}})
	addons := pyjson.As[[]any](pyjson.Get(index, "addons"))
	if got, want := repos(addons), []string{"me/Mine", "other/Real"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("addons %v, want %v", got, want)
	}
	if !pyjson.EqInt(pyjson.Get(index, "format"), Format) || !pyjson.EqInt(pyjson.Get(index, "count"), 2) {
		t.Fatalf("index %s", pyjson.Repr(index))
	}
	if tags := pyjson.As[[]any](pyjson.Get(addons[0], "tags")); len(tags) != 1 {
		t.Fatalf("the curated entry's tags were lost: %v", tags)
	}
	skipped := pyjson.As[*pyjson.Object](pyjson.Get(index, "skipped"))
	if got := skipped.Keys(); !reflect.DeepEqual(got, []string{"old/Classic", "none/Release"}) {
		t.Fatalf("skipped %v", got)
	}
	if got := len(Valid(addons)); got != 2 {
		t.Fatalf("the index's own entries are not all valid: %d", got)
	}
}

func TestBuildLimitStopsTheDiscoveredOnly(t *testing.T) {
	f, g := newFake()
	f.zips["me/Mine"] = addonZip("Mine", "16001")
	f.zips["a/A"] = addonZip("A", "16001")
	f.zips["b/B"] = addonZip("B", "16001")
	f.repoHits = []any{repoHit("a/A", 2), repoHit("b/B", 1)}
	index := Build(context.Background(), g, Options{Sources: []*pyjson.Object{pyjson.Obj("repo", "me/Mine")}, Limit: 1})
	if got := repos(pyjson.As[[]any](pyjson.Get(index, "addons"))); !reflect.DeepEqual(got, []string{"me/Mine", "a/A"}) {
		t.Fatalf("addons %v", got)
	}
}

func goodEntry() *pyjson.Object {
	return pyjson.Obj("id", "Real", "source", "github", "repo", "other/Real", "folders", []any{"Real", "Real_Options"},
		"sha256", strings.Repeat("ab", 32), "download", "https://github.com/other/Real/releases/download/v1/a.zip")
}

func TestValidRefusesWhatALauncherShouldNotInstall(t *testing.T) {
	bad := map[string][2]any{
		"another repository's download": {"download", "https://github.com/evil/x/releases/download/v1/a.zip"},
		"not GitHub":                    {"download", "https://example.com/other/Real/releases/download/v1/a.zip"},
		"no checksum":                   {"sha256", ""},
		"upper-case checksum":           {"sha256", strings.Repeat("AB", 32)},
		"a path for a folder":           {"folders", []any{"../Real"}},
		"no folders":                    {"folders", []any{}},
		"a folder that is not text":     {"folders", []any{"Real", 3}},
		"an id not its first folder":    {"id", "Other"},
		"another source":                {"source", "curseforge"},
		"a malformed repo":              {"repo", "x"},
	}
	for name, change := range bad {
		e := goodEntry()
		e.Set(pyjson.As[string](change[0]), change[1])
		if len(Valid([]any{e})) != 0 {
			t.Errorf("%s: accepted", name)
		}
	}
	if len(Valid([]any{goodEntry(), "not an object"})) != 1 {
		t.Fatal("a good entry was refused")
	}
}

func TestRemoteSyncsCachesAndKeepsTheListWhenTheIndexFails(t *testing.T) {
	cache := filepath.Join(t.TempDir(), "index.json")
	status, doc := 200, any(map[string]any{"format": 1, "addons": []any{goodEntry(), map[string]any{"id": "x"}}})
	r := NewRemote("https://example.org/addons-index.json", cache)
	r.HTTP = fakehttp.Client(func(*http.Request) *http.Response { return fakehttp.JSON(status, doc) })
	if err := r.Sync(context.Background()); err != nil || len(r.Entries()) != 1 {
		t.Fatalf("sync: %v, %d entries", err, len(r.Entries()))
	}
	status, doc = 500, ""
	if err := r.Sync(context.Background()); err == nil || len(r.Entries()) != 1 {
		t.Fatalf("a failed sync emptied the list: %v", err)
	}
	status, doc = 200, map[string]any{"format": 2, "addons": []any{}}
	if err := r.Sync(context.Background()); err == nil || len(r.Entries()) != 1 {
		t.Fatalf("another format was read: %v", err)
	}
	if _, err := os.Stat(cache); err != nil {
		t.Fatal(err)
	}
	if again := NewRemote(r.URL, cache); len(again.Entries()) != 1 {
		t.Fatalf("the cache gave %d entries", len(again.Entries()))
	}
}

func TestCategoriesMapTopicsOnceEach(t *testing.T) {
	got := Categories([]string{"wow-forever", "Unit-Frames", "raid-frames", "bags", "lua"})
	if want := []any{"Unit Frames", "Bags & Inventory"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("%v, want %v", got, want)
	}
}

func TestDiscoveredEntriesGetCategoriesCuratedKeepTheirTags(t *testing.T) {
	f, g := newFake()
	f.zips["me/Mine"] = addonZip("Mine", "16001")
	f.zips["s/Searched"] = addonZip("Searched", "16001")
	f.zips["c/Coded"] = addonZip("Coded", "16001")
	f.repoHits = []any{repoHit("s/Searched", 3, "quests", "map")}
	f.codeHits = []any{codeHit("c/Coded")}
	index := Build(context.Background(), g, Options{Code: true, Sources: []*pyjson.Object{
		pyjson.Obj("repo", "me/Mine", "tags", []any{"GM Tools"}),
	}})
	got := map[string]any{}
	for _, e := range pyjson.As[[]any](pyjson.Get(index, "addons")) {
		got[pyjson.Str(pyjson.Get(e, "repo"))] = pyjson.Get(e, "tags")
	}
	want := map[string]any{
		"me/Mine":    []any{"GM Tools"},
		"s/Searched": []any{"Quests & Leveling", "Map & Minimap"},
		"c/Coded":    []any{"Bags & Inventory"}, // the repository's own topics
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("tags %v, want %v", got, want)
	}
}

func TestTheLastIndexsAddonsAreCheckedAgain(t *testing.T) {
	f, g := newFake()
	f.zips["s/Searched"] = addonZip("Searched", "16001")
	f.zips["gone/FromSearch"] = addonZip("Kept", "16001")
	f.zips["no/Thanks"] = addonZip("Thanks", "16001")
	f.repoHits = []any{repoHit("s/Searched", 3)}
	last := []byte(`{"format": 1, "addons": [{"repo": "gone/FromSearch"}, {"repo": "S/Searched"}, {"repo": "no/Thanks"},
		{"repo": "lost/Release"}, {"repo": "not a repo"}, {"repo": "gone/FromSearch"}]}`)
	previous, err := PreviousRepos(last)
	if err != nil || !reflect.DeepEqual(previous, []string{"gone/FromSearch", "S/Searched", "no/Thanks", "lost/Release"}) {
		t.Fatalf("previous %v %v", previous, err)
	}
	index := Build(context.Background(), g, Options{Previous: previous, Sources: []*pyjson.Object{
		pyjson.Obj("repo", "no/thanks", "skip", true),
	}})
	if got := repos(
		pyjson.As[[]any](pyjson.Get(index, "addons")),
	); !reflect.DeepEqual(
		got,
		[]string{"s/Searched", "gone/FromSearch"},
	) {
		t.Fatalf("addons %v", got)
	}
	if got := pyjson.As[*pyjson.Object](
		pyjson.Get(index, "skipped"),
	).Keys(); !reflect.DeepEqual(
		got,
		[]string{"lost/Release"},
	) {
		t.Fatalf("skipped %v: an addon whose release went away must drop out", got)
	}
	if _, err := PreviousRepos([]byte("not json")); err == nil {
		t.Fatal("a malformed index was read")
	}
}
