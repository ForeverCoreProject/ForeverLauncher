// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: GPL-2.0-or-later

package site

import (
	"errors"
	"io"
	"math/big"
	"mime"
	"mime/multipart"
	"net/http"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/py"
)

// Requests are read as Starlette read them: the last of a repeated query or form field wins, and so does the last of
// a repeated cookie.

// unquotePlus is Python's urllib.parse.unquote_plus of text Starlette decoded as Latin-1: + is a space, %XX runs are
// UTF-8 (invalid bytes replaced), every other byte is the character of that code.
func unquotePlus(raw string) string {
	var out strings.Builder
	var run []byte
	flush := func() {
		for len(run) > 0 {
			r, n := utf8.DecodeRune(run)
			out.WriteRune(r) // utf8.RuneError for an invalid byte, as Python's errors="replace"
			run = run[n:]
		}
	}
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		if c == '%' && i+2 < len(raw) && isHex(raw[i+1]) && isHex(raw[i+2]) {
			run = append(run, unhex(raw[i+1])<<4|unhex(raw[i+2]))
			i += 2
			continue
		}
		flush()
		if c == '+' {
			out.WriteByte(' ')
		} else {
			out.WriteRune(rune(c))
		}
	}
	flush()
	return out.String()
}

func isHex(c byte) bool {
	return '0' <= c && c <= '9' || 'a' <= c && c <= 'f' || 'A' <= c && c <= 'F'
}

func unhex(c byte) byte {
	switch {
	case c <= '9':
		return c - '0'
	case c >= 'a':
		return c - 'a' + 10
	}
	return c - 'A' + 10
}

// query is Starlette's QueryParams: parse_qsl with blank values kept, the last value of a name winning.
func query(r *http.Request) map[string]string {
	out := map[string]string{}
	for field := range strings.SplitSeq(r.URL.RawQuery, "&") {
		if field == "" {
			continue
		}
		name, value, _ := strings.Cut(field, "=")
		out[unquotePlus(name)] = unquotePlus(value)
	}
	return out
}

// cookie is Starlette's cookie_parser's value of name in the first Cookie header, or "".
func cookie(r *http.Request, name string) string {
	found := ""
	for chunk := range strings.SplitSeq(r.Header.Get("Cookie"), ";") {
		key, val, ok := strings.Cut(chunk, "=")
		if !ok {
			key, val = "", chunk
		}
		key, val = py.Strip(key), py.Strip(val)
		if (key != "" || val != "") && key == name {
			found = cookieUnquote(val)
		}
	}
	return found
}

var cookieEscape = regexp.MustCompile(`\\(?:([0-3][0-7]{2})|(.))`)

// cookieUnquote is http.cookies._unquote: a quoted value loses its quotes and its backslash escapes.
func cookieUnquote(v string) string {
	if len(v) < 2 || v[0] != '"' || v[len(v)-1] != '"' {
		return v
	}
	return cookieEscape.ReplaceAllStringFunc(v[1:len(v)-1], func(m string) string {
		if len(m) == 4 && m[1] >= '0' && m[1] <= '3' {
			n := (m[1]-'0')*64 + (m[2]-'0')*8 + (m[3] - '0')
			return string(rune(n))
		}
		return m[1:]
	})
}

// maxForm bounds a sign-up form's body; the page's own form is a few hundred bytes.
const maxForm = 1 << 20

// form is the fields of a POST body as Starlette's request.form() read them: URL-encoded (python-multipart's
// separators: & or, when no & follows, ;), multipart, or nothing for any other type.
func form(r *http.Request) map[string]string {
	out := map[string]string{}
	mediaType, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil && !errors.Is(err, mime.ErrInvalidMediaParameter) {
		return out // not a form: Starlette reads no fields
	}
	switch mediaType {
	case "application/x-www-form-urlencoded":
		data, err := io.ReadAll(io.LimitReader(r.Body, maxForm))
		if err != nil {
			return out
		}
		body := string(data)
		for i := 0; i < len(body); {
			end := strings.IndexByte(body[i:], '&')
			if end < 0 {
				end = strings.IndexByte(body[i:], ';')
			}
			if end < 0 {
				end = len(body)
			} else {
				end += i
			}
			if name, value, ok := strings.Cut(body[i:end], "="); ok {
				out[unquotePlus(name)] = unquotePlus(value)
			}
			i = end + 1
		}
	case "multipart/form-data":
		mr := multipart.NewReader(io.LimitReader(r.Body, maxForm), params["boundary"])
		for {
			part, err := mr.NextPart()
			if err != nil {
				break
			}
			data, err := io.ReadAll(part)
			if err != nil {
				break
			}
			if part.FormName() != "" && part.FileName() == "" {
				out[part.FormName()] = strings.ToValidUTF8(string(data), "\ufffd")
			}
		}
	}
	return out
}

var intText = regexp.MustCompile(`^[+-]?\d(?:_?\d)*(?:\.0+)?$`)

// parseInt is pydantic's int from a string (lax mode): surrounding whitespace, a sign, _ between digits, and a zero
// fraction; any size.
func parseInt(s string) (*big.Int, bool) {
	s = strings.TrimSpace(s)
	if !intText.MatchString(s) {
		return nil, false
	}
	s, _, _ = strings.Cut(strings.ReplaceAll(s, "_", ""), ".")
	n, ok := new(big.Int).SetString(strings.TrimPrefix(s, "+"), 10)
	return n, ok
}
