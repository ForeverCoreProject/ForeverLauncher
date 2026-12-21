// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: GPL-2.0-or-later

// Package logsafe writes values from requests into logs safely: a CR or LF in an e-mail, a command or an error would
// otherwise start a new, forged log line.
package logsafe

import (
	"fmt"
	"strings"
)

var breaks = strings.NewReplacer("\r", `\r`, "\n", `\n`)

// Clean is the value as one log line: CR and LF written as \r and \n.
func Clean(v any) string {
	s, ok := v.(string)
	if !ok {
		s = fmt.Sprint(v)
	}
	return breaks.Replace(s)
}
