// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: GPL-2.0-or-later

package site

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql/driver"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/go-sql-driver/mysql"

	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/config"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/fakehttp"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/fakesql"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/soap"
)

// The admin API's tests, ported from web/tests/test_admin.py, test_accounts.py, test_settings.py and
// test_bots_model.py. They run without MySQL, SOAP, Kubernetes or Ollama: the database is fakesql answering the real
// queries, the console and both APIs are fakes, and nothing reaches the network.

var (
	adminToken   = strings.Repeat("A", 64)
	playerToken  = strings.Repeat("B", 64)
	expiredToken = strings.Repeat("C", 64)
)

func hashed(token string) string {
	sum := sha256.Sum256([]byte(token))
	return strings.ToUpper(hex.EncodeToString(sum[:]))
}

type gameRow struct {
	username string
	id       int64
	security int64
}

// world is the website with its admin API on fakes: the tables the queries read, the console, Kubernetes and Ollama.
type world struct {
	dbDown     error
	s          *Site
	db         *fakesql.DB
	logs       *bytes.Buffer
	soap       *fakeConsole
	answers    func(query string, args []driver.Value) (fakesql.Answer, bool)
	tokens     map[string]tokenRow
	battleTags map[int64]string
	games      map[int64][]gameRow
	players    []string
	bots       int64
	mu         sync.Mutex
}

type tokenRow struct {
	email   string
	bnet    int64
	expired bool // in the table, past its expiry: only a query without the expiry filter finds it
}

// fakeConsole is the worldserver's console: it records the commands and answers by prefix.
type fakeConsole struct {
	answers map[string]any // prefix -> string or error
	sent    []string
	mu      sync.Mutex
}

func (c *fakeConsole) run(_ context.Context, command string) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.sent = append(c.sent, command)
	for prefix, answer := range c.answers {
		if strings.HasPrefix(command, prefix) {
			if err, ok := answer.(error); ok {
				return "", err
			}
			return answer.(string), nil //nolint:forcetypeassert // a test's own answers
		}
	}
	return "", nil
}

func (c *fakeConsole) commands() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string{}, c.sent...)
}

func newWorld(t *testing.T) *world {
	t.Helper()
	t.Setenv("KUBERNETES_SERVICE_HOST", "")
	for _, k := range []string{"REALM_NAMESPACE", "BOTS_NAMESPACE", "OLLAMA_URL", "BOT_BRIDGE_URL", "BOT_BRIDGE_MODEL", "BOT_BRIDGE"} {
		t.Setenv(k, "")
	}
	w := &world{
		tokens: map[string]tokenRow{
			hashed(adminToken):   {bnet: 1, email: "ADMIN@EXAMPLE.COM"},
			hashed(playerToken):  {bnet: 7, email: "PLAYER@EXAMPLE.COM"},
			hashed(expiredToken): {bnet: 1, email: "ADMIN@EXAMPLE.COM", expired: true},
		},
		battleTags: map[int64]string{7: "Arthas#4821"},
		games: map[int64][]gameRow{
			1: {{id: 2, username: "1#1", security: 3}},
			7: {{id: 9, username: "7#1", security: 0}},
		},
		players: []string{},
		soap:    &fakeConsole{answers: map[string]any{}},
		logs:    &bytes.Buffer{},
	}
	w.db = &fakesql.DB{Answer: w.answer}
	w.s = testSite(t, func(c *config.Config) {
		c.WorldHost, c.BNetHost, c.BNetPort, c.AuthFailuresPerHour = "worldserver", "bnetserver", 1119, 10
		c.WorldWorkload, c.RealmEnvConfigMap, c.RealmOverridesConfigMap = "worldserver", "forever-env", "overrides"
	})
	w.s.WorldOnline = func(context.Context) bool { return true }
	w.s.Admin.DB = w.db.Open()
	w.s.Admin.SOAP = w.soap.run
	w.s.Admin.PortOpen = func(context.Context, string, int) bool { return true }
	w.s.Admin.SADir = t.TempDir()
	w.s.Admin.KubeHTTP = fakehttp.Client(func(r *http.Request) *http.Response {
		t.Errorf("unexpected Kubernetes call %s %s", r.Method, r.URL.Path)
		return fakehttp.Text(http.StatusInternalServerError, "")
	})
	w.s.Admin.OllamaHTTP = fakehttp.Client(func(r *http.Request) *http.Response {
		t.Errorf("unexpected Ollama call %s %s", r.Method, r.URL.Path)
		return fakehttp.Text(http.StatusInternalServerError, "")
	})
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(lockedWriter{w}, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() {
		w.s.Admin.Wait()
		slog.SetDefault(previous)
	})
	return w
}

type lockedWriter struct{ w *world }

func (l lockedWriter) Write(p []byte) (int, error) {
	l.w.mu.Lock()
	defer l.w.mu.Unlock()
	return l.w.logs.Write(p)
}

func (w *world) logText() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.logs.String()
}

func rows(cols int, values ...[]driver.Value) fakesql.Answer {
	names := make([]string, cols)
	for i := range names {
		names[i] = string(rune('a' + i))
	}
	return fakesql.Answer{Columns: names, Rows: values}
}

var errNoSuchTable = &mysql.MySQLError{Number: 1146, Message: "Table 'characters.playerbot_v2_account' doesn't exist"}

// answer is the database: the tables the admin API's queries read.
func (w *world) answer(query string, args []driver.Value) fakesql.Answer {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.dbDown != nil {
		return fakesql.Answer{Err: w.dbDown}
	}
	if w.answers != nil {
		if a, ok := w.answers(query, args); ok {
			return a
		}
	}
	switch {
	case strings.Contains(query, "FROM auth.battlenet_launcher_tokens"):
		h, _ := args[0].(string)
		if row, ok := w.tokens[h]; ok && (!row.expired || !strings.Contains(query, "t.expires > UNIX_TIMESTAMP()")) {
			return rows(3, []driver.Value{row.bnet, row.email, h})
		}
		return rows(3)
	case strings.Contains(query, "COALESCE(MAX(aa.SecurityLevel), 0) FROM auth.account a"):
		if !strings.Contains(query, "aa.RealmID = -1") {
			return fakesql.Answer{Err: errors.New("the level must be the one on every realm")}
		}
		bnet, _ := args[0].(int64)
		var out [][]driver.Value
		for _, g := range w.games[bnet] {
			out = append(out, []driver.Value{g.id, g.username, g.security})
		}
		return rows(3, out...)
	case strings.HasPrefix(query, "SELECT battle_tag FROM auth.battlenet_accounts"):
		bnet, _ := args[0].(int64)
		if tag, ok := w.battleTags[bnet]; ok {
			return rows(1, []driver.Value{tag})
		}
		return rows(1, []driver.Value{nil})
	case strings.HasPrefix(query, "SELECT COUNT(*) FROM characters.characters"):
		return rows(1, []driver.Value{int64(len(w.players)) + w.bots})
	case strings.HasPrefix(query, "SELECT c.name FROM characters.characters"):
		var out [][]driver.Value
		for _, p := range w.players {
			out = append(out, []driver.Value{p})
		}
		return rows(1, out...)
	case strings.HasPrefix(query, "SELECT name FROM auth.realmlist"):
		return rows(1, []driver.Value{"Forever"})
	}
	return fakesql.Answer{Err: errors.New("unexpected query: " + query)}
}

func auth(token string) map[string]string {
	return map[string]string{"Authorization": "Bearer " + token}
}

// call sends a request with a JSON body (nil: none).
func (w *world) call(method, target string, body any, headers map[string]string) answer {
	var reader io.Reader
	if body != nil {
		var data []byte
		if s, ok := body.(string); ok {
			data = []byte(s)
		} else {
			var err error
			if data, err = json.Marshal(body); err != nil {
				panic(err)
			}
		}
		reader = bytes.NewReader(data)
	}
	return w.s.do(method, target, reader, headers)
}

func (w *world) get(target string, headers map[string]string) answer {
	return w.call(http.MethodGet, target, nil, headers)
}

// jsonOf decodes a JSON text for comparing.
func jsonOf(t *testing.T, text string) any {
	t.Helper()
	var v any
	if err := json.Unmarshal([]byte(text), &v); err != nil {
		t.Fatalf("not JSON %q: %v", text, err)
	}
	return v
}

// expect checks an answer's status and JSON body.
func expect(t *testing.T, a answer, status int, body string) {
	t.Helper()
	if a.code != status {
		t.Errorf("status %d, want %d (%s)", a.code, status, a.body)
		return
	}
	if body != "" && !reflect.DeepEqual(jsonOf(t, a.body), jsonOf(t, body)) {
		t.Errorf("body %s\nwant %s", a.body, body)
	}
}

// field is one value of a JSON answer, along a path of keys and indexes.
func field(t *testing.T, a answer, path ...any) any {
	t.Helper()
	v := jsonOf(t, a.body)
	for _, p := range path {
		switch k := p.(type) {
		case string:
			m, _ := v.(map[string]any)
			v = m[k]
		case int:
			l, _ := v.([]any)
			if k >= len(l) {
				return nil
			}
			v = l[k]
		}
	}
	return v
}

func soapError(msg string) error { return &soap.Error{Msg: msg} }

// fakeAPI answers requests from a function and records them: Kubernetes or Ollama.
type fakeAPI struct {
	answer func(method, path string, query map[string]string, body any) *http.Response
	calls  []apiCall
	mu     sync.Mutex
}

type apiCall struct {
	body        any
	query       map[string]string
	method      string
	path        string
	contentType string
}

func (f *fakeAPI) client() *http.Client {
	return fakehttp.Client(func(r *http.Request) *http.Response {
		var body any
		if r.Body != nil {
			data, _ := io.ReadAll(r.Body)
			if len(data) > 0 {
				if err := json.Unmarshal(data, &body); err != nil {
					panic(err)
				}
			}
		}
		query := map[string]string{}
		for k, v := range r.URL.Query() {
			query[k] = v[0]
		}
		f.mu.Lock()
		f.calls = append(f.calls, apiCall{
			method: r.Method, path: r.URL.Path, contentType: r.Header.Get("Content-Type"), body: body, query: query,
		})
		f.mu.Unlock()
		return f.answer(r.Method, r.URL.Path, query, body)
	})
}

func (f *fakeAPI) all() []apiCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]apiCall{}, f.calls...)
}

// patches is the PATCH calls: path and body.
func (f *fakeAPI) patches() [][2]any {
	var out [][2]any
	for _, c := range f.all() {
		if c.method == http.MethodPatch {
			out = append(out, [2]any{c.path, c.body})
		}
	}
	return out
}

func jsonResp(status int, v any) *http.Response { return fakehttp.JSON(status, v) }

// obj is a JSON object for comparing with a decoded body.
func obj(text string) any {
	var v any
	if err := json.Unmarshal([]byte(text), &v); err != nil {
		panic(err)
	}
	return v
}
