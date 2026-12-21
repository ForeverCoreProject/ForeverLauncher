// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: GPL-2.0-or-later

package py

import (
	"errors"
	"math/big"
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

// asciiDigits rewrites every Unicode decimal digit (Nd) as its ASCII digit and drops the underscores Python allows
// between digits: what int() and float() read once their grammar has been checked.
func asciiDigits(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r == '_':
		case r > 0x7f && unicode.IsDigit(r):
			b.WriteByte(byte('0' + digitValue(r)))
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// digitValue is the value of a Unicode decimal digit: every run of Nd characters is made of whole sets of ten, from 0
// to 9, so the value is the digit's place in its run, modulo ten.
func digitValue(r rune) int {
	n := 0
	for unicode.IsDigit(r - rune(n) - 1) {
		n++
	}
	return n % 10
}

const digit = `\p{Nd}`

var (
	intText   = regexp.MustCompile(`^[+-]?` + digit + `(?:_?` + digit + `)*\z`)
	digitPart = digit + `(?:_?` + digit + `)*`
	floatText = regexp.MustCompile(`(?i)^[+-]?(?:(?:` + digitPart + `(?:\.(?:` + digitPart + `)?)?|\.` + digitPart + `)` +
		`(?:e[+-]?` + digitPart + `)?|inf|infinity|nan)\z`)
)

// Int is Python's int(text) of a str: surrounding whitespace, a sign, underscores between digits and any Unicode
// decimal digits; false where Python raises ValueError.
func Int(text string) (*big.Int, bool) {
	s := Strip(text)
	if !intText.MatchString(s) {
		return nil, false
	}
	return new(big.Int).SetString(strings.TrimPrefix(asciiDigits(s), "+"), 10)
}

// Float is Python's float(text) of a str: what Int reads, plus a fraction, an exponent, inf, infinity and nan in any
// case. A number too large is an infinity, as in Python.
func Float(text string) (float64, bool) {
	s := Strip(text)
	if !floatText.MatchString(s) {
		return 0, false
	}
	f, err := strconv.ParseFloat(asciiDigits(s), 64)
	if err != nil && !errors.Is(err, strconv.ErrRange) {
		return 0, false
	}
	return f, true
}

// Split is Python's str.split() without arguments: the words between runs of whitespace.
func Split(s string) []string { return strings.FieldsFunc(s, IsSpace) }
