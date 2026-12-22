// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: GPL-2.0-or-later

// Package addons is the launcher's Addons tab: the server's own addon catalog.
//
// ADDONS_DIR holds the addon zips and catalog.json, which the launcher reads from /api/addons; the zips are served
// from /addons/<file>. BuildCatalog builds the catalog from the zips.
//
// Each zip must hold one or more top-level addon folders, each with its .toc. The catalog entry's name, version,
// author and summary come from the first folder's TOC; meta.json in the same folder can add or override fields per
// addon id (description, homepage, tags, icon, summary, and screenshots: image files beside the zips or https URLs,
// shown in the launcher's Gallery). The launcher checks every download against the catalog's SHA-256 and refuses
// any path outside the listed folders, so the catalog is the source of truth.
package addons

import (
	"archive/zip"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/closer"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/gallery"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/py"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/pyjson"
)

var (
	// SafeFileRE is a file /addons/<name> may serve.
	SafeFileRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}\.(zip|png|jpg|jpeg|webp)\z`)
	// SafeFolder is an addon folder the launcher may write.
	SafeFolder = regexp.MustCompile(`^[A-Za-z0-9!_][A-Za-z0-9!_. -]{0,63}\z`)
	// Color is the game's color codes, taken out of TOC titles and notes.
	Color = regexp.MustCompile(`\|c[0-9a-fA-F]{8}|\|r`)
)

// SafeFile reports whether /addons/<name> may serve name: a plain name with an allowed extension.
func SafeFile(name string) bool {
	return SafeFileRE.MatchString(name) && !strings.Contains(name, "..")
}

// ParseTOC reads a TOC's "## Key: value" lines, keys lower-cased.
func ParseTOC(text string) map[string]string {
	out := map[string]string{}
	for _, line := range py.SplitLines(strings.TrimLeft(text, "\ufeff")) {
		if !strings.HasPrefix(line, "##") || !strings.Contains(line, ":") {
			continue
		}
		key, value, _ := strings.Cut(line[2:], ":")
		out[strings.ToLower(py.Strip(key))] = py.Strip(value)
	}
	return out
}

// TOCOr is toc.get(key, def).
func TOCOr(toc map[string]string, key, def string) string {
	if v, ok := toc[key]; ok {
		return v
	}
	return def
}

// ReadFile is one file of a zip, decoded as UTF-8 with invalid bytes replaced.
func ReadFile(f *zip.File) (string, error) {
	r, err := f.Open()
	if err != nil {
		return "", err
	}
	defer func() { closer.Check(r.Close()) }()
	data, err := io.ReadAll(r)
	if err != nil {
		return "", err
	}
	return strings.ToValidUTF8(string(data), "\ufffd"), nil
}

// MainTOC is the TOC of a zip's first folder: <main>/<main>.toc, else any .toc directly in it.
func MainTOC(files []*zip.File, main string) *zip.File {
	for _, f := range files {
		if f.Name == main+"/"+main+".toc" {
			return f
		}
	}
	for _, f := range files {
		if strings.HasPrefix(f.Name, main+"/") && strings.Count(f.Name, "/") == 1 &&
			strings.HasSuffix(strings.ToLower(f.Name), ".toc") {
			return f
		}
	}
	return nil
}

// TopFolders is the zip's top-level folders in order; unsafe is the first path that leaves them (absolute, "..",
// or empty first part). backslash says whether a "\" separates too.
func TopFolders(files []*zip.File, backslash bool) (tops []string, unsafe string) {
	for _, f := range files {
		n := f.Name
		if backslash {
			n = strings.ReplaceAll(n, `\`, "/")
		}
		parts := strings.Split(n, "/")
		if strings.HasPrefix(f.Name, "/") || slices.Contains(parts, "..") || parts[0] == "" {
			return nil, f.Name
		}
		if !slices.Contains(tops, parts[0]) {
			tops = append(tops, parts[0])
		}
	}
	return tops, ""
}

// AllSafe reports whether every folder is a plain addon folder.
func AllSafe(folders []string) bool {
	for _, f := range folders {
		if !SafeFolder.MatchString(f) {
			return false
		}
	}
	return true
}

func strList(s []string) []any {
	out := make([]any, len(s))
	for i, v := range s {
		out[i] = v
	}
	return out
}

// errNotZip is zipfile.BadZipFile's message, which the addons command shows as Python did.
//
//nolint:staticcheck // ST1005: Python's words, capital and all
var errNotZip = errors.New("File is not a zip file")

// DescribeZip is the catalog entry for one addon zip, or an error for a zip the launcher would refuse.
func DescribeZip(path string) (*pyjson.Object, error) {
	name := filepath.Base(path)
	z, err := zip.OpenReader(path)
	if errors.Is(err, zip.ErrFormat) {
		return nil, errNotZip
	}
	if err != nil {
		return nil, err
	}
	defer func() { closer.Check(z.Close()) }()
	tops, unsafe := TopFolders(z.File, true)
	if unsafe != "" {
		return nil, fmt.Errorf("%s: unsafe path %s", name, pyjson.Repr(unsafe))
	}
	if len(tops) == 0 || !AllSafe(tops) {
		return nil, fmt.Errorf("%s: top-level folders %s aren't plain addon folders", name, pyjson.Repr(strList(tops)))
	}
	main := tops[0]
	tocFile := MainTOC(z.File, main)
	if tocFile == nil {
		return nil, fmt.Errorf("%s: %s has no .toc", name, main)
	}
	tocText, err := ReadFile(tocFile)
	if err != nil {
		return nil, err
	}
	toc := ParseTOC(tocText)
	data, err := os.ReadFile(path) //nolint:gosec // a zip of the operator's addons folder
	if err != nil {
		return nil, err
	}
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	title := py.Strip(Color.ReplaceAllString(TOCOr(toc, "title", main), ""))
	if title == "" {
		title = main
	}
	version := toc["version"]
	if version == "" {
		version = "0"
	}
	sum := sha256.Sum256(data)
	return pyjson.Obj(
		"id", main,
		"name", title,
		"author", toc["author"],
		"summary", py.Strip(Color.ReplaceAllString(toc["notes"], "")),
		"version", version,
		"download", "/addons/"+name,
		"sha256", hex.EncodeToString(sum[:]),
		"size", len(data),
		"folders", strList(tops),
		"updated", info.ModTime().Local().Format("2006-01-02"),
	), nil
}

// Screenshots is meta.json's screenshots: image files beside the zips (served at /addons/<name>) or https URLs.
func Screenshots(folder string, items any) ([]gallery.Shot, error) {
	list := pyjson.As[[]any](items)
	local := []any{}
	for _, item := range list {
		o, isObj := item.(*pyjson.Object)
		url := pyjson.Str(item)
		if isObj {
			url = pyjson.Str(pyjson.Get(o, "url"))
			if !pyjson.Has(o, "url") {
				url = ""
			}
		}
		if !strings.HasPrefix(url, "https://") {
			if !SafeFile(url) || !isFile(filepath.Join(folder, url)) {
				return nil, fmt.Errorf("screenshot %s: not an image file in %s", pyjson.Repr(url), folder)
			}
			url = "/addons/" + url
		}
		if isObj {
			c := o.Copy()
			c.Set("url", url)
			local = append(local, c)
		} else {
			local = append(local, url)
		}
	}
	return gallery.Listed(local, ""), nil
}

var metaKeys = []string{"description", "homepage", "tags", "icon", "summary", "name", "featured", "changelog"}

// BuildCatalog is the catalog of the zips in folder, with meta.json's fields.
func BuildCatalog(folder string) ([]any, error) {
	meta := pyjson.NewObject()
	if data, err := os.ReadFile(filepath.Join(folder, "meta.json")); err == nil { //nolint:gosec // the operator's folder
		v, err := pyjson.Decode(data)
		if err != nil {
			return nil, err
		}
		if o, ok := v.(*pyjson.Object); ok {
			meta = o
		}
	}
	zips, err := filepath.Glob(filepath.Join(folder, "*.zip"))
	if err != nil {
		return nil, err
	}
	sort.Strings(zips)
	out := []any{}
	ids := map[string]bool{}
	for _, z := range zips {
		if !SafeFile(filepath.Base(z)) {
			return nil, fmt.Errorf("%s: not a plain file name", filepath.Base(z))
		}
		entry, err := DescribeZip(z)
		if err != nil {
			return nil, err
		}
		id := pyjson.Text(pyjson.Get(entry, "id"))
		if m, ok := pyjson.Get(meta, id).(*pyjson.Object); ok {
			for _, k := range m.Keys() {
				v, _ := m.Get(k)
				switch {
				case slices.Contains(metaKeys, k):
					entry.Set(k, v)
				case k == "screenshots":
					shots, err := Screenshots(folder, v)
					if err != nil {
						return nil, err
					}
					entry.Set(k, shots)
				}
			}
		}
		if ids[id] {
			return nil, errors.New("two zips install the same addon")
		}
		ids[id] = true
		out = append(out, entry)
	}
	return out, nil
}

// LoadCatalog is the catalog the website serves; empty when there is none (the launcher then shows an empty list).
func LoadCatalog(folder string) []any {
	data, err := os.ReadFile(filepath.Join(folder, "catalog.json")) //nolint:gosec // the operator's folder
	if err != nil {
		return []any{}
	}
	if !utf8.Valid(data) {
		return []any{}
	}
	v, err := pyjson.Decode(data)
	if list, ok := v.([]any); err == nil && ok {
		return list
	}
	return []any{}
}

// isFile reports whether path is a regular file; name was checked by SafeFile first.
func isFile(path string) bool {
	st, err := os.Stat(path) //nolint:gosec // G703: SafeFile allows a plain file name only
	return err == nil && st.Mode().IsRegular()
}
