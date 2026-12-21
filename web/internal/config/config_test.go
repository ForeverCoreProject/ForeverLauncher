// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: GPL-2.0-or-later

package config

import (
	"os"
	"strings"
	"testing"
)

func setRequired(t *testing.T) {
	t.Helper()
	t.Setenv("DB_PASSWORD", "pw")
	t.Setenv("SOAP_PASSWORD", "soap")
}

func TestDefaultsAreThePythonWebsites(t *testing.T) {
	setRequired(t)
	for _, k := range []string{"DB_HOST", "DB_PORT", "SOAP_USER", "WORLD_PORT", "SIGNUPS_PER_IP_PER_HOUR", "WOWUP_HUB", "CLIENT_IP_HEADER"} {
		t.Setenv(k, "")
	}
	t.Setenv("DB_HOST", "mysql")
	t.Setenv("DB_PORT", "3306")
	t.Setenv("SOAP_USER", "foreverweb")
	t.Setenv("WORLD_PORT", " 8_085 ")
	t.Setenv("SIGNUPS_PER_IP_PER_HOUR", "3")
	t.Setenv("WOWUP_HUB", "0")
	t.Setenv("CLIENT_IP_HEADER", " CloudFront-Viewer-Address ")
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.DB.Port != 3306 || c.SOAPUser != "FOREVERWEB" || c.WorldPort != 8085 || c.RatePerHour != 3 || c.WowUpOn ||
		c.ClientIPHeader != "cloudfront-viewer-address" || c.DB.Password != "pw" || c.SOAPPassword != "soap" {
		t.Errorf("%+v", c)
	}
}

func TestThePasswordsAreRequired(t *testing.T) {
	for _, missing := range []string{"DB_PASSWORD", "SOAP_PASSWORD"} {
		setRequired(t)
		t.Setenv(missing, "")
		unsetenv(t, missing)
		if _, err := Load(); err == nil || !strings.Contains(err.Error(), missing) {
			t.Errorf("without %s: %v", missing, err)
		}
	}
}

func TestANumberThatIsNotOneStops(t *testing.T) {
	setRequired(t)
	for _, v := range []string{"x", "1.5", "_1", "1__0", ""} {
		t.Setenv("WORLD_PORT", v)
		if _, err := Load(); err == nil {
			t.Errorf("WORLD_PORT=%q loaded", v)
		}
	}
}

// unsetenv removes key for the rest of the test; t.Setenv first, so it is restored after.
func unsetenv(t *testing.T, key string) {
	t.Helper()
	if err := os.Unsetenv(key); err != nil {
		t.Fatal(err)
	}
}
