// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: GPL-2.0-or-later

package py

import "testing"

// What Python 3.12 answers, by hand from its documentation and checked against it.
func TestCaseIsPythons(t *testing.T) {
	for _, tc := range []struct {
		f        func(string) string
		in, want string
	}{
		{Upper, "straße", "STRASSE"},
		{Upper, "ﬁx", "FIX"},
		{Upper, "admin@example.com", "ADMIN@EXAMPLE.COM"},
		{Lower, "İ", "i̇"},
		{Lower, "ΣΑΣ", "σας"},
		{Lower, "Σ", "σ"},
		{Lower, "ǅ", "ǆ"},
		{Lower, "ADMIN@EXAMPLE.COM", "admin@example.com"},
		{Capitalize, "hELLO wORLD", "Hello world"},
		{Capitalize, "ﬁx", "Fix"},
		{Capitalize, "ǆa", "ǅa"},
		{Capitalize, "", ""},
	} {
		if got := tc.f(tc.in); got != tc.want {
			t.Errorf("%q: %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestURLEncodeIsHTTPXs(t *testing.T) {
	if got := URLEncode("q", "a b/c&é", "realm", "g/w"); got != "q=a+b%2Fc%26%C3%A9&realm=g%2Fw" {
		t.Errorf("got %q", got)
	}
}

func TestIsPrintable(t *testing.T) {
	for s, want := range map[string]bool{"a b": true, "a\nb": false, "a\u00a0b": false, "é|": true, "": true, "\u2028": false} {
		if IsPrintable(s) != want {
			t.Errorf("%q: %v", s, !want)
		}
	}
}
