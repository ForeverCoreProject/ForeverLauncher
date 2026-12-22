// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: GPL-2.0-or-later

package curseforge

import (
	"html"
	"regexp"
	"slices"
	"strings"

	xhtml "golang.org/x/net/html"

	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/py"
)

var (
	block      = []string{"p", "div", "br", "tr", "table", "section", "article", "blockquote", "pre", "hr"}
	headings   = []string{"h1", "h2", "h3", "h4"}
	skipped    = []string{"script", "style", "iframe"}
	spaces     = regexp.MustCompile(`[` + py.SpaceClass + `]+`)
	manyBreaks = regexp.MustCompile(`\n{3,}`)
	emptyHead  = regexp.MustCompile(`(?m)^# [` + py.SpaceClass + `]*$`)
)

// HTMLToText turns CurseForge's HTML descriptions and changelogs into the plain text the launcher shows (blank lines
// between paragraphs, "# " headings, "- " bullets), never markup. Scripts, styles and frames are dropped.
func HTMLToText(markup string) string {
	var out strings.Builder
	skip := 0
	start := func(tag string) {
		switch {
		case slices.Contains(skipped, tag):
			skip++
		case slices.Contains(headings, tag):
			out.WriteString("\n\n# ")
		case tag == "li":
			out.WriteString("\n- ")
		case slices.Contains(block, tag):
			out.WriteString("\n\n")
		}
	}
	end := func(tag string) {
		switch {
		case slices.Contains(skipped, tag):
			skip = max(0, skip-1)
		case slices.Contains(headings, tag), tag == "ul", tag == "ol", slices.Contains(block, tag):
			out.WriteString("\n\n")
		}
	}
	z := xhtml.NewTokenizer(strings.NewReader(markup))
	for {
		tt := z.Next()
		if tt == xhtml.ErrorToken {
			break
		}
		tok := z.Token()
		switch tt {
		case xhtml.StartTagToken:
			start(tok.Data)
		case xhtml.EndTagToken:
			end(tok.Data)
		case xhtml.SelfClosingTagToken: // Python's handle_startendtag: both
			start(tok.Data)
			end(tok.Data)
		case xhtml.TextToken:
			if skip == 0 {
				out.WriteString(spaces.ReplaceAllString(tok.Data, " "))
			}
		}
	}
	// the parser already turned character references into text; Python then unescaped the whole text once more
	text := html.UnescapeString(out.String())
	lines := strings.Split(text, "\n")
	for i, ln := range lines {
		lines[i] = py.Strip(ln)
	}
	text = strings.Join(lines, "\n")
	text = manyBreaks.ReplaceAllString(text, "\n\n")
	text = emptyHead.ReplaceAllString(text, "")
	return py.Strip(text)
}
