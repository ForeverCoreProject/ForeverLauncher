// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: GPL-2.0-or-later

package py

import "testing"

// Expected values are CPython 3.12's.

func TestStripIsPythons(t *testing.T) {
	if got := Strip("\x1c\u00a0 a b\u3000\u0085\n"); got != "a b" {
		t.Errorf("%q", got)
	}
	if got := Strip("\u200ba\u200b"); got != "\u200ba\u200b" {
		t.Errorf("zero-width space is not whitespace to Python: %q", got)
	}
}

func TestQuoteIsURLLibs(t *testing.T) {
	for _, c := range [][3]string{
		{"a b/é~", "/", "a%20b/%C3%A9~"},
		{"https://x/a b?q=1&r=é#f", ":/%#?=@[]!$&'()*+,;", "https://x/a%20b?q=1&r=%C3%A9#f"},
		{"100%", "", "100%25"},
	} {
		if got := Quote(c[0], c[1]); got != c[2] {
			t.Errorf("quote(%q): %q, want %q", c[0], got, c[2])
		}
	}
}

func TestEscapes(t *testing.T) {
	if got := Escape(`<a href="x">'&'</a>`); got != "&lt;a href=&#34;x&#34;&gt;&#39;&amp;&#39;&lt;/a&gt;" {
		t.Errorf("markupsafe: %q", got)
	}
	if got := HTMLEscape(`<"'&>`, false); got != `&lt;"'&amp;&gt;` {
		t.Errorf("html.escape(quote=False): %q", got)
	}
	if got := HTMLEscape(`<"'&>`, true); got != "&lt;&quot;&#x27;&amp;&gt;" {
		t.Errorf("html.escape: %q", got)
	}
}

func TestURLJoinIsURLLibs(t *testing.T) {
	for _, c := range [][3]string{
		{"https://a/b/c", "../d", "https://a/d"},
		{"https://a/b/c", "//cdn/x.png", "https://cdn/x.png"},
		{"https://a/b/c", "img/x.png", "https://a/b/img/x.png"},
		{"https://a/b/c", "/x?y#z", "https://a/x?y#z"},
		{"https://a/b/c", "", "https://a/b/c"},
	} {
		if got := URLJoin(c[0], c[1]); got != c[2] {
			t.Errorf("urljoin(%q, %q): %q, want %q", c[0], c[1], got, c[2])
		}
	}
}

func TestReadTextIsUniversalNewlines(t *testing.T) {
	got, ok := ReadText([]byte("\xef\xbb\xbfa\r\nb\rc\n"))
	if !ok || got != "a\nb\nc\n" {
		t.Errorf("%q %v", got, ok)
	}
	if _, ok := ReadText([]byte{0xff}); ok {
		t.Error("invalid UTF-8 read")
	}
}
