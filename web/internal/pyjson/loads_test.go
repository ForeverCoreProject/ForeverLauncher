// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: GPL-2.0-or-later

package pyjson

import (
	"encoding/json"
	"math"
	"testing"
)

// Loads reads what Python's json.loads(bytes) reads, and refuses what it refuses.
func dumps(t *testing.T, v any) string {
	t.Helper()
	b, err := Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestLoads(t *testing.T) {
	for in, want := range map[string]string{
		`{"a": 1, "b": [true, null, "x"]}`: `{"a":1,"b":[true,null,"x"]}`,
		"\xef\xbb\xbf{\"a\": 1}":           `{"a":1}`,
		`{"a": 1, "b": 2, "a": 3}`:         `{"a":3,"b":2}`,
		`"\ud83d\ude00"`:                   "\"\U0001F600\"",
		`"\ud83d"`:                         "\"\uFFFD\"",
		` 1.50 `:                           `1.5`,
		`-0`:                               `0`,
	} {
		v, err := Loads([]byte(in))
		if err != nil {
			t.Errorf("%q: %v", in, err)
			continue
		}
		if got := dumps(t, v); got != want {
			t.Errorf("%q: %s, want %s", in, got, want)
		}
	}
	// UTF-16 and UTF-32, as Python detects them
	for _, in := range [][]byte{
		{'{', 0, '}', 0}, {0, '{', 0, '}'}, {0xff, 0xfe, '{', 0, '}', 0}, {'{', 0, 0, 0, '}', 0, 0, 0},
	} {
		if v, err := Loads(in); err != nil || dumps(t, v) != "{}" {
			t.Errorf("%v: %v, %v", in, v, err)
		}
	}
	for in, check := range map[string]func(float64) bool{
		"NaN": math.IsNaN, "Infinity": func(f float64) bool { return math.IsInf(f, 1) },
		"-Infinity": func(f float64) bool { return math.IsInf(f, -1) },
	} {
		v, err := Loads([]byte(in))
		if f, ok := v.(float64); err != nil || !ok || !check(f) {
			t.Errorf("%s: %v, %v", in, v, err)
		}
	}
	if v, _ := Loads([]byte("1e400")); v != json.Number("1e400") {
		t.Errorf("1e400: %#v", v)
	}
	for _, in := range []string{
		"", " ", "nope", "[1,]", `{"a" 1}`, `{"a": 1} x`, "\"a\nb\"", "\"a\tb\"", `"\x"`, "01", "1.", ".5", "+1",
		"\xff", "[", `{1: 2}`, "nan", "\"\xc3\"",
	} {
		if v, err := Loads([]byte(in)); err == nil {
			t.Errorf("%q: %#v, want an error", in, v)
		}
	}
}
