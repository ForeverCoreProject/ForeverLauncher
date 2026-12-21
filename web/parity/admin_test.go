// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: GPL-2.0-or-later

//go:build parity

package parity

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
)

// The admin API (/api/admin/*, /api/account/me) answered by both websites, each with its own fake MySQL (speaking
// the wire protocol, so pymysql and the Go driver both reach it) and its own fake Ollama, both answering the same
// way, and one fake SOAP. Beside each answer, the statements each side ran and the calls each made to Ollama are
// compared too. Kubernetes cannot be faked for the Python side (its API address is fixed), so this is the compose
// mode: every orchestrator action is a 501 on both.

var (
	adminToken   = strings.Repeat("A", 64)
	playerToken  = strings.Repeat("B", 64)
	expiredToken = strings.Repeat("C", 64)
)

func hashOf(token string) string {
	sum := sha256.Sum256([]byte(token))
	return strings.ToUpper(hex.EncodeToString(sum[:]))
}

var literal = regexp.MustCompile(`'((?:[^'\\]|\\.)*)'`)

// adminDB answers the statements of the admin API and the website's start.
func adminDB(sql string) sqlAnswer {
	rows := func(columns []string, rows ...[]any) sqlAnswer { return sqlAnswer{columns: columns, rows: rows} }
	number := func(after string) int64 {
		i := strings.Index(sql, after)
		if i < 0 {
			return -1
		}
		var n int64
		_, _ = fmt.Sscan(sql[i+len(after):], &n)
		return n
	}
	firstLiteral := func() string {
		if m := literal.FindStringSubmatch(sql); m != nil {
			return m[1]
		}
		return ""
	}
	switch {
	case strings.Contains(sql, "FROM auth.battlenet_launcher_tokens"):
		cols := []string{"account_id", "email", "token_hash"}
		filtered := strings.Contains(sql, "t.expires > UNIX_TIMESTAMP()")
		switch h := firstLiteral(); {
		case h == hashOf(adminToken):
			return rows(cols, []any{int64(1), "ADMIN@EXAMPLE.COM", h})
		case h == hashOf(playerToken):
			return rows(cols, []any{int64(7), "PLAYER@EXAMPLE.COM", h})
		case h == hashOf(expiredToken) && !filtered:
			return rows(cols, []any{int64(1), "ADMIN@EXAMPLE.COM", h})
		}
		return rows(cols)
	case strings.Contains(sql, "COALESCE(MAX(aa.SecurityLevel), 0) FROM auth.account a"):
		cols := []string{"id", "username", "level"}
		switch number("a.battlenet_account = ") {
		case 1:
			return rows(cols, []any{int64(2), "1#1", int64(3)}, []any{int64(3), "1#2", int64(0)})
		case 7:
			return rows(cols, []any{int64(9), "7#1", int64(1)})
		}
		return rows(cols)
	case strings.HasPrefix(sql, "SELECT battle_tag FROM auth.battlenet_accounts WHERE id = "):
		if number("id = ") == 7 {
			return rows([]string{"battle_tag"}, []any{"Arthas#4821"})
		}
		return rows([]string{"battle_tag"}, []any{nil})
	case strings.HasPrefix(sql, "SELECT COUNT(*) FROM characters.characters WHERE online = 1"):
		return rows([]string{"COUNT(*)"}, []any{int64(5)})
	case strings.Contains(sql, "playerbot_v2_account"):
		return sqlAnswer{err: &sqlError{"Table 'characters.playerbot_v2_account' doesn't exist", 1146}}
	case strings.HasPrefix(sql, "SELECT c.name FROM characters.characters"):
		return rows([]string{"name"}, []any{"Arthas"}, []any{"Jaina"})
	case strings.HasPrefix(sql, "SELECT name FROM auth.realmlist ORDER BY id LIMIT 1"):
		return rows([]string{"name"}, []any{"Forever"})
	case strings.Contains(sql, "FROM auth.battlenet_accounts ba LEFT JOIN"):
		return rows([]string{"id", "email", "battle_tag", "level"},
			[]any{int64(7), "PLAYER@EXAMPLE.COM", "Arthas#4821", int64(1)},
			[]any{int64(8), "JAINA@EXAMPLE.COM", nil, int64(0)})
	case strings.HasPrefix(sql, "SELECT a.battlenet_account, a.id, a.username, aa.RealmID, aa.SecurityLevel"):
		return rows([]string{"battlenet_account", "id", "username", "RealmID", "SecurityLevel"},
			[]any{int64(7), int64(9), "7#1", int64(-1), int64(1)},
			[]any{int64(7), int64(10), "7#2", int64(74), int64(2)},
			[]any{int64(8), int64(11), "8#1", nil, nil})
	case sql == "SELECT id, name FROM auth.realmlist ORDER BY id":
		return rows([]string{"id", "name"}, []any{int64(70), "Forever"}, []any{int64(74), "PTR"})
	case strings.HasPrefix(sql, "SELECT username, battlenet_account FROM auth.account WHERE id = "):
		cols := []string{"username", "battlenet_account"}
		switch number("id = ") {
		case 9:
			return rows(cols, []any{"7#1", int64(7)})
		case 2:
			return rows(cols, []any{"1#1", int64(1)})
		case 5:
			return rows(cols, []any{"LEGACY", int64(0)})
		}
		return rows(cols)
	case strings.HasPrefix(sql, "SELECT id FROM auth.account WHERE username = "):
		return rows([]string{"id"}, []any{int64(99)})
	case strings.HasPrefix(sql, "SELECT"):
		return sqlAnswer{err: &sqlError{"the parity fake does not know: " + sql, 1064}}
	}
	return sqlAnswer{}
}

// adminSOAP answers the admin API's console commands.
func adminSOAP(t *testing.T) *httptest.Server {
	t.Helper()
	command := regexp.MustCompile(`<command>(.*)</command>`)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		m := command.FindSubmatch(data)
		if m == nil {
			w.WriteHeader(400)
			return
		}
		cmd := string(m[1])
		fault := func(msg string) {
			w.WriteHeader(500)
			fmt.Fprintf(w, `<SOAP-ENV:Envelope><SOAP-ENV:Body><SOAP-ENV:Fault><faultcode>SOAP-ENV:Client</faultcode>`+
				`<faultstring>%s</faultstring></SOAP-ENV:Fault></SOAP-ENV:Body></SOAP-ENV:Envelope>`, msg)
		}
		result := func(msg string) {
			fmt.Fprintf(w, `<SOAP-ENV:Envelope><SOAP-ENV:Body><ns1:executeCommandResponse><result>%s</result>`+
				`</ns1:executeCommandResponse></SOAP-ENV:Body></SOAP-ENV:Envelope>`, msg)
		}
		fields := strings.Fields(cmd)
		switch {
		case strings.HasPrefix(cmd, "bnetaccount create exists"):
			fault("Account with this name already exist!")
		case strings.HasPrefix(cmd, "bnetaccount create odd"):
			result("Account created, somehow")
		case strings.HasPrefix(cmd, "bnetaccount create"):
			result("Battle.net account created: " + strings.ToUpper(fields[2]) + " with game account 42#1&#xD;\n")
		case strings.HasPrefix(cmd, "account set gmlevel 7#1 3"):
			fault("Your security level is too low")
		case strings.HasPrefix(cmd, "account set gmlevel"):
			result("Security level of account " + fields[3] + " changed to " + fields[4])
		case cmd == "server info":
			result("Uptime: 1 hour &amp; 2 minutes")
		case strings.HasPrefix(cmd, "account set password"):
			result("The password was changed")
		default:
			fault("There is no such command")
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// fakeOllama is the cluster's Ollama: two models installed, pulls streamed line by line.
type fakeOllama struct {
	srv    *httptest.Server
	models []string
	calls  []string
	mu     sync.Mutex
}

func newOllama(t *testing.T) *fakeOllama {
	t.Helper()
	o := &fakeOllama{models: []string{"llama3.2:3b", "qwen2.5:0.5b", "library/foo:1"}}
	o.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(data, &body)
		canonical, _ := json.Marshal(body)
		o.mu.Lock()
		o.calls = append(o.calls, r.Method+" "+r.URL.Path+" "+string(canonical))
		o.mu.Unlock()
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		model, _ := body["model"].(string)
		switch {
		case r.URL.Path == "/api/tags":
			o.mu.Lock()
			var list []string
			for i, m := range o.models {
				list = append(list, fmt.Sprintf(`{"name": %q, "model": %q, "modified_at": "2026-12-0%dT08:00:00Z", "size": %d, `+
					`"digest": "d%d", "details": {"format": "gguf"}}`, m, m, i+1, 1000000*(i+1), i))
			}
			o.mu.Unlock()
			fmt.Fprintf(w, `{"models": [%s]}`, strings.Join(list, ", "))
		case r.URL.Path == "/api/version":
			fmt.Fprint(w, `{"version": "0.40.18"}`)
		case r.URL.Path == "/api/delete":
			o.mu.Lock()
			defer o.mu.Unlock()
			for i, m := range o.models {
				if m == model {
					o.models = append(o.models[:i], o.models[i+1:]...)
					return
				}
			}
			w.WriteHeader(404)
			fmt.Fprintf(w, `{"error": "model '%s' not found"}`, model)
		case r.URL.Path == "/api/pull":
			if model == "missing:1" {
				w.WriteHeader(500)
				fmt.Fprint(w, `{"error": "pull model manifest: file does not exist"}`)
				return
			}
			flusher, _ := w.(http.Flusher)
			lines := []string{
				`{"status": "pulling manifest"}`,
				`{"status": "pulling 6a07", "digest": "sha256:6a07", "total": 1000, "completed": 400}`,
				`{"status": "pulling 6a07", "digest": "sha256:6a07", "total": 1000, "completed": 1000}`,
				`{"status": "verifying sha256 digest"}`, `{"status": "success"}`,
			}
			if model == "broken:1" {
				lines = []string{`{"status": "pulling manifest"}`, `{"error": "max retries exceeded"}`}
			}
			for _, line := range lines {
				fmt.Fprint(w, line+"\r\n")
				if flusher != nil {
					flusher.Flush()
				}
			}
			if model == "qwen2.5:1.5b" {
				o.mu.Lock()
				o.models = append(o.models, model)
				o.mu.Unlock()
			}
		default:
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(o.srv.Close)
	return o
}

func (o *fakeOllama) take() []string {
	o.mu.Lock()
	defer o.mu.Unlock()
	out := o.calls
	o.calls = nil
	return out
}

// side is one website with its own database and Ollama.
type side struct {
	*server
	db     *fakeMySQL
	ollama *fakeOllama
}

func adminServers(t *testing.T) (py, golang side) {
	t.Helper()
	python := os.Getenv("PARITY_PYTHON")
	if python == "" {
		t.Skip("PARITY_PYTHON is not set")
	}
	bin := filepath.Join(t.TempDir(), "forever-web")
	build := exec.Command("go", "build", "-o", bin, "./cmd/forever-web")
	build.Dir = ".."
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	soap := adminSOAP(t)
	_, bnetPort, _ := net.SplitHostPort(closedPort(t))
	base := fixtures(t)
	env := func(db *fakeMySQL, ollama *fakeOllama) []string {
		host, port, _ := net.SplitHostPort(db.addr)
		replaced := map[string]string{
			"DB_HOST": host, "DB_PORT": port, "SOAP_URL": soap.URL + "/", "OLLAMA_URL": ollama.srv.URL,
			"BOT_BRIDGE_URL": "http://bot-chat:11434/v1", "BOT_BRIDGE_MODEL": "llama3.2:3b", "BOT_BRIDGE": "1",
			"BNET_HOST": "127.0.0.1", "BNET_PORT": bnetPort, "ADMIN_AUTH_FAILURES_PER_IP_PER_HOUR": "4",
		}
		var out []string
		for _, e := range base {
			if k, _, _ := strings.Cut(e, "="); replaced[k] == "" {
				out = append(out, e)
			}
		}
		for k, v := range replaced {
			out = append(out, k+"="+v)
		}
		return out
	}
	py = side{db: newFakeMySQL(t, adminDB), ollama: newOllama(t)}
	golang = side{db: newFakeMySQL(t, adminDB), ollama: newOllama(t)}
	pyAddr, goAddr := freeAddr(t), freeAddr(t)
	pyHost, pyPort, _ := net.SplitHostPort(pyAddr)
	py.server = start(t, "python", env(py.db, py.ollama), python, "-m", "uvicorn", "app.main:app",
		"--host", pyHost, "--port", pyPort, "--no-proxy-headers", "--no-access-log")
	golang.server = start(t, "go", env(golang.db, golang.ollama), bin, "-addr", goAddr, "-static", "app/static")
	py.waitUp(t, pyAddr)
	golang.waitUp(t, goAddr)
	return py, golang
}

// bootstrapped waits for the SOAP account's set-up at start and returns its statements.
func bootstrapped(t *testing.T, s side) []string {
	t.Helper()
	var all []string
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		all = append(all, s.db.take()...)
		for _, q := range all {
			if strings.HasPrefix(q, "INSERT INTO auth.account_access") {
				return all
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("no start-up statements:\n%s", s.log)
	return nil
}

var (
	// the SOAP account's salt and verifier are random on each start
	srp = regexp.MustCompile(`salt = (?:_binary)?'(?:[^'\\]|\\.)*', verifier = (?:_binary)?'(?:[^'\\]|\\.)*'`)
	// a pull's start time is the clock's
	started = regexp.MustCompile(`"started":"[^"]*"`)
)

func statements(qs []string) string {
	out := make([]string, 0, len(qs))
	for _, q := range qs {
		// pymysql sets the connection's character set with a statement, the Go driver in its handshake
		if q == "SET NAMES utf8mb4" {
			continue
		}
		out = append(out, srp.ReplaceAllString(q, "salt = <random>, verifier = <random>"))
	}
	// a request may run its statements concurrently (the account search does): compared as a set
	sort.Strings(out)
	return strings.Join(out, "\n")
}

// adminCase is a request, and, for one whose answer comes later, what its answer must contain before it counts.
type adminCase struct {
	request
	until string
}

func adminCases() []adminCase {
	bearer := func(token string) [2]string { return [2]string{"Authorization", "Bearer " + token} }
	from := func(ip string) [2]string { return [2]string{"X-Forwarded-For", ip} }
	jsonType := [2]string{"Content-Type", "application/json"}
	as := func(method, target, body, ip string, headers ...[2]string) adminCase {
		h := append([][2]string{from(ip)}, headers...)
		if body != "" {
			h = append(h, jsonType)
		}
		return adminCase{request: request{method: method, target: target, headers: h, body: body}}
	}
	admin := func(method, target, body string) adminCase {
		return as(method, target, body, "198.51.100.1", bearer(adminToken))
	}
	named := func(name string, c adminCase) adminCase {
		c.name = name
		return c
	}
	out := []adminCase{
		// who may: each refusal from its own address, so the per-address block only counts where a case means it to
		named("no token", as("GET", "/api/admin/me", "", "203.0.113.1")),
		named("short token", as("GET", "/api/admin/me", "", "203.0.113.2", bearer("short"))),
		named(
			"basic scheme",
			as("GET", "/api/admin/me", "", "203.0.113.3", [2]string{"Authorization", "Basic " + adminToken}),
		),
		named("not hex", as("GET", "/api/admin/me", "", "203.0.113.4", bearer(strings.Repeat("G", 64)))),
		named("expired", as("GET", "/api/admin/me", "", "203.0.113.5", bearer(expiredToken))),
		named("65 digits", as("GET", "/api/admin/me", "", "203.0.113.6", bearer(adminToken+"0"))),
		named("lowercase token", as("GET", "/api/admin/me", "", "203.0.113.7", bearer(strings.ToLower(adminToken)))),
		named("not an admin", as("GET", "/api/admin/me", "", "203.0.113.8", bearer(playerToken))),
		named("admin", admin("GET", "/api/admin/me", "")),
		named("scheme in any case, token stripped as Python strips",
			as("GET", "/api/admin/me", "", "198.51.100.2", [2]string{"Authorization", "bEARER  \xa0\x85" + adminToken})),
		named("no scheme", as("GET", "/api/admin/me", "", "203.0.113.9", [2]string{"Authorization", adminToken})),
		named("player's battle tag", as("GET", "/api/account/me", "", "198.51.100.3", bearer(playerToken))),
		named("admin's empty battle tag", admin("GET", "/api/account/me", "")),
		named("account/me without a token", as("GET", "/api/account/me", "", "203.0.113.10")),
		named("POST to a GET", admin("POST", "/api/admin/me", "")),
		named("trailing slash", admin("GET", "/api/admin/me/", "")),
	}
	// the block: four refusals from one address, then even the admin's good token is refused there, not elsewhere
	for range 4 {
		out = append(
			out,
			named("refused toward the block", as("GET", "/api/admin/status", "", "203.0.113.99", bearer(expiredToken))),
		)
	}
	out = append(out,
		named("blocked", as("GET", "/api/admin/me", "", "203.0.113.99", bearer(adminToken))),
		named("blocked, account/me too", as("GET", "/api/account/me", "", "203.0.113.99", bearer(playerToken))),
		named("not blocked elsewhere", as("GET", "/api/admin/me", "", "203.0.113.98", bearer(adminToken))),

		admin("GET", "/api/admin/status", ""),
		// server actions: refused before or at the orchestrator
		admin("POST", "/api/admin/server", `{"action": "restart", "component": "all"}`),
		admin("POST", "/api/admin/server", `{"action": "stop", "component": "worldserver", "force": true}`),
		admin("POST", "/api/admin/server", `{"action": "reboot", "component": "all"}`),
		admin("POST", "/api/admin/server", `{"action": "stop", "component": "mysql"}`),
		admin("POST", "/api/admin/server", `{"action": "stop", "component": "all", "force": "yes"}`),
		admin("POST", "/api/admin/server", `[]`),
		admin("POST", "/api/admin/server", `nope`),
		admin("POST", "/api/admin/server", ""),
		admin("POST", "/api/admin/server", "\xff\xfe{\x00}\x00"),
		admin("POST", "/api/admin/server", "\xff"),
		admin("POST", "/api/admin/server", `{"action": "stop", "action": "start", "component": "bnetserver"}`),
		admin("POST", "/api/admin/server", `{"action": NaN}`),

		// accounts
		admin("POST", "/api/admin/accounts", `{"email": "new@example.com", "password": "Secret-pass1", "security": 2}`),
		admin("POST", "/api/admin/accounts", `{"email": "new@example.com", "password": "Secret-pass1"}`),
		admin("POST", "/api/admin/accounts", `{"email": "exists@example.com", "password": "Secret-pass1"}`),
		admin("POST", "/api/admin/accounts", `{"email": "odd@example.com", "password": "Secret-pass1"}`),
		admin("POST", "/api/admin/accounts", `{"email": "nope", "password": "Secret-pass1"}`),
		admin("POST", "/api/admin/accounts", `{"email": "a@b.co", "password": "short"}`),
		admin("POST", "/api/admin/accounts", `{"email": "a@b.co", "password": "Secret-pass1\n"}`),
		admin("POST", "/api/admin/accounts", `{"email": "a@b.co", "password": "Secret-pass1", "security": 4}`),
		admin("POST", "/api/admin/accounts", `{"email": "a@b.co", "password": "Secret-pass1", "security": true}`),
		admin("POST", "/api/admin/accounts", `{"email": "a@b.co", "password": "Secret-pass1", "security": 1.0}`),
		admin("POST", "/api/admin/accounts", `{"email": "a@b.co", "password": "Secret-pass1", "security": 3}`),

		// console
		admin("POST", "/api/admin/console", `{"command": "server info"}`),
		admin("POST", "/api/admin/console", `{"command": "  server info  "}`),
		admin("POST", "/api/admin/console", `{"command": "nonsense"}`),
		admin("POST", "/api/admin/console", `{"command": "account set password 5#1 Hunter22 Hunter22"}`),
		admin("POST", "/api/admin/console", `{"command": "   "}`),
		admin("POST", "/api/admin/console", `{"command": 7}`),
		admin("POST", "/api/admin/console", `{"command": "`+strings.Repeat("x", 1001)+`"}`),
		admin("POST", "/api/admin/console", `{}`),

		// account search and levels
		admin("GET", "/api/admin/accounts?q=+arthas+", ""),
		admin("GET", "/api/admin/accounts", ""),
		admin("GET", "/api/admin/accounts?q=50%25_a%5Cb", ""),
		admin("GET", "/api/admin/accounts?q=a&q=b", ""),
		admin("GET", "/api/admin/accounts?q="+strings.Repeat("a", 101), ""),
		admin("GET", "/api/admin/accounts?q="+strings.Repeat("%C3%A9", 100), ""),
		admin("GET", "/api/admin/accounts?q=%FF", ""),
		admin("PUT", "/api/admin/accounts/9/level", `{"security": 2, "realm": -1}`),
		admin("PUT", "/api/admin/accounts/9/level", `{"security": 2, "realm": 74}`),
		admin("PUT", "/api/admin/accounts/9/level", `{"security": 3, "realm": -1}`),
		admin("PUT", "/api/admin/accounts/9/level", `{"security": 2, "realm": 99}`),
		admin("PUT", "/api/admin/accounts/9/level", `{"security": 2, "realm": "-1"}`),
		admin("PUT", "/api/admin/accounts/9/level", `{"security": true, "realm": -1}`),
		admin("PUT", "/api/admin/accounts/9/level", `{"security": 2}`),
		admin("PUT", "/api/admin/accounts/2/level", `{"security": 0, "realm": -1}`),
		admin("PUT", "/api/admin/accounts/404/level", `{"security": 0, "realm": -1}`),
		admin("PUT", "/api/admin/accounts/5/level", `{"security": 0, "realm": -1}`),
		admin("PUT", "/api/admin/accounts/-9/level", `{"security": 0, "realm": -1}`),
		admin("PUT", "/api/admin/accounts/abc/level", `{"security": 0, "realm": -1}`),
		admin("GET", "/api/admin/accounts/9/level", ""),
		named("level, not an admin", as("PUT", "/api/admin/accounts/9/level", `{"security": 3, "realm": -1}`, "203.0.113.20",
			bearer(playerToken))),

		// settings (compose: no ConfigMaps to read or write)
		admin("GET", "/api/admin/settings", ""),
		admin("PUT", "/api/admin/settings", `{"values": {"Rate.XP.Kill": 2}}`),
		admin("PUT", "/api/admin/settings", `{"values": {"Rate.XP.Kill": 0.05}}`),
		admin("PUT", "/api/admin/settings", `{"values": {"Nope": 1}}`),
		admin("PUT", "/api/admin/settings", `{"values": {"REALM_NAME": "Forever\n"}}`),
		admin("PUT", "/api/admin/settings", `{"values": {"Playerbot.World.MaxBots": 1e1}}`),
		admin("PUT", "/api/admin/settings", `{"values": []}`),
		admin("PUT", "/api/admin/settings", `{}`),

		// bots
		admin("GET", "/api/admin/bots/model", ""),
		admin("POST", "/api/admin/bots/model/pull", `{"model": "a model"}`),
		admin("POST", "/api/admin/bots/model/pull", `{"model": 7}`),
		admin("POST", "/api/admin/bots/model/pull", `{"model": "qwen2.5:1.5b"}`),
	)
	done := admin("GET", "/api/admin/bots/model", "")
	done.name, done.until = "the pull, finished", `"done":true`
	out = append(out, done,
		admin("POST", "/api/admin/bots/model/pull", `{"model": "missing:1"}`),
	)
	failed := admin("GET", "/api/admin/bots/model", "")
	failed.name, failed.until = "the failed pull", `"done":true`
	out = append(out, failed,
		admin("POST", "/api/admin/bots/model/pull", `{"model": "broken:1"}`),
	)
	failed.name = "the pull that broke off"
	out = append(out, failed,
		admin("DELETE", "/api/admin/bots/model/qwen2.5:0.5b", ""),
		admin("DELETE", "/api/admin/bots/model/llama3.2:3b", ""),
		admin("DELETE", "/api/admin/bots/model/llama3.2", ""),
		admin("DELETE", "/api/admin/bots/model/mistral:7b", ""),
		admin("DELETE", "/api/admin/bots/model/library/foo:1", ""),
		admin("DELETE", "/api/admin/bots/model/a%20b", ""),
		admin("GET", "/api/admin/bots/model", ""),
		admin("POST", "/api/admin/bots/ollama", `{"on": true}`),
		admin("POST", "/api/admin/bots/ollama", `{"on": 1}`),
		admin("POST", "/api/admin/bots/model/select", `{"model": "qwen2.5:1.5b"}`),
		admin("POST", "/api/admin/bots/model/select", `{"model": "a b"}`),
	)
	return out
}

func TestAdminParity(t *testing.T) {
	py, golang := adminServers(t)
	if a, b := statements(bootstrapped(t, py)), statements(bootstrapped(t, golang)); a != b {
		t.Errorf("start-up statements differ:\n  python:\n%s\n  go:\n%s", a, b)
	}
	py.ollama.take()
	golang.ollama.take()
	same, all := 0, adminCases()
	for _, c := range all {
		if c.name == "" {
			c.name = c.method + " " + c.target + " " + c.body
		}
		ask := func(s side) (response, error) {
			deadline := time.Now().Add(10 * time.Second)
			for {
				r, err := send(s.addr, c.request)
				if err != nil || c.until == "" || strings.Contains(r.body, c.until) || time.Now().After(deadline) {
					r.body = started.ReplaceAllString(r.body, `"started":"<clock>"`)
					return r, err
				}
				time.Sleep(20 * time.Millisecond)
			}
		}
		a, err := ask(py)
		if err != nil {
			t.Errorf("%s: python: %v", c.name, err)
			continue
		}
		b, err := ask(golang)
		if err != nil {
			t.Errorf("%s: go: %v", c.name, err)
			continue
		}
		if testing.Verbose() {
			t.Logf("%-60.60s %d %.110s", c.name, a.status, a.body)
		}
		d := diff(a, b)
		if x, y := statements(py.db.take()), statements(golang.db.take()); x != y {
			d = strings.TrimPrefix(d+"\n    statements:\n      python "+strings.ReplaceAll(x, "\n", "\n             ")+
				"\n      go     "+strings.ReplaceAll(y, "\n", "\n             "), "\n    ")
		}
		if x, y := calls(py.ollama.take(), c.until != ""), calls(golang.ollama.take(), c.until != ""); x != y {
			d = strings.TrimPrefix(d+"\n    Ollama calls:\n      python "+x+"\n      go     "+y, "\n    ")
		}
		switch {
		case d != "" && c.known != "":
			t.Logf("KNOWN DIFFERENCE %s (%s):\n    %s", c.name, c.known, d)
		case d != "":
			t.Errorf("%s (python %d):\n    %s", c.name, a.status, d)
		case c.known != "":
			t.Errorf("%s: answered the same, but is listed as a known difference (%s)", c.name, c.known)
		default:
			same++
		}
	}
	t.Logf("%d of %d admin requests answered identically, with the same statements and Ollama calls", same, len(all))
	if testing.Verbose() {
		t.Logf("python log:\n%s\ngo log:\n%s", py.log, golang.log)
	}
}

// calls is a request's calls to Ollama, compared as a set: a website may make them concurrently, and a request
// repeated until its answer is ready (once) makes them as many times as it was repeated.
func calls(cs []string, once bool) string {
	sort.Strings(cs)
	if once {
		cs = slices.Compact(cs)
	}
	return strings.Join(cs, "\n")
}
