// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: GPL-2.0-or-later

package wowup

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/fakehttp"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/pyjson"
)

// test_wowup.py, against a stand-in hub and GitHub, shaped like hub.wowup.io's real responses (featured/{type} ->
// addons + recent, category/{n}/{type} -> addons; releases with game_versions per game_type).

func init() { CategoryPause = 0 } // no politeness pause against the stand-in hub

func makeZip(folders []string, extra map[string]string) []byte {
	var buf bytes.Buffer
	z := zip.NewWriter(&buf)
	for _, f := range folders {
		w, _ := z.Create(f + "/" + f + ".toc")
		_, _ = w.Write([]byte("## Interface: 16001\n"))
	}
	for n, b := range extra {
		w, _ := z.Create(n)
		_, _ = w.Write([]byte(b))
	}
	_ = z.Close()
	return buf.Bytes()
}

type addonOpt struct {
	gameTypes  []string
	prerelease bool
	downloads  int
}

func addon(id int, repo, download string, o addonOpt) map[string]any {
	if o.gameTypes == nil {
		o.gameTypes = []string{"classic", "forever"}
	}
	if o.downloads == 0 {
		o.downloads = 100
	}
	gvs := make([]any, 0, len(o.gameTypes))
	for _, g := range o.gameTypes {
		iface := "11509"
		if g == "forever" {
			iface = "16001"
		}
		gvs = append(gvs, map[string]any{
			"game_type": g, "interface": iface, "interfaces": []any{},
			"title": "|cff00ff00" + repo + "|r", "version": "1.60.1 (v1.2.3)", "authors": "Someone",
		})
	}
	return map[string]any{
		"id": id, "repository": "https://github.com/o/" + repo, "repository_name": repo, "source": "GitHub",
		"description": "<h1>" + repo + "</h1><p>The " + repo + " addon does things.</p>", "owner_name": "o",
		"image_url": "https://img/x.png", "owner_image_url": "", "topics": []any{}, "funding_links": []any{},
		"total_download_count": o.downloads,
		"releases": []any{
			map[string]any{
				"id":             id * 10,
				"name":           "v1",
				"tag_name":       "v1.2.3",
				"prerelease":     o.prerelease,
				"published_at":   "2026-12-10T00:00:00Z",
				"download_url":   download,
				"url":            "",
				"external_id":    "",
				"game_type":      "retail",
				"game_version":   "",
				"toc_title":      repo,
				"toc_titles":     []any{repo},
				"toc_version":    "",
				"previews":       []any{},
				"download_count": 1,
				"addonFolders":   []any{map[string]any{"folder_name": repo, "fingerprint": "x", "id": 1}},
				"game_versions":  gvs,
			},
		},
	}
}

type fakeHub struct {
	categories map[int][]any
	files      map[string][]byte
	featured   []any
	seen       []*http.Request
}

func (f *fakeHub) serve(r *http.Request) *http.Response {
	f.seen = append(f.seen, r)
	if r.URL.Host == "hub.wowup.io" {
		if r.Header.Get("User-Agent") != UserAgent {
			panic("user agent")
		}
		if r.URL.Path == "/addons/featured/forever" {
			return fakehttp.JSON(
				200,
				map[string]any{"addons": f.featured, "recent": []any{}, "count": len(f.featured), "recentCount": 0},
			)
		}
		if strings.HasPrefix(r.URL.Path, "/addons/category/") {
			n, _ := strconv.Atoi(strings.Split(r.URL.Path, "/")[3])
			a := f.categories[n]
			if a == nil {
				a = []any{}
			}
			return fakehttp.JSON(200, map[string]any{"addons": a, "count": 0})
		}
		return fakehttp.Text(404, "")
	}
	if b, ok := f.files[r.URL.String()]; ok {
		return fakehttp.Bytes(200, b)
	}
	return fakehttp.Text(404, "")
}

func gh(repo string) string {
	return "https://github.com/o/" + repo + "/releases/download/v1.2.3/x.zip"
}

var ctx = context.Background()

func syncHub(t *testing.T, f *fakeHub, cache string) (*HubSource, []any) {
	t.Helper()
	if cache == "" {
		cache = filepath.Join(t.TempDir(), "c.json")
	}
	h := New(cache)
	h.HTTP = fakehttp.Client(f.serve)
	out, err := h.Sync(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return h, out
}

func TestEntriesHaveChecksumsFoldersAndText(t *testing.T) {
	z := makeZip([]string{"Masque"}, nil)
	f := &fakeHub{
		featured: []any{addon(1, "Masque", gh("Masque"), addonOpt{downloads: 500})},
		categories: map[int][]any{
			3: {addon(1, "Masque", gh("Masque"), addonOpt{})},
		},
		files: map[string][]byte{gh("Masque"): z},
	}
	_, out := syncHub(t, f, "")
	e := out[0]
	sum := sha256.Sum256(z)
	for i, c := range [][2]any{
		{pyjson.Get(e, "id"), "Masque"},
		{pyjson.Get(e, "source"), "wowup"},
		{pyjson.Get(e, "name"), "Masque"},
		{pyjson.Get(e, "author"), "Someone"},
		{pyjson.Get(e, "version"), "v1.2.3"},
		{pyjson.Get(e, "sha256"), hex.EncodeToString(sum[:])},
		{pyjson.Get(e, "folders"), []any{"Masque"}},
		{pyjson.Get(e, "download"), gh("Masque")},
		{pyjson.Get(e, "tags"), []any{"Action Bars"}},
		{pyjson.Get(e, "summary"), "The Masque addon does things."},
		{pyjson.Get(e, "featured"), true},
	} {
		if !reflect.DeepEqual(c[0], c[1]) {
			t.Errorf("%d: %v, want %v", i, c[0], c[1])
		}
	}
	if strings.Contains(pyjson.Text(pyjson.Get(e, "description")), "<") {
		t.Error("markup in description")
	}
}

func TestOnlyForeverNonPrereleaseGitHubReleases(t *testing.T) {
	f := &fakeHub{featured: []any{
		addon(1, "Classic", gh("Classic"), addonOpt{gameTypes: []string{"classic"}}),
		addon(2, "Pre", gh("Pre"), addonOpt{prerelease: true}),
		addon(3, "Elsewhere", "https://evil.example/x.zip", addonOpt{}),
		addon(4, "Good", gh("Good"), addonOpt{}),
	}, files: map[string][]byte{gh("Good"): makeZip([]string{"Good"}, nil), gh("Pre"): makeZip([]string{"Pre"}, nil), gh("Classic"): makeZip([]string{"Classic"}, nil)}}
	h, out := syncHub(t, f, "")
	if len(out) != 1 || pyjson.Get(out[0], "id") != "Good" {
		t.Fatal(out)
	}
	sk := h.Skipped()
	if !strings.Contains(sk["Classic"], "no WoW Forever release") ||
		!strings.Contains(sk["Pre"], "no WoW Forever release") ||
		!strings.Contains(sk["Elsewhere"], "isn't a GitHub release") {
		t.Error(sk)
	}
	for _, r := range f.seen {
		if r.URL.Host == "evil.example" {
			t.Error("a non-GitHub download is never fetched")
		}
	}
}

func TestUnsafeZipRefused(t *testing.T) {
	f := &fakeHub{
		featured: []any{addon(1, "Bad", gh("Bad"), addonOpt{})},
		files:    map[string][]byte{gh("Bad"): makeZip([]string{"Bad"}, map[string]string{"../escape.lua": "x"})},
	}
	h, out := syncHub(t, f, "")
	if len(out) != 0 || !strings.Contains(h.Skipped()["Bad"], "zip unusable") {
		t.Error(out, h.Skipped())
	}
}

func TestZipDownloadedOnceAndCacheSurvives(t *testing.T) {
	cache := filepath.Join(t.TempDir(), "c.json")
	f := &fakeHub{
		featured: []any{addon(1, "Masque", gh("Masque"), addonOpt{})},
		files:    map[string][]byte{gh("Masque"): makeZip([]string{"Masque"}, nil)},
	}
	h, _ := syncHub(t, f, cache)
	if _, err := h.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, r := range f.seen {
		if r.URL.String() == gh("Masque") {
			n++
		}
	}
	if n != 1 {
		t.Errorf("one download per version, got %d", n)
	}
	again := New(cache)
	if pyjson.Get(again.Entries()[0], "id") != "Masque" || !again.HasZip(gh("Masque")) {
		t.Error("cache")
	}
}

func TestHubDownKeepsCachedList(t *testing.T) {
	cache := filepath.Join(t.TempDir(), "c.json")
	syncHub(
		t,
		&fakeHub{
			featured: []any{addon(1, "Masque", gh("Masque"), addonOpt{})},
			files:    map[string][]byte{gh("Masque"): makeZip([]string{"Masque"}, nil)},
		},
		cache,
	)
	down := New(cache)
	down.HTTP = fakehttp.Client(func(*http.Request) *http.Response { return fakehttp.Text(503, "") })
	var status StatusError
	if _, err := down.Sync(ctx); !errors.As(err, &status) {
		t.Errorf("err = %v", err)
	}
	if pyjson.Get(down.Entries()[0], "id") != "Masque" {
		t.Error("a failed sync leaves the cached list in place")
	}
}
