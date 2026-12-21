// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: GPL-2.0-or-later

// Package py holds the few Python standard-library behaviors the website relied on and that Go's own differ from:
// str.strip()'s idea of whitespace, slicing by code point, urllib.parse.quote, html.escape and markupsafe's escape.
// The website was a Python program and its answers are the contract; these keep the Go port's answers the same.
package py

import (
	"strings"
	"unicode/utf8"
)

// IsSpace reports whether Python's str.isspace() is true for r. It is Go's unicode.IsSpace plus the four ASCII
// separators \x1c-\x1f, which Python counts as whitespace and Go does not.
func IsSpace(r rune) bool {
	switch r {
	case '\t', '\n', '\v', '\f', '\r', ' ', 0x1c, 0x1d, 0x1e, 0x1f, 0x85, 0xa0, 0x1680,
		0x2028, 0x2029, 0x202f, 0x205f, 0x3000:
		return true
	}
	return r >= 0x2000 && r <= 0x200a
}

// SpaceClass is Python's `\s` for str patterns, as the body of a regexp character class.
const SpaceClass = `\t\n\v\f\r \x{1c}-\x{1f}\x{85}\x{a0}\x{1680}\x{2000}-\x{200a}\x{2028}\x{2029}\x{202f}\x{205f}\x{3000}`

// Strip is Python's str.strip() without arguments.
func Strip(s string) string { return strings.TrimFunc(s, IsSpace) }

// Head is Python's s[:n]: the first n code points.
func Head(s string, n int) string {
	if n <= 0 {
		return ""
	}
	i := 0
	for j := range s {
		if i == n {
			return s[:j]
		}
		i++
	}
	return s
}

// Len is Python's len(s): code points, not bytes.
func Len(s string) int { return utf8.RuneCountInString(s) }

const alwaysSafe = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789_.-~"

// Quote is urllib.parse.quote(s, safe): UTF-8 bytes outside the unreserved set and `safe` are percent-encoded with
// upper-case hex.
func Quote(s, safe string) string {
	const hex = "0123456789ABCDEF"
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c < utf8.RuneSelf && (strings.IndexByte(alwaysSafe, c) >= 0 || strings.IndexByte(safe, c) >= 0) {
			b.WriteByte(c)
			continue
		}
		b.WriteByte('%')
		b.WriteByte(hex[c>>4])
		b.WriteByte(hex[c&15])
	}
	return b.String()
}

// HTMLEscape is html.escape(s, quote): &, < and > always; " and ' too when quote is set.
func HTMLEscape(s string, quote bool) string {
	if quote {
		return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;", "'", "&#x27;").Replace(s)
	}
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace(s)
}

var markup = strings.NewReplacer("&", "&amp;", ">", "&gt;", "<", "&lt;", "'", "&#39;", `"`, "&#34;")

// Escape is markupsafe.escape, what Jinja's autoescape applied to every value the page drew.
func Escape(s string) string { return markup.Replace(s) }

// ReadText is the text of a file as Python's Path.read_text(encoding='utf-8-sig') gives it: without a leading BOM,
// with universal newlines (CRLF and a lone CR become LF). ok is false when the file cannot be read or is not UTF-8.
func ReadText(data []byte) (string, bool) {
	if !utf8.Valid(data) {
		return "", false
	}
	s := strings.TrimPrefix(string(data), "\ufeff")
	return strings.ReplaceAll(strings.ReplaceAll(s, "\r\n", "\n"), "\r", "\n"), true
}

// SplitLines is Python's str.splitlines(): lines split on \n, \r, \r\n, \v, \f, \x1c-\x1e, \x85, \u2028 and \u2029,
// without their ends.
func SplitLines(s string) []string {
	var lines []string
	start := 0
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		switch r {
		case '\n', '\r', '\v', '\f', 0x1c, 0x1d, 0x1e, 0x85, 0x2028, 0x2029:
			lines = append(lines, s[start:i])
			if r == '\r' && i+1 < len(s) && s[i+1] == '\n' {
				size++
			}
			start = i + size
		}
		i += size
	}
	if start < len(s) {
		lines = append(lines, s[start:])
	}
	return lines
}
