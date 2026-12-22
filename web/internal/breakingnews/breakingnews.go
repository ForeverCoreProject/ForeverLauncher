// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: GPL-2.0-or-later

// Package breakingnews is the game's Breaking News box (login and character screens).
//
// The client downloads it from https://breaking-news.support.blizzard.com/service/<product>/<branch>/<region>/<locale>.
// Pointed at this website, it gets the answer Blizzard's service gives: "SERVERALERT:" and the message as HTML, or an
// empty body for no box. Same format as ForeverCore's contrib/support_site/support_server.py.
//
// The message comes from NEWS_DIR (in EKS, the optional ConfigMap forever-breaking-news mounted there):
// breaking_news.html is sent as it is and wins over breaking_news.txt, whose paragraphs (split on blank lines) are
// escaped and wrapped. Both are read on every request, so changing the news needs no restart. No file, or an empty
// one, means no box.
//
// The box is the game's SimpleHTML frame, not a browser: h1 h2 h3 p br a and align= work, colors are |cffRRGGBB…|r,
// icons |TInterface\Icons\<name>:<size>|t; img, b, font, CSS and scripts do not.
package breakingnews

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/py"
)

// The files read from the news folder.
const (
	HTMLFile = "breaking_news.html"
	TextFile = "breaking_news.txt"
)

// read is the file's text without a BOM and surrounding whitespace; "" when it cannot be read or is not UTF-8.
func read(path string) string {
	data, err := os.ReadFile(path) //nolint:gosec // a fixed name inside the operator's news folder
	if err != nil {
		return ""
	}
	text, _ := py.ReadText(data)
	return py.Strip(text)
}

// Render is the body to answer the client with: empty for no box.
func Render(newsDir string) []byte {
	page := read(filepath.Join(newsDir, HTMLFile))
	if page != "" {
		if !strings.HasPrefix(strings.ToLower(page), "<html") {
			page = "<html><body>" + page + "</body></html>"
		}
		return []byte("SERVERALERT:\n" + page)
	}
	text := strings.ReplaceAll(read(filepath.Join(newsDir, TextFile)), "\r\n", "\n")
	var paragraphs strings.Builder
	for p := range strings.SplitSeq(text, "\n\n") {
		if p = py.Strip(p); p != "" {
			paragraphs.WriteString("<p>" + strings.ReplaceAll(py.HTMLEscape(p, false), "\n", "<br>") + "</p>")
		}
	}
	if paragraphs.Len() == 0 {
		return []byte{}
	}
	return []byte("SERVERALERT:\n<html><body>" + paragraphs.String() + "</body></html>")
}
