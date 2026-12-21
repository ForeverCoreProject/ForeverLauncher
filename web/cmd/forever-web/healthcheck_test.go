// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: GPL-2.0-or-later

package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestHealthcheckPassesOnlyOnA200(t *testing.T) {
	status := http.StatusOK
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(status) }))
	defer srv.Close()
	var errs bytes.Buffer
	if code := healthcheck(srv.URL, &errs); code != 0 {
		t.Errorf("200: exit %d, %q", code, errs.String())
	}
	status = http.StatusServiceUnavailable
	if code := healthcheck(srv.URL, &errs); code != 1 || !bytes.Contains(errs.Bytes(), []byte("503")) {
		t.Errorf("503: exit %d, %q", code, errs.String())
	}
	srv.Close()
	if code := healthcheck(srv.URL, &errs); code != 1 {
		t.Errorf("closed: exit %d", code)
	}
}
