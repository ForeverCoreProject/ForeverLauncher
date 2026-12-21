// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: GPL-2.0-or-later

package breakingnews

import (
	"os"
	"path/filepath"
	"testing"
)

// test_breakingnews.py RenderTest; the route test is in the site package.

func write(t *testing.T, dir, name, text string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func check(t *testing.T, dir, want string) {
	t.Helper()
	if got := string(Render(dir)); got != want {
		t.Errorf("Render = %q, want %q", got, want)
	}
}

func TestNoFilesMeansNoBox(t *testing.T) { check(t, t.TempDir(), "") }

func TestMissingDirectoryMeansNoBox(t *testing.T) { check(t, filepath.Join(t.TempDir(), "absent"), "") }

func TestBlankFilesMeanNoBox(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, HTMLFile, "  \n")
	write(t, dir, TextFile, "\n\n \n")
	check(t, dir, "")
}

func TestTextBecomesEscapedParagraphs(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, TextFile, "Welcome <all>!\nLine two\n\n\nSecond & last\n")
	check(
		t,
		dir,
		"SERVERALERT:\n<html><body><p>Welcome &lt;all&gt;!<br>Line two</p><p>Second &amp; last</p></body></html>",
	)
}

func TestWindowsLineEndingsAndBOM(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, TextFile, "\ufeffOne\r\n\r\nTwo")
	check(t, dir, "SERVERALERT:\n<html><body><p>One</p><p>Two</p></body></html>")
}

func TestHTMLWinsAndIsSentAsIs(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, TextFile, "plain")
	write(t, dir, HTMLFile, "<html><body><h1>|cffffd100Hi|r</h1></body></html>")
	check(t, dir, "SERVERALERT:\n<html><body><h1>|cffffd100Hi|r</h1></body></html>")
}

func TestHTMLFragmentIsWrapped(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, HTMLFile, "<p>Hi</p>")
	check(t, dir, "SERVERALERT:\n<html><body><p>Hi</p></body></html>")
}

func TestBlankHTMLFallsBackToText(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, HTMLFile, "")
	write(t, dir, TextFile, "plain")
	check(t, dir, "SERVERALERT:\n<html><body><p>plain</p></body></html>")
}

func TestEditsShowWithoutRestart(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, TextFile, "first")
	check(t, dir, "SERVERALERT:\n<html><body><p>first</p></body></html>")
	write(t, dir, TextFile, "second")
	check(t, dir, "SERVERALERT:\n<html><body><p>second</p></body></html>")
	if err := os.Remove(filepath.Join(dir, TextFile)); err != nil {
		t.Fatal(err)
	}
	check(t, dir, "")
}
