// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: GPL-2.0-or-later

package py

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// Upper is Python's str.upper(): the full case mapping, so "ß" is "SS".
func Upper(s string) string {
	var b strings.Builder
	for _, r := range s {
		if full, ok := upperSpecial[r]; ok {
			b.WriteString(full)
			continue
		}
		b.WriteRune(unicode.ToUpper(r))
	}
	return b.String()
}

// Lower is Python's str.lower(): the full case mapping, and a capital sigma at the end of a word is a final sigma.
func Lower(s string) string {
	var b strings.Builder
	lowerInto(&b, s, 0)
	return b.String()
}

// lowerInto lowercases s[from:] into b, s[:from] still counting as context for a final sigma.
func lowerInto(b *strings.Builder, s string, from int) {
	for i, r := range s[from:] {
		i += from
		switch {
		case r == 'Σ':
			if finalSigma(s, i) {
				b.WriteRune('ς')
			} else {
				b.WriteRune('σ')
			}
		case lowerSpecial[r] != "":
			b.WriteString(lowerSpecial[r])
		default:
			b.WriteRune(unicode.ToLower(r))
		}
	}
}

// Capitalize is Python's str.capitalize() (3.8 and later): the first character in title case, the rest lowercased.
func Capitalize(s string) string {
	if s == "" {
		return s
	}
	r, size := utf8.DecodeRuneInString(s)
	var b strings.Builder
	if full, ok := titleSpecial[r]; ok {
		b.WriteString(full)
	} else {
		b.WriteRune(unicode.ToTitle(r))
	}
	lowerInto(&b, s, size)
	return b.String()
}

// cased is Unicode's Cased property: Lowercase, Uppercase or titlecase letters.
func cased(r rune) bool {
	return unicode.IsUpper(r) || unicode.IsLower(r) || unicode.IsTitle(r) ||
		unicode.Is(unicode.Other_Lowercase, r) || unicode.Is(unicode.Other_Uppercase, r)
}

// caseIgnorable is Unicode's Case_Ignorable property: marks, format characters, modifiers, and the word-internal
// punctuation of Word_Break MidLetter, MidNumLet and Single_Quote.
func caseIgnorable(r rune) bool {
	switch r {
	case '\'', '.', ':', 0xb7, 0x387, 0x55f, 0x5f4, 0x2018, 0x2019, 0x2024, 0x2027, 0xfe13, 0xfe52, 0xfe55, 0xff07,
		0xff0e, 0xff1a:
		return true
	}
	return unicode.In(r, unicode.Mn, unicode.Me, unicode.Cf, unicode.Lm, unicode.Sk)
}

// finalSigma is Unicode's Final_Sigma condition for the capital sigma at s[i]: a cased letter before it and none
// after it, case-ignorable characters skipped on both sides.
func finalSigma(s string, i int) bool {
	before := false
	for j := i; j > 0; {
		r, size := utf8.DecodeLastRuneInString(s[:j])
		j -= size
		if !caseIgnorable(r) {
			before = cased(r)
			break
		}
	}
	if !before {
		return false
	}
	for _, r := range s[i+len("Σ"):] {
		if !caseIgnorable(r) {
			return !cased(r)
		}
	}
	return true
}

// IsPrintable is Python's str.isprintable(): no character of the Unicode categories Other and Separator, the ASCII
// space excepted. The empty string is printable.
func IsPrintable(s string) bool {
	for _, r := range s {
		if r != ' ' && !unicode.In(r, unicode.L, unicode.M, unicode.N, unicode.P, unicode.S) {
			return false
		}
	}
	return true
}

// IsAlpha is Python's str.isalpha(): not empty, and every character a letter.
func IsAlpha(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if !unicode.IsLetter(r) {
			return false
		}
	}
	return true
}

// IsDecimal reports whether Python's re counts r as \d in a str pattern: a decimal digit of any script.
func IsDecimal(r rune) bool { return unicode.Is(unicode.Nd, r) }

// QuotePlus is urllib.parse.quote_plus(s, safe=”): what urlencode writes for a key or a value (a space is "+").
func QuotePlus(s string) string { return strings.ReplaceAll(Quote(s, " "), " ", "+") }

// URLEncode is urllib.parse.urlencode of pairs, in order (httpx.QueryParams' str()).
func URLEncode(pairs ...string) string {
	parts := make([]string, 0, len(pairs)/2)
	for i := 0; i+1 < len(pairs); i += 2 {
		parts = append(parts, QuotePlus(pairs[i])+"="+QuotePlus(pairs[i+1]))
	}
	return strings.Join(parts, "&")
}
