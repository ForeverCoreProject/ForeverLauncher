// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: GPL-2.0-or-later

package site

import (
	"io/fs"
	"regexp"
	"testing"
	"text/template"
	"text/template/parse"
)

var templateCall = regexp.MustCompile(`^another template \{\{template "([^"]+)"`)

var exempt = regexp.MustCompile(`\{\{-?\s*(\$\.T\b|\.JSTexts\b)`)

// adminUnescaped is unescaped over every template of a page's set: a {{template}} (Jinja's block, include or macro)
// is allowed when it names a template of the same set, which is checked too.
func adminUnescaped(set *template.Template) (bad []string, checked int) {
	for _, tmpl := range set.Templates() {
		if tmpl.Tree == nil {
			continue
		}
		b, n := unescaped(tmpl.Root, func(node parse.Node) string {
			loc, _ := tmpl.ErrorContext(node)
			return loc
		})
		checked += n
		for _, msg := range b {
			if m := templateCall.FindStringSubmatch(msg); m != nil && set.Lookup(m[1]) != nil {
				continue
			}
			bad = append(bad, tmpl.Name()+": "+msg)
		}
	}
	return bad, checked
}

// TestEveryAdminActionIsEscaped keeps the admin page as safe as Jinja's autoescape made it: every value it writes
// goes through esc.
func TestEveryAdminActionIsEscaped(t *testing.T) {
	total := 0
	for name, set := range adminPages {
		bad, checked := adminUnescaped(set)
		for _, b := range bad {
			t.Errorf("%s: %s", name, b)
		}
		total += checked
	}
	if total < 200 {
		t.Fatalf("only %d actions checked: the walk is not reaching the pages", total)
	}
	// and no action is exempt as the public page's texts are
	err := fs.WalkDir(adminTemplateFiles, ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := adminTemplateFiles.ReadFile(path)
		if exempt.Match(data) {
			t.Errorf("%s writes an exempt action", path)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

// The admin guard fires on an unescaped action in any template of a set, and on a call of a template that is not
// there: proof it is able to fail.
func TestTheAdminEscapeGuardFires(t *testing.T) {
	for text, want := range map[string]int{
		`{{define "content"}}{{.Email}}{{end}}{{template "content" .}}`:            1,
		`{{define "typed"}}{{esc .A}}{{end}}{{template "typed" .}}{{.B}}`:          1,
		`{{template "missing" .}}`:                                                 1,
		`{{define "typed"}}{{esc .A}}{{end}}{{template "typed" (typed . "stop")}}`: 0,
	} {
		set := template.Must(template.New("x").Funcs(adminFuncs).Parse(text))
		bad, _ := adminUnescaped(set)
		if len(bad) != want {
			t.Errorf("%s: %q, want %d", text, bad, want)
		}
	}
}
