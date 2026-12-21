// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: GPL-2.0-or-later

package logsafe

import "testing"

// test_validators.py LogSafeTest.
func TestLineBreaksCannotForgeALogLine(t *testing.T) {
	cases := []struct {
		in   any
		want string
	}{
		{"a@b.c\n2026 INFO admin root: restart", `a@b.c\n2026 INFO admin root: restart`},
		{"x\r\ny", `x\r\ny`},
		{3, "3"},
	}
	for _, c := range cases {
		if got := Clean(c.in); got != c.want {
			t.Errorf("Clean(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}
