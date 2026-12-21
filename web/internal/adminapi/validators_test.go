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
