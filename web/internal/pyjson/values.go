// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: GPL-2.0-or-later

package pyjson

import (
	"encoding/json"
	"math/big"
	"strconv"
	"strings"
)

// Get is value.get(key) on a decoded value: nil when v is not an object or has no such key.
func Get(v any, key string) any {
	o := As[*Object](v)
	r, _ := o.Get(key)
	return r
}

// Has reports whether v is an object with key.
func Has(v any, key string) bool {
	o := As[*Object](v)
	_, ok := o.Get(key)
	return ok
}

// Or is Python's `a or b`.
func Or(a, b any) any {
	if Truthy(a) {
		return a
	}
	return b
}

// Truthy is Python's bool(v).
func Truthy(v any) bool {
	switch t := v.(type) {
	case nil:
		return false
	case bool:
		return t
	case string:
		return t != ""
	case json.Number:
		f, ok := new(big.Float).SetString(string(t))
		return !ok || f.Sign() != 0
	case int:
		return t != 0
	case []any:
		return len(t) > 0
	case *Object:
		return t.Len() > 0
	}
	return true
}

// Text returns v when it is a string, else "".
func Text(v any) string {
	s := As[string](v)
	return s
}

// EqInt is Python's v == n for a decoded value: a number of that value (2.0 == 2), or a bool (True == 1).
func EqInt(v any, n int64) bool {
	switch t := v.(type) {
	case bool:
		return (t && n == 1) || (!t && n == 0)
	case json.Number:
		f, ok := new(big.Float).SetString(string(t))
		return ok && f.Cmp(new(big.Float).SetInt64(n)) == 0
	case int:
		return int64(t) == n
	case int64:
		return t == n
	}
	return false
}

// Str is Python's str(v) of a decoded value.
func Str(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return Repr(v)
}

// Repr is Python's repr(v) of a decoded value.
func Repr(v any) string {
	switch t := v.(type) {
	case nil:
		return "None"
	case bool:
		if t {
			return "True"
		}
		return "False"
	case string:
		return reprString(t)
	case json.Number:
		if s, err := Number(t); err == nil {
			return s
		}
		if strings.HasPrefix(string(t), "-") {
			return "-inf"
		}
		return "inf"
	case int:
		return strconv.Itoa(t)
	case []any:
		parts := make([]string, len(t))
		for i, e := range t {
			parts[i] = Repr(e)
		}
		return "[" + strings.Join(parts, ", ") + "]"
	case *Object:
		parts := make([]string, 0, t.Len())
		for _, k := range t.Keys() {
			parts = append(parts, reprString(k)+": "+Repr(t.vals[k]))
		}
		return "{" + strings.Join(parts, ", ") + "}"
	}
	return ""
}

// reprString is repr(str): single quotes unless the text holds ' and no ".
func reprString(s string) string {
	q := byte('\'')
	if strings.Contains(s, "'") && !strings.Contains(s, `"`) {
		q = '"'
	}
	var b strings.Builder
	b.WriteByte(q)
	for _, r := range s {
		switch {
		case r == '\\':
			b.WriteString(`\\`)
		case r == rune(q):
			b.WriteByte('\\')
			b.WriteByte(q)
		case r == '\n':
			b.WriteString(`\n`)
		case r == '\r':
			b.WriteString(`\r`)
		case r == '\t':
			b.WriteString(`\t`)
		case r < 0x20 || r == 0x7f:
			b.WriteString(`\x`)
			b.WriteString(strconv.FormatInt(int64(r)|0x100, 16)[1:])
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte(q)
	return b.String()
}

// As is v as a T, or T's zero value: a JSON value of another type reads as missing.
func As[T any](v any) T {
	if t, ok := v.(T); ok {
		return t
	}
	var zero T
	return zero
}
