// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: GPL-2.0-or-later

package pyyaml

import (
	"encoding/json"
	"os"
	"testing"
)

// testdata/golden.json is what PyYAML 6.0.4 (Python 3.12) answered: for each YAML text,
// yaml.safe_dump(yaml.safe_load(text), sort_keys=False, allow_unicode=True); for each BLOCK text, the dump of
// {'data': {'k': Block(text)}} and, for BLOCKEND, of {'k': Block(text)}, with the admin page's literal representer.
func TestDumpWritesWhatPyYAMLWrote(t *testing.T) {
	data, err := os.ReadFile("testdata/golden.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases [][]string
	if err := json.Unmarshal(data, &cases); err != nil {
		t.Fatal(err)
	}
	if len(cases) < 30 {
		t.Fatalf("only %d cases: the golden file is not being read", len(cases))
	}
	for _, c := range cases {
		var got string
		var err error
		switch c[0] {
		case "BLOCK":
			got, err = Dump(&Map{keys: []any{"data"}, vals: []any{&Map{keys: []any{"k"}, vals: []any{Block(c[1])}}}})
		case "BLOCKEND":
			got, err = Dump(&Map{keys: []any{"k"}, vals: []any{Block(c[1])}})
		default:
			var doc any
			doc, err = Load([]byte(c[0]))
			if err == nil {
				got, err = Dump(doc)
			}
		}
		want := c[len(c)-1]
		if err != nil {
			got = "ERROR " + err.Error()
		}
		if got != want {
			t.Errorf("%q:\n got %q\nwant %q", c[len(c)-2], got, want)
		}
	}
}
