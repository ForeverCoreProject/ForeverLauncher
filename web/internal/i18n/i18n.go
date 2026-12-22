// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: GPL-2.0-or-later

// Package i18n holds the website's texts in French, English, Spanish and Portuguese (Latin America), the launcher's
// languages.
//
// The language comes from ?lang= (remembered in a cookie), then the cookie, then the browser's Accept-Language, then
// English. Texts may hold HTML: they are ours; {name} values are escaped as markupsafe's Markup.format escaped them.
package i18n

import (
	"fmt"
	"sort"
	"strings"

	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/py"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/pyjson"
)

// Default is the language when nothing else names one.
const Default = "en"

// Language is one of the page's language links.
type Language struct{ Code, Name string }

// Languages are the page's language links, in the order shown.
var Languages = []Language{{"fr", "FR"}, {"en", "EN"}, {"es", "ES"}, {"pt", "PT"}}

// JSKeys are the texts the page script needs.
//
//nolint:goconst // the keys of Texts, named again for the script
var JSKeys = []string{
	"status_online",
	"status_offline",
	"players_one",
	"players_many",
	"download_for",
	"copy",
	"copied",
}

// Known reports whether code is one of the languages.
func Known(code string) bool {
	_, ok := Texts[code]
	return ok
}

// PickLanguage chooses the page's language: the query's, the cookie's, then the first known one of Accept-Language.
// Empty query or cookie strings mean none was given.
func PickLanguage(query, cookie, accept string) string {
	for _, code := range []string{query, cookie} {
		if Known(code) {
			return code
		}
	}
	// Accept-Language: "es-AR,es;q=0.9,en;q=0.8" (order is good enough, q values are nearly always decreasing)
	for part := range strings.SplitSeq(accept, ",") {
		code, _, _ := strings.Cut(part, ";")
		code = strings.ToLower(py.Head(py.Strip(code), 2))
		if Known(code) {
			return code
		}
	}
	return Default
}

// Text is a raw text: the language's, else English's.
func Text(lang, key string) string {
	if s := Texts[lang][key]; s != "" {
		return s
	}
	return Texts[Default][key]
}

// T is the text `key` in `lang` with its {name} fields filled with the escaped values, as HTML. values are name,
// value pairs; a value is written with fmt's %v.
func T(lang, key string, values ...any) string {
	return Format(Text(lang, key), values...)
}

// Format fills {name} fields of an HTML text with escaped values (markupsafe's Markup.format).
func Format(text string, values ...any) string {
	if !strings.Contains(text, "{") {
		return text
	}
	pairs := make([]string, 0, len(values))
	for i := 0; i+1 < len(values); i += 2 {
		pairs = append(pairs, "{"+fmt.Sprint(values[i])+"}", py.Escape(fmt.Sprint(values[i+1])))
	}
	return strings.NewReplacer(pairs...).Replace(text)
}

// JSTexts is Jinja's `js_texts|tojson` for lang: the texts the script needs, as JSON with sorted keys, ", " and ": "
// separators, non-ASCII as \u escapes, and <, >, & and ' escaped for a <script>.
func JSTexts(lang string) string {
	keys := append([]string(nil), JSKeys...)
	sort.Strings(keys)
	parts := make([]string, len(keys))
	for i, k := range keys {
		parts[i] = pyjson.ASCIIString(k) + ": " + pyjson.ASCIIString(Texts[lang][k])
	}
	out := "{" + strings.Join(parts, ", ") + "}"
	return strings.NewReplacer("<", `\u003c`, ">", `\u003e`, "&", `\u0026`, "'", `\u0027`).Replace(out)
}
