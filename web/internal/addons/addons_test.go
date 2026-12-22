// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: GPL-2.0-or-later

package addons

import (
	"archive/zip"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/gallery"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/pyjson"
)

// test_addons.py, and test_gallery.py's test_meta_json_screenshots_beside_the_zips.

func makeZip(t *testing.T, path string, files [][2]string) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	z := zip.NewWriter(f)
	for _, nf := range files {
		w, err := z.Create(nf[0])
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(nf[1])); err != nil {
			t.Fatal(err)
		}
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

func get(e any, k string) any { return pyjson.Get(e, k) }

func TestBuildFromZip(t *testing.T) {
	dir := t.TempDir()
	makeZip(t, filepath.Join(dir, "Overseer-1.0.0.zip"), [][2]string{
		{
			"Overseer/Overseer.toc",
			"## Interface: 16001\n## Title: |cffFFD700Overseer|r GM Tools\n## Version: 1.0.0\n## Notes: GM tools\n## Author: blairham\n",
		},
		{"Overseer/Core/Init.lua", "-- hi"},
	})
	if err := os.WriteFile(
		filepath.Join(dir, "meta.json"),
		[]byte(`{"Overseer": {"tags": ["GM"], "homepage": "https://x.test", "evil": 1}}`),
		0o600,
	); err != nil {
		t.Fatal(err)
	}
	cat, err := BuildCatalog(dir)
	if err != nil || len(cat) != 1 {
		t.Fatalf("catalog %v, %v", cat, err)
	}
	e := cat[0]
	got := []any{get(e, "id"), get(e, "name"), get(e, "version"), get(e, "author"), get(e, "summary")}
	if !reflect.DeepEqual(got, []any{"Overseer", "Overseer GM Tools", "1.0.0", "blairham", "GM tools"}) {
		t.Errorf("fields %v", got)
	}
	if !reflect.DeepEqual(get(e, "folders"), []any{"Overseer"}) || get(e, "download") != "/addons/Overseer-1.0.0.zip" {
		t.Errorf("folders %v download %v", get(e, "folders"), get(e, "download"))
	}
	data, _ := os.ReadFile(filepath.Join(dir, "Overseer-1.0.0.zip"))
	sum := sha256.Sum256(data)
	if get(e, "sha256") != hex.EncodeToString(sum[:]) {
		t.Error("sha256")
	}
	if !reflect.DeepEqual(get(e, "tags"), []any{"GM"}) {
		t.Errorf("tags %v", get(e, "tags"))
	}
	if pyjson.Has(e, "evil") {
		t.Error("meta.json can only set known fields")
	}
}

func TestUnsafeZipsRefused(t *testing.T) {
	dir := t.TempDir()
	makeZip(
		t,
		filepath.Join(dir, "bad.zip"),
		[][2]string{{"Overseer/Overseer.toc", "## Title: x"}, {"../escape.lua", "x"}},
	)
	if _, err := BuildCatalog(dir); err == nil || !strings.Contains(err.Error(), "unsafe path") {
		t.Errorf("err = %v", err)
	}
}

func TestZipWithoutTOCRefused(t *testing.T) {
	dir := t.TempDir()
	makeZip(t, filepath.Join(dir, "notoc.zip"), [][2]string{{"Thing/readme.txt", "x"}})
	if _, err := BuildCatalog(dir); err == nil || !strings.Contains(err.Error(), "no .toc") {
		t.Errorf("err = %v", err)
	}
}

func TestSafeFileNames(t *testing.T) {
	for _, ok := range []string{"Overseer-1.0.0.zip", "passport.png"} {
		if !SafeFile(ok) {
			t.Error(ok)
		}
	}
	for _, bad := range []string{"../catalog.json", "catalog.json", ".hidden.zip", "a/b.zip", "x.exe", "..zip"} {
		if SafeFile(bad) {
			t.Error(bad)
		}
	}
}

func TestLoadCatalogMissingOrBad(t *testing.T) {
	dir := t.TempDir()
	if got := LoadCatalog(dir); len(got) != 0 {
		t.Error(got)
	}
	p := filepath.Join(dir, "catalog.json")
	_ = os.WriteFile(p, []byte("{not json"), 0o600)
	if got := LoadCatalog(dir); len(got) != 0 {
		t.Error(got)
	}
	_ = os.WriteFile(p, []byte(`[{"id": "Overseer"}]`), 0o600)
	if got, _ := pyjson.Marshal(LoadCatalog(dir)); string(got) != `[{"id":"Overseer"}]` {
		t.Error(string(got))
	}
}

func TestMetaJSONScreenshotsBesideTheZips(t *testing.T) {
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, "shot.png"), []byte("png"), 0o600)
	got, err := Screenshots(dir, []any{"shot.png", pyjson.Obj("url", "https://i.imgur.com/x.jpg", "title", "Map")})
	if err != nil {
		t.Fatal(err)
	}
	want := []gallery.Shot{{URL: "/addons/shot.png"}, {URL: "https://i.imgur.com/x.jpg", Title: "Map"}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v", got)
	}
	for _, bad := range []string{"missing.png", "../etc/passwd"} {
		if _, err := Screenshots(dir, []any{bad}); err == nil {
			t.Errorf("%s accepted", bad)
		}
	}
}

// test_validators.py: the allowlists refuse a trailing newline.
func TestValidatorsRefuseATrailingNewline(t *testing.T) {
	for _, c := range []struct {
		re   interface{ MatchString(string) bool }
		good string
	}{{SafeFileRE, "Passport.zip"}, {SafeFolder, "Passport"}} {
		if !c.re.MatchString(c.good) {
			t.Errorf("%q refused", c.good)
		}
		for _, bad := range []string{c.good + "\n", c.good + "\r\n"} {
			if c.re.MatchString(bad) {
				t.Errorf("%q accepted", bad)
			}
		}
	}
	if SafeFile("Passport.zip\n") {
		t.Error("safe_file took a newline name")
	}
}
