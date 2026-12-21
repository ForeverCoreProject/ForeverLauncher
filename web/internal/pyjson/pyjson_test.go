// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: GPL-2.0-or-later

package pyjson

import (
	"errors"
	"math"
	"testing"
)

// The values below are what CPython 3.12 prints: repr(float) and json.dumps(..., ensure_ascii=False,
// separators=(",", ":")), Starlette's JSONResponse.

func TestFloatReprIsPythons(t *testing.T) {
	for f, want := range map[float64]string{
		1: "1.0", 0.1: "0.1", -0.5: "-0.5", 1e16: "1e+16", 1e-5: "1e-05", 0.0001: "0.0001",
		123456789012345678: "1.2345678901234568e+17", 1e15: "1000000000000000.0", 2.5e-7: "2.5e-07",
	} {
		if got := FloatRepr(f); got != want {
			t.Errorf("%v: %s, want %s", f, got, want)
		}
	}
	if got := FloatRepr(math.Copysign(0, -1)); got != "-0.0" {
		t.Errorf("-0.0: %s", got)
	}
}

func TestMarshalIsStarlettes(t *testing.T) {
	// json.loads reads 1E400 as inf, which json.dumps then refuses: a 500, as Starlette answered
	big, err := Decode([]byte(`{"e": 1E400}`))
	if err != nil {
		t.Fatal(err)
	}
	if _, nanErr := Marshal(big); !errors.Is(nanErr, ErrNaN) {
		t.Errorf("1E400: %v", nanErr)
	}
	v, err := Decode([]byte(`{"b": 1.0, "a": [true, null, "é<&>\u2028\"\\\u0001"], "n": 12345678901234567890, "x": 1e2}`))
	if err != nil {
		t.Fatal(err)
	}
	got, err := Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	const want = `{"b":1.0,"a":[true,null,"é<&>` + "\u2028" + `\"\\\u0001"],"n":12345678901234567890,"x":100.0}`
	if string(got) != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
	if _, err := Marshal(math.Inf(1)); !errors.Is(err, ErrNaN) {
		t.Errorf("inf: %v", err)
	}
}

func TestObjectKeepsItsOrder(t *testing.T) {
	o := Obj("z", 1, "a", 2)
	o.Set("z", 3)
	if got, _ := Marshal(o); string(got) != `{"z":3,"a":2}` {
		t.Error(string(got))
	}
}
