// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: GPL-2.0-or-later

package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/closer"
)

// healthURL is the website's own /healthz, from inside its container.
const healthURL = "http://127.0.0.1:8000/healthz"

// healthcheck is `forever-web healthcheck` (url is healthURL; tests give their own): 0 when url answers 200 within
// 2 s, else 1.
func healthcheck(url string, stderr io.Writer) int {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, http.NoBody)
	if err == nil {
		var resp *http.Response
		if resp, err = http.DefaultClient.Do(req); err == nil {
			closer.Check(resp.Body.Close())
			if resp.StatusCode == http.StatusOK {
				return 0
			}
			err = fmt.Errorf("%s answered %d", url, resp.StatusCode)
		}
	}
	fmt.Fprintln(stderr, "forever-web healthcheck:", err) //nolint:errcheck // it exits 1 whether or not this is written
	return 1
}
