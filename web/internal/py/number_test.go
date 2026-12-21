// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: GPL-2.0-or-later

package py

import (
	"math"
	"reflect"
	"testing"
)

// Python's int() of a str.
func TestInt(t *testing.T) {
	for text, want := range map[string]string{
		"7": "7", " +7 ": "7", "-0": "0", "1_000": "1000", "\u0663\u0664": "34", "\t12\n": "12",
		"99999999999999999999999": "99999999999999999999999", "007": "7",
	} {
		got, ok := Int(text)
		if !ok || got.String() != want {
			t.Errorf("int(%q) = %v, %v; want %s", text, got, ok, want)
		}
	}
	for _, text := range []string{"", " ", "1.0", "1e3", "_1", "1_", "1__0", "0x10", "+-1", "1 2", "\u00b2"} {
		if got, ok := Int(text); ok {
			t.Errorf("int(%q) = %v, want ValueError", text, got)
		}
	}
}

// Python's float() of a str.
func TestFloat(t *testing.T) {
	for text, want := range map[string]float64{
		"2.5": 2.5, " 1e1 ": 10, "1_0.5": 10.5, "\u0663.5": 3.5, "-0.1": -0.1, "1e-400": 0, ".5": 0.5, "5.": 5,
	} {
		if got, ok := Float(text); !ok || got != want {
			t.Errorf("float(%q) = %v, %v; want %v", text, got, ok, want)
		}
	}
	for text, check := range map[string]func(float64) bool{
		"inf": func(f float64) bool { return math.IsInf(f, 1) }, "-Infinity": func(f float64) bool { return math.IsInf(f, -1) },
		"nan": math.IsNaN, "1e400": func(f float64) bool { return math.IsInf(f, 1) },
	} {
		if got, ok := Float(text); !ok || !check(got) {
			t.Errorf("float(%q) = %v, %v", text, got, ok)
		}
	}
	for _, text := range []string{"", "x", "1,5", "0x1p3", "_1", "1__0", "infinite"} {
		if got, ok := Float(text); ok {
			t.Errorf("float(%q) = %v, want ValueError", text, got)
		}
	}
}

func TestSplit(t *testing.T) {
	if got := Split(" a\u3000b\x1cc  "); !reflect.DeepEqual(got, []string{"a", "b", "c"}) {
		t.Errorf("%q", got)
	}
	if got := Split("   "); len(got) != 0 {
		t.Errorf("%q", got)
	}
}
