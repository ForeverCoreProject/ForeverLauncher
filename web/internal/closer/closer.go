// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: GPL-2.0-or-later

// Package closer reports a failed close. A failed close of a response body, a zip or a file the website only read
// changes nothing for the visitor, so it is logged, not returned.
package closer

import (
	"log/slog"
)

// Check logs a failed close: defer func() { closer.Check(resp.Body.Close()) }() keeps the close visible to the
// linters that look for it.
func Check(err error) {
	if err != nil {
		slog.Debug("close", "error", err)
	}
}
