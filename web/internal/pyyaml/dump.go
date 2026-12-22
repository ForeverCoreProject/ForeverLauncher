// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: GPL-2.0-or-later

package pyyaml

import (
	"fmt"
	"math"
	"math/big"
	"strings"
	"unicode/utf8"

	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/pyjson"
)

// Dump is yaml.safe_dump(v, sort_keys=False, allow_unicode=True): block collections (an empty one in flow style),
// each scalar in the style PyYAML's emitter chooses for it.
func Dump(v any) (string, error) {
	e := &emitter{indent: -1, whitespace: true, indention: true, bestIndent: 2, bestWidth: 80}
	if err := e.node(v, true, false, false, false); err != nil {
		return "", err
	}
	// expect_document_end: the line is ended; stream end: a "+" literal left the document open
	e.writeIndent()
	if e.openEnded {
		e.writeIndicator("...", true, false, false)
		e.writeIndent()
	}
	return e.out.String(), nil
}

// scalar is a ScalarEvent: its text, whether a plain scalar of that text resolves to its own tag (implicit[0]), and
// its requested style (0 or '|').
type scalar struct {
	analysis *analysis
	text     string
	plainOK  bool
	style    byte
}

// represent is SafeRepresenter: the scalar of a Python value, or ok false for a collection.
func represent(v any) (*scalar, error) {
	str := func(s string, style byte) *scalar {
		return &scalar{text: s, plainOK: Resolve(s) == tagStr, style: style}
	}
	switch t := v.(type) {
	case nil:
		return &scalar{text: tagNull, plainOK: true}, nil
	case bool:
		if t {
			return &scalar{text: "true", plainOK: true}, nil
		}
		return &scalar{text: "false", plainOK: true}, nil
	case string:
		return str(t, 0), nil
	case Block:
		return str(string(t), '|'), nil
	case *big.Int:
		return &scalar{text: t.String(), plainOK: Resolve(t.String()) == tagInt}, nil
	case int:
		return represent(big.NewInt(int64(t)))
	case int64:
		return represent(big.NewInt(t))
	case float64:
		var text string
		switch {
		case math.IsNaN(t):
			text = ".nan"
		case math.IsInf(t, 1):
			text = ".inf"
		case math.IsInf(t, -1):
			text = "-.inf"
		default:
			text = strings.ToLower(pyjson.FloatRepr(t))
			if !strings.Contains(text, ".") && strings.Contains(text, "e") {
				text = strings.Replace(text, "e", ".0e", 1)
			}
		}
		return &scalar{text: text, plainOK: Resolve(text) == tagFloat}, nil
	case Timestamp:
		return &scalar{text: t.ISO(), plainOK: Resolve(t.ISO()) == tagTimestamp}, nil
	}
	return nil, fmt.Errorf("cannot represent an object: %T", v)
}

// emitter is PyYAML's Emitter, reduced to what safe_dump of block collections and scalars reaches: no anchors, tags,
// canonical form or flow collections with items.
type emitter struct {
	out        strings.Builder
	indents    []int
	indent     int // -1: None
	column     int
	bestIndent int
	bestWidth  int
	flowLevel  int
	// contexts of the node being written
	rootContext, sequenceContext, mappingContext, simpleKeyContext bool
	whitespace, indention, openEnded                               bool
}

func (e *emitter) increaseIndent(flow, indentless bool) {
	e.indents = append(e.indents, e.indent)
	switch {
	case e.indent < 0 && flow:
		e.indent = e.bestIndent
	case e.indent < 0:
		e.indent = 0
	case !indentless:
		e.indent += e.bestIndent
	}
}

func (e *emitter) popIndent() {
	e.indent = e.indents[len(e.indents)-1]
	e.indents = e.indents[:len(e.indents)-1]
}

func empty(v any) bool {
	switch t := v.(type) {
	case []any:
		return len(t) == 0
	case *Map:
		return t.Len() == 0
	}
	return false
}

// node is expect_node.
func (e *emitter) node(v any, root, sequence, mapping, simpleKey bool) error {
	e.rootContext, e.sequenceContext, e.mappingContext, e.simpleKeyContext = root, sequence, mapping, simpleKey
	switch t := v.(type) {
	case []any:
		if e.flowLevel > 0 || len(t) == 0 {
			e.writeIndicator("[", true, true, false)
			e.writeIndicator("]", false, false, false)
			return nil
		}
		return e.blockSequence(t)
	case *Map:
		if e.flowLevel > 0 || t.Len() == 0 {
			e.writeIndicator("{", true, true, false)
			e.writeIndicator("}", false, false, false)
			return nil
		}
		return e.blockMapping(t)
	}
	s, err := represent(v)
	if err != nil {
		return err
	}
	e.increaseIndent(true, false)
	e.processScalar(s)
	e.popIndent()
	return nil
}

func (e *emitter) blockSequence(items []any) error {
	indentless := e.mappingContext && !e.indention
	e.increaseIndent(false, indentless)
	for _, item := range items {
		e.writeIndent()
		e.writeIndicator("-", true, false, true)
		if err := e.node(item, false, true, false, false); err != nil {
			return err
		}
	}
	e.popIndent()
	return nil
}

func (e *emitter) blockMapping(m *Map) error {
	e.increaseIndent(false, false)
	for i, k := range m.keys {
		e.writeIndent()
		simple, err := e.simpleKey(k)
		if err != nil {
			return err
		}
		if simple {
			if err := e.node(k, false, false, true, true); err != nil {
				return err
			}
			e.writeIndicator(":", false, false, false)
		} else {
			e.writeIndicator("?", true, false, true)
			if err := e.node(k, false, false, true, false); err != nil {
				return err
			}
			e.writeIndent()
			e.writeIndicator(":", true, false, true)
		}
		if err := e.node(m.vals[i], false, false, true, false); err != nil {
			return err
		}
	}
	e.popIndent()
	return nil
}

// simpleKey is check_simple_key: a short single-line scalar, or an empty collection.
func (e *emitter) simpleKey(k any) (bool, error) {
	switch k.(type) {
	case []any, *Map:
		return empty(k), nil
	}
	s, err := represent(k)
	if err != nil {
		return false, err
	}
	a := analyze(s.text)
	return utf8.RuneCountInString(s.text) < 128 && !a.empty && !a.multiline, nil
}

// analysis is ScalarAnalysis.
type analysis struct {
	empty, multiline                                                      bool
	allowFlowPlain, allowBlockPlain, allowSingle, allowDouble, allowBlock bool
}

func isBreak(r rune) bool { return r == '\n' || r == 0x85 || r == 0x2028 || r == 0x2029 }

func isSpaceOrBreak(r rune) bool { return r == 0 || r == ' ' || r == '\t' || r == '\r' || isBreak(r) }

// analyze is analyze_scalar, with allow_unicode.
func analyze(text string) *analysis {
	if text == "" {
		return &analysis{empty: true, allowBlockPlain: true, allowSingle: true, allowDouble: true}
	}
	s := []rune(text)
	var blockIndicators, flowIndicators, lineBreaks, special bool
	var leadingSpace, leadingBreak, trailingSpace, trailingBreak, breakSpace, spaceBreak bool
	if strings.HasPrefix(text, "---") || strings.HasPrefix(text, "...") {
		blockIndicators, flowIndicators = true, true
	}
	precededByWhitespace := true
	followedByWhitespace := len(s) == 1 || isSpaceOrBreak(s[1])
	previousSpace, previousBreak := false, false
	for i, ch := range s {
		flow, block := indicators(i == 0, ch, precededByWhitespace, followedByWhitespace)
		flowIndicators, blockIndicators = flowIndicators || flow, blockIndicators || block
		if isBreak(ch) {
			lineBreaks = true
		}
		if ch != '\n' && (ch < 0x20 || ch > 0x7e) {
			unicodeOK := (ch == 0x85 || (ch >= 0xa0 && ch <= 0xd7ff) || (ch >= 0xe000 && ch <= 0xfffd) ||
				(ch >= 0x10000 && ch < 0x10ffff)) && ch != 0xfeff
			if !unicodeOK {
				special = true
			}
		}
		switch {
		case ch == ' ':
			if i == 0 {
				leadingSpace = true
			}
			if i == len(s)-1 {
				trailingSpace = true
			}
			if previousBreak {
				breakSpace = true
			}
			previousSpace, previousBreak = true, false
		case isBreak(ch):
			if i == 0 {
				leadingBreak = true
			}
			if i == len(s)-1 {
				trailingBreak = true
			}
			if previousSpace {
				spaceBreak = true
			}
			previousSpace, previousBreak = false, true
		default:
			previousSpace, previousBreak = false, false
		}
		precededByWhitespace = isSpaceOrBreak(ch)
		followedByWhitespace = i+2 >= len(s) || isSpaceOrBreak(s[i+2])
	}
	a := &analysis{
		multiline: lineBreaks, allowFlowPlain: true, allowBlockPlain: true, allowSingle: true,
		allowDouble: true, allowBlock: true,
	}
	if leadingSpace || leadingBreak || trailingSpace || trailingBreak {
		a.allowFlowPlain, a.allowBlockPlain = false, false
	}
	if trailingSpace {
		a.allowBlock = false
	}
	if breakSpace {
		a.allowFlowPlain, a.allowBlockPlain, a.allowSingle = false, false, false
	}
	if spaceBreak || special {
		a.allowFlowPlain, a.allowBlockPlain, a.allowSingle, a.allowBlock = false, false, false, false
	}
	if lineBreaks {
		a.allowFlowPlain, a.allowBlockPlain = false, false
	}
	if flowIndicators {
		a.allowFlowPlain = false
	}
	if blockIndicators {
		a.allowBlockPlain = false
	}
	return a
}

// chooseStyle is choose_scalar_style: 0 (plain), '\”, '"' or '|'.
func (e *emitter) chooseStyle(s *scalar) byte {
	a := s.analysis
	if s.style == 0 && s.plainOK {
		if !(e.simpleKeyContext && (a.empty || a.multiline)) &&
			(e.flowLevel > 0 && a.allowFlowPlain || e.flowLevel == 0 && a.allowBlockPlain) {
			return 0
		}
	}
	if s.style == '|' && e.flowLevel == 0 && !e.simpleKeyContext && a.allowBlock {
		return '|'
	}
	if s.style == 0 && a.allowSingle && !(e.simpleKeyContext && a.multiline) {
		return '\''
	}
	return '"'
}

func (e *emitter) processScalar(s *scalar) {
	s.analysis = analyze(s.text)
	split := !e.simpleKeyContext
	switch e.chooseStyle(s) {
	case '"':
		e.writeDoubleQuoted([]rune(s.text), split)
	case '\'':
		e.writeSingleQuoted([]rune(s.text), split)
	case '|':
		e.writeLiteral([]rune(s.text))
	default:
		e.writePlain([]rune(s.text), split)
	}
}

func (e *emitter) write(data string) {
	e.out.WriteString(data)
}

func (e *emitter) writeIndicator(indicator string, needWhitespace, whitespace, indention bool) {
	data := indicator
	if !e.whitespace && needWhitespace {
		data = " " + indicator
	}
	e.whitespace = whitespace
	e.indention = e.indention && indention
	e.column += utf8.RuneCountInString(data)
	e.openEnded = false
	e.write(data)
}

func (e *emitter) writeIndent() {
	indent := max(e.indent, 0)
	if !e.indention || e.column > indent || (e.column == indent && !e.whitespace) {
		e.writeLineBreak("")
	}
	if e.column < indent {
		e.whitespace = true
		e.write(strings.Repeat(" ", indent-e.column))
		e.column = indent
	}
}

func (e *emitter) writeLineBreak(data string) {
	if data == "" {
		data = "\n"
	}
	e.whitespace, e.indention = true, true
	e.column = 0
	e.write(data)
}

// writeBreaks writes the line breaks of text as they are: "\n" as the emitter's line break, the others as such.
func (e *emitter) writeBreaks(text []rune) {
	for _, br := range text {
		e.writeLineBreak(string(br))
	}
}

func (e *emitter) writeText(text []rune) {
	e.column += len(text)
	e.write(string(text))
}

func (e *emitter) writeSingleQuoted(text []rune, split bool) {
	e.writeIndicator("'", true, false, false)
	spaces, breaks := false, false
	start := 0
	for end := 0; end <= len(text); end++ {
		var ch rune = -1
		if end < len(text) {
			ch = text[end]
		}
		switch {
		case spaces:
			if ch != ' ' {
				if start+1 == end && e.column > e.bestWidth && split && start != 0 && end != len(text) {
					e.writeIndent()
				} else {
					e.writeText(text[start:end])
				}
				start = end
			}
		case breaks:
			if ch == -1 || !isBreak(ch) {
				if text[start] == '\n' {
					e.writeLineBreak("")
				}
				e.writeBreaks(text[start:end])
				e.writeIndent()
				start = end
			}
		default:
			if ch == -1 || ch == ' ' || isBreak(ch) || ch == '\'' {
				if start < end {
					e.writeText(text[start:end])
					start = end
				}
			}
		}
		if ch == '\'' {
			e.column += 2
			e.write("''")
			start = end + 1
		}
		if ch != -1 {
			spaces = ch == ' '
			breaks = isBreak(ch)
		}
	}
	e.writeIndicator("'", false, false, false)
}

var escapes = map[rune]string{
	0: "0", 0x07: "a", 0x08: "b", 0x09: "t", 0x0a: "n", 0x0b: "v", 0x0c: "f", 0x0d: "r", 0x1b: "e", '"': "\"",
	'\\': "\\", 0x85: "N", 0xa0: "_", 0x2028: "L", 0x2029: "P",
}

func (e *emitter) writeDoubleQuoted(text []rune, split bool) {
	e.writeIndicator("\"", true, false, false)
	start := 0
	for end := 0; end <= len(text); end++ {
		var ch rune = -1
		if end < len(text) {
			ch = text[end]
		}
		if ch == -1 || strings.ContainsRune("\"\\\u0085\u2028\u2029\ufeff", ch) ||
			!(ch >= 0x20 && ch <= 0x7e || ch >= 0xa0 && ch <= 0xd7ff || ch >= 0xe000 && ch <= 0xfffd) {
			if start < end {
				e.writeText(text[start:end])
				start = end
			}
			if ch != -1 {
				var data string
				switch esc, ok := escapes[ch]; {
				case ok:
					data = "\\" + esc
				case ch <= 0xff:
					data = fmt.Sprintf("\\x%02X", ch)
				case ch <= 0xffff:
					data = fmt.Sprintf("\\u%04X", ch)
				default:
					data = fmt.Sprintf("\\U%08X", ch)
				}
				e.column += utf8.RuneCountInString(data)
				e.write(data)
				start = end + 1
			}
		}
		if end > 0 && end < len(text)-1 && (ch == ' ' || start >= end) && e.column+(end-start) > e.bestWidth && split {
			data := string(text[start:end]) + "\\"
			if start < end {
				start = end
			}
			e.column += utf8.RuneCountInString(data)
			e.write(data)
			e.writeIndent()
			e.whitespace, e.indention = false, false
			if text[start] == ' ' {
				e.column++
				e.write("\\")
			}
		}
	}
	e.writeIndicator("\"", false, false, false)
}

func blockHints(text []rune, bestIndent int) string {
	hints := ""
	if len(text) > 0 {
		if text[0] == ' ' || isBreak(text[0]) {
			hints += fmt.Sprint(bestIndent)
		}
		switch last := text[len(text)-1]; {
		case !isBreak(last):
			hints += "-"
		case len(text) == 1 || isBreak(text[len(text)-2]):
			hints += "+"
		}
	}
	return hints
}

func (e *emitter) writeLiteral(text []rune) {
	hints := blockHints(text, e.bestIndent)
	e.writeIndicator("|"+hints, true, false, false)
	if strings.HasSuffix(hints, "+") {
		e.openEnded = true
	}
	e.writeLineBreak("")
	breaks := true
	start := 0
	for end := 0; end <= len(text); end++ {
		var ch rune = -1
		if end < len(text) {
			ch = text[end]
		}
		switch {
		case breaks && (ch == -1 || !isBreak(ch)):
			e.writeBreaks(text[start:end])
			if ch != -1 {
				e.writeIndent()
			}
			start = end
		case !breaks && (ch == -1 || isBreak(ch)):
			e.write(string(text[start:end])) // PyYAML does not count these columns
			if ch == -1 {
				e.writeLineBreak("")
			}
			start = end
		}
		if ch != -1 {
			breaks = isBreak(ch)
		}
	}
}

func (e *emitter) writePlain(text []rune, split bool) {
	if e.rootContext {
		e.openEnded = true
	}
	if len(text) == 0 {
		return
	}
	if !e.whitespace {
		e.column++
		e.write(" ")
	}
	e.whitespace, e.indention = false, false
	spaces, breaks := false, false
	start := 0
	for end := 0; end <= len(text); end++ {
		var ch rune = -1
		if end < len(text) {
			ch = text[end]
		}
		switch {
		case spaces:
			if ch != ' ' {
				if start+1 == end && e.column > e.bestWidth && split {
					e.writeIndent()
					e.whitespace, e.indention = false, false
				} else {
					e.writeText(text[start:end])
				}
				start = end
			}
		case breaks:
			if !isBreak(ch) {
				if text[start] == '\n' {
					e.writeLineBreak("")
				}
				e.writeBreaks(text[start:end])
				e.writeIndent()
				e.whitespace, e.indention = false, false
				start = end
			}
		default:
			if ch == -1 || ch == ' ' || isBreak(ch) {
				e.writeText(text[start:end])
				start = end
			}
		}
		if ch != -1 {
			spaces = ch == ' '
			breaks = isBreak(ch)
		}
	}
}

// indicators is whether ch, first in the scalar or not, is a flow or a block indicator there (Emitter.analyze_scalar).
func indicators(first bool, ch rune, precededByWhitespace, followedByWhitespace bool) (flow, block bool) {
	if first {
		switch {
		case strings.ContainsRune("#,[]{}&*!|>'\"%@`", ch):
			return true, true
		case ch == '?' || ch == ':':
			return true, followedByWhitespace
		case ch == '-' && followedByWhitespace:
			return true, true
		}
		return false, false
	}
	switch {
	case strings.ContainsRune(",?[]{}", ch):
		return true, false
	case ch == ':':
		return true, followedByWhitespace
	case ch == '#' && precededByWhitespace:
		return true, true
	}
	return false, false
}
