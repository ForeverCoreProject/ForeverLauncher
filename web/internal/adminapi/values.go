// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: GPL-2.0-or-later

package adminapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"math/big"
	"net"
	"os"

	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/py"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/pyjson"
)

// errorName is the name of the httpx exception (or OSError) the Python website saw for a failed call: its K8sError
// and OllamaError carried that name, and a pull's error shows it to the launcher.
func errorName(err error) string {
	var opErr *net.OpError
	var dnsErr *net.DNSError
	var netErr net.Error
	switch {
	case errors.Is(err, os.ErrNotExist):
		return "FileNotFoundError"
	case errors.Is(err, os.ErrPermission):
		return "PermissionError"
	case errors.As(err, &dnsErr):
		return connectError
	case errors.As(err, &opErr) && opErr.Op == "dial":
		if opErr.Timeout() {
			return "ConnectTimeout"
		}
		return connectError
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &netErr) && netErr.Timeout():
		return "ReadTimeout"
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		return "RemoteProtocolError"
	}
	return connectError
}

// eqStr is Python's v == s for a decoded value.
func eqStr(v any, s string) bool {
	t, ok := v.(string)
	return ok && t == s
}

// equal is Python's a == b for decoded values: numbers by value, the rest by their text.
func equal(a, b any) bool {
	fa, aNum := number(a)
	fb, bNum := number(b)
	if aNum && bNum {
		return fa.Cmp(fb) == 0
	}
	if aNum != bNum {
		return false
	}
	return pyjson.Repr(a) == pyjson.Repr(b)
}

// number is a decoded number (bools are numbers in Python) as an exact value.
func number(v any) (*big.Float, bool) {
	switch t := v.(type) {
	case bool:
		if t {
			return big.NewFloat(1), true
		}
		return big.NewFloat(0), true
	case json.Number:
		f, ok := new(big.Float).SetString(string(t))
		return f, ok
	case int:
		return new(big.Float).SetInt64(int64(t)), true
	case int64:
		return new(big.Float).SetInt64(t), true
	case float64:
		if math.IsNaN(t) || math.IsInf(t, 0) {
			return nil, false
		}
		return big.NewFloat(t), true
	}
	return nil, false
}

// pyInt is Python's int(v) of a decoded value, saturated to int64; the name of the exception it raised otherwise.
func pyInt(v any) (int64, string) {
	switch t := v.(type) {
	case bool:
		if t {
			return 1, ""
		}
		return 0, ""
	case int:
		return int64(t), ""
	case int64:
		return t, ""
	case json.Number:
		if pyjson.IsInt(t) {
			n, ok := new(big.Int).SetString(string(t), 10)
			if !ok {
				return 0, valueError
			}
			return saturate(n), ""
		}
		f, ok := new(big.Float).SetString(string(t))
		if !ok || f.IsInf() {
			return 0, "OverflowError"
		}
		n, _ := f.Int(nil)
		return saturate(n), ""
	case float64:
		if math.IsNaN(t) {
			return 0, valueError
		}
		if math.IsInf(t, 0) {
			return 0, "OverflowError"
		}
		n, _ := big.NewFloat(t).Int(nil)
		return saturate(n), ""
	case string:
		n, ok := py.Int(t)
		if !ok {
			return 0, valueError
		}
		return saturate(n), ""
	}
	return 0, "TypeError"
}

func saturate(n *big.Int) int64 {
	switch {
	case n.IsInt64():
		return n.Int64()
	case n.Sign() > 0:
		return math.MaxInt64
	}
	return math.MinInt64
}

// Python exception names the launcher may be shown.
const (
	connectError = "ConnectError"
	valueError   = "ValueError"
)
