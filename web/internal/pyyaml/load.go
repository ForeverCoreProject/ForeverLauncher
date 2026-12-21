// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: GPL-2.0-or-later

// Package pyyaml reads and writes YAML as PyYAML's yaml.safe_load and yaml.safe_dump(sort_keys=False,
// allow_unicode=True) did for the admin page's Settings tab: the site repo's ConfigMap files are read, changed and
// written back, and what lands in git must be what the Python page wrote.
//
// Load parses with go.yaml.in/yaml/v3 and gives plain scalars PyYAML's YAML 1.1 types (yes/no/on/off are booleans,
// 0o17 is a string, 017 an octal int, 1_000 an int, dates are timestamps). Dump is a port of PyYAML's representer,
// resolver and emitter for block style: the same scalar styles, quoting, line folding at 80 columns and literal
// block hints.
//
// Values are nil, bool, *big.Int, float64, string, Block (a string written in literal style), Timestamp, []any and
// *Map.
package pyyaml

import (
	"errors"
	"fmt"
	"math"
	"math/big"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"
)

// Map is a YAML mapping that keeps its keys in order, as a Python dict built by PyYAML does: a repeated key keeps its
// first place and its last value.
type Map struct {
	keys []any
	vals []any
}

// Len is the number of keys.
func (m *Map) Len() int {
	if m == nil {
		return 0
	}
	return len(m.keys)
}

// Keys returns the keys in order.
func (m *Map) Keys() []any {
	if m == nil {
		return nil
	}
	return append([]any(nil), m.keys...)
}

func (m *Map) index(key any) int {
	if m == nil {
		return -1
	}
	for i, k := range m.keys {
		if sameKey(k, key) {
			return i
		}
	}
	return -1
}

// Get is the value of key and whether it is there.
func (m *Map) Get(key any) (any, bool) {
	i := m.index(key)
	if i < 0 {
		return nil, false
	}
	return m.vals[i], true
}

// Set adds or replaces a key.
func (m *Map) Set(key, value any) {
	if i := m.index(key); i >= 0 {
		m.vals[i] = value
		return
	}
	m.keys = append(m.keys, key)
	m.vals = append(m.vals, value)
}

// Copy is a shallow copy: dict(m).
func (m *Map) Copy() *Map {
	if m == nil {
		return &Map{}
	}
	return &Map{keys: append([]any(nil), m.keys...), vals: append([]any(nil), m.vals...)}
}

// sameKey is Python's == of two keys as dict lookups compare them (1 == 1.0 == True is ignored: keys here are text).
func sameKey(a, b any) bool {
	switch x := a.(type) {
	case *big.Int:
		y, ok := b.(*big.Int)
		return ok && x.Cmp(y) == 0
	case Timestamp:
		y, ok := b.(Timestamp)
		return ok && x == y
	}
	return a == b
}

// Block is a string written as a literal block (|), as the Python page's Block(str) representer asked.
type Block string

// Timestamp is a date (when !HasTime) or a datetime, as PyYAML constructs a timestamp scalar.
type Timestamp struct {
	Year, Month, Day             int
	Hour, Minute, Second, Micros int
	OffsetMinutes                int
	HasTime, HasZone             bool
}

// ISO is the timestamp as PyYAML writes it back: date.isoformat(), or datetime.isoformat(' ').
func (t Timestamp) ISO() string {
	s := fmt.Sprintf("%04d-%02d-%02d", t.Year, t.Month, t.Day)
	if !t.HasTime {
		return s
	}
	s += fmt.Sprintf(" %02d:%02d:%02d", t.Hour, t.Minute, t.Second)
	if t.Micros != 0 {
		s += fmt.Sprintf(".%06d", t.Micros)
	}
	if t.HasZone {
		off, sign := t.OffsetMinutes, "+"
		if off < 0 {
			sign, off = "-", -off
		}
		s += fmt.Sprintf("%s%02d:%02d", sign, off/60, off%60)
	}
	return s
}

// ErrMultipleDocuments is safe_load's refusal of a stream with more than one document.
var ErrMultipleDocuments = errors.New("expected a single document in the stream")

// Load is yaml.safe_load(data): nil for an empty stream.
func Load(data []byte) (any, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return nil, err
	}
	if doc.Kind == 0 {
		return nil, nil //nolint:nilnil // an empty document is None, as safe_load answers it
	}
	return construct(&doc)
}

const tagPrefix = "tag:yaml.org,2002:"

func construct(n *yaml.Node) (any, error) {
	switch n.Kind {
	case yaml.DocumentNode:
		if len(n.Content) == 0 {
			return nil, nil //nolint:nilnil // an empty document is None
		}
		return construct(n.Content[0])
	case yaml.AliasNode:
		return construct(n.Alias)
	case yaml.SequenceNode:
		out := make([]any, 0, len(n.Content))
		for _, c := range n.Content {
			v, err := construct(c)
			if err != nil {
				return nil, err
			}
			out = append(out, v)
		}
		return out, nil
	case yaml.MappingNode:
		return constructMap(n)
	case yaml.ScalarNode:
		return constructScalar(n)
	}
	return nil, fmt.Errorf("unknown node kind %d", n.Kind)
}

// constructMap is PyYAML's construct_mapping after flatten_mapping: the pairs of merged mappings (<<) come first, the
// mapping's own after them, so its own win.
func constructMap(n *yaml.Node) (*Map, error) {
	m := &Map{}
	var own [][2]*yaml.Node
	var merged [][2]*yaml.Node
	for i := 0; i+1 < len(n.Content); i += 2 {
		k, v := n.Content[i], n.Content[i+1]
		if k.Kind == yaml.ScalarNode && k.Style&(yaml.SingleQuotedStyle|yaml.DoubleQuotedStyle|yaml.TaggedStyle) == 0 &&
			k.Value == "<<" {
			src := v
			if src.Kind == yaml.AliasNode {
				src = src.Alias
			}
			var sources []*yaml.Node
			switch src.Kind {
			case yaml.MappingNode:
				sources = []*yaml.Node{src}
			case yaml.SequenceNode:
				for i := len(src.Content) - 1; i >= 0; i-- { // PyYAML: later mappings first, earlier ones win
					s := src.Content[i]
					if s.Kind == yaml.AliasNode {
						s = s.Alias
					}
					if s.Kind != yaml.MappingNode {
						return nil, errors.New("expected a mapping for merging")
					}
					sources = append(sources, s)
				}
			default:
				return nil, errors.New("expected a mapping or list of mappings for merging")
			}
			for _, s := range sources {
				for j := 0; j+1 < len(s.Content); j += 2 {
					merged = append(merged, [2]*yaml.Node{s.Content[j], s.Content[j+1]})
				}
			}
			continue
		}
		own = append(own, [2]*yaml.Node{k, v})
	}
	for _, p := range append(merged, own...) {
		k, err := construct(p[0])
		if err != nil {
			return nil, err
		}
		switch k.(type) {
		case []any, *Map:
			return nil, errors.New("found unhashable key")
		}
		v, err := construct(p[1])
		if err != nil {
			return nil, err
		}
		m.Set(k, v)
	}
	return m, nil
}

func constructScalar(n *yaml.Node) (any, error) {
	var tag string
	switch {
	case n.Style&yaml.TaggedStyle != 0:
		tag = strings.TrimPrefix(strings.TrimPrefix(n.Tag, "!!"), tagPrefix)
	case n.Style&(yaml.SingleQuotedStyle|yaml.DoubleQuotedStyle|yaml.LiteralStyle|yaml.FoldedStyle) != 0:
		return n.Value, nil
	default:
		tag = Resolve(n.Value)
	}
	switch tag {
	case tagStr, "value": // "=" (PyYAML: a str as a key, refused as a value)
		return n.Value, nil
	case tagNull:
		return nil, nil //nolint:nilnil // a YAML null is Python's None, not an error
	case "bool":
		switch strings.ToLower(n.Value) {
		case "yes", "true", "on":
			return true, nil
		}
		return false, nil
	case tagInt:
		return constructInt(n.Value)
	case tagFloat:
		return constructFloat(n.Value)
	case tagTimestamp:
		return constructTimestamp(n.Value)
	}
	return nil, fmt.Errorf("could not determine a constructor for the tag %q", n.Tag)
}

func constructInt(text string) (*big.Int, error) {
	v := strings.ReplaceAll(text, "_", "")
	sign := 1
	switch {
	case strings.HasPrefix(v, "-"):
		sign, v = -1, v[1:]
	case strings.HasPrefix(v, "+"):
		v = v[1:]
	}
	n := new(big.Int)
	ok := true
	switch {
	case v == "0":
	case strings.HasPrefix(v, "0b"):
		_, ok = n.SetString(v[2:], 2)
	case strings.HasPrefix(v, "0x"):
		_, ok = n.SetString(v[2:], 16)
	case strings.HasPrefix(v, "0"):
		_, ok = n.SetString(v, 8)
	case strings.Contains(v, ":"):
		base := big.NewInt(1)
		parts := strings.Split(v, ":")
		for i := len(parts) - 1; i >= 0; i-- {
			d, err := strconv.ParseInt(parts[i], 10, 64)
			if err != nil {
				return nil, err
			}
			n.Add(n, new(big.Int).Mul(big.NewInt(d), base))
			base.Mul(base, big.NewInt(60))
		}
	default:
		_, ok = n.SetString(v, 10)
	}
	if !ok {
		return nil, fmt.Errorf("invalid literal for int(): %q", text)
	}
	if sign < 0 {
		n.Neg(n)
	}
	return n, nil
}

func constructFloat(text string) (float64, error) {
	v := strings.ToLower(strings.ReplaceAll(text, "_", ""))
	sign := 1.0
	switch {
	case strings.HasPrefix(v, "-"):
		sign, v = -1, v[1:]
	case strings.HasPrefix(v, "+"):
		v = v[1:]
	}
	switch {
	case v == ".inf":
		return sign * math.Inf(1), nil
	case v == ".nan":
		return math.NaN(), nil
	case strings.Contains(v, ":"):
		base, total := 1.0, 0.0
		parts := strings.Split(v, ":")
		for i := len(parts) - 1; i >= 0; i-- {
			d, err := strconv.ParseFloat(parts[i], 64)
			if err != nil {
				return 0, err
			}
			total += d * base
			base *= 60
		}
		return sign * total, nil
	}
	f, err := strconv.ParseFloat(v, 64)
	if err != nil && !errors.Is(err, strconv.ErrRange) {
		return 0, err
	}
	return sign * f, nil
}

func constructTimestamp(text string) (Timestamp, error) {
	m := timestampRE.FindStringSubmatch(text)
	if m == nil {
		return Timestamp{}, fmt.Errorf("not a timestamp: %q", text)
	}
	at := func(name string) string { return m[timestampRE.SubexpIndex(name)] }
	num := func(name string) int {
		n, err := strconv.Atoi(at(name))
		if err != nil {
			return -1 // only digits match: never, and out of range if it were
		}
		return n
	}
	t := Timestamp{Year: num("year"), Month: num("month"), Day: num("day")}
	if t.Month < 1 || t.Month > 12 || t.Day < 1 || t.Day > daysIn(t.Year, t.Month) {
		return Timestamp{}, fmt.Errorf("day is out of range for month: %q", text)
	}
	if at("hour") == "" {
		return t, nil
	}
	t.HasTime = true
	t.Hour, t.Minute, t.Second = num("hour"), num("minute"), num("second")
	if t.Hour > 23 || t.Minute > 59 || t.Second > 59 {
		return Timestamp{}, fmt.Errorf("time out of range: %q", text)
	}
	if f := at("fraction"); f != "" {
		f = (f + "000000")[:6]
		micros, err := strconv.Atoi(f)
		if err != nil {
			return Timestamp{}, err
		}
		t.Micros = micros
	}
	switch {
	case at("tz_sign") != "":
		t.HasZone = true
		t.OffsetMinutes = num("tz_hour")*60 + num("tz_minute")
		if at("tz_sign") == "-" {
			t.OffsetMinutes = -t.OffsetMinutes
		}
		if t.OffsetMinutes <= -24*60 || t.OffsetMinutes >= 24*60 {
			return Timestamp{}, fmt.Errorf("offset out of range: %q", text)
		}
	case at("tz") != "":
		t.HasZone = true
	}
	return t, nil
}

func daysIn(year, month int) int {
	switch month {
	case 2:
		if year%4 == 0 && (year%100 != 0 || year%400 == 0) {
			return 29
		}
		return 28
	case 4, 6, 9, 11:
		return 30
	}
	return 31
}
