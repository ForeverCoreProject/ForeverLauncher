// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: GPL-2.0-or-later

package i18n

import (
	"strings"
	"testing"
)

func TestEveryLanguageHasEveryText(t *testing.T) {
	for _, l := range Languages {
		for key := range Texts[Default] {
			if _, ok := Texts[l.Code][key]; !ok {
				t.Errorf("%s has no %s", l.Code, key)
			}
		}
	}
	if len(Texts[Default]) < 50 {
		t.Fatalf("only %d texts: the table did not load", len(Texts[Default]))
	}
}

func TestPickLanguage(t *testing.T) {
	for _, c := range [][4]string{
		{"fr", "es", "pt", "fr"},
		{"xx", "es", "pt", "es"},
		{"", "", "pt-BR,en;q=0.5", "pt"},
		{"", "", "de, ES;q=0.5", "es"},
		{"", "", "", "en"},
		{"", "zz", "*", "en"},
	} {
		if got := PickLanguage(c[0], c[1], c[2]); got != c[3] {
			t.Errorf("%v: %s", c, got)
		}
	}
}

func TestValuesAreEscapedTextsAreNot(t *testing.T) {
	got := T("en", "created_tag", "tag", `<b>"x"</b>`)
	if !strings.Contains(got, "<strong>&lt;b&gt;&#34;x&#34;&lt;/b&gt;</strong>") {
		t.Error(got)
	}
}

func TestJSTextsAreTojson(t *testing.T) {
	got := JSTexts("fr")
	if !strings.HasPrefix(got, `{"copied": `) || !strings.Contains(got, `"status_online": "En ligne"`) ||
		strings.ContainsAny(got, "<>&'") {
		t.Error(got)
	}
}
