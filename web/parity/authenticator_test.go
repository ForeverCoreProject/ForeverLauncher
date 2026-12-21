// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: GPL-2.0-or-later

//go:build parity

package parity

import (
	"bytes"
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// `forever-web authenticator` against the script it replaces: ForeverDeploy's authenticator.Remote, run by the
// website's Python as `python -c Remote` in the pod. The script is read from a ForeverDeploy checkout, never copied
// here:
//
//	PARITY_FOREVERDEPLOY=/path/to/ForeverDeploy PARITY_PYTHON=... go test -tags parity -run Authenticator ./web/parity
//
// Each side gets its own fake MySQL answering the same way; the line printed, whether it failed, and the statements
// it ran are compared.

// remoteScript is the Remote constant of ForeverDeploy's internal/authenticator.
func remoteScript(t *testing.T, checkout string) string {
	t.Helper()
	path := filepath.Join(checkout, "internal", "authenticator", "authenticator.go")
	f, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, decl := range f.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.CONST {
			continue
		}
		for _, spec := range gen.Specs {
			v, _ := spec.(*ast.ValueSpec)
			if v == nil || len(v.Names) != 1 || v.Names[0].Name != "Remote" || len(v.Values) != 1 {
				continue
			}
			lit, _ := v.Values[0].(*ast.BasicLit)
			if lit == nil {
				t.Fatalf("%s: Remote is not a literal", path)
			}
			s, err := strconv.Unquote(lit.Value)
			if err != nil {
				t.Fatal(err)
			}
			return s
		}
	}
	t.Fatalf("%s has no Remote", path)
	return ""
}

func authenticatorDB(sql string) sqlAnswer {
	cols := []string{"id", "has", "level"}
	switch {
	case strings.HasPrefix(sql, "SELECT b.id"):
		_, after, _ := strings.Cut(sql, "b.email = ")
		switch email := literal.FindStringSubmatch(after); {
		case strings.Contains(sql, "b.email = 7 "):
			return sqlAnswer{columns: cols, rows: [][]any{{int64(70), int64(0), int64(0)}}}
		case email == nil:
			return sqlAnswer{columns: cols}
		case email[1] == "ADMIN@EXAMPLE.COM":
			return sqlAnswer{columns: cols, rows: [][]any{{int64(1), int64(0), int64(3)}}}
		case email[1] == "RACE@EXAMPLE.COM":
			return sqlAnswer{columns: cols, rows: [][]any{{int64(4), int64(0), int64(3)}}}
		case email[1] == "PLAYER@EXAMPLE.COM":
			return sqlAnswer{columns: cols, rows: [][]any{{int64(2), int64(0), int64(2)}}}
		case email[1] == "HAS@EXAMPLE.COM":
			return sqlAnswer{columns: cols, rows: [][]any{{int64(3), int64(1), int64(3)}}}
		}
		return sqlAnswer{columns: cols}
	case strings.HasPrefix(sql, "UPDATE"):
		// RACE's authenticator was saved by someone else between the check and the update
		return sqlAnswer{
			unchanged: strings.HasSuffix(sql, "WHERE id = 4 AND (authenticator_secret IS NULL OR authenticator_secret = '')"),
		}
	}
	return sqlAnswer{}
}

func TestAuthenticatorParity(t *testing.T) {
	python, checkout := os.Getenv("PARITY_PYTHON"), os.Getenv("PARITY_FOREVERDEPLOY")
	if python == "" || checkout == "" {
		t.Skip("PARITY_PYTHON or PARITY_FOREVERDEPLOY is not set")
	}
	script := remoteScript(t, checkout)
	bin := filepath.Join(t.TempDir(), "forever-web")
	build := exec.Command("go", "build", "-o", bin, "./cmd/forever-web")
	build.Dir = ".."
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	base := fixtures(t)
	run := func(args []string, question string) (out string, failed bool, sql string) {
		db := newFakeMySQL(t, authenticatorDB)
		host, port, _ := net.SplitHostPort(db.addr)
		env := []string{"DB_HOST=" + host, "DB_PORT=" + port}
		for _, e := range base {
			if !strings.HasPrefix(e, "DB_HOST=") && !strings.HasPrefix(e, "DB_PORT=") {
				env = append(env, e)
			}
		}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, args[0], args[1:]...) //nolint:gosec // the harness's own programs
		cmd.Dir, cmd.Env, cmd.Stdin = "..", env, strings.NewReader(question)
		var stdout, stderr bytes.Buffer
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		err := cmd.Run()
		var exit *exec.ExitError
		if err != nil && !errors.As(err, &exit) {
			t.Fatal(err)
		}
		var ran []string
		for _, q := range db.take() {
			// pymysql sets the character set and commits with statements; the Go driver in its handshake, and
			// autocommit (on for both) makes the COMMIT a no-op
			if q != "SET NAMES utf8mb4" && q != "COMMIT" {
				ran = append(ran, q)
			}
		}
		return stdout.String(), err != nil, strings.Join(ran, "\n")
	}
	same := 0
	questions := []string{
		`{"email": "ADMIN@EXAMPLE.COM"}`,
		`{"email": "PLAYER@EXAMPLE.COM"}`,
		`{"email": "HAS@EXAMPLE.COM"}`,
		`{"email": "NOBODY@EXAMPLE.COM"}`,
		`{"email": "o'brien\\\"@example.com\n"}`,
		`{"email": "ADMIN@EXAMPLE.COM", "secret": "JBSWY3DPEHPK3PXP"}`,
		`{"email": "RACE@EXAMPLE.COM", "secret": "JBSWY3DPEHPK3PXP"}`,
		`{"email": "PLAYER@EXAMPLE.COM", "secret": "JBSWY3DPEHPK3PXP"}`,
		`{"email": "HAS@EXAMPLE.COM", "secret": "JBSWY3DPEHPK3PXP"}`,
		`{"email": "ADMIN@EXAMPLE.COM", "secret": ""}`,
		`{"email": "ADMIN@EXAMPLE.COM", "secret": null}`,
		`{"email": "ADMIN@EXAMPLE.COM", "secret": 0}`,
		`{"email": 7}`,
		`{"email": "ADMIN@EXAMPLE.COM", "extra": [1]}`,
		`{"secret": "x"}`,
		`nope`,
		`[]`,
		``,
	}
	for _, q := range questions {
		a, aFailed, aSQL := run([]string{python, "-c", script}, q)
		b, bFailed, bSQL := run([]string{bin, "authenticator"}, q)
		switch {
		case a != b || aFailed != bFailed:
			t.Errorf("%s:\n  python %q (failed %v)\n  go     %q (failed %v)", q, a, aFailed, b, bFailed)
		case aSQL != bSQL:
			t.Errorf("%s: statements\n  python %s\n  go     %s", q, aSQL, bSQL)
		default:
			same++
			if testing.Verbose() {
				t.Logf("%-70s %q failed=%v", q, a, aFailed)
			}
		}
	}
	t.Logf("%d of %d questions answered identically, with the same statements", same, len(questions))
}
