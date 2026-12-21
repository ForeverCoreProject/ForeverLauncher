// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: GPL-2.0-or-later

package pyjson

import (
	"bytes"
	"encoding/json"
	"errors"
	"math"
	"strconv"
	"strings"
)

// Dumps is json.dumps(v) with Python's defaults: every character past ASCII escaped, ", " between items and ": "
// after a key, NaN and the infinities written as JavaScript names.
func Dumps(v any) (string, error) {
	d := dumper{ascii: true, item: ", "}
	if err := d.write(v, 0); err != nil {
		return "", err
	}
	return d.b.String(), nil
}

// DumpsIndent is json.dumps(v, indent=n, ensure_ascii=False): one item per line, n spaces per level.
func DumpsIndent(v any, n int) (string, error) {
	d := dumper{item: ",", indent: n, pretty: true}
	if err := d.write(v, 0); err != nil {
		return "", err
	}
	return d.b.String(), nil
}

type dumper struct {
	item   string
	b      bytes.Buffer
	indent int
	ascii  bool
	pretty bool
}

func (d *dumper) newline(level int) {
	if d.pretty {
		d.b.WriteByte('\n')
		d.b.WriteString(strings.Repeat(" ", d.indent*level))
	}
}

func (d *dumper) float(f float64) {
	switch {
	case math.IsNaN(f):
		d.b.WriteString("NaN")
	case math.IsInf(f, 1):
		d.b.WriteString("Infinity")
	case math.IsInf(f, -1):
		d.b.WriteString("-Infinity")
	default:
		d.b.WriteString(FloatRepr(f))
	}
}

func (d *dumper) write(v any, level int) error {
	switch t := v.(type) {
	case string:
		writeString(&d.b, t, d.ascii)
	case float64:
		d.float(t)
	case json.Number:
		if IsInt(t) {
			s, err := Number(t)
			if err != nil {
				return err
			}
			d.b.WriteString(s)
			return nil
		}
		f, err := strconv.ParseFloat(string(t), 64) // past float64: an infinity, as float() gives
		if err != nil && !errors.Is(err, strconv.ErrRange) {
			return err
		}
		d.float(f)
	case []string:
		list := make([]any, len(t))
		for i, s := range t {
			list[i] = s
		}
		return d.write(list, level)
	case []any:
		if len(t) == 0 {
			d.b.WriteString("[]")
			return nil
		}
		d.b.WriteByte('[')
		for i, e := range t {
			if i > 0 {
				d.b.WriteString(d.item)
			}
			d.newline(level + 1)
			if err := d.write(e, level+1); err != nil {
				return err
			}
		}
		d.newline(level)
		d.b.WriteByte(']')
	case *Object:
		if t.Len() == 0 {
			d.b.WriteString("{}")
			return nil
		}
		d.b.WriteByte('{')
		for i, k := range t.Keys() {
			if i > 0 {
				d.b.WriteString(d.item)
			}
			d.newline(level + 1)
			writeString(&d.b, k, d.ascii)
			d.b.WriteString(": ")
			if err := d.write(t.vals[k], level+1); err != nil {
				return err
			}
		}
		d.newline(level)
		d.b.WriteByte('}')
	default:
		// the scalars, and values of other Go types through encoding/json, as Marshal does
		raw, err := Marshal(v)
		if err != nil {
			return err
		}
		decoded, err := Decode(raw)
		if err != nil {
			return err
		}
		if _, scalar := decoded.(*Object); !scalar {
			if _, list := decoded.([]any); !list {
				if s, ok := decoded.(string); ok {
					writeString(&d.b, s, d.ascii)
					return nil
				}
				d.b.Write(raw)
				return nil
			}
		}
		return d.write(decoded, level)
	}
	return nil
}
