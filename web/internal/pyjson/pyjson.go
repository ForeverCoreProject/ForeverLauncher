// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: GPL-2.0-or-later

// Package pyjson reads and writes JSON the way the Python website did: objects keep their keys in the order they were
// written (a Python dict's order), numbers keep their exact value, and Marshal writes what FastAPI's JSONResponse
// wrote — compact, UTF-8 as is (ensure_ascii=False), no HTML escaping, floats as Python's repr.
//
// Decoded values are nil, bool, string, json.Number, []any and *Object.
package pyjson

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"math/big"
	"strconv"
	"strings"
)

// Object is a JSON object that keeps its keys in order. A repeated key keeps its first place and its last value, as
// a Python dict built by json.loads does.
type Object struct {
	vals map[string]any
	keys []string
}

// NewObject returns an empty object.
func NewObject() *Object { return &Object{vals: map[string]any{}} }

// Obj builds an object from key, value pairs.
func Obj(kv ...any) *Object {
	o := NewObject()
	for i := 0; i+1 < len(kv); i += 2 {
		k := As[string](kv[i])
		o.Set(k, kv[i+1])
	}
	return o
}

// Set adds or replaces a key.
func (o *Object) Set(key string, value any) {
	if _, ok := o.vals[key]; !ok {
		o.keys = append(o.keys, key)
	}
	o.vals[key] = value
}

// Get returns a key's value and whether it is there.
func (o *Object) Get(key string) (any, bool) {
	if o == nil {
		return nil, false
	}
	v, ok := o.vals[key]
	return v, ok
}

// Keys returns the keys in order.
func (o *Object) Keys() []string {
	if o == nil {
		return nil
	}
	return o.keys
}

// Len is the number of keys.
func (o *Object) Len() int {
	if o == nil {
		return 0
	}
	return len(o.keys)
}

// Copy is a shallow copy, dict(o).
func (o *Object) Copy() *Object {
	c := NewObject()
	for _, k := range o.Keys() {
		c.Set(k, o.vals[k])
	}
	return c
}

// MarshalJSON lets encoding/json write an Object inside other values.
func (o *Object) MarshalJSON() ([]byte, error) { return Marshal(o) }

// Decode reads one JSON document.
func Decode(data []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	v, err := decodeValue(dec)
	if err != nil {
		return nil, err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("extra data after the JSON value")
	}
	return v, nil
}

func decodeValue(dec *json.Decoder) (any, error) {
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	switch t := tok.(type) {
	case json.Delim:
		switch t {
		case '{':
			o := NewObject()
			for dec.More() {
				kt, err := dec.Token()
				if err != nil {
					return nil, err
				}
				k := As[string](kt)
				v, err := decodeValue(dec)
				if err != nil {
					return nil, err
				}
				o.Set(k, v)
			}
			_, err := dec.Token()
			return o, err
		case '[':
			list := []any{}
			for dec.More() {
				v, err := decodeValue(dec)
				if err != nil {
					return nil, err
				}
				list = append(list, v)
			}
			_, err := dec.Token()
			return list, err
		}
		return nil, fmt.Errorf("unexpected %v", t)
	default:
		return t, nil
	}
}

// ErrNaN is Python's "Out of range float values are not JSON compliant", which FastAPI raised as a server error.
var ErrNaN = errors.New("out of range float values are not JSON compliant")

// Marshal writes v as FastAPI's JSONResponse did. Values other than the decoded kinds (structs, maps, other number
// types) go through encoding/json first, then are written the same way.
func Marshal(v any) ([]byte, error) {
	var b bytes.Buffer
	if err := write(&b, v); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

func write(b *bytes.Buffer, v any) error {
	switch t := v.(type) {
	case nil:
		b.WriteString("null")
	case bool:
		if t {
			b.WriteString("true")
		} else {
			b.WriteString("false")
		}
	case string:
		writeString(b, t, false)
	case json.Number:
		s, err := Number(t)
		if err != nil {
			return err
		}
		b.WriteString(s)
	case int:
		b.WriteString(strconv.Itoa(t))
	case int64:
		b.WriteString(strconv.FormatInt(t, 10))
	case float64:
		if math.IsInf(t, 0) || math.IsNaN(t) {
			return ErrNaN
		}
		b.WriteString(FloatRepr(t))
	case []any:
		b.WriteByte('[')
		for i, e := range t {
			if i > 0 {
				b.WriteByte(',')
			}
			if err := write(b, e); err != nil {
				return err
			}
		}
		b.WriteByte(']')
	case *Object:
		b.WriteByte('{')
		for i, k := range t.Keys() {
			if i > 0 {
				b.WriteByte(',')
			}
			writeString(b, k, false)
			b.WriteByte(':')
			if err := write(b, t.vals[k]); err != nil {
				return err
			}
		}
		b.WriteByte('}')
	default:
		var raw bytes.Buffer
		enc := json.NewEncoder(&raw)
		enc.SetEscapeHTML(false)
		if err := enc.Encode(v); err != nil {
			return err
		}
		d, err := Decode(raw.Bytes())
		if err != nil {
			return err
		}
		return write(b, d)
	}
	return nil
}

// writeString writes a JSON string as Python's json module does; ascii is its ensure_ascii.
func writeString(b *bytes.Buffer, s string, ascii bool) {
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '"':
			b.WriteString(`\"`)
		case '\\':
			b.WriteString(`\\`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		case '\b':
			b.WriteString(`\b`)
		case '\f':
			b.WriteString(`\f`)
		default:
			switch {
			case r < 0x20 || (ascii && r > 0x7e):
				if r > 0xffff {
					r -= 0x10000
					fmt.Fprintf(b, `\u%04x\u%04x`, 0xd800+(r>>10), 0xdc00+(r&0x3ff))
				} else {
					fmt.Fprintf(b, `\u%04x`, r)
				}
			default:
				b.WriteRune(r)
			}
		}
	}
	b.WriteByte('"')
}

// ASCIIString is json.dumps(s) with Python's default ensure_ascii=True.
func ASCIIString(s string) string {
	var b bytes.Buffer
	writeString(&b, s, true)
	return b.String()
}

// IsInt reports whether a JSON number was written as an integer, which Python reads as int rather than float.
func IsInt(n json.Number) bool { return !strings.ContainsAny(string(n), ".eE") }

// Number writes a JSON number back as Python did: an int as its value, a float as its repr.
func Number(n json.Number) (string, error) {
	if IsInt(n) {
		i, ok := new(big.Int).SetString(string(n), 10)
		if !ok {
			return "", fmt.Errorf("bad number %q", n)
		}
		return i.String(), nil
	}
	f, err := strconv.ParseFloat(string(n), 64)
	if err != nil && !math.IsInf(f, 0) {
		return "", err
	}
	if math.IsInf(f, 0) {
		return "", ErrNaN
	}
	return FloatRepr(f), nil
}

// FloatRepr is Python's repr(float): the shortest round-trip digits, fixed between 1e-4 and 1e16, else exponent
// form with at least two exponent digits.
func FloatRepr(f float64) string {
	if f == 0 {
		if math.Signbit(f) {
			return "-0.0"
		}
		return "0.0"
	}
	s := strconv.FormatFloat(f, 'e', -1, 64) // d.ddde±XX
	mant, expPart, _ := strings.Cut(s, "e")
	exp, err := strconv.Atoi(expPart)
	if err != nil {
		panic("FormatFloat wrote no exponent: " + s) // it always writes one with 'e'
	}
	sign := ""
	if strings.HasPrefix(mant, "-") {
		sign, mant = "-", mant[1:]
	}
	digits := strings.Replace(mant, ".", "", 1)
	if exp < -4 || exp >= 16 {
		m := digits[:1]
		if len(digits) > 1 {
			m += "." + digits[1:]
		}
		es := "+"
		if exp < 0 {
			es, exp = "-", -exp
		}
		return fmt.Sprintf("%s%se%s%02d", sign, m, es, exp)
	}
	if exp < 0 {
		return sign + "0." + strings.Repeat("0", -exp-1) + digits
	}
	if len(digits) <= exp+1 {
		return sign + digits + strings.Repeat("0", exp+1-len(digits)) + ".0"
	}
	return sign + digits[:exp+1] + "." + digits[exp+1:]
}
