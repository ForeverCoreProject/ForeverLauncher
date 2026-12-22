// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: GPL-2.0-or-later

package updates

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/fakehttp"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/pyjson"
)

// test_updates.py, against a stand-in GitHub, a stand-in CDN and a downloads folder.

const base = "https://play.example.com"

func manifest(urlBase string) map[string]any {
	if urlBase == "" {
		urlBase = "https://github.com/o/l/releases/download/v1.2.0"
	}
	return map[string]any{
		"version": "1.2.0", "notes": "Faster start", "pub_date": "2026-12-13T10:00:00Z",
		"platforms": map[string]any{
			"darwin-aarch64": map[string]any{"signature": "SIG-MAC", "url": urlBase + "/Forever.Launcher.app.tar.gz"},
			"windows-x86_64": map[string]any{"signature": "SIG-WIN", "url": urlBase + "/Forever.Launcher_1.2.0_x64-setup.exe"},
		},
	}
}

// fakeGitHub: /repos/o/l/releases/latest lists the assets; an asset URL answers latest.json, or a redirect to the file.
type fakeGitHub struct {
	manifest any
	auth     []string
	paths    []string
	status   int
	calls    int
}

func (g *fakeGitHub) serve(r *http.Request) *http.Response {
	g.calls++
	g.auth = append(g.auth, r.Header.Get("Authorization"))
	g.paths = append(g.paths, r.URL.Path)
	switch {
	case r.URL.Path == "/repos/o/l/releases/latest" || r.URL.Path == "/repos/o/l/releases/tags/v1.2.0":
		if g.status != 200 {
			return fakehttp.JSON(g.status, map[string]any{})
		}
		names := []string{"Forever.Launcher.app.tar.gz", "Forever.Launcher_1.2.0_x64-setup.exe"}
		if g.manifest != nil {
			names = append(names, "latest.json")
		}
		assets := []any{}
		for i, n := range names {
			assets = append(
				assets,
				map[string]any{"name": n, "url": fmt.Sprintf("https://api.github.com/repos/o/l/releases/assets/%d", i)},
			)
		}
		return fakehttp.JSON(200, map[string]any{"assets": assets})
	case strings.HasPrefix(r.URL.Path, "/repos/o/l/releases/assets/"):
		i, _ := strconv.Atoi(r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:])
		if i == 2 {
			return fakehttp.JSON(200, g.manifest)
		}
		return fakehttp.Redirect(302, fmt.Sprintf("https://objects.example.com/signed/%d", i))
	case r.URL.Host == "cdn.example.com":
		return fakehttp.JSON(200, manifest("https://cdn.example.com/launchers"))
	}
	return fakehttp.JSON(404, map[string]any{})
}

func newGitHub(m any) *fakeGitHub { return &fakeGitHub{manifest: m, status: 200} }

type clock struct{ now float64 }

func (c *clock) time() float64 { return c.now }

type opts struct {
	clock  *clock
	token  string
	url    string
	tag    string
	noRepo bool
}

func newUpdates(t *testing.T, dir string, gh *fakeGitHub, o opts) *Updates {
	t.Helper()
	repo := "o/l"
	if o.noRepo {
		repo = ""
	}
	u := New(dir, repo, o.token, o.url, o.tag)
	u.HTTP = fakehttp.Client(gh.serve)
	if o.clock == nil {
		o.clock = &clock{10_000}
	}
	u.Clock = o.clock.time
	return u
}

var ctx = context.Background()

func entry(t *testing.T, u *Updates, target, arch string) *pyjson.Object {
	t.Helper()
	e, err := u.Entry(ctx, target, arch, base)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func file(t *testing.T, u *Updates, name string) (string, string) {
	t.Helper()
	p, r, err := u.File(ctx, name)
	if err != nil {
		t.Fatal(err)
	}
	return p, r
}

func TestReleaseManifestLinksPointBackAtTheWebsite(t *testing.T) {
	got := entry(t, newUpdates(t, t.TempDir(), newGitHub(manifest("")), opts{}), "darwin", "aarch64")
	want := `{"version":"1.2.0","url":"` + base + `/api/launcher/files/Forever.Launcher.app.tar.gz","signature":"SIG-MAC","notes":"Faster start","pub_date":"2026-12-13T10:00:00Z"}`
	if b, _ := pyjson.Marshal(got); string(b) != want {
		t.Errorf("got %s", b)
	}
}

func TestReleaseURLLatestOrPinned(t *testing.T) {
	for _, c := range [][3]string{
		{"o/l", "", "https://api.github.com/repos/o/l/releases/latest"},
		{"o/l", " ", "https://api.github.com/repos/o/l/releases/latest"},
		{"o/l", "v1.5.0", "https://api.github.com/repos/o/l/releases/tags/v1.5.0"},
		{"o/l", "a/../b", "https://api.github.com/repos/o/l/releases/tags/a%2F..%2Fb"},
	} {
		if got := ReleaseURL(c[0], c[1]); got != c[2] {
			t.Errorf("ReleaseURL(%q) = %s", c[1], got)
		}
	}
}

func TestPinnedTagReadsThatRelease(t *testing.T) {
	gh := newGitHub(manifest(""))
	u := newUpdates(t, t.TempDir(), gh, opts{tag: "v1.2.0"})
	if v := pyjson.Get(entry(t, u, "darwin", "aarch64"), "version"); v != "1.2.0" {
		t.Error(v)
	}
	if !slices.Contains(gh.paths, "/repos/o/l/releases/tags/v1.2.0") ||
		slices.Contains(gh.paths, "/repos/o/l/releases/latest") {
		t.Errorf("paths %v", gh.paths)
	}
	// the files it serves come from the pinned release too
	if _, r := file(t, u, "Forever.Launcher.app.tar.gz"); r != "https://objects.example.com/signed/0" {
		t.Error(r)
	}
	if slices.Contains(gh.paths, "/repos/o/l/releases/latest") {
		t.Errorf("paths %v", gh.paths)
	}
}

func TestUnpinnedReadsTheLatestRelease(t *testing.T) {
	gh := newGitHub(manifest(""))
	entry(t, newUpdates(t, t.TempDir(), gh, opts{}), "darwin", "aarch64")
	if !slices.Contains(gh.paths, "/repos/o/l/releases/latest") {
		t.Errorf("paths %v", gh.paths)
	}
	for _, p := range gh.paths {
		if strings.Contains(p, "/releases/tags/") {
			t.Errorf("asked %s", p)
		}
	}
}

func TestAPinGitHubDoesNotKnowOffersNothing(t *testing.T) {
	if e := entry(
		t,
		newUpdates(t, t.TempDir(), newGitHub(manifest("")), opts{tag: "v9.9.9"}),
		"darwin",
		"aarch64",
	); e != nil {
		t.Error(e)
	}
}

func TestFromEnvReadsLauncherTag(t *testing.T) {
	t.Setenv("LAUNCHER_REPO", "o/l")
	t.Setenv("LAUNCHER_TAG", "v1.5.0")
	if FromEnv(t.TempDir()).Tag != "v1.5.0" {
		t.Error("tag")
	}
	t.Setenv("LAUNCHER_TAG", "")
	if err := os.Unsetenv("LAUNCHER_TAG"); err != nil {
		t.Fatal(err)
	}
	if FromEnv(t.TempDir()).Tag != "" {
		t.Error("no tag")
	}
}

func TestASystemTheManifestDoesNotListGetsNothing(t *testing.T) {
	if e := entry(t, newUpdates(t, t.TempDir(), newGitHub(manifest("")), opts{}), "linux", "x86_64"); e != nil {
		t.Error(e)
	}
}

func TestNoManifestInTheReleaseMeansNoUpdate(t *testing.T) {
	if e := entry(t, newUpdates(t, t.TempDir(), newGitHub(nil), opts{}), "darwin", "aarch64"); e != nil {
		t.Error(e)
	}
}

func TestOddTargetsAreRefusedBeforeAnyRequest(t *testing.T) {
	gh := newGitHub(manifest(""))
	u := newUpdates(t, t.TempDir(), gh, opts{})
	if entry(t, u, "../etc", "x86_64") != nil || entry(t, u, "darwin", "AARCH64;") != nil || gh.calls != 0 {
		t.Errorf("calls %d", gh.calls)
	}
}

func TestAPrivateRepositoryIsAskedWithTheToken(t *testing.T) {
	gh := newGitHub(manifest(""))
	entry(t, newUpdates(t, t.TempDir(), gh, opts{token: "secret"}), "darwin", "aarch64")
	if len(gh.auth) == 0 {
		t.Fatal("no requests")
	}
	for _, a := range gh.auth {
		if a != "Bearer secret" {
			t.Errorf("auth %q", a)
		}
	}
}

func TestFilesRedirectToTheReleaseAsset(t *testing.T) {
	if _, r := file(
		t,
		newUpdates(t, t.TempDir(), newGitHub(manifest("")), opts{}),
		"Forever.Launcher.app.tar.gz",
	); r != "https://objects.example.com/signed/0" {
		t.Error(r)
	}
}

func TestOnlyFilesTheManifestNamesAreServed(t *testing.T) {
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, "secret.txt"), []byte("no"), 0o600)
	u := newUpdates(t, dir, newGitHub(manifest("")), opts{})
	for _, name := range []string{"secret.txt", "../latest.json"} {
		if p, r := file(t, u, name); p != "" || r != "" {
			t.Errorf("%s served", name)
		}
	}
}

func writeJSON(t *testing.T, path string, v any) {
	t.Helper()
	b, _ := pyjson.Marshal(v)
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestDownloadsFolderManifestAndFiles(t *testing.T) {
	dir := t.TempDir()
	writeJSON(t, filepath.Join(dir, "latest.json"), manifest(""))
	_ = os.WriteFile(filepath.Join(dir, "Forever.Launcher.app.tar.gz"), []byte("tar"), 0o600)
	u := newUpdates(t, dir, newGitHub(nil), opts{noRepo: true})
	if got := pyjson.Get(
		entry(t, u, "darwin", "aarch64"),
		"url",
	); got != base+"/api/launcher/files/Forever.Launcher.app.tar.gz" {
		t.Error(got)
	}
	if p, _ := file(t, u, "Forever.Launcher.app.tar.gz"); p != filepath.Join(dir, "Forever.Launcher.app.tar.gz") {
		t.Error(p)
	}
	// named by the manifest but not in the folder
	if p, r := file(t, u, "Forever.Launcher_1.2.0_x64-setup.exe"); p != "" || r != "" {
		t.Error(p, r)
	}
}

func TestAManifestURLKeepsItsOwnLinks(t *testing.T) {
	u := newUpdates(
		t,
		t.TempDir(),
		newGitHub(nil),
		opts{noRepo: true, url: "https://cdn.example.com/launchers/latest.json"},
	)
	if got := pyjson.Get(
		entry(t, u, "windows", "x86_64"),
		"url",
	); got != "https://cdn.example.com/launchers/Forever.Launcher_1.2.0_x64-setup.exe" {
		t.Error(got)
	}
	if p, r := file(t, u, "Forever.Launcher_1.2.0_x64-setup.exe"); p != "" || r != "" {
		t.Error(p, r)
	}
}

func TestCachedAndKeptWhenGitHubFails(t *testing.T) {
	c := &clock{10_000}
	gh := newGitHub(manifest(""))
	u := newUpdates(t, t.TempDir(), gh, opts{clock: c})
	entry(t, u, "darwin", "aarch64")
	calls := gh.calls
	entry(t, u, "darwin", "aarch64")
	if gh.calls != calls {
		t.Error("asked again inside the cache window")
	}
	c.now += cacheSeconds + 1
	gh.status = 500
	if v := pyjson.Get(entry(t, u, "darwin", "aarch64"), "version"); v != "1.2.0" {
		t.Error("a failing GitHub keeps the last manifest")
	}
	if gh.calls <= calls {
		t.Error("asked again once the cache expired")
	}
}

func TestAManifestWithoutPlatformsIsIgnored(t *testing.T) {
	dir := t.TempDir()
	writeJSON(t, filepath.Join(dir, "latest.json"), map[string]any{"version": "9.9.9"})
	if e := entry(t, newUpdates(t, dir, newGitHub(nil), opts{noRepo: true}), "darwin", "aarch64"); e != nil {
		t.Error(e)
	}
}

// test_validators.py: the allowlists refuse a trailing newline.
func TestValidatorsRefuseATrailingNewline(t *testing.T) {
	for re, good := range map[interface{ MatchString(string) bool }]string{Name: "Forever.Launcher.app.tar.gz", Part: "aarch64"} {
		if !re.MatchString(good) || re.MatchString(good+"\n") || re.MatchString(good+"\r\n") {
			t.Errorf("%q", good)
		}
	}
}
