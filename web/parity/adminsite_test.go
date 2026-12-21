// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: GPL-2.0-or-later

//go:build parity

package parity

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
)

// The administrators' page (app.admin_site, `forever-web admin`) answered by both websites. The Python page's
// Kubernetes client has a fixed ServiceAccount folder and API address, and its GitHub client a fixed address, so both
// websites run in a container of the website's own Python image (its deps stage), each with:
//
//   - a ServiceAccount folder mounted where the pod has it, with a token and this harness's CA;
//   - HTTP(S)_PROXY pointing at a fake proxy here, which terminates TLS for kubernetes.default.svc and api.github.com
//     with certificates of that CA (SSL_CERT_FILE trusts it for GitHub) and answers the world servers' SOAP;
//   - its own fake MySQL, fake bnetserver (BNET_REST_URL, its certificate checked against CA_CERT, the same CA), and
//     the same answers on every fake.
//
// Every route is sent the same requests in the same order, a session kept on each side, and the answers, the
// statements each side ran, the calls each made to Kubernetes, GitHub and the world servers, and the audit lines each
// wrote are compared. Random tokens and the clock are the only things normalised.
//
//	PARITY_DOCKER=<a folder Docker can mount> go test -tags parity -run AdminSite ./web/parity
//
// The image is built from web/Dockerfile's deps stage when it is missing; the Go binary is cross-built for Docker's
// architecture and mounted beside the Python app.

const (
	parityImage   = "forever-web-parity:deps"
	parityFreight = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
)

// testCA is a CA and the certificates it signs.
type testCA struct {
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
	pem  []byte
}

func newCA(t *testing.T) *testCA {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "parity CA"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return &testCA{cert: cert, key: key, pem: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})}
}

func (ca *testCA) leaf(t *testing.T, names ...string) tls.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	serial, _ := rand.Int(rand.Reader, big.NewInt(1<<62))
	tmpl := &x509.Certificate{
		SerialNumber: serial, Subject: pkix.Name{CommonName: names[0]}, DNSNames: names,
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca.cert, &key.PublicKey, ca.key)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}

// recorder keeps what a side asked of a fake, one line each.
type recorder struct {
	lines []string
	mu    sync.Mutex
}

func (r *recorder) add(line string) {
	r.mu.Lock()
	r.lines = append(r.lines, line)
	r.mu.Unlock()
}

func (r *recorder) take() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := r.lines
	r.lines = nil
	return out
}

// adminSiteSide is one website in its container, with its own fakes.
type adminSiteSide struct {
	name      string
	container string
	addr      string
	db        *fakeMySQL
	calls     *recorder // Kubernetes, GitHub and SOAP
	cookies   map[string]string
	csrf      string
}

func jsonAnswer(w http.ResponseWriter, status int, text string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, text)
}

// kubeFake is the cluster: two realm groups with one world server each, Argo CD and Kargo.
func kubeFake(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Path
	if r.Method != http.MethodGet {
		if strings.Contains(path, "/deployments/world-broken") {
			jsonAnswer(w, http.StatusForbidden, `{"kind": "Status", "message": "forbidden"}`)
			return
		}
		status := http.StatusOK
		if r.Method == http.MethodPost {
			status = http.StatusCreated
		}
		jsonAnswer(w, status, `{}`)
		return
	}
	group := ""
	if parts := strings.Split(path, "/"); len(parts) > 5 {
		group = parts[5]
		if strings.HasPrefix(path, "/api/v1/") {
			group = parts[4]
		}
	}
	switch {
	case strings.HasSuffix(path, "/deployments"):
		jsonAnswer(w, 200, `{"items": [{"metadata": {"name": "world-normal"}, "spec": {"replicas": 1,
			"selector": {"matchLabels": {"app": "world"}}, "template": {"spec": {"containers": [{"name": "worldserver",
			"image": "r.example/forever-trinitycore:v1-`+group+`"}]}}}, "status": {"readyReplicas": 1, "updatedReplicas": 1}}]}`)
	case strings.HasSuffix(path, "/pods"):
		jsonAnswer(w, 200, `{"items": [{"metadata": {"labels": {"app": "world"}}, "status": {"containerStatuses":
			[{"name": "worldserver", "restartCount": 2}, {"name": "sidecar", "restartCount": 5}]}}]}`)
	case strings.Contains(path, "/configmaps/forever-env-normal"):
		if strings.Contains(group, "ptr") {
			jsonAnswer(w, 200, `{"data": {"REALM_NAME": "PTR <Test>", "REALM_ID": "80", "CHARACTERS_DB": "characters_ptr"}}`)
			return
		}
		jsonAnswer(w, 200, `{"data": {"REALM_NAME": "Forever", "REALM_ID": "70", "CHARACTERS_DB": "characters",
			"BOT_BRIDGE": "1", "BOT_BRIDGE_MODEL": "gemma4:12b", "Playerbot.World.MaxBots": "lots"}}`)
	case strings.Contains(path, "/configmaps/overrides-normal"):
		if strings.Contains(group, "ptr") {
			jsonAnswer(w, http.StatusNotFound, `{"kind": "Status"}`)
			return
		}
		jsonAnswer(w, 200, `{"data": {"worldserver.conf": "# kept comment\nRate.XP.Kill = 2\nBots.Size = High\n"}}`)
	case strings.HasSuffix(path, "/applications"):
		jsonAnswer(w, 200, `{"items": [
			{"metadata": {"name": "login"}, "spec": {"source": {"repoURL": "https://github.com/blairham/ForeverSite.git"}},
			 "status": {"sync": {"status": "Synced"}, "health": {"status": "Healthy"}}},
			{"metadata": {"name": "wow-forever-live-normal"}, "status": {"sync": {"status": "OutOfSync"}, "health": {"status": "Progressing"}}},
			{"metadata": {"name": "odd"}}]}`)
	case strings.HasSuffix(path, "/freights"):
		jsonAnswer(w, 200, `{"items": [
			{"metadata": {"name": "`+parityFreight+`", "creationTimestamp": "2026-12-16T00:00:00Z"}, "alias": "happy-fox",
			 "images": [{"tag": "v0.1.43-rc.7"}, {"tag": "v0.1.43-rc.7"}], "status": {"verifiedIn": {"ptr": {}}}},
			{"metadata": {"name": "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", "creationTimestamp": "2026-12-17T00:00:00Z",
			 "labels": {"kargo.akuity.io/alias": "sad-owl"}}, "images": [{"tag": "v0.1.44"}, {"tag": "v0.1.44-b"}], "status": {}}]}`)
	case strings.HasSuffix(path, "/stages"):
		jsonAnswer(w, 200, `{"items": [
			{"metadata": {"name": "live"}, "spec": {"requestedFreight": [{"sources": {"stages": ["ptr"]}}]},
			 "status": {"lastPromotion": {"status": {"phase": "Succeeded"}}}},
			{"metadata": {"name": "ptr"}, "spec": {"requestedFreight": [{"sources": {"direct": true}}]},
			 "status": {"freightHistory": [{"items": {"x": {"name": "`+parityFreight+`"}}}], "currentPromotion": {"name": "p1"}}}]}`)
	default:
		jsonAnswer(w, http.StatusNotFound, `{"kind": "Status"}`)
	}
}

// githubFake is the site repo: both settings files there, the pull request opened.
func githubFake(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, "/repos/blairham/ForeverSite")
	stub := "# the site's file\napiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: %s\n  namespace: wow-forever-live\ndata:\n  KEEP: \"yes\"\n  NOTE: |\n    two\n    lines\n"
	switch {
	case r.Method == http.MethodGet && strings.HasPrefix(path, "/contents/settings/wow-forever-live-normal/"):
		name := strings.TrimSuffix(filepath.Base(path), ".yaml")
		text := fmt.Sprintf(stub, name+"-normal")
		jsonAnswer(w, 200, fmt.Sprintf(
			`{"content": %q, "sha": "blob-%s"}`,
			base64.StdEncoding.EncodeToString([]byte(text))[:20]+"\n"+base64.StdEncoding.EncodeToString([]byte(text))[20:],
			name,
		))
	case r.Method == http.MethodGet && strings.HasPrefix(path, "/contents/"):
		jsonAnswer(w, http.StatusNotFound, `{"message": "Not Found"}`)
	case path == "/git/ref/heads/main":
		jsonAnswer(w, 200, `{"object": {"sha": "abc"}}`)
	case path == "/git/refs" || r.Method == http.MethodPut:
		jsonAnswer(w, http.StatusCreated, `{}`)
	case path == "/pulls":
		jsonAnswer(w, http.StatusCreated, `{"html_url": "https://github.com/blairham/ForeverSite/pull/9"}`)
	default:
		jsonAnswer(w, http.StatusNotFound, `{"message": "no"}`)
	}
}

var soapCommand = regexp.MustCompile(`<command>(.*)</command>`)

// worldFake is a world server's SOAP.
func worldFake(w http.ResponseWriter, r *http.Request, body []byte) {
	m := soapCommand.FindSubmatch(body)
	cmd := ""
	if m != nil {
		cmd = string(m[1])
	}
	result := func(msg string) {
		fmt.Fprintf(w, `<SOAP-ENV:Envelope><SOAP-ENV:Body><ns1:executeCommandResponse><result>%s</result>`+
			`</ns1:executeCommandResponse></SOAP-ENV:Body></SOAP-ENV:Envelope>`, msg)
	}
	switch {
	case strings.HasPrefix(r.Host, "world-normal.wow-forever-ptr") && strings.HasPrefix(cmd, "announce down"):
		w.WriteHeader(http.StatusBadGateway) // a proxy that cannot reach it
	case strings.HasPrefix(cmd, "bnetaccount create exists"):
		w.WriteHeader(500)
		fmt.Fprint(
			w,
			`<SOAP-ENV:Envelope><SOAP-ENV:Body><SOAP-ENV:Fault><faultstring>Account with this name already exist!</faultstring></SOAP-ENV:Fault></SOAP-ENV:Body></SOAP-ENV:Envelope>`,
		)
	case strings.HasPrefix(cmd, "bnetaccount create"):
		result("Battle.net account created: " + strings.ToUpper(strings.Fields(cmd)[2]) + " with game account 42#1&#xD;\n")
	case strings.HasPrefix(cmd, "server info"):
		result("Uptime: 1 hour &amp; 2 minutes&#xD;\nline two")
	case strings.HasPrefix(cmd, "nothing"):
		result("")
	default:
		result("ok")
	}
}

// proxy is the containers' HTTP(S)_PROXY: TLS for the cluster and GitHub with the CA's certificates, plain HTTP for
// the world servers.
func proxy(t *testing.T, ca *testCA, rec *recorder) string {
	t.Helper()
	certs := map[string]tls.Certificate{
		"kubernetes.default.svc": ca.leaf(t, "kubernetes.default.svc"),
		"api.github.com":         ca.leaf(t, "api.github.com"),
	}
	record := func(r *http.Request, body []byte) {
		line := r.Method + " " + r.Host + r.URL.Path
		if r.URL.RawQuery != "" {
			line += "?" + r.URL.RawQuery
		}
		if ct := r.Header.Get("Content-Type"); ct != "" {
			line += " [" + ct + "]"
		}
		if a := r.Header.Get("Authorization"); a != "" {
			line += " [" + a + "]"
		}
		if len(body) > 0 {
			line += " " + string(body)
		}
		rec.add(line)
	}
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		record(r, body)
		if r.TLS != nil && r.TLS.ServerName == "api.github.com" {
			githubFake(w, r)
			return
		}
		kubeFake(w, r)
	})
	l, err := net.Listen("tcp", "0.0.0.0:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{
		ReadHeaderTimeout: 10 * time.Second,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodConnect {
				body, _ := io.ReadAll(r.Body)
				record(r, body)
				worldFake(w, r, body)
				return
			}
			host, _, _ := net.SplitHostPort(r.Host)
			cert, ok := certs[host]
			if !ok {
				http.Error(w, "no tunnel to "+r.Host, http.StatusForbidden)
				return
			}
			conn, buf, err := http.NewResponseController(w).Hijack()
			if err != nil {
				return
			}
			_, _ = buf.WriteString("HTTP/1.1 200 Connection established\r\n\r\n")
			_ = buf.Flush()
			tc := tls.Server(conn, &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12})
			go (&http.Server{Handler: inner, ReadHeaderTimeout: 10 * time.Second}).Serve(&oneConn{conn: tc})
		}),
	}
	go func() { _ = srv.Serve(l) }()
	t.Cleanup(func() { _ = srv.Close() })
	_, port, _ := net.SplitHostPort(l.Addr().String())
	return port
}

// oneConn is a listener of one connection.
type oneConn struct {
	conn net.Conn
	done bool
	mu   sync.Mutex
	wait chan struct{}
}

func (o *oneConn) Accept() (net.Conn, error) {
	o.mu.Lock()
	if !o.done {
		o.done = true
		o.wait = make(chan struct{})
		o.mu.Unlock()
		return o.conn, nil
	}
	wait := o.wait
	o.mu.Unlock()
	<-wait
	return nil, net.ErrClosed
}

func (o *oneConn) Close() error {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.wait != nil {
		select {
		case <-o.wait:
		default:
			close(o.wait)
		}
	}
	return nil
}

func (o *oneConn) Addr() net.Addr { return o.conn.LocalAddr() }

// bnetFake is bnetserver's REST login, over TLS with a certificate of the CA (not for its address: the page checks
// the CA only).
func bnetFake(t *testing.T, ca *testCA) string {
	t.Helper()
	accounts := map[string][3]string{
		"ADMIN@EXAMPLE.COM":  {"right-password", "123456", "TC-ADMIN"},
		"PLAYER@EXAMPLE.COM": {"right-password", "654321", "TC-PLAYER"},
		"NOAUTH@EXAMPLE.COM": {"right-password", "", "TC-NOAUTH"},
		"ODD@EXAMPLE.COM":    {"right-password", "111111", "TC-ODD"},
	}
	var mu sync.Mutex
	sessions := map[string]string{}
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Inputs []struct {
				ID    string `json:"input_id"`
				Value string `json:"value"`
			} `json:"inputs"`
		}
		data, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(data, &body)
		inputs := map[string]string{}
		for _, in := range body.Inputs {
			inputs[in.ID] = in.Value
		}
		mu.Lock()
		defer mu.Unlock()
		if strings.HasSuffix(r.URL.Path, "/login/") {
			if inputs["account_name"] == "broken@example.com" {
				jsonAnswer(w, 200, `not json`)
				return
			}
			account, ok := accounts[strings.ToUpper(inputs["account_name"])]
			if !ok || account[0] != inputs["password"] {
				jsonAnswer(w, 200, `{"authentication_state": "LOGIN", "error_code": "UNABLE_TO_DECODE"}`)
				return
			}
			if account[1] == "" {
				jsonAnswer(w, 200, `{"authentication_state": "DONE", "login_ticket": "`+account[2]+`"}`)
				return
			}
			sid := fmt.Sprintf("s%d", len(sessions))
			sessions[sid] = strings.ToUpper(inputs["account_name"])
			w.Header().Set("Set-Cookie", "JSESSIONID="+sid+"; Path=/; Secure; HttpOnly")
			jsonAnswer(w, 200, `{"authentication_state": "AUTHENTICATOR"}`)
			return
		}
		sid := ""
		if c, err := r.Cookie("JSESSIONID"); err == nil {
			sid = c.Value
		}
		email := sessions[sid]
		switch {
		case email == "":
			jsonAnswer(w, 200, `{"authentication_state": "DONE"}`)
		case inputs["authenticator_input"] == "999999":
			jsonAnswer(w, 200, `{"authentication_state": "LOCKED"}`)
		case inputs["authenticator_input"] != accounts[email][1]:
			jsonAnswer(w, 200, `{"authentication_state": "AUTHENTICATOR"}`)
		default:
			jsonAnswer(w, 200, `{"authentication_state": "DONE", "login_ticket": "`+accounts[email][2]+`"}`)
		}
	}))
	l, err := net.Listen("tcp", "0.0.0.0:0")
	if err != nil {
		t.Fatal(err)
	}
	srv.Listener = l
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{ca.leaf(t, "bnetserver.example")}, MinVersion: tls.VersionTLS12}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	_, port, _ := net.SplitHostPort(l.Addr().String())
	return port
}

// adminSiteDB answers the page's statements.
func adminSiteDB(sql string) sqlAnswer {
	rows := func(columns []string, rows ...[]any) sqlAnswer { return sqlAnswer{columns: columns, rows: rows} }
	has := func(s string) bool { return strings.Contains(sql, s) }
	switch {
	case has("FROM auth.battlenet_accounts WHERE LoginTicket = "):
		cols := []string{"id", "email"}
		switch {
		case has("'TC-ADMIN'"):
			return rows(cols, []any{int64(1), "ADMIN@EXAMPLE.COM"})
		case has("'TC-PLAYER'"):
			return rows(cols, []any{int64(7), "PLAYER@EXAMPLE.COM"})
		}
		return rows(cols)
	case has("COALESCE(MAX(aa.SecurityLevel), 0) FROM auth.account a LEFT JOIN"):
		cols := []string{"id", "username", "level"}
		switch {
		case has("a.battlenet_account = 1 "):
			return rows(cols, []any{int64(2), "1#1", int64(3)})
		case has("a.battlenet_account = 7 "):
			return rows(cols, []any{int64(9), "7#1", int64(0)})
		}
		return rows(cols)
	case has("SELECT COUNT(*) FROM `characters`.characters"):
		return rows([]string{"COUNT(*)"}, []any{int64(4)})
	case has("SELECT COUNT(*) FROM `characters_ptr`.characters"):
		return sqlAnswer{err: &sqlError{"Unknown database 'characters_ptr'", 1049}}
	case has("playerbot_v2_account"):
		return sqlAnswer{err: &sqlError{"Table 'characters.playerbot_v2_account' doesn't exist", 1146}}
	case has("SELECT c.name FROM `characters`.characters"):
		return rows([]string{"name"}, []any{"Arthas"})
	case has("SELECT c.name, c.level, c.online, a.username, b.email FROM `characters`"):
		return rows([]string{"name", "level", "online", "username", "email"},
			[]any{"Arthas", int64(60), int64(1), "5#1", "ARTHAS@EXAMPLE.COM"},
			[]any{"Boss", int64(70), int64(0), "1#1", "ADMIN@EXAMPLE.COM"},
			[]any{"Ghost", int64(1), int64(0), "6#1", nil})
	case has("SELECT c.name, c.level, c.online, a.username, b.email FROM `characters_ptr`"):
		return sqlAnswer{err: &sqlError{"Unknown database 'characters_ptr'", 1049}}
	case has("SELECT c.name, a.battlenet_account FROM `characters`.characters"):
		cols := []string{"name", "battlenet_account"}
		switch {
		case has("c.name = 'Arthas'") || has("c.name = 'arthas'"):
			return rows(cols, []any{"Arthas", int64(5)})
		case has("c.name = 'Boss'"):
			return rows(cols, []any{"Boss", int64(1)})
		case has("c.name = 'Gm'"):
			return rows(cols, []any{"Gm", int64(9)})
		}
		return rows(cols)
	case has("SELECT COALESCE(MAX(aa.SecurityLevel), 0) FROM auth.account a JOIN"):
		if has("= 9") {
			return rows([]string{"level"}, []any{int64(3)})
		}
		return rows([]string{"level"}, []any{int64(0)})
	case has("FROM auth.account_banned ab"):
		return rows([]string{"username", "email", "bandate", "unbandate", "banreason", "now"},
			[]any{"5#1", "ARTHAS@EXAMPLE.COM", int64(1000), int64(1000 + 2*86400 + 5), "gold <selling>", int64(1000)},
			[]any{"6#1", nil, int64(900), int64(900), nil, int64(1000)})
	case has("FROM auth.battlenet_accounts ba LEFT JOIN"):
		return rows([]string{"id", "email", "battle_tag", "level"},
			[]any{int64(1), "ADMIN@EXAMPLE.COM", nil, int64(3)},
			[]any{int64(7), "PLAYER@EXAMPLE.COM", "Arthas#4821", int64(1)},
			[]any{int64(8), "JAINA@EXAMPLE.COM", nil, int64(0)})
	case strings.HasPrefix(sql, "SELECT a.battlenet_account, a.id, a.username, aa.RealmID, aa.SecurityLevel"):
		return rows([]string{"battlenet_account", "id", "username", "RealmID", "SecurityLevel"},
			[]any{int64(1), int64(2), "1#1", int64(-1), int64(3)},
			[]any{int64(7), int64(9), "7#1", int64(-1), int64(1)},
			[]any{int64(7), int64(10), "7#2", int64(74), int64(2)},
			[]any{int64(7), int64(12), "7#3", int64(99), int64(5)})
	case sql == "SELECT id, name FROM auth.realmlist ORDER BY id":
		return rows([]string{"id", "name"}, []any{int64(70), "Forever"}, []any{int64(74), "PTR"})
	case strings.HasPrefix(sql, "SELECT username, battlenet_account FROM auth.account WHERE id = "):
		cols := []string{"username", "battlenet_account"}
		switch {
		case strings.HasSuffix(sql, "= 9"):
			return rows(cols, []any{"7#1", int64(7)})
		case strings.HasSuffix(sql, "= 2"):
			return rows(cols, []any{"1#1", int64(1)})
		case strings.HasSuffix(sql, "= 5"):
			return rows(cols, []any{"LEGACY", nil})
		}
		return rows(cols)
	case strings.HasPrefix(sql, "SELECT"):
		return sqlAnswer{err: &sqlError{"the parity fake does not know: " + sql, 1064}}
	}
	return sqlAnswer{}
}

func docker(t *testing.T, args ...string) string {
	t.Helper()
	out, err := exec.Command("docker", args...).CombinedOutput() //nolint:gosec // the harness's own containers
	if err != nil {
		t.Fatalf("docker %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

// adminSiteSides starts both pages in their containers.
func adminSiteSides(t *testing.T) (py, golang *adminSiteSide) {
	t.Helper()
	mountRoot := os.Getenv("PARITY_DOCKER")
	if mountRoot == "" {
		t.Skip("PARITY_DOCKER is not set")
	}
	if _, err := exec.Command("docker", "image", "inspect", parityImage).CombinedOutput(); err != nil {
		docker(t, "build", "-q", "--target", "deps", "-t", parityImage, "..")
	}
	dir, err := os.MkdirTemp(mountRoot, "admin-parity-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	arch := docker(t, "version", "--format", "{{.Server.Arch}}")
	build := exec.Command("go", "build", "-o", filepath.Join(dir, "forever-web"), "./cmd/forever-web")
	build.Dir = ".."
	build.Env = append(os.Environ(), "GOOS=linux", "GOARCH="+arch, "CGO_ENABLED=0")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	ca := newCA(t)
	writeFile(t, filepath.Join(dir, "ca.pem"), string(ca.pem))
	writeFile(t, filepath.Join(dir, "sa", "token"), "sa-token\n")
	writeFile(t, filepath.Join(dir, "sa", "ca.crt"), string(ca.pem))
	writeFile(t, filepath.Join(dir, "sa", "namespace"), "forever-admin")
	app, err := filepath.Abs(filepath.Join("..", "app"))
	if err != nil {
		t.Fatal(err)
	}
	run := func(name string, command ...string) *adminSiteSide {
		s := &adminSiteSide{name: name, calls: &recorder{}, cookies: map[string]string{}}
		s.db = newFakeMySQLAt(t, "0.0.0.0:0", adminSiteDB)
		_, dbPort, _ := net.SplitHostPort(s.db.addr)
		proxyPort := proxy(t, ca, s.calls)
		bnetPort := bnetFake(t, ca)
		env := []string{
			"DB_HOST=host.docker.internal", "DB_PORT=" + dbPort, "DB_PASSWORD=pw", "SOAP_PASSWORD=soap-pw",
			"SOAP_USER=foreverweb", "CA_CERT=/parity/ca.pem", "SSL_CERT_FILE=/parity/ca.pem",
			"BNET_REST_URL=https://host.docker.internal:" + bnetPort + "/bnetserver/",
			"ADMIN_GROUPS=wow-forever-live, wow-forever-ptr,", "ADMIN_SECURE_COOKIES=auto", "GITHUB_TOKEN=gh-token",
			"ADMIN_SIGN_IN_FAILURES_PER_IP_PER_HOUR=12", "HTTP_PROXY=http://host.docker.internal:" + proxyPort,
			"HTTPS_PROXY=http://host.docker.internal:" + proxyPort, "NO_PROXY=host.docker.internal", "LANG=C.UTF-8",
			"TZ=UTC", "PYTHONDONTWRITEBYTECODE=1",
		}
		args := []string{
			"run", "-d", "--rm", "--name", "forever-admin-parity-" + name + "-" + filepath.Base(dir),
			"--add-host=host.docker.internal:host-gateway", "-p", "127.0.0.1::8001", "-w", "/srv",
			"-v", app + ":/srv/app:ro", "-v", dir + ":/parity:ro",
			"-v", filepath.Join(dir, "sa") + ":/var/run/secrets/kubernetes.io/serviceaccount:ro",
		}
		for _, e := range env {
			args = append(args, "-e", e)
		}
		args = append(args, parityImage)
		s.container = docker(t, append(args, command...)...)
		t.Cleanup(func() { _ = exec.Command("docker", "rm", "-f", s.container).Run() })
		port := docker(t, "port", s.container, "8001/tcp")
		s.addr = port[strings.LastIndex(port, "\n")+1:]
		deadline := time.Now().Add(60 * time.Second)
		for {
			if r, err := send(s.addr, request{method: "GET", target: "/healthz"}); err == nil && r.status == 200 {
				break
			}
			if time.Now().After(deadline) {
				logs, _ := exec.Command("docker", "logs", s.container).CombinedOutput()
				t.Fatalf("%s did not start:\n%s", name, logs)
			}
			time.Sleep(200 * time.Millisecond)
		}
		s.db.take()
		s.calls.take()
		return s
	}
	py = run("python", "/venv/bin/uvicorn", "app.admin_site:app", "--host", "0.0.0.0", "--port", "8001",
		"--no-proxy-headers", "--no-access-log")
	golang = run("go", "/parity/forever-web", "admin", "-addr", ":8001", "-static", "/srv/app/static")
	return py, golang
}

// adminStep is one request of the session, its {csrf} filled from each side's own page.
type adminStep struct {
	request
	// cookies sends the side's cookies; false sends none.
	cookies bool
}

func step(method, target string, form ...string) adminStep {
	s := adminStep{request: request{method: method, target: target}, cookies: true}
	if method == http.MethodPost {
		s.headers = [][2]string{urlencoded}
		v := url.Values{}
		var parts []string
		for i := 0; i+1 < len(form); i += 2 {
			parts = append(parts, url.QueryEscape(form[i])+"="+url.QueryEscape(form[i+1]))
		}
		_ = v
		s.body = strings.Join(parts, "&")
	}
	return s
}

func (s adminStep) with(headers ...[2]string) adminStep {
	s.headers = append(append([][2]string{}, s.headers...), headers...)
	return s
}

func (s adminStep) bare() adminStep { s.cookies = false; return s }

func (s adminStep) because(known string) adminStep { s.known = known; return s }

func adminSiteSteps() []adminStep {
	get := func(target string) adminStep { return step(http.MethodGet, target) }
	post := func(target string, form ...string) adminStep { return step(http.MethodPost, target, form...) }
	act := func(target string, form ...string) adminStep {
		return post(target, append([]string{"csrf", "{csrf}"}, form...)...)
	}
	live := "/realms/wow-forever-live/world-normal/"
	ptr := "/realms/wow-forever-ptr/world-normal/"
	steps := []adminStep{
		// routing and the middleware
		get("/healthz"),
		get("/nope"),
		get("/releases/"),
		get("/healthz?x=1"),
		get("/sign-out"),
		step(http.MethodDelete, "/"),
		get("/static/admin/admin.css"),
		get("/static/admin/nope.css"),
		get("/static/../app/main.py"),
		step(http.MethodHead, "/sign-in"),
		// signed out
		get("/"),
		get("/releases"),
		get("/activity"),
		get("/players"),
		get("/accounts"),
		get("/settings"),
		get("/console"),
		act(live + "restart"),
		act("/promote", "stage", "live", "freight", parityFreight),
		get("/sign-in"),
		get("/sign-in?why=expired"),
		get("/sign-in?why=codes"),
		get("/sign-in?why=%3Cb%3E"),
		// sign-in refused
		post("/sign-in", "email", "not-an-email", "password", "x"),
		post("/sign-in", "email", "ADMIN@EXAMPLE.COM", "password", ""),
		post("/sign-in", "email", "ADMIN@EXAMPLE.COM", "password", strings.Repeat("p", 129)),
		post("/sign-in", "email", " admin@example.com ", "password", "wrong"),
		post("/sign-in", "email", "noauth@example.com", "password", "right-password"),
		post("/sign-in", "email", "broken@example.com", "password", "right-password"),
		post("/sign-in/code", "code", "123456"),
		post("/sign-in/code", "code", "123456").with([2]string{"Cookie", "forever_admin_pending=forged"}).bare(),
		// a player: right password and code, not an administrator
		post(
			"/sign-in",
			"email",
			"player@example.com",
			"password",
			"right-password",
		).with([2]string{"X-Forwarded-Proto", "https"}),
		post("/sign-in/code", "code", "654321"),
		// a code bnetserver gives up on, then a ticket the database does not know
		post("/sign-in", "email", "admin@example.com", "password", "right-password"),
		post("/sign-in/code", "code", "999999"),
		post("/sign-in/code", "code", "123456"),
		post("/sign-in", "email", "odd@example.com", "password", "right-password"),
		post("/sign-in/code", "code", "111111"),
		// the administrator
		post(
			"/sign-in",
			"email",
			"admin@example.com",
			"password",
			"right-password",
		).with([2]string{"CloudFront-Forwarded-Proto", "https"}),
		post("/sign-in/code", "code", "12345"),
		post("/sign-in/code", "code", "12 34 5a"),
		post("/sign-in/code", "code", "000000"),
		post("/sign-in/code", "code", "١٢٣٤٥٦"),
		post("/sign-in", "email", "admin@example.com", "password", "right-password"),
		post("/sign-in/code", "code", "123-456"),
		// every page
		get("/"),
		get("/?realm=wow-forever-ptr/world-normal"),
		get("/?realm=wow-forever-live%2Fworld-normal"),
		get("/?realm=bogus&message=call+me"),
		get("/releases"),
		get("/activity"),
		get("/players"),
		get("/players?q=ar"),
		get("/players?q=%25_%5C"),
		get("/players?q=" + strings.Repeat("x", 120)),
		get("/accounts"),
		get("/accounts?q=PLAYER"),
		get("/settings"),
		get("/settings?realm=wow-forever-ptr/world-normal"),
		get(
			"/settings?realm=wow-forever-live/world-normal",
		),
		get("/console"),
		get("/console?realm=wow-forever-ptr/world-normal"),
		// the realms' actions
		act(live + "restart"),
		act(live+"restart", "confirm", "world-normal"),
		act(live+"restart", "minutes", "5", "reason", " New   version "),
		get("/?realm=wow-forever-live/world-normal"),
		act(
			live + "cancel-restart",
		),
		act(live+"restart", "minutes", "abc"),
		act(live+"restart", "minutes", "7", "reason", "x"),
		act(live+"restart", "minutes", "5", "reason", "0 x"),
		act(live+"restart", "minutes", "5", "reason", ""),
		act(live+"restart", "minutes", "1_0", "reason", "x"),
		act(live+"restart", "minutes", " 10 ", "reason", "Soon"),
		act(
			live+"restart",
			"minutes",
			"5.0",
			"reason",
			"y",
		),
		act(live+"restart", "minutes", "99999999999999999999", "reason", "y"),
		act(ptr + "restart"),
		act(live + "stop"),
		act(live+"stop", "confirm", "world-normal"),
		act(live + "start"),
		act(live+"announce", "text", " Hello   there "),
		act(live+"announce", "text", "a|cff0000 colour"),
		act(live+"announce", "text", ""),
		act(live+"announce", "text", strings.Repeat("é", 151)),
		act(ptr+"announce", "text", "down now"),
		act("/realms/kube-system/world-normal/restart", "confirm", "world-normal"),
		act("/realms/wow-forever-live/bnetserver/stop"),
		act("/realms/wow-forever-live/world-broken/start"),
		act(live + "restart").with([2]string{"Cookie", "forever_admin=forged"}).bare(),
		post(live+"restart", "csrf", "forged", "confirm", "world-normal"),
		// players
		act(
			"/players/kick",
			"realm",
			"wow-forever-live/world-normal",
			"player",
			" Arthas ",
			"reason",
			"stuck",
			"to",
			"realm",
		),
		act("/players/kick", "realm", "wow-forever-live/world-normal", "player", "Arthas x", "reason", "r"),
		act("/players/kick", "realm", "wow-forever-live/world-normal", "player", "Nobody", "reason", "r"),
		act("/players/kick", "realm", "wow-forever-ptr/world-normal", "player", "Arthas", "reason", "r"),
		act("/players/kick", "realm", "nope", "player", "Arthas", "reason", "r"),
		act("/players/ban", "realm", "wow-forever-live/world-normal", "player", "Arthas", "duration", "7d", "reason", "gold"),
		act("/players/ban", "realm", "wow-forever-live/world-normal", "player", "Boss", "duration", "7d", "reason", "x"),
		act("/players/ban", "realm", "wow-forever-live/world-normal", "player", "Gm", "duration", "7d", "reason", "x"),
		act("/players/ban", "realm", "wow-forever-live/world-normal", "player", "Arthas", "duration", "0", "reason", "x"),
		act("/players/unban", "account", "5#1", "realm", "wow-forever-live/world-normal"),
		act("/players/unban", "account", "7#1", "realm", "wow-forever-live/world-normal"),
		act("/players/unban", "account", "5#1 x", "realm", "wow-forever-live/world-normal"),
		act("/players/unban", "account", "5#1", "realm", ""),
		get("/players"),
		// accounts
		act("/accounts/create", "email", "new@example.com", "password", "Secret-pass1", "battletag", "Newbie"),
		act("/accounts/create", "email", "exists@example.com", "password", "Secret-pass1"),
		act("/accounts/create", "email", "x@example.com", "password", "two words!"),
		act("/accounts/create", "email", "x@example", "password", "Secret-pass1"),
		act("/accounts/create", "email", "y@example.com", "password", "Secret-pass1", "battletag", "1bad"),
		act("/accounts/level", "account", "9", "security", "2", "realm", "70", "q", "PLAYER"),
		act("/accounts/level", "account", "9", "security", "3", "realm", "-1"),
		act("/accounts/level", "account", "9", "security", "3", "realm", "-1", "confirm", "administrator"),
		act("/accounts/level", "account", "2", "security", "0", "realm", "-1"),
		act("/accounts/level", "account", "5", "security", "1", "realm", "-1"),
		act("/accounts/level", "account", "77", "security", "1", "realm", "-1"),
		act("/accounts/level", "account", "9", "security", "4", "realm", "-1"),
		act("/accounts/level", "account", "9", "security", "1", "realm", "99"),
		act("/accounts/level", "account", "x", "security", "y", "realm", "70"),
		act("/accounts/level"),
		// settings
		act("/settings", "realm", "wow-forever-live/world-normal", "Rate.XP.Kill", "3", "BOT_BRIDGE", "on",
			"BOT_BRIDGE_MODEL", "gemma4:27b", "Playerbot.World.Enable", "on", "AuctionHouseBot.Seller.Enabled", "on"),
		get("/settings?realm=wow-forever-live/world-normal"),
		act("/settings", "realm", "wow-forever-live/world-normal", "Rate.XP.Kill", "999"),
		act("/settings", "realm", "wow-forever-live/world-normal", "Rate.XP.Kill", "lots"),
		act("/settings", "realm", "wow-forever-live/world-normal", "BOT_BRIDGE", "on", "Playerbot.World.Enable", "on",
			"AuctionHouseBot.Seller.Enabled", "on", "BOT_BRIDGE_MODEL", "gemma4:12b", "Rate.XP.Kill", "2"),
		act("/settings", "realm", "wow-forever-ptr/world-normal", "Rate.XP.Kill", "3"),
		act("/settings", "realm", "nope/world-normal"),
		// releases
		act("/releases/sync", "application", "wow-forever-live-normal"),
		act("/releases/sync", "application", "../x"),
		act("/promote", "stage", "live", "freight", parityFreight),
		act("/promote", "stage", "live", "freight", parityFreight, "confirm", "live"),
		act("/promote", "stage", "ptr", "freight", "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"),
		act("/promote", "stage", "live", "freight", "xyz"),
		// the console
		act("/console", "realm", "wow-forever-ptr/world-normal", "command", " server info "),
		act("/console", "realm", "wow-forever-ptr/world-normal", "command", "bnetacc cre a@b.c Hunter22x"),
		act("/console", "realm", "wow-forever-ptr/world-normal", "command", "nothing"),
		act("/console", "realm", "wow-forever-ptr/world-normal", "command", "announce down"),
		act("/console", "realm", "kube-system/world-normal", "command", "server info"),
		act("/console", "realm", "wow-forever-ptr/world-normal", "command", "a\nb"),
		act("/console", "realm", "wow-forever-ptr/world-normal", "command", strings.Repeat("x", 1001)),
		get("/console?realm=wow-forever-ptr/world-normal"),
		// the record, then out
		get("/activity"),
		post("/sign-out", "csrf", "forged"),
		get("/accounts"),
		post("/sign-out", "csrf", "ébc"),
		act("/sign-out"),
		get("/"),
	}
	// failures until the address is blocked
	for range 6 {
		steps = append(steps, post("/sign-in", "email", "admin@example.com", "password", "wrong"))
	}
	return append(steps, post("/sign-in", "email", "admin@example.com", "password", "right-password"))
}

var (
	tokenCookie  = regexp.MustCompile(`(forever_admin(?:_pending)?=)[A-Za-z0-9_-]{43}`)
	csrfValue    = regexp.MustCompile(`name="csrf" value="[A-Za-z0-9_-]{32}"`)
	cookieDate   = regexp.MustCompile(`expires=[A-Za-z]{3}, \d\d [A-Za-z]{3} \d{4} \d\d:\d\d:\d\d GMT`)
	clockText    = regexp.MustCompile(`\d{4}-\d\d-\d\d[ T]\d\d:\d\d:\d\dZ?`)
	branchStamp  = regexp.MustCompile(`settings-([a-z0-9-]+)-\d{8}-\d{6}`)
	auditLine    = regexp.MustCompile(`(?m)^\d{4}-\d\d-\d\d \d\d:\d\d:\d\d,\d{3} INFO (\{"time": .*)$`)
	sessionToken = regexp.MustCompile(`forever_admin=([A-Za-z0-9_-]{43})`)
)

func normalise(s string) string {
	s = tokenCookie.ReplaceAllString(s, "${1}<token>")
	s = csrfValue.ReplaceAllString(s, `name="csrf" value="<csrf>"`)
	s = cookieDate.ReplaceAllString(s, "expires=<now>")
	s = branchStamp.ReplaceAllString(s, "settings-$1-<stamp>")
	s = clockText.ReplaceAllString(s, "<clock>")
	// the branch's file contents are base64 of text that holds no clock: compared as they are
	return s
}

func (s *adminSiteSide) send(t *testing.T, st adminStep) response {
	t.Helper()
	r := st.request
	r.body = strings.ReplaceAll(r.body, "%7Bcsrf%7D", url.QueryEscape(s.csrf))
	if st.cookies && len(s.cookies) > 0 {
		names := make([]string, 0, len(s.cookies))
		for k := range s.cookies {
			names = append(names, k)
		}
		sort.Strings(names)
		parts := make([]string, 0, len(names))
		for _, k := range names {
			parts = append(parts, k+"="+s.cookies[k])
		}
		r.headers = append(append([][2]string{}, r.headers...), [2]string{"Cookie", strings.Join(parts, "; ")})
	}
	res, err := send(s.addr, r)
	if err != nil {
		t.Fatalf("%s: %v", s.name, err)
	}
	for _, c := range res.headers["set-cookie"] {
		name, rest, _ := strings.Cut(c, "=")
		value, _, _ := strings.Cut(rest, ";")
		if strings.Contains(strings.ToLower(c), "max-age=0") {
			delete(s.cookies, name)
		} else {
			s.cookies[name] = value
		}
	}
	if m := regexp.MustCompile(`name="csrf" value="([^"]+)"`).FindStringSubmatch(res.body); m != nil {
		s.csrf = m[1]
	}
	for k, v := range res.headers {
		for i := range v {
			v[i] = normalise(v[i])
		}
		res.headers[k] = v
	}
	res.body = normalise(res.body)
	return res
}

// sideCalls is what a side asked of the cluster, GitHub and the world servers during one request, as a sorted set:
// a page reads the realm groups concurrently.
func sideCalls(s *adminSiteSide) string {
	lines := s.calls.take()
	for i := range lines {
		lines[i] = normalise(lines[i])
	}
	sort.Strings(lines)
	return strings.Join(lines, "\n")
}

func TestAdminSiteParity(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("needs Docker")
	}
	py, golang := adminSiteSides(t)
	same, steps := 0, adminSiteSteps()
	nStatements, nCalls := 0, 0
	for _, st := range steps {
		name := st.method + " " + st.target + " " + st.body
		a := py.send(t, st)
		x, xc := statements(py.db.take()), sideCalls(py)
		b := golang.send(t, st)
		y, yc := statements(golang.db.take()), sideCalls(golang)
		if y != "" {
			nStatements += strings.Count(y, "\n") + 1
		}
		if yc != "" {
			nCalls += strings.Count(yc, "\n") + 1
		}
		if testing.Verbose() {
			t.Logf("%-70.70s %d %d", name, a.status, b.status)
		}
		d := diff(a, b)
		if x != y {
			d = strings.TrimPrefix(d+"\n    statements:\n      python "+strings.ReplaceAll(x, "\n", "\n             ")+
				"\n      go     "+strings.ReplaceAll(y, "\n", "\n             "), "\n    ")
		}
		if xc != yc {
			d = strings.TrimPrefix(d+"\n    calls:\n      python "+strings.ReplaceAll(xc, "\n", "\n             ")+
				"\n      go     "+strings.ReplaceAll(yc, "\n", "\n             "), "\n    ")
		}
		switch {
		case d != "" && st.known != "":
			t.Logf("KNOWN DIFFERENCE %s (%s):\n    %s", name, st.known, d)
		case d != "":
			t.Errorf("%s (python %d):\n    %s", name, a.status, d)
		case st.known != "":
			t.Errorf("%s: answered the same, but is listed as a known difference (%s)", name, st.known)
		default:
			same++
		}
	}
	t.Logf("%d of %d admin page requests answered identically, with the same statements and calls", same, len(steps))
	t.Logf("compared %d statements and %d calls to the cluster, GitHub and the world servers", nStatements, nCalls)
	if nStatements < 50 || nCalls < 100 {
		t.Errorf("too few statements or calls were seen: the fakes are not being reached")
	}
	// the audit: the same records, in the same order
	audit := func(s *adminSiteSide) []string {
		logs, _ := exec.Command("docker", "logs", s.container).CombinedOutput()
		var out []string
		for _, m := range auditLine.FindAllStringSubmatch(string(logs), -1) {
			out = append(out, normalise(m[1]))
		}
		return out
	}
	pa, ga := audit(py), audit(golang)
	if strings.Join(pa, "\n") != strings.Join(ga, "\n") {
		t.Errorf(
			"audit lines differ:\n  python:\n    %s\n  go:\n    %s",
			strings.Join(pa, "\n    "),
			strings.Join(ga, "\n    "),
		)
	} else {
		t.Logf("%d audit lines written identically", len(pa))
	}
	if len(pa) < 20 {
		t.Errorf("only %d audit lines: the log is not being read", len(pa))
	}
}
