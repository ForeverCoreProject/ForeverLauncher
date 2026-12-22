// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: GPL-2.0-or-later

// Package gallery finds screenshots for an addon's Gallery: preview images in its README (Markdown or the HTML WowUp
// Hub keeps), or listed by the source itself (CurseForge, meta.json, sources.json).
//
// An entry's screenshots is a list of {url, thumb, title}; the launcher shows them in the addon page's Gallery and
// Overview. Only https images are kept, badges and other decorations are skipped, and at most Max are listed.
package gallery

import (
	"html"
	"regexp"
	"sort"
	"strings"

	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/py"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/pyjson"
)

// Max is the most screenshots an entry lists.
const Max = 8

const s = py.SpaceClass

var (
	mdImage = regexp.MustCompile(`!\[([^\]]*)\]\([` + s + `]*<?([^)` + s + `>]+)>?(?:[` + s + `]+"[^"]*")?[` + s + `]*\)`)
	// an attribute's value ends at its own closing quote, so "the server's reply" keeps its apostrophe
	htmlImage = regexp.MustCompile(`(?i)<img\b[^>]*?\bsrc[` + s + `]*=[` + s + `]*(?:"([^"]+)"|'([^']+)')[^>]*>`)
	htmlAlt   = regexp.MustCompile(`(?i)\balt[` + s + `]*=[` + s + `]*(?:"([^"]*)"|'([^']*)')`)
	blob      = regexp.MustCompile(`^https://github\.com/([^/]+)/([^/]+)/(?:blob|raw)/(.+)$`)
	repoRE    = regexp.MustCompile(`^https://github\.com/([^/]+)/([^/#?]+)`)
	// badge services, shields and donation buttons: not what the addon looks like
	notScreenshots = regexp.MustCompile(
		`(?i)shields\.io|badgen\.net|badge|travis-ci|circleci|codecov|coveralls|ko-fi|paypal|patreon|buymeacoffee|` +
			`discord(app)?\.com/api|/actions/workflows/|gitter\.im|liberapay|opencollective|sonarcloud|` +
			`curseforge\.com/.*/download|wago\.io/.*\.svg|\.svg(\?|$)`,
	)
)

// Shot is one screenshot.
type Shot struct {
	URL   string `json:"url"`
	Thumb string `json:"thumb"`
	Title string `json:"title"`
}

// RawBase is where a GitHub repository's README-relative images live, or "" when it is not a GitHub repository.
func RawBase(repository, branch string) string {
	m := repoRE.FindStringSubmatch(py.Strip(repository))
	if m == nil {
		return ""
	}
	if branch == "" {
		branch = "HEAD"
	}
	return "https://raw.githubusercontent.com/" + m[1] + "/" + strings.TrimSuffix(m[2], ".git") + "/" + branch + "/"
}

func absolute(url, base string) string {
	url = html.UnescapeString(py.Strip(url))
	switch {
	case strings.HasPrefix(url, "//"):
		url = "https:" + url
	case py.URLParse(url, "").Scheme == "":
		if base == "" {
			return ""
		}
		if strings.HasPrefix(url, "/") {
			url = py.URLJoin(base, strings.TrimLeft(url, "/"))
		} else {
			url = py.URLJoin(base, strings.TrimLeft(url, "./"))
		}
	}
	if m := blob.FindStringSubmatch(url); m != nil { // a file page on github.com, not the image itself
		url = "https://raw.githubusercontent.com/" + m[1] + "/" + m[2] + "/" + m[3]
	}
	return url
}

// Keep reports whether url is a preview image worth showing: https, and not a badge or a button.
func Keep(url string) bool {
	p := py.URLParse(url, "")
	return p.Scheme == "https" && p.Netloc != "" && !notScreenshots.MatchString(url) && py.Len(url) <= 1000
}

type found struct{ url, title string }

// FromReadme is the preview images in a README, Markdown or HTML, in order; relative links are read against base.
func FromReadme(text, base string) []Shot {
	type hit struct {
		found
		at int
	}
	md := mdImage.FindAllStringSubmatchIndex(text, -1)
	hits := make([]hit, 0, len(md))
	for _, m := range md {
		hits = append(hits, hit{found{text[m[4]:m[5]], text[m[2]:m[3]]}, m[0]})
	}
	for _, m := range htmlImage.FindAllStringSubmatchIndex(text, -1) {
		var src string
		if m[2] >= 0 {
			src = text[m[2]:m[3]]
		} else {
			src = text[m[4]:m[5]]
		}
		title := ""
		if a := htmlAlt.FindStringSubmatch(text[m[0]:m[1]]); a != nil {
			title = a[1] + a[2]
		}
		hits = append(hits, hit{found{src, title}, m[0]})
	}
	// Python sorted (start, url, title) tuples
	sort.SliceStable(hits, func(i, j int) bool {
		a, b := hits[i], hits[j]
		if a.at != b.at {
			return a.at < b.at
		}
		if a.url != b.url {
			return a.url < b.url
		}
		return a.title < b.title
	})
	shots := []Shot{}
	seen := map[string]bool{}
	for _, h := range hits {
		url := absolute(h.url, base)
		if url != "" && !seen[url] && Keep(url) {
			seen[url] = true
			shots = append(shots, Shot{URL: url, Title: py.Head(py.Strip(html.UnescapeString(h.title)), 120)})
		}
		if len(shots) >= Max {
			break
		}
	}
	return shots
}

// Listed is the screenshots a source lists itself: URLs, or {url, thumb, title}; relative ones are read against
// base. items is a decoded JSON value.
func Listed(items any, base string) []Shot {
	shots := []Shot{}
	list := pyjson.As[[]any](items)
	if !pyjson.Truthy(items) {
		return shots
	}
	if list == nil {
		return shots
	}
	seen := map[string]bool{}
	for _, item := range list {
		if s, ok := item.(string); ok {
			item = pyjson.Obj("url", s)
		}
		o, ok := item.(*pyjson.Object)
		if !ok {
			continue
		}
		raw := pyjson.Str(pyjson.Or(pyjson.Get(o, "url"), ""))
		url := py.Strip(raw)
		if base != "" {
			url = absolute(raw, base)
		}
		thumb := py.Strip(pyjson.Str(pyjson.Or(pyjson.Or(pyjson.Get(o, "thumb"), pyjson.Get(o, "thumbnailUrl")), "")))
		if strings.HasPrefix(url, "/") || Keep(url) {
			if seen[url] {
				continue
			}
			seen[url] = true
			if !strings.HasPrefix(thumb, "/") && !Keep(thumb) {
				thumb = ""
			}
			shots = append(shots, Shot{
				URL: url, Thumb: thumb,
				Title: py.Head(py.Strip(pyjson.Str(pyjson.Or(pyjson.Get(o, "title"), ""))), 120),
			})
		}
		if len(shots) >= Max {
			break
		}
	}
	return shots
}
