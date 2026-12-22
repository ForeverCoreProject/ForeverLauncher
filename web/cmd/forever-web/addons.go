// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: GPL-2.0-or-later

package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/addons"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/py"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/pyjson"
)

// addonsCatalog is `forever-web addons ADDONS_DIR` (args[0] is the subcommand's name): it writes the folder's
// catalog.json and lists each addon; its exit status.
func addonsCatalog(args []string, stdout, stderr io.Writer) int {
	if len(args) != 2 {
		if _, err := fmt.Fprintln(stderr, "usage: forever-web addons ADDONS_DIR"); err != nil {
			return 1
		}
		return 2
	}
	folder := args[1]
	catalog, err := addons.BuildCatalog(folder)
	if err == nil {
		var text string
		if text, err = pyjson.DumpsIndent(catalog, 2); err == nil {
			err = os.WriteFile(filepath.Join(folder, "catalog.json"), []byte(text+"\n"), 0o644) //nolint:gosec // public
		}
	}
	if err != nil {
		fmt.Fprintln(stderr, "forever-web addons:", err) //nolint:errcheck // it exits 1 whether or not this is written
		return 1
	}
	for _, e := range catalog {
		if _, err := fmt.Fprintf(stdout, "%s %s %s %s bytes\n", field(e, "id"), field(e, "version"),
			py.Head(field(e, "sha256"), 12), field(e, "size")); err != nil {
			return 1
		}
	}
	return 0
}

// field is str(entry[key]).
func field(entry any, key string) string {
	v := pyjson.Get(entry, key)
	if raw, err := pyjson.Marshal(v); err == nil {
		if decoded, err := pyjson.Decode(raw); err == nil {
			return pyjson.Str(decoded)
		}
	}
	return pyjson.Str(v)
}
