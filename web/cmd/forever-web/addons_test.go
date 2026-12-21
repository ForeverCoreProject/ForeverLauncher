// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: GPL-2.0-or-later

package main

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAddonsNeedsItsFolder(t *testing.T) {
	var out, errs bytes.Buffer
	if code := addonsCatalog(
		[]string{"addons"},
		&out,
		&errs,
	); code != 2 ||
		errs.String() != "usage: python -m app.addons ADDONS_DIR\n" {
		t.Errorf("exit %d, %q", code, errs.String())
	}
}

func TestAddonsWritesTheCatalogAndListsIt(t *testing.T) {
	dir := t.TempDir()
	zipPath := filepath.Join(dir, "Overseer-1.0.0.zip")
	f, err := os.Create(zipPath)
	if err != nil {
		t.Fatal(err)
	}
	z := zip.NewWriter(f)
	w, err := z.Create("Overseer/Overseer.toc")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = w.Write([]byte("## Interface: 16001\n## Title: Overseer é\n## Version: 1.0.0\n")); err != nil {
		t.Fatal(err)
	}
	if err = z.Close(); err != nil {
		t.Fatal(err)
	}
	if err = f.Close(); err != nil {
		t.Fatal(err)
	}
	var out, errs bytes.Buffer
	if code := addonsCatalog([]string{"addons", dir}, &out, &errs); code != 0 {
		t.Fatalf("exit %d: %s", code, errs.String())
	}
	data, _ := os.ReadFile(zipPath)
	sum := sha256.Sum256(data)
	want := "Overseer 1.0.0 " + hex.EncodeToString(sum[:])[:12] + " " + itoa(len(data)) + " bytes\n"
	if out.String() != want {
		t.Errorf("listed %q, want %q", out.String(), want)
	}
	catalog, err := os.ReadFile(filepath.Join(dir, "catalog.json"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(catalog)
	if !strings.HasPrefix(text, "[\n  {\n    \"id\": \"Overseer\",") || !strings.HasSuffix(text, "\n]\n") ||
		!strings.Contains(text, `"Overseer é"`) {
		t.Errorf("catalog %s", text)
	}
}

func itoa(n int) string {
	var b []byte
	for n > 0 || len(b) == 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	return string(b)
}

func TestAddonsNamesABrokenZipAsPythonDid(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "Broken.zip"), []byte("not a zip"), 0o600); err != nil {
		t.Fatal(err)
	}
	var out, errs bytes.Buffer
	if code := addonsCatalog([]string{"addons", dir}, &out, &errs); code != 1 ||
		errs.String() != "forever-web addons: File is not a zip file\n" {
		t.Errorf("exit %d, %q", code, errs.String())
	}
}
