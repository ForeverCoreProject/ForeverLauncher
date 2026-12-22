// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: GPL-2.0-or-later

package site

import (
	"bytes"
	"context"
	"database/sql/driver"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/config"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/fakehttp"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/fakesql"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/pyjson"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/pyyaml"
)

// The admin page's tests, ported from web/tests/test_admin_site.py. Nothing reaches the network or a real database:
// bnetserver, Kubernetes, GitHub and the world servers are fakes, and the database is fakesql answering the page's
// own queries.

const (
	adminEmail = "ADMIN@EXAMPLE.COM"
	freightID  = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
)

// bnetAccounts are bnetserver's accounts: e-mail -> password, authenticator code ("" for none), the ticket it issues.
var bnetAccounts = map[string][3]string{
	adminEmail:           {"right-password", "123456", "TC-ADMIN"},
	"PLAYER@EXAMPLE.COM": {"right-password", "654321", "TC-PLAYER"},
	"NOAUTH@EXAMPLE.COM": {"right-password", "", "TC-NOAUTH"},
	"ODD@EXAMPLE.COM":    {"right-password", "111111", "TC-UNKNOWN"},
}

type ticketRow struct {
	email string
	id    int64
}

type kubeCall struct {
	method, path string
	body         []byte
}

type soapCall struct{ command, url string }

type charRow struct {
	account, email string
	bnet, level    int64
	online         bool
}

type banEntry struct{ account, email, reason string }

// adminWorld is the admin page on fakes.
type adminWorld struct {
	now        time.Time
	dbDown     error
	playersDB  error
	players    map[string][]string
	sessions   map[string]string
	db         *fakesql.DB
	kubeAnswer func(r *http.Request) *http.Response
	soapAnswer func(command string) (string, error)
	tickets    map[string]ticketRow
	levels     map[int64]int64
	levelReads int
	t          *testing.T
	chars      map[string]charRow
	audit      *bytes.Buffer
	games      map[int64][2]any
	a          *AdminSite
	realmList  [][2]any
	kube       []kubeCall
	soap       []soapCall
	bnetLog    []string
	banned     []banEntry
	finds      [][]driver.Value
	copyChars  map[string][][]driver.Value
	tokens     int
	mu         sync.Mutex
}

func newAdminWorld(t *testing.T, env ...string) *adminWorld {
	t.Helper()
	base := map[string]string{
		"ADMIN_GROUPS": "wow-forever-live,wow-forever-ptr", "ADMIN_SECURE_COOKIES": "0", "GITHUB_TOKEN": "",
		"SETTINGS_REPO": "", "SETTINGS_BRANCH": "", "ARGOCD_NAMESPACE": "", "KARGO_PROJECT": "", "KARGO_LIVE_STAGE": "",
		"BNET_REST_URL": "", "ADMIN_SESSION_HOURS": "", "ADMIN_IDLE_MINUTES": "",
		"ADMIN_SIGN_IN_FAILURES_PER_IP_PER_HOUR": "",
	}
	for i := 0; i+1 < len(env); i += 2 {
		base[env[i]] = env[i+1]
	}
	for k, v := range base {
		if v == "" && k != "GITHUB_TOKEN" && k != "SETTINGS_REPO" {
			unsetEnv(t, k)
			continue
		}
		t.Setenv(k, v)
	}
	w := &adminWorld{
		t:     t,
		audit: &bytes.Buffer{},
		tickets: map[string]ticketRow{
			"TC-ADMIN": {id: 1, email: adminEmail}, "TC-PLAYER": {id: 7, email: "PLAYER@EXAMPLE.COM"},
		},
		levels:   map[int64]int64{1: 3, 7: 0},
		players:  map[string][]string{"characters": {}, "characters_ptr": {}},
		sessions: map[string]string{},
		now:      time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC),
	}
	w.db = &fakesql.DB{Answer: w.answer}
	tmp := t.TempDir()
	cfg := &config.Config{CACert: filepath.Join(tmp, "ca.crt"), StaticDir: filepath.Join("..", "..", "static")}
	a, err := NewAdminSite(cfg)
	if err != nil {
		t.Fatal(err)
	}
	a.DB = w.db.Open()
	a.Kube.DB = a.DB
	a.Kube.SADir = tmp
	a.Kube.KubeHTTP = fakehttp.Client(w.k8s)
	a.BNetHTTP = fakehttp.Client(w.bnet)
	a.GitHubHTTP = fakehttp.Client(func(r *http.Request) *http.Response {
		t.Errorf("unexpected GitHub call %s %s", r.Method, r.URL.Path)
		return fakehttp.Text(http.StatusInternalServerError, "")
	})
	a.SOAP = func(_ context.Context, command, url string) (string, error) {
		w.mu.Lock()
		w.soap = append(w.soap, soapCall{command, url})
		answer := w.soapAnswer
		w.mu.Unlock()
		if answer != nil {
			return answer(command)
		}
		return "ok", nil
	}
	a.Now = func() time.Time {
		w.mu.Lock()
		defer w.mu.Unlock()
		return w.now
	}
	a.NewToken = func(n int) string {
		w.mu.Lock()
		defer w.mu.Unlock()
		w.tokens++
		return fmt.Sprintf("tok%d-%d", n, w.tokens)
	}
	a.Audit = w.audit
	w.a = a
	return w
}

// unsetEnv removes key for the test, restoring it after.
func unsetEnv(t *testing.T, key string) {
	t.Helper()
	t.Setenv(key, "")
	if err := os.Unsetenv(key); err != nil {
		t.Fatal(err)
	}
}

func (w *adminWorld) bnet(r *http.Request) *http.Response {
	var body struct {
		Inputs []struct {
			ID    string `json:"input_id"`
			Value string `json:"value"`
		} `json:"inputs"`
	}
	if err := json.Unmarshal([]byte(fakehttp.Body(r)), &body); err != nil {
		w.t.Errorf("bnetserver got %v", err)
	}
	inputs := map[string]string{}
	for _, in := range body.Inputs {
		inputs[in.ID] = in.Value
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.bnetLog = append(w.bnetLog, r.URL.Path)
	if strings.HasSuffix(r.URL.Path, "/login/") {
		account, ok := bnetAccounts[strings.ToUpper(inputs["account_name"])]
		if !ok || account[0] != inputs["password"] {
			return fakehttp.JSON(
				http.StatusOK,
				map[string]any{"authentication_state": "LOGIN", "error_code": "UNABLE_TO_DECODE"},
			)
		}
		if account[1] == "" {
			return fakehttp.JSON(http.StatusOK, map[string]any{"authentication_state": "DONE", "login_ticket": account[2]})
		}
		sid := fmt.Sprintf("s%d", len(w.sessions))
		w.sessions[sid] = strings.ToUpper(inputs["account_name"])
		res := fakehttp.JSON(http.StatusOK, map[string]any{"authentication_state": "AUTHENTICATOR"})
		res.Header.Set("Set-Cookie", "JSESSIONID="+sid+"; Path=/")
		return res
	}
	sid := ""
	if c, err := r.Cookie("JSESSIONID"); err == nil {
		sid = c.Value
	}
	email := w.sessions[sid]
	if email == "" {
		return fakehttp.JSON(http.StatusOK, map[string]any{"authentication_state": "DONE"})
	}
	if inputs["authenticator_input"] == "999999" {
		return fakehttp.JSON(http.StatusOK, map[string]any{"authentication_state": "LOCKED"})
	}
	if inputs["authenticator_input"] != bnetAccounts[email][1] {
		return fakehttp.JSON(http.StatusOK, map[string]any{"authentication_state": "AUTHENTICATOR"})
	}
	return fakehttp.JSON(
		http.StatusOK,
		map[string]any{"authentication_state": "DONE", "login_ticket": bnetAccounts[email][2]},
	)
}

func (w *adminWorld) k8s(r *http.Request) *http.Response {
	var data []byte
	if r.Body != nil {
		data, _ = io.ReadAll(r.Body)
	}
	w.mu.Lock()
	w.kube = append(w.kube, kubeCall{r.Method, r.URL.Path, data})
	answer := w.kubeAnswer
	w.mu.Unlock()
	if answer != nil {
		if res := answer(r); res != nil {
			return res
		}
	}
	return defaultCluster(r)
}

// defaultCluster is the cluster of the Python tests' Fakes.k8s: one world server in each group, Argo CD, Kargo.
func defaultCluster(r *http.Request) *http.Response {
	path := r.URL.Path
	if r.Method != http.MethodGet {
		status := http.StatusOK
		if r.Method == http.MethodPost {
			status = http.StatusCreated
		}
		return fakehttp.JSON(status, map[string]any{})
	}
	switch {
	case strings.HasSuffix(path, "/deployments"):
		group := strings.Split(path, "/")[5]
		return fakehttp.JSON(http.StatusOK, obj(`{"items": [{"metadata": {"name": "world-normal"}, "spec": {"replicas": 1,
			"selector": {"matchLabels": {"app": "world"}}, "template": {"spec": {"containers": [{"name": "worldserver",
			"image": "r.example/forever-trinitycore:v1-`+group+`"}]}}}, "status": {"readyReplicas": 1, "updatedReplicas": 1}}]}`))
	case strings.Contains(path, "/configmaps/forever-env-normal"):
		if strings.Contains(path, "ptr") {
			return fakehttp.JSON(
				http.StatusOK,
				obj(`{"data": {"REALM_NAME": "PTR", "REALM_ID": "80", "CHARACTERS_DB": "characters_ptr"}}`),
			)
		}
		return fakehttp.JSON(
			http.StatusOK,
			obj(`{"data": {"REALM_NAME": "Forever", "REALM_ID": "70", "CHARACTERS_DB": "characters"}}`),
		)
	case strings.HasSuffix(path, "/pods"):
		return fakehttp.JSON(http.StatusOK, obj(`{"items": []}`))
	case strings.HasSuffix(path, "/applications"):
		return fakehttp.JSON(
			http.StatusOK,
			obj(`{"items": [{"metadata": {"name": "login"}, "status": {"sync": {"status": "Synced"},
			"health": {"status": "Healthy"}}}]}`),
		)
	case strings.HasSuffix(path, "/freights"):
		return fakehttp.JSON(
			http.StatusOK,
			obj(`{"items": [{"metadata": {"name": "`+freightID+`", "creationTimestamp": "2026-12-16T00:00:00Z"},
			"alias": "happy-fox", "images": [{"tag": "v0.1.43-rc.7"}, {"tag": "v0.1.43-rc.7"}], "status": {"verifiedIn": {"ptr": {}}}}]}`),
		)
	case strings.HasSuffix(path, "/stages"):
		return fakehttp.JSON(http.StatusOK, obj(`{"items": [
			{"metadata": {"name": "ptr"}, "spec": {"requestedFreight": [{"sources": {"direct": true}}]}, "status": {}},
			{"metadata": {"name": "live"}, "spec": {"requestedFreight": [{"sources": {"stages": ["ptr"]}}]}, "status": {}}]}`))
	}
	return fakehttp.JSON(http.StatusNotFound, map[string]any{})
}

var backtickDB = regexp.MustCompile("FROM `([A-Za-z0-9_]+)`\\.characters")

// answer is the database: the queries the admin page runs.
func (w *adminWorld) answer(query string, args []driver.Value) fakesql.Answer {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.dbDown != nil {
		return fakesql.Answer{Err: w.dbDown}
	}
	db := ""
	if m := backtickDB.FindStringSubmatch(query); m != nil {
		db = m[1]
	}
	switch {
	case strings.HasPrefix(query, "SELECT id, email FROM auth.battlenet_accounts WHERE LoginTicket"):
		ticket, _ := args[0].(string)
		if row, ok := w.tickets[ticket]; ok {
			return rows(2, []driver.Value{row.id, row.email})
		}
		return rows(2)
	case strings.HasPrefix(query, "SELECT a.id, a.username, COALESCE(MAX(aa.SecurityLevel), 0) FROM auth.account a"):
		w.levelReads++
		bnet, _ := args[0].(int64)
		if level, ok := w.levels[bnet]; ok {
			return rows(3, []driver.Value{int64(2), "1#1", level})
		}
		return rows(3)
	case strings.HasPrefix(query, "SELECT COUNT(*) FROM `"):
		if w.playersDB != nil {
			return fakesql.Answer{Err: w.playersDB}
		}
		return rows(1, []driver.Value{int64(len(w.players[db]) + 3)})
	case strings.HasPrefix(query, "SELECT guid, name, class, level, online, account FROM `"):
		var out [][]driver.Value
		for _, row := range w.copyChars[db] {
			if !strings.Contains(query, "guid = ?") || row[0] == args[len(args)-1] {
				out = append(out, row)
			}
		}
		return rows(6, out...)
	case strings.HasPrefix(query, "SELECT c.name FROM `"):
		var out [][]driver.Value
		for _, p := range w.players[db] {
			out = append(out, []driver.Value{p})
		}
		return rows(1, out...)
	case strings.HasPrefix(query, "SELECT c.name, c.level, c.online, a.username, b.email FROM `"):
		like, _ := args[3].(string)
		q := strings.ToLower(strings.Trim(like, "%"))
		var out [][]driver.Value
		for _, name := range slices.Sorted(mapKeys(w.chars)) {
			c := w.chars[name]
			if strings.Contains(strings.ToLower(name), q) {
				online := int64(0)
				if c.online {
					online = 1
				}
				out = append(out, []driver.Value{name, int64(60), online, c.account, c.email})
			}
		}
		return rows(5, out...)
	case strings.HasPrefix(query, "SELECT c.name, a.battlenet_account FROM `"):
		p, _ := args[0].(string)
		if c, ok := w.chars[p]; ok {
			return rows(2, []driver.Value{p, c.bnet})
		}
		return rows(2)
	case strings.HasPrefix(query, "SELECT COALESCE(MAX(aa.SecurityLevel), 0) FROM auth.account a JOIN"):
		bnet, _ := args[0].(int64)
		for _, c := range w.chars {
			if c.bnet == bnet {
				return rows(1, []driver.Value{c.level})
			}
		}
		return rows(1, []driver.Value{int64(0)})
	case strings.HasPrefix(query, "SELECT a.username, b.email, ab.bandate"):
		var out [][]driver.Value
		for _, b := range w.banned {
			out = append(out, []driver.Value{b.account, b.email, int64(100), int64(100 + 3*86400), b.reason, int64(150)})
		}
		return rows(6, out...)
	case strings.HasPrefix(query, "SELECT id, name FROM auth.realmlist"):
		var out [][]driver.Value
		for _, r := range w.realmList {
			out = append(out, []driver.Value{r[0], r[1]})
		}
		return rows(2, out...)
	case strings.HasPrefix(query, "SELECT username, battlenet_account FROM auth.account WHERE id"):
		id, _ := args[0].(int64)
		if g, ok := w.games[id]; ok {
			return rows(2, []driver.Value{g[0], g[1]})
		}
		return rows(2)
	case strings.HasPrefix(query, "SELECT ba.id, ba.email, ba.battle_tag"):
		return rows(4, w.finds...)
	case strings.HasPrefix(query, "SELECT a.battlenet_account, a.id, a.username, aa.RealmID"):
		return rows(5, []driver.Value{int64(7), int64(9), "9#1", int64(-1), int64(3)})
	}
	return fakesql.Answer{Err: errors.New("unexpected query: " + query)}
}

func mapKeys[V any](m map[string]V) func(func(string) bool) {
	return func(yield func(string) bool) {
		for k := range m {
			if !yield(k) {
				return
			}
		}
	}
}

// browser is TestClient: it keeps the page's cookies and follows redirects unless told not to.
type browser struct {
	w       *adminWorld
	cookies map[string]string
	headers map[string]string
}

func (w *adminWorld) browser() *browser {
	return &browser{w: w, cookies: map[string]string{}, headers: map[string]string{}}
}

var maxAgeZero = regexp.MustCompile(`(?i);\s*max-age=0`)

func (b *browser) send(method, target string, body io.Reader, contentType string, headers map[string]string) answer {
	r := httptest.NewRequest(method, target, body)
	r.RemoteAddr = "192.0.2.1:1234"
	if contentType != "" {
		r.Header.Set("Content-Type", contentType)
	}
	parts := make([]string, 0, len(b.cookies))
	for _, k := range slices.Sorted(mapKeys(b.cookies)) {
		parts = append(parts, k+"="+b.cookies[k])
	}
	if len(parts) > 0 {
		r.Header.Set("Cookie", strings.Join(parts, "; "))
	}
	for k, v := range headers {
		r.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	b.w.a.ServeHTTP(rec, r)
	for _, c := range rec.Result().Header.Values("Set-Cookie") {
		name, rest, _ := strings.Cut(c, "=")
		value, _, _ := strings.Cut(rest, ";")
		if maxAgeZero.MatchString(c) {
			delete(b.cookies, name)
		} else {
			b.cookies[name] = value
		}
	}
	return answer{rec.Header(), rec.Body.String(), rec.Code}
}

func (b *browser) get(target string, follow bool) answer {
	a := b.send(http.MethodGet, target, nil, "", nil)
	if follow && a.code == http.StatusSeeOther {
		return b.get(a.header.Get("Location"), true)
	}
	return a
}

func (b *browser) post(target string, data url.Values, follow bool, headers ...map[string]string) answer {
	h := map[string]string{}
	for _, m := range headers {
		for k, v := range m {
			h[k] = v
		}
	}
	a := b.send(http.MethodPost, target, strings.NewReader(data.Encode()), "application/x-www-form-urlencoded", h)
	if follow && (a.code == http.StatusSeeOther || a.code == http.StatusTemporaryRedirect) {
		return b.get(a.header.Get("Location"), true)
	}
	return a
}

func (b *browser) signIn(email, password, code string) answer {
	r := b.post("/sign-in", url.Values{"email": {email}, "password": {password}}, false)
	if r.code != http.StatusOK || !strings.Contains(r.body, "one-time-code") {
		return r
	}
	return b.post("/sign-in/code", url.Values{"code": {code}}, false)
}

func (b *browser) signInAdmin() answer { return b.signIn(adminEmail, "right-password", "123456") }

var csrfField = regexp.MustCompile(`name="csrf" value="([^"]+)"`)

func (b *browser) csrf(t *testing.T) string {
	t.Helper()
	m := csrfField.FindStringSubmatch(b.get("/", true).body)
	if m == nil {
		t.Fatal("no CSRF token on the page")
	}
	return m[1]
}

func (w *adminWorld) calls(method string) []kubeCall {
	w.mu.Lock()
	defer w.mu.Unlock()
	var out []kubeCall
	for _, c := range w.kube {
		if c.method == method {
			out = append(out, c)
		}
	}
	return out
}

func (w *adminWorld) sent() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	out := make([]string, 0, len(w.soap))
	for _, c := range w.soap {
		out = append(out, c.command)
	}
	return out
}

func (w *adminWorld) last() *pyjson.Object {
	w.a.mu.Lock()
	defer w.a.mu.Unlock()
	if len(w.a.recent) == 0 {
		return pyjson.NewObject()
	}
	return w.a.recent[len(w.a.recent)-1]
}

func (w *adminWorld) lastText(key string) string { return auditText(w.last(), key) }

func (w *adminWorld) sessionCount() int {
	w.a.mu.Lock()
	defer w.a.mu.Unlock()
	return len(w.a.sessions)
}

func form2(kv ...string) url.Values {
	v := url.Values{}
	for i := 0; i+1 < len(kv); i += 2 {
		v.Set(kv[i], kv[i+1])
	}
	return v
}

func TestAdminThePageNeedsASession(t *testing.T) {
	w := newAdminWorld(t)
	r := w.browser().get("/", false)
	if r.code != http.StatusSeeOther || r.header.Get("Location") != "/sign-in" {
		t.Errorf("got %d %q", r.code, r.header.Get("Location"))
	}
}

func TestAdminAnAdministratorWithAnAuthenticatorSignsIn(t *testing.T) {
	w := newAdminWorld(t)
	b := w.browser()
	r := b.signInAdmin()
	if r.code != http.StatusSeeOther || r.header.Get("Location") != "/" {
		t.Fatalf("got %d %q %s", r.code, r.header.Get("Location"), r.body)
	}
	page := b.get("/", true)
	for _, want := range []string{"Forever", "PTR", "v1-wow-forever-live"} {
		if !strings.Contains(page.body, want) {
			t.Errorf("page without %q", want)
		}
	}
	if w.lastText("action") != "sign-in" || w.lastText("who") != adminEmail {
		t.Errorf("audit %v", pyjson.Repr(w.last()))
	}
	if page.header.Get("Cache-Control") != "no-store" || page.header.Get("X-Frame-Options") != "DENY" {
		t.Errorf("headers %v", page.header)
	}
}

func TestAdminAWrongPasswordIsRefused(t *testing.T) {
	w := newAdminWorld(t)
	r := w.browser().signIn(adminEmail, "wrong", "123456")
	if r.code != http.StatusUnauthorized || !strings.Contains(r.body, "Wrong e-mail or password") {
		t.Errorf("got %d %s", r.code, r.body)
	}
	if w.lastText("result") != "refused" {
		t.Errorf("audit %v", pyjson.Repr(w.last()))
	}
}

func TestAdminAnAccountWithoutAnAuthenticatorIsRefused(t *testing.T) {
	w := newAdminWorld(t)
	r := w.browser().signIn("NOAUTH@EXAMPLE.COM", "right-password", "")
	if r.code != http.StatusUnauthorized || !strings.Contains(r.body, "no authenticator") || w.sessionCount() != 0 {
		t.Errorf("got %d %s", r.code, r.body)
	}
	if w.lastText("reason") != "no authenticator" {
		t.Errorf("audit %v", pyjson.Repr(w.last()))
	}
}

func TestAdminAWrongCodeAsksAgainAndNoSessionIsMade(t *testing.T) {
	w := newAdminWorld(t)
	r := w.browser().signIn(adminEmail, "right-password", "000000")
	if r.code != http.StatusUnauthorized || !strings.Contains(r.body, "Wrong code") || w.sessionCount() != 0 {
		t.Errorf("got %d %s", r.code, r.body)
	}
}

func TestAdminAPlayerIsRefusedEvenWithTheRightCode(t *testing.T) {
	w := newAdminWorld(t)
	r := w.browser().signIn("PLAYER@EXAMPLE.COM", "right-password", "654321")
	if r.code != http.StatusForbidden || !strings.Contains(r.body, "not a server administrator") || w.sessionCount() != 0 {
		t.Errorf("got %d %s", r.code, r.body)
	}
}

func TestAdminTheCodeStepNeedsThePasswordStepFirst(t *testing.T) {
	w := newAdminWorld(t)
	r := w.browser().post("/sign-in/code", form2("code", "123456"), false)
	if r.code != http.StatusSeeOther || !strings.HasPrefix(r.header.Get("Location"), "/sign-in") {
		t.Errorf("got %d %q", r.code, r.header.Get("Location"))
	}
}

func TestAdminAPendingSignInExpires(t *testing.T) {
	w := newAdminWorld(t)
	b := w.browser()
	b.post("/sign-in", form2("email", adminEmail, "password", "right-password"), false)
	w.mu.Lock()
	w.now = w.now.Add(301 * time.Second)
	w.mu.Unlock()
	r := b.post("/sign-in/code", form2("code", "123456"), false)
	if r.code != http.StatusSeeOther || r.header.Get("Location") != "/sign-in?why=expired" || w.sessionCount() != 0 {
		t.Errorf("got %d %q", r.code, r.header.Get("Location"))
	}
}

func TestAdminSignInIsRateLimited(t *testing.T) {
	w := newAdminWorld(t, "ADMIN_SIGN_IN_FAILURES_PER_IP_PER_HOUR", "2")
	b := w.browser()
	b.signIn(adminEmail, "wrong", "")
	b.signIn(adminEmail, "wrong", "")
	if r := b.signInAdmin(); r.code != http.StatusTooManyRequests {
		t.Errorf("got %d", r.code)
	}
	// an hour later the failures no longer count
	w.mu.Lock()
	w.now = w.now.Add(3601 * time.Second)
	w.mu.Unlock()
	if r := b.signInAdmin(); r.code != http.StatusSeeOther {
		t.Errorf("an hour later: %d", r.code)
	}
}

func TestAdminTheSessionCookieIsHttpOnlyStrictAndExpires(t *testing.T) {
	w := newAdminWorld(t, "ADMIN_SESSION_HOURS", "8", "ADMIN_IDLE_MINUTES", "30")
	b := w.browser()
	pending := b.post("/sign-in", form2("email", adminEmail, "password", "right-password"), false)
	if got := pending.header.Get(
		"Set-Cookie",
	); got != "forever_admin_pending=tok32-1; HttpOnly; Max-Age=300; Path=/; SameSite=strict" {
		t.Errorf("pending cookie %q", got)
	}
	r := b.post("/sign-in/code", form2("code", "123456"), false)
	cookies := r.header.Values("Set-Cookie")
	want := []string{
		"forever_admin=tok32-2; HttpOnly; Max-Age=28800; Path=/; SameSite=strict",
		`forever_admin_pending=""; expires=Sun, 20 Dec 2026 12:00:00 GMT; Max-Age=0; Path=/; SameSite=lax`,
	}
	if !reflect.DeepEqual(cookies, want) {
		t.Errorf("cookies %q\nwant %q", cookies, want)
	}
	// idle too long: signed out
	w.mu.Lock()
	w.now = w.now.Add(31 * time.Minute)
	w.mu.Unlock()
	if r := b.get("/", false); r.code != http.StatusSeeOther || w.sessionCount() != 0 {
		t.Errorf("idle session: %d", r.code)
	}
	// kept busy, it still ends after its hours
	b = w.browser()
	b.signInAdmin()
	for range 17 {
		w.mu.Lock()
		w.now = w.now.Add(29 * time.Minute)
		w.mu.Unlock()
		b.get("/activity", false)
	}
	if r := b.get("/activity", false); r.code != http.StatusSeeOther {
		t.Errorf("a session past its hours: %d", r.code)
	}
}

func TestAdminSecureCookiesByDefault(t *testing.T) {
	w := newAdminWorld(t, "ADMIN_SECURE_COOKIES", "1")
	r := w.browser().post("/sign-in", form2("email", adminEmail, "password", "right-password"), false)
	if c := r.header.Get("Set-Cookie"); !strings.HasSuffix(c, "; SameSite=strict; Secure") {
		t.Errorf("cookie %q", c)
	}
}

func TestAdminAutoSecureCookiesFollowTheVisitorsScheme(t *testing.T) {
	for _, tc := range []struct {
		headers map[string]string
		secure  bool
	}{
		{map[string]string{}, false},
		{map[string]string{"CloudFront-Forwarded-Proto": "https"}, true},
		{map[string]string{"X-Forwarded-Proto": "https"}, true},
		{map[string]string{"CloudFront-Forwarded-Proto": "http"}, false},
	} {
		w := newAdminWorld(t, "ADMIN_SECURE_COOKIES", "auto")
		r := w.browser().post("/sign-in", form2("email", adminEmail, "password", "right-password"), false, tc.headers)
		c := r.header.Get("Set-Cookie")
		if c == "" || slices.Contains(strings.Split(strings.ToLower(c), "; "), "secure") != tc.secure {
			t.Errorf("%v: cookie %q", tc.headers, c)
		}
	}
}

func TestAdminAnActionWithoutTheSessionsCSRFTokenDoesNothing(t *testing.T) {
	w := newAdminWorld(t)
	b := w.browser()
	b.signInAdmin()
	r := b.post("/realms/wow-forever-live/world-normal/restart", form2("csrf", "forged", "confirm", "world-normal"), false)
	if r.header.Get("Location") != "/sign-in" || len(w.calls(http.MethodPatch)) != 0 {
		t.Errorf("got %d %q", r.code, r.header.Get("Location"))
	}
	r = b.post("/realms/wow-forever-live/world-normal/restart", form2("confirm", "world-normal"), false)
	if r.header.Get("Location") != "/sign-in" || len(w.calls(http.MethodPatch)) != 0 {
		t.Errorf("without a token: %d %q", r.code, r.header.Get("Location"))
	}
}

// TestAdminEveryActionChecksTheToken posts each action with a wrong token: none may act, and each answers with the
// sign-in page.
func TestAdminEveryActionChecksTheToken(t *testing.T) {
	w := newAdminWorld(t)
	b := w.browser()
	b.signInAdmin()
	for _, path := range []string{
		"/realms/wow-forever-live/world-normal/restart", "/realms/wow-forever-live/world-normal/cancel-restart",
		"/realms/wow-forever-live/world-normal/stop", "/realms/wow-forever-live/world-normal/start",
		"/realms/wow-forever-live/world-normal/announce", "/players/kick", "/players/ban", "/players/unban",
		"/accounts/create", "/accounts/level", "/settings", "/releases/sync", "/console", "/promote",
	} {
		r := b.post(path, form2("csrf", "forged", "confirm", "world-normal", "text", "hi", "realm",
			"wow-forever-live/world-normal", "command", "server info", "stage", "ptr", "freight", freightID,
			"application", "login", "account", "5", "player", "Arthas", "reason", "r", "duration", "7d",
			"email", "a@example.com", "password", "Secret-pass1"), false)
		if path == "/accounts/level" { // its realm is a number
			r = b.post(path, form2("csrf", "forged", "account", "9", "security", "2", "realm", "70"), false)
		}
		if r.code != http.StatusSeeOther || r.header.Get("Location") != "/sign-in" {
			t.Errorf("%s: %d %q", path, r.code, r.header.Get("Location"))
		}
	}
	if len(w.sent()) != 0 || len(w.calls(http.MethodPatch))+len(w.calls(http.MethodPost)) != 0 {
		t.Errorf("acted: %v %v", w.sent(), w.calls(http.MethodPatch))
	}
}

func TestAdminARestartWithPlayersOnlineNeedsTheRealmsName(t *testing.T) {
	w := newAdminWorld(t)
	b := w.browser()
	b.signInAdmin()
	w.players["characters"] = []string{"Arthas"}
	token := b.csrf(t)
	r := b.post("/realms/wow-forever-live/world-normal/restart", form2("csrf", token), true)
	if !strings.Contains(r.body, "Arthas") || len(w.calls(http.MethodPatch)) != 0 {
		t.Errorf("restarted without the name: %s", r.body)
	}
	b.post("/realms/wow-forever-live/world-normal/restart", form2("csrf", token, "confirm", "world-normal"), true)
	patches := w.calls(http.MethodPatch)
	if len(patches) != 1 || patches[0].path != "/apis/apps/v1/namespaces/wow-forever-live/deployments/world-normal" ||
		!bytes.Contains(patches[0].body, []byte("restartedAt")) {
		t.Errorf("patches %v", patches)
	}
	if players, _ := w.last().
		Get("players"); w.lastText("action") != "restart" ||
		!reflect.DeepEqual(players, []string{"Arthas"}) {
		t.Errorf("audit %v", pyjson.Repr(w.last()))
	}
}

func TestAdminOnlyTheConfiguredGroupsWorldServersCanBeRestarted(t *testing.T) {
	w := newAdminWorld(t)
	b := w.browser()
	b.signInAdmin()
	token := b.csrf(t)
	for _, gn := range [][2]string{{"kube-system", "world-normal"}, {"wow-forever-live", "bnetserver"}, {"wow-forever-live", "world-.."}} {
		b.post("/realms/"+gn[0]+"/"+gn[1]+"/restart", form2("csrf", token, "confirm", gn[1]), true)
	}
	if len(w.calls(http.MethodPatch)) != 0 {
		t.Errorf("patched %v", w.calls(http.MethodPatch))
	}
}

func TestAdminAnAnnouncementGoesToThatRealmOnly(t *testing.T) {
	w := newAdminWorld(t)
	b := w.browser()
	b.signInAdmin()
	token := b.csrf(t)
	b.post("/realms/wow-forever-ptr/world-normal/announce", form2("csrf", token, "text", " Restart   in 5 minutes "), true)
	want := []soapCall{{"announce Restart in 5 minutes", "http://world-normal.wow-forever-ptr:7878/"}}
	if !reflect.DeepEqual(w.soap, want) {
		t.Errorf("sent %v", w.soap)
	}
	b.post("/realms/wow-forever-ptr/world-normal/announce", form2("csrf", token, "text", "a|cff0000 color"), true)
	if len(w.soap) != 1 {
		t.Errorf("sent %v", w.soap)
	}
}

func TestAdminPromotingToLiveWithPlayersOnlineNeedsConfirmation(t *testing.T) {
	w := newAdminWorld(t)
	b := w.browser()
	b.signInAdmin()
	w.players["characters"] = []string{"Jaina"}
	token := b.csrf(t)
	r := b.post("/promote", form2("csrf", token, "stage", "live", "freight", freightID), true)
	if !strings.Contains(r.body, "Jaina") || len(w.calls(http.MethodPost)) != 0 {
		t.Errorf("promoted: %s", r.body)
	}
	b.post("/promote", form2("csrf", token, "stage", "live", "freight", freightID, "confirm", "live"), true)
	posts := w.calls(http.MethodPost)
	if len(posts) != 1 || posts[0].path != "/apis/kargo.akuity.io/v1alpha1/namespaces/forever-releases/promotions" {
		t.Fatalf("posts %v", posts)
	}
	body := jsonOf(t, string(posts[0].body))
	if !reflect.DeepEqual(jsonAt(body, "spec"), map[string]any{"stage": "live", "freight": freightID}) ||
		jsonAt(body, "metadata", "annotations", "forever.game/requested-by") != adminEmail {
		t.Errorf("body %v", body)
	}
}

func TestAdminPromotingToLiveNeedsConfirmationWhenWhoIsOnlineIsUnknown(t *testing.T) {
	for _, broken := range []string{"database", "cluster"} {
		t.Run(broken, func(t *testing.T) {
			w := newAdminWorld(t)
			b := w.browser()
			b.signInAdmin()
			token := b.csrf(t)
			if broken == "database" {
				w.playersDB = errors.New("down")
			} else {
				w.kubeAnswer = func(r *http.Request) *http.Response {
					if r.Method == http.MethodGet {
						return fakehttp.JSON(http.StatusForbidden, map[string]any{"message": "no"})
					}
					return nil
				}
			}
			r := b.post("/promote", form2("csrf", token, "stage", "live", "freight", freightID), true)
			if !strings.Contains(r.body, "unknown") || len(w.calls(http.MethodPost)) != 0 {
				t.Errorf("promoted: %s", r.body)
			}
			b.post("/promote", form2("csrf", token, "stage", "live", "freight", freightID, "confirm", "live"), true)
			if len(w.calls(http.MethodPost)) != 1 {
				t.Errorf("not promoted with confirmation")
			}
		})
	}
}

func TestAdminAPTRPlayerDoesNotHoldALivePromotion(t *testing.T) {
	w := newAdminWorld(t)
	b := w.browser()
	b.signInAdmin()
	w.players["characters_ptr"] = []string{"Tester"}
	b.post("/promote", form2("csrf", b.csrf(t), "stage", "live", "freight", freightID), true)
	if len(w.calls(http.MethodPost)) != 1 {
		t.Errorf("not promoted")
	}
}

func TestAdminThePageOffersLiveOnlyWhatPassedThePTR(t *testing.T) {
	w := newAdminWorld(t)
	b := w.browser()
	b.signInAdmin()
	page := b.get("/releases", true).body
	if !strings.Contains(page, "Promote to live") || !strings.Contains(page, "happy-fox") {
		t.Errorf("page %s", page)
	}
}

func TestAdminAClusterWithoutArgoCDAndKargoSaysSo(t *testing.T) {
	w := newAdminWorld(t)
	b := w.browser()
	b.signInAdmin()
	w.kubeAnswer = func(*http.Request) *http.Response {
		return fakehttp.JSON(http.StatusNotFound, map[string]any{"message": "no"})
	}
	page := b.get("/releases", true).body
	if !strings.Contains(page, "No Kargo stages here") || !strings.Contains(page, "No Argo CD applications here") {
		t.Errorf("page %s", page)
	}
}

func TestAdminEachRealmHasItsPageAndAnActionReturnsToIt(t *testing.T) {
	w := newAdminWorld(t)
	b := w.browser()
	b.signInAdmin()
	page := b.get("/?realm=wow-forever-ptr%2Fworld-normal", true).body
	if !strings.Contains(page, "v1-wow-forever-ptr") || strings.Contains(page, "v1-wow-forever-live") {
		t.Errorf("page %s", page)
	}
	r := b.post("/realms/wow-forever-ptr/world-normal/announce", form2("csrf", b.csrf(t), "text", "hello"), true)
	if !strings.Contains(r.body, "Announced on") || !strings.Contains(r.body, "v1-wow-forever-ptr") {
		t.Errorf("answer %s", r.body)
	}
	if strings.Contains(b.get("/", true).body, "Announced on") {
		t.Errorf("the message is shown twice")
	}
}

func TestAdminALinkCannotPutItsOwnTextOnThePage(t *testing.T) {
	w := newAdminWorld(t)
	b := w.browser()
	if strings.Contains(b.get("/sign-in?why=call+me&error=call+me", true).body, "call me") {
		t.Error("sign-in page")
	}
	b.signInAdmin()
	if strings.Contains(b.get("/?message=call+me&error=call+me&realm=call+me", true).body, "call me") {
		t.Error("realms page")
	}
}

func TestAdminEveryTabNeedsASession(t *testing.T) {
	for _, path := range []string{"/releases", "/activity", "/players", "/accounts", "/console", "/settings"} {
		w := newAdminWorld(t)
		w.chars = map[string]charRow{}
		w.finds = [][]driver.Value{{int64(7), "P@X.COM", "P#1", int64(3)}}
		w.realmList = [][2]any{{int64(70), "Forever"}}
		b := w.browser()
		r := b.get(path, false)
		if r.code != http.StatusSeeOther || r.header.Get("Location") != "/sign-in" {
			t.Errorf("%s: %d", path, r.code)
		}
		b.signInAdmin()
		r = b.get(path, false)
		if r.code != http.StatusOK {
			t.Errorf("%s signed in: %d %s", path, r.code, r.body)
		}
		if strings.Contains(r.body, " style=") || inlineScript(r.body) ||
			regexp.MustCompile(` on[a-z]+=`).MatchString(r.body) {
			t.Errorf("%s has what its content policy blocks", path)
		}
	}
}

func TestAdminSignOutEndsTheSession(t *testing.T) {
	w := newAdminWorld(t)
	b := w.browser()
	b.signInAdmin()
	b.post("/sign-out", form2("csrf", b.csrf(t)), true)
	if b.get("/", false).code != http.StatusSeeOther || w.sessionCount() != 0 {
		t.Error("still signed in")
	}
}

func TestAdminSignOutNeedsTheToken(t *testing.T) {
	w := newAdminWorld(t)
	b := w.browser()
	b.signInAdmin()
	sid := b.cookies[sessionCookie]
	r := b.post("/sign-out", form2("csrf", "forged"), false)
	if r.header.Get("Location") != "/sign-in" || w.sessionCount() != 1 {
		t.Errorf("a forged sign-out ended the session")
	}
	b.cookies[sessionCookie] = sid
	if b.get("/", false).code != http.StatusOK {
		t.Error("the session is gone")
	}
}

func charsWorld(w *adminWorld) {
	w.chars = map[string]charRow{
		"Arthas": {bnet: 5, online: true, account: "5#1", email: "ARTHAS@EXAMPLE.COM", level: 0},
		"Boss":   {bnet: 1, online: true, account: "1#1", email: adminEmail, level: 3},
		"Gm":     {bnet: 9, online: true, account: "9#1", email: "GM@EXAMPLE.COM", level: 3},
	}
}

func TestAdminAKickIsTheServersOwnCommand(t *testing.T) {
	w := newAdminWorld(t)
	charsWorld(w)
	b := w.browser()
	b.signInAdmin()
	r := b.post("/players/kick", form2("csrf", b.csrf(t), "realm", "wow-forever-live/world-normal", "player", "Arthas",
		"reason", "stuck"), true)
	if !reflect.DeepEqual(w.sent(), []string{"kick Arthas stuck"}) || !strings.Contains(r.body, "was kicked") {
		t.Errorf("sent %v", w.sent())
	}
	if w.soap[0].url != "http://world-normal.wow-forever-live:7878/" {
		t.Errorf("url %s", w.soap[0].url)
	}
}

func TestAdminNothingElseGetsIntoAKick(t *testing.T) {
	for _, tc := range [][2]string{{"Arthas x", "r"}, {"Arthas", ""}, {"Arthas", "a\nserver shutdown 1"}, {"Arthas", "|cffff0000red"}, {"Nobody", "r"}} {
		w := newAdminWorld(t)
		charsWorld(w)
		b := w.browser()
		b.signInAdmin()
		b.post(
			"/players/kick",
			form2("csrf", b.csrf(t), "realm", "wow-forever-live/world-normal", "player", tc[0], "reason", tc[1]),
			true,
		)
		if len(w.sent()) != 0 {
			t.Errorf("%q: sent %v", tc, w.sent())
		}
	}
}

func TestAdminABanNamesItsDurationAndSparesAdministrators(t *testing.T) {
	w := newAdminWorld(t)
	charsWorld(w)
	b := w.browser()
	b.signInAdmin()
	token := b.csrf(t)
	ban := func(p, d string) answer {
		return b.post("/players/ban", form2("csrf", token, "realm", "wow-forever-live/world-normal", "player", p,
			"duration", d, "reason", "gold selling"), true)
	}
	if r := ban("Arthas", "7d"); !strings.Contains(r.body, "is banned (7 days)") {
		t.Errorf("answer %s", r.body)
	}
	if !reflect.DeepEqual(w.sent(), []string{"ban playeraccount Arthas 7d gold selling"}) {
		t.Errorf("sent %v", w.sent())
	}
	if !strings.Contains(ban("Boss", "7d").body, "your own account") ||
		!strings.Contains(ban("Gm", "7d").body, "is an administrator") {
		t.Error("an administrator was not spared")
	}
	ban("Arthas", "0")
	ban("Arthas", "7d; server shutdown")
	if len(w.sent()) != 1 {
		t.Errorf("sent %v", w.sent())
	}
}

func TestAdminAnUnbanThatDidNotLiftTheBanSaysSo(t *testing.T) {
	w := newAdminWorld(t)
	charsWorld(w)
	b := w.browser()
	b.signInAdmin()
	w.banned = []banEntry{{"5#1", "A", "r"}}
	r := b.post(
		"/players/unban",
		form2("csrf", b.csrf(t), "account", "5#1", "realm", "wow-forever-live/world-normal"),
		true,
	)
	if !reflect.DeepEqual(w.sent(), []string{"unban account 5#1"}) || !strings.Contains(r.body, "still banned") {
		t.Errorf("sent %v %s", w.sent(), r.body)
	}
	b.post("/players/unban", form2("csrf", b.csrf(t), "account", "5#1 x", "realm", "wow-forever-live/world-normal"), true)
	if len(w.sent()) != 1 {
		t.Errorf("sent %v", w.sent())
	}
}

func TestAdminACountdownRestartIsAnnouncedAndCanBeCancelled(t *testing.T) {
	w := newAdminWorld(t)
	b := w.browser()
	b.signInAdmin()
	w.players["characters"] = []string{"Arthas"}
	token := b.csrf(t)
	r := b.post(
		"/realms/wow-forever-live/world-normal/restart",
		form2("csrf", token, "minutes", "5", "reason", "New version"),
		true,
	)
	if !reflect.DeepEqual(w.sent(), []string{"server restart 300 New version"}) ||
		!strings.Contains(r.body, "Restarting in about 5 minutes") {
		t.Errorf("sent %v", w.sent())
	}
	if len(w.calls(http.MethodPatch)) != 0 {
		t.Error("a countdown needs no typed name and no Kubernetes")
	}
	r = b.post("/realms/wow-forever-live/world-normal/cancel-restart", form2("csrf", token), true)
	if s := w.sent(); s[len(s)-1] != "server restart cancel" || strings.Contains(r.body, "Restarting in about") {
		t.Errorf("sent %v", s)
	}
	for _, bad := range [][2]string{{"7", "x"}, {"5", "0 x"}, {"5", ""}} {
		b.post(
			"/realms/wow-forever-live/world-normal/restart",
			form2("csrf", token, "minutes", bad[0], "reason", bad[1]),
			true,
		)
	}
	if len(w.sent()) != 2 {
		t.Errorf("sent %v", w.sent())
	}
}

func TestAdminAFormIntegerThatIsNotOneIsFastAPIs422(t *testing.T) {
	w := newAdminWorld(t)
	b := w.browser()
	b.signInAdmin()
	r := b.post("/realms/wow-forever-live/world-normal/restart", form2("csrf", b.csrf(t), "minutes", "five"), false)
	want := `{"detail":[{"type":"int_parsing","loc":["body","minutes"],"msg":"Input should be a valid integer, unable to parse string as an integer","input":"five"}]}`
	if r.code != http.StatusUnprocessableEntity || r.body != want || r.header.Get("X-Frame-Options") != "DENY" {
		t.Errorf("got %d %s", r.code, r.body)
	}
}

func TestAdminStopNeedsTheNameWithPlayersOnlineAndStartDoesNot(t *testing.T) {
	w := newAdminWorld(t)
	b := w.browser()
	b.signInAdmin()
	w.players["characters"] = []string{"Arthas"}
	token := b.csrf(t)
	b.post("/realms/wow-forever-live/world-normal/stop", form2("csrf", token), true)
	if len(w.calls(http.MethodPatch)) != 0 {
		t.Error("stopped without the name")
	}
	b.post("/realms/wow-forever-live/world-normal/stop", form2("csrf", token, "confirm", "world-normal"), true)
	b.post("/realms/wow-forever-live/world-normal/start", form2("csrf", token), true)
	bodies := make([]string, 0, 2)
	for _, c := range w.calls(http.MethodPatch) {
		bodies = append(bodies, string(c.body))
	}
	if !reflect.DeepEqual(bodies, []string{`{"spec":{"replicas":0}}`, `{"spec":{"replicas":1}}`}) {
		t.Errorf("patches %v", bodies)
	}
	w.a.mu.Lock()
	n := len(w.a.recent)
	actions := []string{auditText(w.a.recent[n-2], "action"), auditText(w.a.recent[n-1], "action")}
	w.a.mu.Unlock()
	if !reflect.DeepEqual(actions, []string{"stop", "start"}) {
		t.Errorf("audit %v", actions)
	}
}

func TestAdminAnAccountIsCreatedWithItsNameAndThePasswordIsNeverKept(t *testing.T) {
	w := newAdminWorld(t)
	b := w.browser()
	b.signInAdmin()
	w.soapAnswer = func(command string) (string, error) {
		if strings.Contains(command, "create") {
			return "Battle.net account created: NEW@EXAMPLE.COM with game account 12#1", nil
		}
		return "ok", nil
	}
	r := b.post("/accounts/create", form2("csrf", b.csrf(t), "email", "new@example.com", "password", "Secret-pass1",
		"battletag", "Newbie"), true)
	want := []string{"bnetaccount create new@example.com Secret-pass1", "bnetaccount set battletag new@example.com Newbie"}
	if !reflect.DeepEqual(w.sent(), want) || !strings.Contains(r.body, "can log in now") {
		t.Errorf("sent %v", w.sent())
	}
	if strings.Contains(w.audit.String(), "Secret-pass1") {
		t.Error("the password is in the audit")
	}
	b.post("/accounts/create", form2("csrf", b.csrf(t), "email", "x@example.com", "password", "two words!"), true)
	if len(w.sent()) != 2 {
		t.Errorf("sent %v", w.sent())
	}
}

func TestAdminLevelsNameTheRealmNeedTypingForAdministratorAndNeverTouchYourOwn(t *testing.T) {
	w := newAdminWorld(t)
	w.realmList = [][2]any{{int64(70), "Forever"}}
	w.games = map[int64][2]any{9: {"9#1", int64(9)}, 2: {"2#1", int64(1)}}
	b := w.browser()
	b.signInAdmin()
	token := b.csrf(t)
	level := func(kv ...string) answer {
		return b.post("/accounts/level", form2(append([]string{"csrf", token}, kv...)...), true)
	}
	level("account", "9", "security", "2", "realm", "70")
	if !reflect.DeepEqual(w.sent(), []string{"account set gmlevel 9#1 2 70"}) {
		t.Errorf("sent %v", w.sent())
	}
	if !strings.Contains(level("account", "9", "security", "3", "realm", "-1").body, "Type &#34;administrator&#34;") {
		t.Error("administrator without typing")
	}
	level("account", "9", "security", "3", "realm", "-1", "confirm", "administrator")
	if s := w.sent(); s[len(s)-1] != "account set gmlevel 9#1 3 -1" {
		t.Errorf("sent %v", s)
	}
	if !strings.Contains(level("account", "2", "security", "0", "realm", "-1").body, "Your own level") {
		t.Error("own level changed")
	}
	level("account", "9", "security", "4", "realm", "-1")
	level("account", "9", "security", "1", "realm", "99")
	if len(w.sent()) != 2 {
		t.Errorf("sent %v", w.sent())
	}
}

func TestAdminALevelRefusedForItsNameIsAuditedUnderItsNumber(t *testing.T) {
	w := newAdminWorld(t)
	w.realmList = [][2]any{{int64(70), "Forever"}}
	w.games = map[int64][2]any{5: {"LEGACY", nil}}
	b := w.browser()
	b.signInAdmin()
	r := b.post("/accounts/level", form2("csrf", b.csrf(t), "account", "5", "security", "1", "realm", "-1"), true)
	if !strings.Contains(r.body, "That is not a game account.") || len(w.sent()) != 0 {
		t.Errorf("sent %v: %.300s", w.sent(), r.body)
	}
	if !strings.Contains(w.audit.String(), `"action": "set level", "target": "5", "result": "failed"`) {
		t.Errorf("audit %s", w.audit.String())
	}
}

func TestAdminTheConsoleRunsWhatIsTypedAndHidesPasswords(t *testing.T) {
	w := newAdminWorld(t)
	b := w.browser()
	b.signInAdmin()
	token := b.csrf(t)
	r := b.post("/console", form2("csrf", token, "realm", "wow-forever-ptr/world-normal", "command", "server info"), true)
	want := []soapCall{{"server info", "http://world-normal.wow-forever-ptr:7878/"}}
	if !reflect.DeepEqual(w.soap, want) || !strings.Contains(r.body, "<pre>ok</pre>") {
		t.Errorf("sent %v", w.soap)
	}
	r = b.post(
		"/console",
		form2("csrf", token, "realm", "wow-forever-ptr/world-normal", "command", "bnetacc cre a@b.c Hunter22x"),
		true,
	)
	if strings.Contains(r.body, "Hunter22x") || strings.Contains(w.audit.String(), "Hunter22x") {
		t.Error("the password is shown or kept")
	}
	b.post("/console", form2("csrf", token, "realm", "kube-system/world-normal", "command", "server info"), true)
	b.post("/console", form2("csrf", token, "realm", "wow-forever-ptr/world-normal", "command", "a\nb"), true)
	if len(w.soap) != 2 {
		t.Errorf("sent %v", w.soap)
	}
}

func TestAdminSomeoneWhoLostTheLevelIsSignedOutBeforeActing(t *testing.T) {
	w := newAdminWorld(t)
	b := w.browser()
	b.signInAdmin()
	token := b.csrf(t)
	w.mu.Lock()
	w.levels[1] = 0
	w.mu.Unlock()
	r := b.post("/console", form2("csrf", token, "realm", "wow-forever-ptr/world-normal", "command", "server info"), false)
	if r.header.Get("Location") != "/sign-in" || len(w.soap) != 0 || w.sessionCount() != 0 {
		t.Errorf("acted: %d %q", r.code, r.header.Get("Location"))
	}
}

func TestAdminTheLevelIsReadAgainWithinAMinute(t *testing.T) {
	w := newAdminWorld(t)
	b := w.browser()
	b.signInAdmin()
	b.get("/activity", false) // the first page reads the level
	w.mu.Lock()
	w.levels[1] = 0
	w.mu.Unlock()
	if b.get("/activity", false).code != http.StatusOK {
		t.Error("read again before a minute")
	}
	w.mu.Lock()
	w.now = w.now.Add(61 * time.Second)
	w.mu.Unlock()
	if r := b.get("/activity", false); r.code != http.StatusSeeOther || w.sessionCount() != 0 {
		t.Errorf("still in after a minute: %d", r.code)
	}
}

func TestAdminAServerThatDoesNotAnswerIsSaidSoInEnglish(t *testing.T) {
	w := newAdminWorld(t)
	b := w.browser()
	b.signInAdmin()
	w.soapAnswer = func(string) (string, error) { return "", soapError("serveur injoignable (ConnectError)") }
	r := b.post("/realms/wow-forever-live/world-normal/announce", form2("csrf", b.csrf(t), "text", "hi"), true)
	if !strings.Contains(r.body, "does not answer") || strings.Contains(r.body, "injoignable") {
		t.Errorf("answer %s", r.body)
	}
}

// fakeGitHub is the site repo on GitHub.
type fakeGitHub struct {
	files map[string]string
	calls []string
	pulls []map[string]any
	mu    sync.Mutex
}

func (g *fakeGitHub) serve(r *http.Request) *http.Response {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.calls = append(g.calls, r.Method+" "+r.URL.Path)
	path := strings.TrimPrefix(r.URL.Path, "/repos/blairham/ForeverSite")
	switch {
	case r.Method == http.MethodGet && strings.HasPrefix(path, "/contents/"):
		text, ok := g.files[strings.TrimPrefix(path, "/contents/")]
		if !ok {
			return fakehttp.JSON(http.StatusNotFound, map[string]any{"message": "Not Found"})
		}
		return fakehttp.JSON(http.StatusOK, map[string]any{
			"content": base64.StdEncoding.EncodeToString([]byte(text)),
			"sha":     "blob-" + path[len(path)-20:],
		})
	case path == "/git/ref/heads/main":
		return fakehttp.JSON(http.StatusOK, map[string]any{"object": map[string]any{"sha": "abc"}})
	case path == "/git/refs":
		return fakehttp.JSON(http.StatusCreated, map[string]any{})
	case r.Method == http.MethodPut:
		var body map[string]any
		_ = json.Unmarshal([]byte(fakehttp.Body(r)), &body)
		content, _ := body["content"].(string)
		data, _ := base64.StdEncoding.DecodeString(content)
		g.files[strings.TrimPrefix(path, "/contents/")] = string(data)
		return fakehttp.JSON(http.StatusCreated, map[string]any{})
	case path == "/pulls":
		var body map[string]any
		_ = json.Unmarshal([]byte(fakehttp.Body(r)), &body)
		g.pulls = append(g.pulls, body)
		return fakehttp.JSON(http.StatusCreated, map[string]any{"html_url": "https://github.com/blairham/ForeverSite/pull/9"})
	}
	return fakehttp.JSON(http.StatusNotFound, map[string]any{"message": "no"})
}

const settingsStub = "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: %s\n  namespace: wow-forever-live\ndata: {}\n"

func githubWorld(t *testing.T, token string) (*adminWorld, *fakeGitHub) {
	t.Helper()
	w := newAdminWorld(t, "GITHUB_TOKEN", token)
	hub := &fakeGitHub{files: map[string]string{
		"settings/wow-forever-live-normal/forever-env.yaml": fmt.Sprintf(settingsStub, "forever-env-normal"),
		"settings/wow-forever-live-normal/overrides.yaml":   fmt.Sprintf(settingsStub, "overrides-normal"),
	}}
	w.a.GitHubHTTP = fakehttp.Client(hub.serve)
	w.kubeAnswer = func(r *http.Request) *http.Response {
		switch {
		case strings.Contains(r.URL.Path, "/configmaps/overrides-normal"):
			return fakehttp.JSON(
				http.StatusOK,
				obj(`{"data": {"worldserver.conf": "# kept comment\nRate.XP.Kill = 2\nBots.Size = High\n"}}`),
			)
		case strings.HasSuffix(r.URL.Path, "/applications"):
			return fakehttp.JSON(
				http.StatusOK,
				obj(
					`{"items": [{"metadata": {"name": "login"}, "spec": {"source": {"repoURL": "https://github.com/blairham/ForeverSite.git"}}}]}`,
				),
			)
		case strings.Contains(r.URL.Path, "/configmaps/forever-env-normal") && !strings.Contains(r.URL.Path, "ptr"):
			return fakehttp.JSON(
				http.StatusOK,
				obj(`{"data": {"REALM_NAME": "Forever", "REALM_ID": "70", "CHARACTERS_DB": "characters",
				"BOT_BRIDGE": "1", "BOT_BRIDGE_MODEL": "gemma4:12b"}}`),
			)
		}
		return nil
	}
	return w, hub
}

func TestAdminSettingsShowWhatRunsNow(t *testing.T) {
	w, _ := githubWorld(t, "t")
	b := w.browser()
	b.signInAdmin()
	page := b.get("/settings?realm=wow-forever-live%2Fworld-normal", true).body
	for _, want := range []string{`value="gemma4:12b"`, `name="Rate.XP.Kill" value="2.0"`, "wow-forever-live-normal"} {
		if !strings.Contains(page, want) {
			t.Errorf("page without %s", want)
		}
	}
}

func TestAdminASettingsChangeIsAPullRequestOnTheSiteRepoAndNothingInTheCluster(t *testing.T) {
	w, hub := githubWorld(t, "t")
	b := w.browser()
	b.signInAdmin()
	r := b.post("/settings", form2("csrf", b.csrf(t), "realm", "wow-forever-live/world-normal", "Rate.XP.Kill", "3",
		"BOT_BRIDGE", "on", "BOT_BRIDGE_MODEL", "gemma4:27b", "Playerbot.World.Enable", "on",
		"AuctionHouseBot.Seller.Enabled", "on", "MMAP_PATHFINDING", ""), true)
	if !strings.Contains(r.body, "Pull request opened") || !strings.Contains(r.body, "pull/9") {
		t.Fatalf("answer %s", r.body)
	}
	env, err := pyyaml.Load([]byte(hub.files["settings/wow-forever-live-normal/forever-env.yaml"]))
	if err != nil {
		t.Fatal(err)
	}
	if name := yamlAt(env, "metadata", "name"); name != "forever-env-normal" {
		t.Errorf("metadata name %v", name)
	}
	if data, ok := yamlAt(env, "data").(*pyyaml.Map); !ok || data.Len() != 1 ||
		yamlAt(data, "BOT_BRIDGE_MODEL") != "gemma4:27b" {
		t.Errorf("data %v", yamlAt(env, "data"))
	}
	over, err := pyyaml.Load([]byte(hub.files["settings/wow-forever-live-normal/overrides.yaml"]))
	if err != nil {
		t.Fatal(err)
	}
	if conf := yamlAt(over, "data", "worldserver.conf"); conf != "# kept comment\nRate.XP.Kill = 3\nBots.Size = High\n" {
		t.Errorf("the first change starts from what runs now: %q", conf)
	}
	if title, _ := hub.pulls[0]["title"].(string); hub.pulls[0]["base"] != "main" ||
		!strings.Contains(title, "Experience from kills 3") {
		t.Errorf("pull %v", hub.pulls[0])
	}
	if len(w.calls(http.MethodPatch))+len(w.calls(http.MethodPost))+len(w.calls(http.MethodPut)) != 0 ||
		w.lastText("action") != "settings" {
		t.Error("the cluster was changed")
	}
}

func TestAdminABadSettingOpensNothing(t *testing.T) {
	w, hub := githubWorld(t, "t")
	b := w.browser()
	b.signInAdmin()
	for _, bad := range [][]string{{"Rate.XP.Kill", "999"}, {"Rate.XP.Kill", "lots"}, {"BOT_BRIDGE_MODEL", "a b"}, {}} {
		b.post("/settings", form2(append([]string{
			"csrf", b.csrf(t), "realm", "wow-forever-live/world-normal", "BOT_BRIDGE", "on",
			"Playerbot.World.Enable", "on", "AuctionHouseBot.Seller.Enabled", "on",
		}, bad...)...), true)
	}
	if len(hub.pulls) != 0 {
		t.Errorf("pulls %v", hub.pulls)
	}
}

func TestAdminWithoutATokenSettingsAreShownAndNeverChanged(t *testing.T) {
	w, hub := githubWorld(t, "")
	b := w.browser()
	b.signInAdmin()
	if !strings.Contains(b.get("/settings", true).body, "not set up here") {
		t.Error("not said")
	}
	b.post("/settings", form2("csrf", b.csrf(t), "realm", "wow-forever-live/world-normal", "Rate.XP.Kill", "3"), true)
	if len(hub.calls) != 0 {
		t.Errorf("calls %v", hub.calls)
	}
}

func TestAdminSyncAsksArgoCDForOneApplication(t *testing.T) {
	w := newAdminWorld(t)
	b := w.browser()
	b.signInAdmin()
	b.post("/releases/sync", form2("csrf", b.csrf(t), "application", "wow-forever-live-normal"), true)
	b.post("/releases/sync", form2("csrf", b.csrf(t), "application", "../x"), true)
	patches := w.calls(http.MethodPatch)
	if len(patches) != 1 ||
		patches[0].path != "/apis/argoproj.io/v1alpha1/namespaces/argocd/applications/wow-forever-live-normal" ||
		string(
			patches[0].body,
		) != `{"operation":{"initiatedBy":{"username":"admin page: admin@example.com"},"sync":{"prune":true}}}` {
		t.Errorf("patches %v", patches)
	}
}

func TestAdminAnAuditRecordIsOneLineWhateverWasTyped(t *testing.T) {
	w := newAdminWorld(t)
	w.a.audit("a@b", "announce", "", "ok", "text", "one\ntwo\r three\u0085four")
	line := strings.TrimSuffix(w.audit.String(), "\n")
	if strings.Count(w.audit.String(), "\n") != 1 || strings.ContainsAny(line, "\r\u0085") {
		t.Fatalf("audit %q", w.audit.String())
	}
	want := `2026-12-20 12:00:00,000 INFO {"time": "2026-12-20T12:00:00Z", "who": "a@b", "action": "announce", "target": "", "result": "ok", "text": "one\ntwo\r three\u0085four"}`
	if line != want {
		t.Errorf("audit %s\nwant  %s", line, want)
	}
}

func TestAdminBehindCloudFrontFailuresCountPerVisitorNotPerCDNAddress(t *testing.T) {
	w := newAdminWorld(t)
	w.a.cfg.ClientIPHeader = "cloudfront-viewer-address"
	b := w.browser()
	edge := map[string]string{"X-Forwarded-For": "203.0.113.9, 10.0.0.5", "Cloudfront-Viewer-Address": "198.51.100.7:5000"}
	for range 10 {
		b.post("/sign-in", form2("email", "x@y", "password", "wrong"), false, edge)
	}
	if !w.a.blocked("198.51.100.7") || w.a.blocked("10.0.0.5") || w.a.blocked("2001:db8::1") {
		t.Error("blocked the wrong visitor")
	}
	edge["Cloudfront-Viewer-Address"] = "2001:db8::1:443"
	b.post("/sign-in", form2("email", "x@y", "password", "wrong"), false, edge)
	if n := len(w.a.failures["2001:db8::1"]); n != 1 {
		t.Errorf("failures %d", n)
	}
}

func TestAdminWithoutTheSettingAVisitorCannotChooseTheirAddress(t *testing.T) {
	w := newAdminWorld(t)
	w.browser().post("/sign-in", form2("email", "x@y", "password", "wrong"), false,
		map[string]string{"Cloudfront-Viewer-Address": "198.51.100.7:5000"})
	if _, ok := w.a.failures["198.51.100.7"]; ok {
		t.Error("the visitor chose their address")
	}
}

func TestAdminHealthz(t *testing.T) {
	w := newAdminWorld(t)
	r := w.browser().get("/healthz", false)
	if r.code != http.StatusOK || r.body != `{"ok":true}` || r.header.Get("Content-Security-Policy") == "" {
		t.Errorf("got %d %s", r.code, r.body)
	}
}

func TestAdminTheActivityTabListsTheAudit(t *testing.T) {
	w := newAdminWorld(t)
	b := w.browser()
	b.signInAdmin()
	page := b.get("/activity", true).body
	if !strings.Contains(page, "<td>admin@example.com</td><td><b>Sign-in</b></td>") {
		t.Errorf("page %s", page)
	}
}

// TestAdminTheLoginServerDownIsSaidSo: bnetserver unreachable or answering something that is not JSON.
func TestAdminTheLoginServerDownIsSaidSo(t *testing.T) {
	w := newAdminWorld(t)
	w.a.BNetHTTP = fakehttp.Client(func(*http.Request) *http.Response { return fakehttp.Text(http.StatusOK, "<html>") })
	r := w.browser().signInAdmin()
	if r.code != http.StatusServiceUnavailable || !strings.Contains(r.body, "The login server cannot be reached.") {
		t.Errorf("got %d %s", r.code, r.body)
	}
}

func TestAdminTheDatabaseDownAtSignInIsSaidSo(t *testing.T) {
	w := newAdminWorld(t)
	b := w.browser()
	b.post("/sign-in", form2("email", adminEmail, "password", "right-password"), false)
	w.dbDown = errors.New("down")
	r := b.post("/sign-in/code", form2("code", "123456"), false)
	if r.code != http.StatusServiceUnavailable || !strings.Contains(r.body, "The database cannot be reached.") ||
		w.sessionCount() != 0 {
		t.Errorf("got %d %s", r.code, r.body)
	}
}

func TestAdminTheCodeStepTakesOnlySixDigits(t *testing.T) {
	w := newAdminWorld(t)
	b := w.browser()
	b.post("/sign-in", form2("email", adminEmail, "password", "right-password"), false)
	for _, code := range []string{"12345", "1234567", "abcdef"} {
		r := b.post("/sign-in/code", form2("code", code), false)
		if r.code != http.StatusBadRequest || !strings.Contains(r.body, "The code is six digits.") {
			t.Errorf("%q: %d", code, r.code)
		}
	}
	// spaces and dashes are dropped
	if r := b.post("/sign-in/code", form2("code", "123 456"), false); r.code != http.StatusSeeOther {
		t.Errorf("123 456: %d %s", r.code, r.body)
	}
}

func TestAdminAMalformedSignInIsRefusedBeforeBnetserver(t *testing.T) {
	w := newAdminWorld(t)
	for _, f := range []url.Values{
		form2("email", "not-an-email", "password", "x"), form2("email", adminEmail, "password", ""),
		form2("email", adminEmail, "password", strings.Repeat("p", 129)),
	} {
		r := w.browser().post("/sign-in", f, false)
		if r.code != http.StatusBadRequest || !strings.Contains(r.body, "Enter your account e-mail and password.") {
			t.Errorf("%v: %d", f, r.code)
		}
	}
	if len(w.bnetLog) != 0 {
		t.Errorf("bnetserver was asked: %v", w.bnetLog)
	}
}

var scriptTag = regexp.MustCompile(`<script[^>]*>`)

// inlineScript reports a <script> without src: what the page's content policy blocks.
func inlineScript(page string) bool {
	for _, tag := range scriptTag.FindAllString(page, -1) {
		if !strings.Contains(tag, "src=") {
			return true
		}
	}
	return false
}

// jsonAt is a decoded JSON value along a path of keys, nil where there is none.
func jsonAt(v any, keys ...string) any {
	for _, k := range keys {
		m, ok := v.(map[string]any)
		if !ok {
			return nil
		}
		v = m[k]
	}
	return v
}

// yamlAt is a loaded YAML value along a path of keys, nil where there is none.
func yamlAt(v any, keys ...string) any {
	for _, k := range keys {
		m, ok := v.(*pyyaml.Map)
		if !ok {
			return nil
		}
		v, _ = m.Get(k)
	}
	return v
}

func TestAdminWrongCodesCountAndABlockedAddressCannotFinishASignIn(t *testing.T) {
	w := newAdminWorld(t, "ADMIN_SIGN_IN_FAILURES_PER_IP_PER_HOUR", "2")
	b := w.browser()
	b.post("/sign-in", form2("email", adminEmail, "password", "right-password"), false)
	for range 2 {
		if r := b.post("/sign-in/code", form2("code", "000000"), false); r.code != http.StatusUnauthorized {
			t.Fatalf("a wrong code: %d", r.code)
		}
	}
	r := b.post("/sign-in/code", form2("code", "123456"), false)
	if r.code != http.StatusSeeOther || r.header.Get("Location") != "/sign-in?why=expired" || w.sessionCount() != 0 {
		t.Errorf("blocked, the right code: %d %q, %d sessions", r.code, r.header.Get("Location"), w.sessionCount())
	}
}

func TestAdminWhenBnetserverGivesUpOnCodesThePendingSignInIsGone(t *testing.T) {
	w := newAdminWorld(t)
	b := w.browser()
	b.post("/sign-in", form2("email", adminEmail, "password", "right-password"), false)
	r := b.post("/sign-in/code", form2("code", "999999"), false)
	if r.code != http.StatusSeeOther || r.header.Get("Location") != "/sign-in?why=codes" {
		t.Fatalf("got %d %q", r.code, r.header.Get("Location"))
	}
	r = b.post("/sign-in/code", form2("code", "123456"), false)
	if r.header.Get("Location") != "/sign-in?why=expired" || w.sessionCount() != 0 {
		t.Errorf("the pending sign-in was used again: %d %q", r.code, r.header.Get("Location"))
	}
}

func TestAdminAPendingSignInIsUsedOnce(t *testing.T) {
	w := newAdminWorld(t)
	b := w.browser()
	b.post("/sign-in", form2("email", adminEmail, "password", "right-password"), false)
	pending := b.cookies[pendingCookie]
	if r := b.post("/sign-in/code", form2("code", "123456"), false); r.code != http.StatusSeeOther {
		t.Fatalf("sign-in: %d", r.code)
	}
	replay := w.browser()
	replay.cookies[pendingCookie] = pending
	r := replay.post("/sign-in/code", form2("code", "123456"), false)
	if r.header.Get("Location") != "/sign-in?why=expired" || w.sessionCount() != 1 {
		t.Errorf("a replayed pending sign-in: %d %q, %d sessions", r.code, r.header.Get("Location"), w.sessionCount())
	}
}

func TestAdminOnlyLevelThreeIsAnAdministratorAndARefusalCounts(t *testing.T) {
	w := newAdminWorld(t, "ADMIN_SIGN_IN_FAILURES_PER_IP_PER_HOUR", "1")
	w.levels[7] = 2
	b := w.browser()
	if r := b.signIn("player@example.com", "right-password", "654321"); r.code != http.StatusForbidden {
		t.Errorf("a game master: %d", r.code)
	}
	if r := w.browser().signInAdmin(); r.code != http.StatusTooManyRequests {
		t.Errorf("after a refused game master the address is not blocked: %d", r.code)
	}
}

func TestAdminATicketNoAccountHasReadsNoLevels(t *testing.T) {
	w := newAdminWorld(t)
	if r := w.browser().signIn("odd@example.com", "right-password", "111111"); r.code != http.StatusForbidden {
		t.Errorf("got %d", r.code)
	}
	if w.levelReads != 0 {
		t.Errorf("%d level reads for an account that does not exist", w.levelReads)
	}
}

func TestAdminASessionInUseStaysOpen(t *testing.T) {
	w := newAdminWorld(t, "ADMIN_IDLE_MINUTES", "30")
	b := w.browser()
	b.signInAdmin()
	for i := range 4 {
		w.mu.Lock()
		w.now = w.now.Add(20 * time.Minute)
		w.mu.Unlock()
		if r := b.get("/activity", false); r.code != http.StatusOK {
			t.Fatalf("seen every 20 minutes, signed out at the %d. visit: %d", i+1, r.code)
		}
	}
}

func TestAdminCookiesAreSecureUnlessTurnedOff(t *testing.T) {
	for _, tc := range []struct {
		value  string
		secure bool
	}{{"yes", true}, {"1", true}, {" 0 ", false}, {"AUTO", false}} {
		w := newAdminWorld(t, "ADMIN_SECURE_COOKIES", tc.value)
		r := w.browser().post("/sign-in", form2("email", adminEmail, "password", "right-password"), false)
		if c := r.header.Get("Set-Cookie"); c == "" || strings.HasSuffix(c, "; Secure") != tc.secure {
			t.Errorf("ADMIN_SECURE_COOKIES=%q: cookie %q", tc.value, c)
		}
	}
}

func TestAdminSignOutDropsTheCookieEvenWithoutASession(t *testing.T) {
	w := newAdminWorld(t)
	b := w.browser()
	b.signInAdmin()
	r := b.post("/sign-out", form2("csrf", b.csrf(t)), false)
	want := `forever_admin=""; expires=Sun, 20 Dec 2026 12:00:00 GMT; Max-Age=0; Path=/; SameSite=lax`
	if got := r.header.Values("Set-Cookie"); !reflect.DeepEqual(got, []string{want}) {
		t.Errorf("signed out: %q", got)
	}
	if got := w.browser().post("/sign-out", form2("csrf", "x"), false).header.Values("Set-Cookie"); !reflect.DeepEqual(
		got, []string{want},
	) {
		t.Errorf("no session: %q", got)
	}
}

func TestAdminEveryRealmActionRefusesAGroupNotConfigured(t *testing.T) {
	for _, tc := range []struct {
		target, refusal string
		form            []string
	}{
		{"/realms/kube-system/world-normal/restart", "No such realm.", []string{"confirm", "world-normal"}},
		{"/realms/kube-system/world-normal/cancel-restart", "No such realm.", nil},
		{"/realms/kube-system/world-normal/stop", "No such realm.", []string{"confirm", "world-normal"}},
		{"/realms/kube-system/world-normal/start", "No such realm.", nil},
		{"/realms/kube-system/world-normal/announce", "No such realm.", []string{"text", "hello"}},
		{"/players/kick", "No such realm.", []string{"realm", "kube-system/world-normal", "player", "Arthas", "reason", "r"}},
		{"/players/ban", "No such realm.", []string{
			"realm", "kube-system/world-normal", "player", "Arthas", "duration", "7d", "reason", "r",
		}},
		{"/players/unban", "A ban is lifted by a world server, and none is running.", []string{
			"realm", "kube-system/world-normal", "account", "5#1",
		}},
		{"/settings", "No such realm.", []string{"realm", "kube-system/world-normal", "Rate.XP.Kill", "3"}},
		{"/console", "No such realm.", []string{"realm", "kube-system/world-normal", "command", "server info"}},
	} {
		w, _ := githubWorld(t, "gh-token")
		charsWorld(w)
		b := w.browser()
		b.signInAdmin()
		r := b.post(tc.target, form2(append([]string{"csrf", b.csrf(t)}, tc.form...)...), true)
		if !strings.Contains(r.body, tc.refusal) {
			t.Errorf("%s: not refused: %.200s", tc.target, r.body)
		}
		if sent := w.sent(); len(sent) != 0 || len(w.calls(http.MethodPatch)) != 0 || len(w.calls(http.MethodPost)) != 0 {
			t.Errorf("%s: sent %v, patched %v", tc.target, sent, w.calls(http.MethodPatch))
		}
	}
}

func TestAdminAPromotionNamesAStage(t *testing.T) {
	w := newAdminWorld(t)
	b := w.browser()
	b.signInAdmin()
	r := b.post(
		"/promote",
		form2("csrf", b.csrf(t), "stage", "Live/../x", "freight", freightID, "confirm", "Live/../x"),
		true,
	)
	if !strings.Contains(r.body, "Choose a stage and a release.") || len(w.calls(http.MethodPost)) != 0 {
		t.Errorf("promoted to a stage that is not a name: %v", w.calls(http.MethodPost))
	}
}

func TestAdminAPlayerActionNamesAWorldServerEvenWhenTheClusterListsMore(t *testing.T) {
	// a deployment carrying the world label that is not a world server: listed by realms, never a kick's target
	w := newAdminWorld(t)
	charsWorld(w)
	w.kubeAnswer = func(r *http.Request) *http.Response {
		if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/deployments") {
			return fakehttp.JSON(http.StatusOK, obj(`{"items": [{"metadata": {"name": "bnetserver"}, "spec": {"replicas": 1},
				"status": {"readyReplicas": 1}}]}`))
		}
		if strings.Contains(r.URL.Path, "/configmaps/forever-env-bnetserver") {
			return fakehttp.JSON(http.StatusOK, obj(`{"data": {"REALM_NAME": "Login", "CHARACTERS_DB": "characters"}}`))
		}
		return nil
	}
	b := w.browser()
	b.signInAdmin()
	for _, action := range []string{"kick", "ban"} {
		b.post("/players/"+action, form2("csrf", b.csrf(t), "realm", "wow-forever-live/bnetserver", "player", "Arthas",
			"reason", "r", "duration", "7d"), true)
	}
	if len(w.sent()) != 0 {
		t.Errorf("sent %v", w.sent())
	}
}
