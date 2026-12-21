// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: GPL-2.0-or-later

package adminapi

import (
	"regexp"
	"testing"
)

// Ported from web/tests/test_validators.py: every allowlist refuses a trailing newline, which Python's `$` let through.

func TestValidatorsRefuseATrailingNewline(t *testing.T) {
	for _, c := range []struct {
		re   *regexp.Regexp
		good string
	}{
		{emailRE, "player@example.com"},
		{passwordRE, "correcthorse"},
		{token, "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"},
		{realmNameRE, "Forever"},
		{modelRE, "gemma4:12b"},
		{buildsRE, "71346,70450"},
	} {
		if !c.re.MatchString(c.good) {
			t.Errorf("%s refuses %q", c.re, c.good)
		}
		for _, bad := range []string{c.good + "\n", c.good + "\r\n"} {
			if c.re.MatchString(bad) {
				t.Errorf("%s takes %q", c.re, bad)
			}
		}
	}
}

func TestSettingsRefuseAValueThatWouldAddAConfigMapLine(t *testing.T) {
	for key, good := range map[string]string{"REALM_NAME": "Forever", "BOT_BRIDGE_MODEL": "gemma4:12b"} {
		if got, bad := validate(ByKey[key], good); bad != nil || got != good {
			t.Errorf("%s: %q, %v", key, got, bad)
		}
		if _, bad := validate(ByKey[key], good+"\n"); bad == nil {
			t.Errorf("%s takes a newline", key)
		}
	}
}

func TestRedactKeepsTheCommandAndHidesItsSecrets(t *testing.T) {
	if got := Redact("  account   set password bob a b  "); got != "account set password bob *** ***" {
		t.Errorf("%q", got)
	}
}

func TestEditOverridesCRLFAndNoTrailingNewline(t *testing.T) {
	text := "# c\r\nRate.XP.Kill = 2\r\nGM.StartLevel = 1"
	for _, c := range []struct {
		text    string
		want    string
		changes []change
	}{
		{
			text:    text,
			changes: []change{{key: "Rate.XP.Kill", value: "3"}, {key: "Rate.XP.Quest", value: "2"}},
			want:    "# c\r\nRate.XP.Kill = 3\r\nGM.StartLevel = 1\nRate.XP.Quest = 2\n",
		},
		{text: "", changes: []change{{key: "Rate.XP.Kill", value: "3"}}, want: "Rate.XP.Kill = 3\n"},
		{text: text, want: text},
	} {
		if got := editOverrides(c.text, c.changes); got != c.want {
			t.Errorf("%q %v: %q, want %q", c.text, c.changes, got, c.want)
		}
	}
}
