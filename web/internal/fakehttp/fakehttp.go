// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: GPL-2.0-or-later

// Package fakehttp stands in for the services the website calls (GitHub, CurseForge, WowUp Hub) in tests, the way
// the Python tests used httpx.MockTransport: a function answers every request, whatever its host, so the code under
// test keeps its real URLs and nothing reaches the network.
package fakehttp

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"
)

// Func answers requests.
type Func func(*http.Request) *http.Response

// RoundTrip implements http.RoundTripper.
func (f Func) RoundTrip(r *http.Request) (*http.Response, error) {
	resp := f(r)
	resp.Request = r
	return resp, nil
}

// Client is an http.Client whose every request f answers.
func Client(f Func) *http.Client { return &http.Client{Transport: f} }

// Bytes is a response with a body.
func Bytes(status int, body []byte) *http.Response {
	return &http.Response{
		StatusCode: status, Status: http.StatusText(status), Header: http.Header{},
		Body: io.NopCloser(bytes.NewReader(body)), ContentLength: int64(len(body)),
		Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1,
	}
}

// Text is a response with a text body.
func Text(status int, body string) *http.Response { return Bytes(status, []byte(body)) }

// JSON is a response with v as JSON; a string is sent as it is.
func JSON(status int, v any) *http.Response {
	if s, ok := v.(string); ok {
		r := Text(status, s)
		r.Header.Set("Content-Type", "application/json")
		return r
	}
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	r := Bytes(status, b)
	r.Header.Set("Content-Type", "application/json")
	return r
}

// Redirect is a redirect to location.
func Redirect(status int, location string) *http.Response {
	r := Text(status, "")
	r.Header.Set("Location", location)
	return r
}

// Body reads a request's body.
func Body(r *http.Request) string {
	if r.Body == nil {
		return ""
	}
	b, err := io.ReadAll(r.Body)
	if err != nil {
		panic(err) // a test request's body is in memory
	}
	return strings.TrimSpace(string(b))
}
