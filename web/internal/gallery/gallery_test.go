// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: GPL-2.0-or-later

package gallery

import (
	"fmt"
	"net/url"
	"reflect"
	"strings"
	"testing"
)

// test_gallery.py FromReadmeTest; ListedTest and CommunityReadmeTest are with curseforge, addons and community.

const base = "https://raw.githubusercontent.com/o/Addon/main/"

const readme = `
# Addon
[![Build](https://github.com/o/Addon/actions/workflows/ci.yml/badge.svg)](x)
![Downloads](https://img.shields.io/github/downloads/o/Addon/total)
![The main window](docs/main.png)
Some text ![inline](https://i.imgur.com/abc.jpg "a title")
<img src="./docs/options.png" alt="Options">
<img src="https://github.com/o/Addon/blob/main/docs/map.png">
![logo](logo.svg)
![insecure](http://example.com/x.png)
![again](docs/main.png)
`

func urls(shots []Shot) []string {
	out := make([]string, 0, len(shots))
	for _, s := range shots {
		out = append(out, s.URL)
	}
	return out
}

func TestScreenshotsInOrderWithRelativeAndBlobLinksResolved(t *testing.T) {
	got := FromReadme(readme, base)
	want := []string{
		base + "docs/main.png",
		"https://i.imgur.com/abc.jpg",
		base + "docs/options.png",
		"https://raw.githubusercontent.com/o/Addon/main/docs/map.png",
	}
	if !reflect.DeepEqual(urls(got), want) {
		t.Errorf("urls = %q", urls(got))
	}
	titles := make([]string, 0, len(got))
	for _, s := range got {
		titles = append(titles, s.Title)
	}
	if !reflect.DeepEqual(titles, []string{"The main window", "inline", "Options", ""}) {
		t.Errorf("titles = %q", titles)
	}
}

func TestBadgesSVGsHTTPAndRepeatsAreLeftOut(t *testing.T) {
	got := urls(FromReadme(readme, base))
	seen := map[string]bool{}
	for _, u := range got {
		p, _ := url.Parse(u)
		if strings.Contains(u, "badge") || p.Hostname() == "img.shields.io" || strings.HasSuffix(u, ".svg") ||
			strings.HasPrefix(u, "http:") {
			t.Errorf("kept %s", u)
		}
		if seen[u] {
			t.Errorf("repeated %s", u)
		}
		seen[u] = true
	}
}

func TestAnApostropheInsideAQuotedAttributeIsPartOfIt(t *testing.T) {
	got := FromReadme(`<img src="docs/a.png" alt="The server's reply"> <img src='docs/b.png' alt='Say "hi"'>`, base)
	want := []Shot{{URL: base + "docs/a.png", Title: "The server's reply"}, {URL: base + "docs/b.png", Title: `Say "hi"`}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v", got)
	}
}

func TestRelativeLinksNeedABase(t *testing.T) {
	if got := FromReadme("![a](docs/a.png)", ""); len(got) != 0 {
		t.Errorf("got %+v", got)
	}
}

func TestAtMostMax(t *testing.T) {
	lines := make([]string, 0, 20)
	for i := range 20 {
		lines = append(lines, fmt.Sprintf("![s%d](https://i.imgur.com/%d.png)", i, i))
	}
	if got := FromReadme(strings.Join(lines, "\n"), ""); len(got) != Max {
		t.Errorf("len = %d", len(got))
	}
}

func TestRawBaseOfAGitHubRepository(t *testing.T) {
	if got := RawBase("https://github.com/o/Addon.git", ""); got != "https://raw.githubusercontent.com/o/Addon/HEAD/" {
		t.Error(got)
	}
	if got := RawBase("https://gitlab.com/o/Addon", ""); got != "" {
		t.Error(got)
	}
}
