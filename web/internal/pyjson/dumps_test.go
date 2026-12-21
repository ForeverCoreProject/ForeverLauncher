// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: GPL-2.0-or-later

package pyjson

import (
	"encoding/json"
	"testing"
)

func TestDumpsIsPythons(t *testing.T) {
	got, err := Dumps(Obj("a", "é\n\u2028", "b", []any{json.Number("1"), 2.5}, "c", nil, "d", []string{"x"}))
	if want := `{"a": "\u00e9\n\u2028", "b": [1, 2.5], "c": null, "d": ["x"]}`; err != nil || got != want {
		t.Errorf("got %s, want %s", got, want)
	}
	got, err = DumpsIndent([]any{Obj("x", "é", "y", []any{}, "z", NewObject())}, 2)
	if want := "[\n  {\n    \"x\": \"é\",\n    \"y\": [],\n    \"z\": {}\n  }\n]"; err != nil || got != want {
		t.Errorf("got %s, want %s", got, want)
	}
}
