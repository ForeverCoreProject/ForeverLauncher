// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: GPL-2.0-or-later

//go:build parity

package parity

import (
	"archive/zip"
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// `forever-web addons DIR` against `python -m app.addons DIR`: the same folder copied for each, then the catalog each
// wrote, what each printed and how each exited compared.

func addonsZip(t *testing.T, path string, files ...[2]string) {
	t.Helper()
	var buf bytes.Buffer
	z := zip.NewWriter(&buf)
	for _, f := range files {
		name, text := f[0], f[1]
		w, err := z.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = w.Write([]byte(text)); err != nil {
			t.Fatal(err)
		}
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	writeFile(t, path, buf.String())
}

type addonsRun struct {
	catalog, stdout, stderr string
	code                    int
}

func runAddons(t *testing.T, folder string, args ...string) addonsRun {
	t.Helper()
	cmd := exec.Command(args[0], args[1:]...) //nolint:gosec // the harness's own programs
	cmd.Dir = ".."
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "LANG=C.UTF-8", "HOME=" + t.TempDir()}
	var out, errs bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errs
	err := cmd.Run()
	code := 0
	if exit := (*exec.ExitError)(nil); errors.As(err, &exit) {
		code = exit.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	catalog, _ := os.ReadFile(filepath.Join(folder, "catalog.json"))
	return addonsRun{catalog: string(catalog), stdout: out.String(), stderr: errs.String(), code: code}
}

func TestAddonsParity(t *testing.T) {
	python := os.Getenv("PARITY_PYTHON")
	if python == "" {
		t.Skip("PARITY_PYTHON is not set")
	}
	bin := filepath.Join(t.TempDir(), "forever-web")
	build := exec.Command("go", "build", "-o", bin, "./cmd/forever-web")
	build.Dir = ".."
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	fill := func(dir string) {
		addonsZip(t, filepath.Join(dir, "Overseer-1.0.0.zip"),
			[2]string{"Overseer/Overseer.toc", "## Interface: 16001\n## Title: |cff00ff00Overseer|r é\n## Version: 1.0.0\n" +
				"## Author: Someone <a@b>\n## Notes: Watches |cffff0000things|r & more\n"},
			[2]string{"Overseer/core.lua", "print('hi')\n"},
			[2]string{"Overseer_Options/Overseer_Options.toc", "## Title: Options\n"},
		)
		addonsZip(t, filepath.Join(dir, "Plain.zip"), [2]string{"Plain/Plain.toc", "## Title:\n"})
		writeFile(t, filepath.Join(dir, "shot.png"), "png")
		writeFile(t, filepath.Join(dir, "meta.json"), `{"Overseer": {"summary": "Override \u2014 ok", "screenshots":
			["shot.png", "https://example.com/a.png"], "extra": [1, 2.5, null]}}`)
	}
	cases := []struct {
		name string
		args func(dir string) []string
	}{
		{"a folder", func(dir string) []string { fill(dir); return []string{dir} }},
		{"an empty folder", func(string) []string { return nil }},
		{"no folder", func(string) []string { return []string{} }},
		{"two folders", func(dir string) []string { return []string{dir, dir} }},
		{"a screenshot outside the folder", func(dir string) []string {
			fill(dir)
			writeFile(t, filepath.Join(dir, "meta.json"), `{"Overseer": {"screenshots": ["../x.png"]}}`)
			return []string{dir}
		}},
		{"a broken zip", func(dir string) []string {
			writeFile(t, filepath.Join(dir, "Broken.zip"), "not a zip")
			return []string{dir}
		}},
	}
	for _, c := range cases {
		pyDir, goDir := t.TempDir(), t.TempDir()
		pyArgs, goArgs := c.args(pyDir), c.args(goDir)
		if c.name == "an empty folder" {
			pyArgs, goArgs = []string{pyDir}, []string{goDir}
		}
		a := runAddons(t, pyDir, append([]string{python, "-m", "app.addons"}, pyArgs...)...)
		b := runAddons(t, goDir, append([]string{bin, "addons"}, goArgs...)...)
		if a.code == 1 {
			// Python ends on a traceback, Go on one line: the exception's message is what must match
			a.stderr, b.stderr = lastLine(a.stderr), lastLine(b.stderr)
			if _, m, ok := strings.Cut(a.stderr, ": "); ok {
				a.stderr = m
			}
			b.stderr = strings.TrimPrefix(b.stderr, "forever-web addons: ")
			a.stderr, b.stderr = strings.ReplaceAll(a.stderr, pyDir, "<dir>"), strings.ReplaceAll(b.stderr, goDir, "<dir>")
		}
		if a != b {
			t.Errorf("%s:\n  python %+v\n  go     %+v", c.name, a, b)
			continue
		}
		t.Logf("%s: the same (exit %d, %d catalog bytes, %d output bytes)", c.name, a.code, len(a.catalog), len(a.stdout))
	}
}

func lastLine(s string) string {
	s = strings.TrimRight(s, "\n")
	return s[strings.LastIndex(s, "\n")+1:]
}
