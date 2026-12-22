// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: GPL-2.0-or-later

package curseforge

import (
	"context"
	"crypto/sha1" //nolint:gosec // CurseForge publishes SHA-1 checksums
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/fakehttp"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/gallery"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/pyjson"
)

// test_curseforge.py, against a stand-in for api.curseforge.com shaped like the documented API: Mod, File, the
// description/changelog/download-url strings.

var (
	zipBytes = []byte("PK\x03\x04 a pretend zip")
	sha1Hex  = func() string { s := sha1.Sum(zipBytes); return hex.EncodeToString(s[:]) }() //nolint:gosec // CurseForge's
)

type m = map[string]any

type fileOpt struct {
	date        string
	modules     []string
	versionType int64
	release     int
	download    bool
}

func file(modID, fileID int, o fileOpt) m {
	if o.versionType == 0 {
		o.versionType = VersionType
	}
	if o.modules == nil {
		o.modules = []string{"Bagnon"}
	}
	if o.release == 0 {
		o.release = 1
	}
	if o.date == "" {
		o.date = "2026-12-01T10:00:00Z"
	}
	var dl any
	if o.download {
		dl = fmt.Sprintf("https://edge.forgecdn.net/files/%d/Bagnon.zip", fileID)
	}
	mods := make([]any, 0, len(o.modules))
	for _, name := range o.modules {
		mods = append(mods, m{"name": name, "fingerprint": 1})
	}
	return m{
		"id": fileID, "gameId": 1, "modId": modID, "isAvailable": true, "displayName": fmt.Sprintf("Bagnon-%d.zip", fileID),
		"fileName": fmt.Sprintf("Bagnon-%d.zip", fileID), "releaseType": o.release, "fileStatus": 4,
		"hashes":   []any{m{"value": sha1Hex, "algo": 1}, m{"value": "md5md5", "algo": 2}},
		"fileDate": o.date, "fileLength": len(zipBytes), "downloadCount": 10, "downloadUrl": dl,
		"gameVersions": []any{"1.60.1"},
		"sortableGameVersions": []any{m{
			"gameVersionName": "1.60.1", "gameVersionPadded": "", "gameVersion": "1.60.1",
			"gameVersionReleaseDate": o.date, "gameVersionTypeId": o.versionType,
		}},
		"dependencies": []any{}, "fileFingerprint": 1, "modules": mods,
	}
}

func ok() fileOpt { return fileOpt{download: true} }

func mod(id int, files []m, allow bool, name string) m {
	if name == "" {
		name = "Bagnon"
	}
	main := 0
	if len(files) > 0 {
		main = pyjson.As[int](files[0]["id"])
	}
	latest := make([]any, 0, len(files))
	for _, f := range files {
		latest = append(latest, f)
	}
	return m{
		"id":      id,
		"gameId":  1,
		"name":    name,
		"slug":    strings.ToLower(name),
		"summary": "Bags in one window",
		"links": m{
			"websiteUrl": "https://www.curseforge.com/wow/addons/" + strings.ToLower(name),
			"wikiUrl":    "",
			"issuesUrl":  "",
			"sourceUrl":  "",
		},
		"status":            4,
		"downloadCount":     1234,
		"isFeatured":        false,
		"primaryCategoryId": 1,
		"classId":           1,
		"categories":        []any{m{"id": 1, "gameId": 1, "name": "Bags & Inventory", "slug": "bags"}},
		"authors":           []any{m{"id": 1, "name": "jaliborc", "url": ""}},
		"logo": m{
			"id":           1,
			"modId":        id,
			"title":        "",
			"description":  "",
			"thumbnailUrl": "https://media.forgecdn.net/l.png",
			"url":          "",
		},
		"screenshots":          []any{},
		"mainFileId":           main,
		"latestFiles":          latest,
		"latestFilesIndexes":   []any{},
		"dateCreated":          "",
		"dateModified":         "",
		"dateReleased":         "",
		"allowModDistribution": allow,
		"gamePopularityRank":   1,
		"isAvailable":          true,
		"thumbsUpCount":        0,
		"rating":               0,
	}
}

type fake struct {
	mods   map[int]m
	cdn    map[string][2]any // url -> status, body or redirect target
	order  []int
	seen   []*http.Request
	bodies []string
}

func newFake(mods ...m) *fake {
	f := &fake{mods: map[int]m{}, cdn: map[string][2]any{}}
	for _, md := range mods {
		id := pyjson.As[int](md["id"])
		f.mods[id] = md
		f.order = append(f.order, id)
	}
	return f
}

func (f *fake) list() []any {
	out := make([]any, 0, len(f.order))
	for _, id := range f.order {
		out = append(out, f.mods[id])
	}
	return out
}

func (f *fake) serve(req *http.Request) *http.Response {
	f.seen = append(f.seen, req)
	f.bodies = append(f.bodies, fakehttp.Body(req))
	if req.URL.Host != "api.curseforge.com" {
		if c, ok := f.cdn[req.URL.String()]; ok {
			status := pyjson.As[int](c[0])
			if status == 301 || status == 302 {
				return fakehttp.Redirect(status, pyjson.As[string](c[1]))
			}
			return fakehttp.Bytes(status, pyjson.As[[]byte](c[1]))
		}
		return fakehttp.Bytes(200, zipBytes)
	}
	if req.Header.Get("x-api-key") != "good-key" {
		return fakehttp.Text(403, "")
	}
	path := req.URL.Path
	var data any
	switch {
	case path == "/v1/mods/search":
		data = f.list()
	case path == "/v1/mods/featured":
		ms := f.list()
		data = m{"featured": ms[:1], "popular": ms, "recentlyUpdated": ms[len(ms)-1:]}
	case strings.HasSuffix(path, "/description"):
		data = "<h2>Bagnon</h2><p>All bags in <b>one</b> window.</p><script>alert(1)</script><ul><li>Bank</li><li>Guild bank</li></ul>"
	case strings.HasSuffix(path, "/changelog"):
		data = "<p>Fixed &amp; improved</p>"
	case strings.HasSuffix(path, "/download-url"):
		data = "https://edge.forgecdn.net/files/via-endpoint/Bagnon.zip"
	default:
		parts := strings.Split(strings.Trim(path, "/"), "/")
		var md m
		if len(parts) > 2 {
			id, _ := strconv.Atoi(parts[2])
			md = f.mods[id]
		}
		if md == nil {
			return fakehttp.Text(404, "")
		}
		switch {
		case len(parts) == 3:
			data = md
		case len(parts) == 4 && parts[3] == "files":
			want, _ := strconv.ParseInt(req.URL.Query().Get("gameVersionTypeId"), 10, 64)
			files := make([]any, 0, len(pyjson.As[[]any](md["latestFiles"])))
			for _, fl := range pyjson.As[[]any](md["latestFiles"]) {
				if pyjson.As[int64](
					pyjson.As[m](pyjson.As[[]any](pyjson.As[m](fl)["sortableGameVersions"])[0])["gameVersionTypeId"],
				) == want {
					files = append(files, fl)
				}
			}
			data = files
		case len(parts) == 5:
			id, _ := strconv.Atoi(parts[4])
			for _, mm := range f.mods {
				for _, fl := range pyjson.As[[]any](mm["latestFiles"]) {
					if pyjson.As[int](pyjson.As[m](fl)["id"]) == id {
						data = fl
					}
				}
			}
			if data == nil {
				return fakehttp.Text(404, "")
			}
		}
	}
	return fakehttp.JSON(200, m{"data": data})
}

func client(f *fake, key string) *Client {
	c := New(key)
	c.HTTP = fakehttp.Client(f.serve)
	return c
}

func check(t *testing.T) func([]any, error) []any {
	t.Helper()
	return func(got []any, err error) []any {
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
}

var ctx = context.Background()

func TestSearchKeepsForeverFilesAndShapesEntries(t *testing.T) {
	f := newFake(
		mod(1, []m{file(1, 11, ok())}, true, ""),
		mod(2, []m{file(2, 21, fileOpt{download: true, versionType: 67408})}, true, "ClassicOnly"),
	)
	es := check(t)(client(f, "good-key").Search(ctx, "bag", "popular", big.NewInt(0)))
	if len(es) != 1 || pyjson.Get(es[0], "id") != "cf-1" {
		t.Fatalf("a mod without a WoW Forever file is left out: %v", es)
	}
	e := es[0]
	got := []any{
		pyjson.Get(e, "source"),
		pyjson.Get(e, "name"),
		pyjson.Get(e, "author"),
		pyjson.Get(e, "sha1"),
		pyjson.Get(e, "folders"),
	}
	if !reflect.DeepEqual(got, []any{"curseforge", "Bagnon", "jaliborc", sha1Hex, []any{"Bagnon"}}) {
		t.Errorf("fields %v", got)
	}
	if pyjson.Get(e, "download") != "/api/curseforge/download/1/11" || pyjson.Get(e, "installable") != true {
		t.Errorf("download %v", pyjson.Get(e, "download"))
	}
	if !reflect.DeepEqual(pyjson.Get(e, "tags"), []any{"Bags & Inventory"}) {
		t.Errorf("tags %v", pyjson.Get(e, "tags"))
	}
	req := f.seen[0]
	if req.Header.Get("x-api-key") != "good-key" ||
		req.URL.Query().Get("gameVersionTypeId") != strconv.FormatInt(VersionType, 10) ||
		req.URL.Query().Get("searchFilter") != "bag" {
		t.Errorf("request %v %v", req.Header, req.URL)
	}
}

func TestReleasePreferredOverNewerBeta(t *testing.T) {
	md := mod(1, []m{
		file(1, 12, fileOpt{download: true, release: 2, date: "2026-12-09T00:00:00Z"}),
		file(1, 11, fileOpt{download: true, release: 1, date: "2026-12-01T00:00:00Z"}),
	}, true, "")
	es := check(t)(client(newFake(md), "good-key").Search(ctx, "", "popular", big.NewInt(0)))
	if pyjson.Get(es[0], "download") != "/api/curseforge/download/1/11" {
		t.Error(pyjson.Get(es[0], "download"))
	}
}

func TestNotInstallableCases(t *testing.T) {
	for i, md := range []m{
		mod(1, []m{file(1, 11, ok())}, false, ""),
		mod(1, []m{file(1, 11, fileOpt{})}, true, ""),
		mod(1, []m{file(1, 11, fileOpt{download: true, modules: []string{"../evil"}})}, true, ""),
		mod(1, []m{file(1, 11, fileOpt{download: true, modules: []string{}})}, true, ""),
	} {
		e := check(t)(client(newFake(md), "good-key").Search(ctx, "", "popular", big.NewInt(0)))[0]
		if pyjson.Get(e, "installable") != false || pyjson.Get(e, "download") != "" {
			t.Errorf("case %d installable", i)
		}
		if !strings.HasPrefix(pyjson.Text(pyjson.Get(e, "homepage")), "https://www.curseforge.com/") {
			t.Errorf("case %d: still viewable on curseforge.com", i)
		}
	}
}

func TestFeaturedDedupsAndFlags(t *testing.T) {
	f := newFake(mod(1, []m{file(1, 11, ok())}, true, ""), mod(2, []m{file(2, 21, ok())}, true, "Bartender"))
	es := check(t)(client(f, "good-key").Featured(ctx))
	if len(es) != 2 || pyjson.Get(es[0], "id") != "cf-1" || pyjson.Get(es[1], "id") != "cf-2" {
		t.Fatalf("ids %v", es)
	}
	if pyjson.Get(es[0], "featured") != true {
		t.Error("featured")
	}
	var body map[string]any
	_ = json.Unmarshal([]byte(f.bodies[0]), &body)
	if body["gameVersionTypeId"] != float64(VersionType) {
		t.Errorf("body %v", body)
	}
}

func TestModPageTextNeverHTML(t *testing.T) {
	e, err := client(newFake(mod(1, []m{file(1, 11, ok())}, true, "")), "good-key").Mod(ctx, big.NewInt(1))
	if err != nil {
		t.Fatal(err)
	}
	d := pyjson.Text(pyjson.Get(e, "description"))
	for _, want := range []string{"# Bagnon", "All bags in one window.", "- Bank"} {
		if !strings.Contains(d, want) {
			t.Errorf("description %q lacks %q", d, want)
		}
	}
	if strings.Contains(d, "<") || strings.Contains(d, "alert") {
		t.Errorf("description %q: markup or script kept", d)
	}
	if c := pyjson.Get(e, "changelog"); c != "Fixed & improved" {
		t.Errorf("changelog %q", c)
	}
}

func TestDownloadProxiedAndChecked(t *testing.T) {
	f := newFake(mod(1, []m{file(1, 11, ok())}, true, ""))
	data, err := client(f, "good-key").Download(ctx, big.NewInt(1), big.NewInt(11))
	if err != nil || string(data) != string(zipBytes) {
		t.Fatalf("%q %v", data, err)
	}
	last := f.seen[len(f.seen)-1]
	if last.URL.Host != "edge.forgecdn.net" || last.Header.Get("x-api-key") != "good-key" {
		t.Errorf("the key goes along to the CDN: %v %v", last.URL, last.Header)
	}
}

func TestDownloadRefusals(t *testing.T) {
	refused := func(f *fake, modID, fileID int64, why string) {
		t.Helper()
		_, err := client(f, "good-key").Download(ctx, big.NewInt(modID), big.NewInt(fileID))
		var cfErr *Error
		if !errors.As(err, &cfErr) || !strings.Contains(err.Error(), why) {
			t.Errorf("err = %v, want %q", err, why)
		}
	}
	refused(newFake(mod(1, []m{file(1, 11, ok())}, false, "")), 1, 11, "doesn't allow")
	refused(
		newFake(mod(1, []m{file(1, 11, ok())}, true, ""), mod(2, []m{file(2, 21, ok())}, true, "")),
		1,
		21,
		"isn't part of that addon",
	)
	evil := newFake(mod(1, []m{file(1, 11, ok())}, true, ""))
	pyjson.As[m](pyjson.As[[]any](evil.mods[1]["latestFiles"])[0])["downloadUrl"] = "https://evil.example/x.zip"
	refused(evil, 1, 11, "no download")
	hop := newFake(mod(1, []m{file(1, 11, ok())}, true, ""))
	hop.cdn["https://edge.forgecdn.net/files/11/Bagnon.zip"] = [2]any{302, "http://169.254.169.254/latest/meta-data"}
	refused(hop, 1, 11, "left CurseForge")
}

func TestRefusedKey(t *testing.T) {
	_, err := client(newFake(mod(1, []m{file(1, 11, ok())}, true, "")), "bad").Search(ctx, "", "popular", big.NewInt(0))
	if err == nil || !strings.Contains(err.Error(), "refused this server's API key") {
		t.Errorf("err = %v", err)
	}
}

func TestCDNHosts(t *testing.T) {
	for _, u := range []string{"https://edge.forgecdn.net/f/a.zip", "https://mediafilez.forgecdn.net/f", "https://www.curseforge.com/x"} {
		if !CDNURL(u) {
			t.Error(u)
		}
	}
	for _, u := range []string{"http://edge.forgecdn.net/a", "https://forgecdn.net.evil.com/a", "https://evilforgecdn.net/a", "file:///etc/passwd"} {
		if CDNURL(u) {
			t.Error(u)
		}
	}
}

// test_gallery.py ListedTest.test_curseforge_screenshots.
func TestCurseForgeScreenshots(t *testing.T) {
	md, _ := pyjson.Decode([]byte(`{"id": 1, "name": "A", "screenshots": [
	  {"title": "Bags", "thumbnailUrl": "https://media.forgecdn.net/t.png", "url": "https://media.forgecdn.net/b.png"},
	  {"title": "bad", "url": "http://media.forgecdn.net/x.png"}]}`))
	fl, _ := pyjson.Decode([]byte(`{"id": 2, "modules": [{"name": "A"}], "hashes": [], "fileLength": 1}`))
	got := pyjson.Get(ToEntry(md, fl), "screenshots")
	want := []gallery.Shot{
		{URL: "https://media.forgecdn.net/b.png", Thumb: "https://media.forgecdn.net/t.png", Title: "Bags"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v", got)
	}
}
