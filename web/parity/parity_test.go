// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: GPL-2.0-or-later

//go:build parity

// Package parity runs the Python website (uvicorn) and the Go one side by side against the same fakes, sends both the
// same requests, and fails on any difference in status, headers or body.
//
//	PARITY_PYTHON=/path/to/venv/bin/python go test -tags parity -count=1 ./web/parity
//
// PARITY_PYTHON is a Python with web/requirements.txt installed. Nothing here reaches the network or a database: the
// worldserver's SOAP and game port are local fakes, the database is a closed port, and every folder is a temporary
// one. Two headers are left out of the comparison because they cannot match and no client reads them: Date (the
// clock) and Server (uvicorn names itself; Go's net/http sends none).
//
// admin_test.go does the same for the admin API, each website with its own fake MySQL and Ollama (see there), and
// authenticator_test.go compares `forever-web authenticator` with the ForeverDeploy script it replaces.
package parity

import (
	"archive/zip"
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// request is one request, written byte for byte to both servers.
type request struct {
	name    string
	method  string
	target  string // sent as is: percent-escapes and dots reach the server unchanged
	headers [][2]string
	body    string
	// known is why this request is answered differently, on purpose; its difference is reported, not failed on.
	known string
}

func (r request) raw(host string) []byte {
	var b bytes.Buffer
	fmt.Fprintf(&b, "%s %s HTTP/1.1\r\nHost: %s\r\nConnection: close\r\n", r.method, r.target, host)
	for _, h := range r.headers {
		fmt.Fprintf(&b, "%s: %s\r\n", h[0], h[1])
	}
	if r.body != "" || r.method == http.MethodPost {
		fmt.Fprintf(&b, "Content-Length: %d\r\n", len(r.body))
	}
	b.WriteString("\r\n")
	b.WriteString(r.body)
	return b.Bytes()
}

type response struct {
	headers map[string][]string
	body    string
	status  int
}

func send(addr string, r request) (response, error) {
	conn, err := net.DialTimeout("tcp", addr, 5*time.Second)
	if err != nil {
		return response{}, err
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(30 * time.Second))
	// the Host header names the website as a visitor would reach it, the same for both servers
	if _, err := conn.Write(r.raw("play.example.com")); err != nil {
		return response{}, err
	}
	req, _ := http.NewRequest(r.method, "http://x/", nil)
	res, err := http.ReadResponse(bufio.NewReader(conn), req)
	if err != nil {
		return response{}, err
	}
	defer res.Body.Close()
	data, err := io.ReadAll(res.Body)
	if err != nil {
		return response{}, err
	}
	out := response{status: res.StatusCode, body: string(data), headers: map[string][]string{}}
	for k, v := range res.Header {
		switch strings.ToLower(k) {
		case "date", "server":
			continue
		}
		out.headers[strings.ToLower(k)] = v
	}
	if len(res.TransferEncoding) > 0 {
		out.headers["transfer-encoding"] = res.TransferEncoding
	}
	if res.ContentLength >= 0 && out.headers["content-length"] == nil && r.method != http.MethodHead {
		out.headers["content-length"] = []string{strconv.FormatInt(res.ContentLength, 10)}
	}
	return out, nil
}

// diff is how b differs from a, or "".
func diff(a, b response) string {
	var out []string
	if a.status != b.status {
		out = append(out, fmt.Sprintf("status: python %d, go %d", a.status, b.status))
	}
	keys := map[string]bool{}
	for k := range a.headers {
		keys[k] = true
	}
	for k := range b.headers {
		keys[k] = true
	}
	sorted := make([]string, 0, len(keys))
	for k := range keys {
		sorted = append(sorted, k)
	}
	sort.Strings(sorted)
	for _, k := range sorted {
		if strings.Join(a.headers[k], "\n") != strings.Join(b.headers[k], "\n") {
			out = append(out, fmt.Sprintf("header %s: python %q, go %q", k, a.headers[k], b.headers[k]))
		}
	}
	if a.body != b.body {
		out = append(out, "body: "+firstDifference(a.body, b.body))
	}
	return strings.Join(out, "\n    ")
}

func firstDifference(a, b string) string {
	i := 0
	for i < len(a) && i < len(b) && a[i] == b[i] {
		i++
	}
	clip := func(s string) string {
		start := max(0, i-60)
		end := min(len(s), i+60)
		return strconv.Quote(s[start:end])
	}
	return fmt.Sprintf(
		"at byte %d (python %d bytes, go %d bytes)\n      python %s\n      go     %s",
		i,
		len(a),
		len(b),
		clip(a),
		clip(b),
	)
}

// fakeSOAP answers as a worldserver does, by the command: an e-mail starting "exists" is taken, "down" drops the
// connection, "odd" gets an answer without "created"; a name "Full" has no free numbers, "Fails" an unknown command.
func fakeSOAP(t *testing.T) *httptest.Server {
	t.Helper()
	command := regexp.MustCompile(`<command>(.*)</command>`)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		m := command.FindSubmatch(data)
		if m == nil {
			w.WriteHeader(400)
			return
		}
		fields := strings.Fields(string(m[1]))
		fault := func(msg string) {
			w.WriteHeader(500)
			fmt.Fprintf(
				w,
				`<SOAP-ENV:Envelope><SOAP-ENV:Body><SOAP-ENV:Fault><faultcode>SOAP-ENV:Client</faultcode><faultstring>%s</faultstring></SOAP-ENV:Fault></SOAP-ENV:Body></SOAP-ENV:Envelope>`,
				msg,
			)
		}
		result := func(msg string) {
			fmt.Fprintf(
				w,
				`<SOAP-ENV:Envelope><SOAP-ENV:Body><ns1:executeCommandResponse><result>%s</result></ns1:executeCommandResponse></SOAP-ENV:Body></SOAP-ENV:Envelope>`,
				msg,
			)
		}
		switch {
		case len(fields) >= 3 && fields[1] == "create":
			email := fields[2]
			switch {
			case strings.HasPrefix(email, "exists"):
				fault("Account already exist")
			case strings.HasPrefix(email, "down"):
				hj, _ := w.(http.Hijacker)
				conn, _, _ := hj.Hijack()
				_ = conn.Close()
			case strings.HasPrefix(email, "odd"):
				result("Hmm.&#xD;\n")
			default:
				result("Battle.net account created: " + strings.ToUpper(email))
			}
		case len(fields) >= 5 && fields[1] == "set":
			switch fields[4] {
			case "Full":
				fault("That name has no free numbers left, pick another one.")
			case "Fails":
				fault("There is no such subcommand")
			default:
				result("BattleTag of " + fields[3] + " is now " + fields[4] + "#1234.")
			}
		default:
			fault("unknown")
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// world accepts connections, as a worldserver that is up.
func world(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			_ = c.Close()
		}
	}()
	t.Cleanup(func() { _ = l.Close() })
	return l.Addr().String()
}

func closedPort(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	_ = l.Close()
	return addr
}

func freeAddr(t *testing.T) string { return closedPort(t) }

func writeFile(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	// a whole second, so Starlette's float st_mtime and Go's agree on the ETag whatever the clock's precision
	at := time.Unix(1765000000, 0)
	_ = os.Chtimes(path, at, at)
}

func addonZip(t *testing.T, path string) {
	t.Helper()
	var buf bytes.Buffer
	z := zip.NewWriter(&buf)
	w, _ := z.Create("Passport/Passport.toc")
	_, _ = w.Write([]byte("## Interface: 16001\n## Title: Passport\n## Version: 1.0\n"))
	_ = z.Close()
	writeFile(t, path, buf.String())
}

// fixtures is the folders both websites read, and the environment naming them.
func fixtures(t *testing.T) []string {
	t.Helper()
	tmp := t.TempDir()
	soap := fakeSOAP(t)
	worldHost, worldPort, _ := net.SplitHostPort(world(t))
	dbHost, dbPort, _ := net.SplitHostPort(closedPort(t))

	downloads := filepath.Join(tmp, "downloads")
	writeFile(t, filepath.Join(downloads, "Forever.Launcher_1.2.0_x64-setup.exe"), "windows launcher")
	writeFile(t, filepath.Join(downloads, "Forever Launcher 1.1.0.dmg"), "older mac launcher")
	writeFile(t, filepath.Join(downloads, "Forever.Launcher.app.tar.gz"), "mac update")
	writeFile(
		t,
		filepath.Join(downloads, "latest.json"),
		`{"version": "1.2.0", "notes": "Faster start", "pub_date": "2026-12-13T10:00:00Z",
 "platforms": {"darwin-aarch64": {"signature": "SIG-MAC", "url": "https://github.com/o/l/releases/download/v1.2.0/Forever.Launcher.app.tar.gz"},
 "windows-x86_64": {"signature": "SIG-WIN", "url": "https://github.com/o/l/releases/download/v1.2.0/Forever.Launcher_1.2.0_x64-setup.exe"},
 "linux-x86_64": {"signature": "", "url": "x"}}}`,
	)

	addons := filepath.Join(tmp, "addons")
	addonZip(t, filepath.Join(addons, "Passport.zip"))
	writeFile(t, filepath.Join(addons, "shot.png"), "not really a png")
	writeFile(
		t,
		filepath.Join(addons, "catalog.json"),
		`[{"id": "Passport", "name": "Passport", "version": "1.0", "file": "Passport.zip",
 "sha256": "00", "size": 1, "folders": ["Passport"], "summary": "Travel <fast> & \u00e9", "ratio": 0.1, "big": 12345678901234567890}]`,
	)
	writeFile(t, filepath.Join(addons, "sources.json"), "[]")

	news := filepath.Join(tmp, "news")
	writeFile(t, filepath.Join(news, "breaking_news.txt"), "\ufeffServer up\r\n\r\nRaids <open> & ready")
	writeFile(
		t,
		filepath.Join(news, "launcher_news.json"),
		`[{"tag": "Server", "title": "Welcome <b>all</b> & \"you\"", "body": "Raids open", "url": "https://play.example.com/blog/1?a=1&b=2",
 "image": "/static/img/post.png", "date": "2026-12-13", "locales": {"fr": {"tag": "Serveur", "title": "Bienvenue"}}},
 {"title": "Launcher 1.5 \u2014 \u00e9t\u00e9", "url": "javascript:alert(1)", "image": "//evil.example.com/x.png"}]`,
	)

	gamesFile := filepath.Join(tmp, "games", "games.json")
	writeFile(
		t,
		gamesFile,
		`[{"id": "forever", "name": "WoW Forever", "flavor": "forever", "enabled": true, "realms": ["forever"],
 "client": {"products": ["wowf"], "gameDirs": ["_forever_"], "exes": ["Wow.exe"], "portal": "trinity.actual.battle.net", "build": 60895}},
 {"id": "broken"}]`,
	)
	ca := filepath.Join(tmp, "ca", "forever_root_ca.crt")
	writeFile(t, ca, "-----BEGIN CERTIFICATE-----\nMIIBfake\n-----END CERTIFICATE-----\n")

	return []string{
		"PATH=" + os.Getenv("PATH"), "HOME=" + tmp, "LANG=C.UTF-8", "TMPDIR=" + tmp,
		"DB_HOST=" + dbHost, "DB_PORT=" + dbPort, "DB_PASSWORD=pw", "SOAP_PASSWORD=soap-pw", "SOAP_URL=" + soap.URL + "/",
		"WORLD_HOST=" + worldHost, "WORLD_PORT=" + worldPort, "SERVER_NAME=Forever <Test> & Co", "GAME_VERSION=1.60.1",
		"PUBLIC_ADDRESS=play.example.com", "CA_CERT=" + ca, "DOWNLOADS_DIR=" + downloads, "ADDONS_DIR=" + addons,
		"NEWS_DIR=" + news, "GAMES_FILE=" + gamesFile, "COMMUNITY_CACHE=" + filepath.Join(tmp, "community.json"),
		"WOWUP_CACHE=" + filepath.Join(tmp, "wowup.json"), "WOWUP_HUB=0",
		"LAUNCHER_LINUX_URL=https://cdn.example.com/Forever Launcher.AppImage?x=1&y=é",
		"CLIENT_IP_HEADER=X-Forever-Viewer", "CLIENT_IP_SECRET=s3cret",
	}
}

// server is a running website.
type server struct {
	cmd  *exec.Cmd
	log  *bytes.Buffer
	addr string
}

func start(t *testing.T, name string, env []string, args ...string) *server {
	t.Helper()
	cmd := exec.Command(args[0], args[1:]...) //nolint:gosec // the harness's own servers
	cmd.Dir = ".."
	cmd.Env = env
	log := &bytes.Buffer{}
	cmd.Stdout, cmd.Stderr = log, log
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	s := &server{cmd: cmd, log: log}
	t.Cleanup(func() {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		_ = cmd.Wait()
	})
	return s
}

func (s *server) waitUp(t *testing.T, addr string) {
	t.Helper()
	s.addr = addr
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		if r, err := send(addr, request{method: "GET", target: "/healthz"}); err == nil && r.status == 200 {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("%s did not start:\n%s", addr, s.log)
}

func servers(t *testing.T, env []string) (py, golang *server) {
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
	pyAddr, goAddr := freeAddr(t), freeAddr(t)
	pyHost, pyPort, _ := net.SplitHostPort(pyAddr)
	py = start(
		t,
		"python",
		env,
		python,
		"-m",
		"uvicorn",
		"app.main:app",
		"--host",
		pyHost,
		"--port",
		pyPort,
		"--no-proxy-headers",
		"--no-access-log",
	)
	golang = start(t, "go", env, bin, "-addr", goAddr, "-static", "app/static")
	py.waitUp(t, pyAddr)
	golang.waitUp(t, goAddr)
	return py, golang
}

func form(values ...string) string {
	v := url.Values{}
	for i := 0; i+1 < len(values); i += 2 {
		v.Set(values[i], values[i+1])
	}
	return v.Encode()
}

var urlencoded = [2]string{"Content-Type", "application/x-www-form-urlencoded"}

// signup is a sign-up form from its own address, so the sign-up limit only counts where a case means it to.
func signup(name, ip string, extra [][2]string, values ...string) request {
	base := []string{
		"email",
		"player@example.com",
		"password",
		"correcthorse",
		"confirm",
		"correcthorse",
		"battletag",
		"Arthas",
		"website",
		"",
	}
	headers := append([][2]string{urlencoded, {"X-Forwarded-For", ip}}, extra...)
	return request{
		name:    name,
		method:  "POST",
		target:  "/register",
		headers: headers,
		body:    form(append(base, values...)...),
	}
}

func multipartBody() (string, string) {
	var b bytes.Buffer
	w := multipart.NewWriter(&b)
	_ = w.SetBoundary("parityboundary")
	for _, kv := range [][2]string{{"email", "multi@example.com"}, {"password", "correcthorse"}, {"confirm", "correcthorse"}, {"battletag", "Multi"}} {
		_ = w.WriteField(kv[0], kv[1])
	}
	_ = w.Close()
	return b.String(), w.FormDataContentType()
}

func cases() []request {
	get := func(target string, headers ...[2]string) request {
		return request{name: "GET " + target, method: "GET", target: target, headers: headers}
	}
	mp, mpType := multipartBody()
	cdn := func(origin, viewer string) [][2]string {
		h := [][2]string{{"X-Forever-Viewer", viewer}}
		if origin != "" {
			h = append(h, [2]string{"X-Forever-Origin", origin})
		}
		return h
	}
	out := []request{
		// the page, in each language and each way of choosing it
		get("/"),
		get("/?lang=fr"),
		get("/?lang=es"),
		get("/?lang=pt"),
		get("/?lang=en"),
		get("/?lang=xx"),
		get("/?lang=fr&lang=es"),
		get("/?lang"),
		get("/?lang=%66r"),
		get("/?a=1;lang=fr"),
		get(
			"/",
			[2]string{"Cookie", "lang=es"},
		),
		get("/", [2]string{"Cookie", `lang="pt"; other=1`}),
		get("/", [2]string{"Cookie", "lang=zz"}),
		get("/?lang=en", [2]string{"Cookie", "lang=fr"}),
		get(
			"/",
			[2]string{"Accept-Language", "pt-BR,pt;q=0.9,en;q=0.8"},
		),
		get("/", [2]string{"Accept-Language", "de-DE, ES;q=0.5"}),
		get("/", [2]string{"Accept-Language", "*"}),
		{name: "HEAD /", method: "HEAD", target: "/"},
		// status
		get("/api/status"),
		{name: "HEAD /api/status", method: "HEAD", target: "/api/status"},
		{name: "POST /api/status", method: "POST", target: "/api/status"},
		{name: "OPTIONS /healthz", method: "OPTIONS", target: "/healthz"},
		{name: "DELETE /register", method: "DELETE", target: "/register"},
		get("/api/status/"),
		get("/api/status/?x=1&y=%20"),
		get("/api/status//"),
		get("/healthz"),
		get("/healthz%0A"),
		get("/healthz/%0A"),
		get("/nope"),
		get("/nope/"),
		get("/%7E"),
		get("/api/"),
		get("/api"),
		// downloads
		get("/download/windows"),
		get("/download/macos"),
		get("/download/linux"),
		get("/download/plan9"),
		get("/download/"),
		get("/download/windows/"),
		get("/download/WINDOWS"),
		get("/download/windows", [2]string{"Range", "bytes=0-6"}),
		get("/download/windows", [2]string{"Range", "bytes=-3"}),
		get("/download/windows", [2]string{"Range", "bytes=5-"}),
		get("/download/windows", [2]string{"Range", "bytes=99-"}),
		get("/download/windows", [2]string{"Range", "items=0-1"}),
		get("/download/windows", [2]string{"Range", "bytes"}),
		get("/download/windows", [2]string{"Range", "bytes=x"}),
		get("/download/windows", [2]string{"Range", "bytes=5-2"}),
		get("/download/windows", [2]string{"Range", "bytes=0-1"}, [2]string{"If-Range", `"nope"`}),
		get("/download/windows", [2]string{"If-None-Match", "*"}),
		{name: "HEAD /download/windows", method: "HEAD", target: "/download/windows"},
		// self-update
		get("/api/launcher/update/windows/x86_64/1.0.0"),
		get("/api/launcher/update/darwin/aarch64/1.0.0"),
		get(
			"/api/launcher/update/windows/x86_64/1.0.0",
			[2]string{"X-Forwarded-Proto", "https, http"},
			[2]string{"X-Forwarded-Host", "cdn.example.com, x"},
		),
		get("/api/launcher/update/windows/x86_64/1.0.0", [2]string{"X-Forwarded-Proto", "HTTPS"}),
		get("/api/launcher/update/linux/x86_64/1.0.0"),
		get("/api/launcher/update/plan9/x86_64/1.0.0"),
		get("/api/launcher/update/win%20dows/x86_64/1.0.0"),
		get("/api/launcher/update/windows/x86_64"),
		get(
			"/api/launcher/files/Forever.Launcher_1.2.0_x64-setup.exe",
		),
		get("/api/launcher/files/Forever.Launcher.app.tar.gz"),
		get(
			"/api/launcher/files/latest.json",
		),
		get("/api/launcher/files/..%2Flatest.json"),
		get("/api/launcher/files/nope.exe"),
		// the CA certificate
		get("/forever_root_ca.crt"),
		get("/forever_root_ca.crt", [2]string{"Range", "bytes=0-9"}),
		{name: "HEAD /forever_root_ca.crt", method: "HEAD", target: "/forever_root_ca.crt"},
		// addons, news, games, patch notes
		get("/api/addons"),
		get("/api/news"),
		get("/api/news?lang=fr"),
		get("/api/news?lang=xx"),
		get("/api/news", [2]string{"Accept-Language", "fr-CA"}),
		get("/api/news", [2]string{"Cookie", "lang=fr"}),
		get("/api/games"),
		get("/api/patchnotes"),
		get("/addons/Passport.zip"),
		get("/addons/shot.png"),
		get("/addons/catalog.json"),
		get("/addons/sources.json"),
		get(
			"/addons/nope.zip",
		),
		get("/addons/..%2Fnews%2Fx.zip"),
		get("/addons/.hidden.zip"),
		get("/addons/Passport.zip", [2]string{"Range", "bytes=0-3"}),
		// CurseForge, off on this server
		get("/api/curseforge/status"),
		get("/api/curseforge/search"),
		get("/api/curseforge/search?q=bag&sort=name&page=2"),
		get(
			"/api/curseforge/search?page=abc",
		),
		get("/api/curseforge/search?page=1_0"),
		get("/api/curseforge/search?page=%201%20"),
		get(
			"/api/curseforge/search?page=1.0",
		),
		get("/api/curseforge/search?page=1.5"),
		get("/api/curseforge/search?page=1e3"),
		get(
			"/api/curseforge/search?page=99999999999999999999999",
		),
		get("/api/curseforge/search?page=-3"),
		get("/api/curseforge/search?page=&page=2"),
		get(
			"/api/curseforge/featured",
		),
		get("/api/curseforge/mod/12"),
		get("/api/curseforge/mod/abc"),
		get("/api/curseforge/mod/0x10"),
		get(
			"/api/curseforge/mod/%C3%A9",
		),
		get("/api/curseforge/download/1/2"),
		get("/api/curseforge/download/a/b"),
		get("/api/curseforge/download/1/b"),
		// the game's Breaking News
		get("/service/wow_forever/public/us/enUS"),
		get("/service/"),
		get("/service"),
		get("/service/a/b/../c"),
		{name: "HEAD /service/x", method: "HEAD", target: "/service/x"},
		// static files
		get("/static/style.css"),
		get("/static/favicon.svg"),
		get("/static/img/os-linux.svg"),
		get("/static/admin/admin.js"),
		get("/static/nope.css"),
		get("/static/"),
		get("/static"),
		get("/static/img"),
		get("/static/img/"),
		get(
			"/static/../app/main.py",
		),
		get("/static/%2e%2e/app/main.py"),
		get("/static/img/../style.css"),
		get("/static//style.css"),
		get("/static/style.css", [2]string{"Range", "bytes=10-19"}),
		{name: "HEAD /static/style.css", method: "HEAD", target: "/static/style.css"},
		{name: "POST /static/style.css", method: "POST", target: "/static/style.css"},
		// the sign-up: every refusal, then the server's answers
		signup("honeypot", "10.1.0.1", nil, "website", "http://spam"),
		signup("bad e-mail", "10.1.0.2", nil, "email", "player@example"),
		signup("e-mail with a space", "10.1.0.3", nil, "email", " a b@example.com "),
		signup("e-mail too long", "10.1.0.4", nil, "email", strings.Repeat("a", 65)+"@example.com"),
		signup("bad name", "10.1.0.5", nil, "battletag", "1abc"),
		signup("name with markup", "10.1.0.6", nil, "battletag", `<b>"x"</b>&`),
		signup("short password", "10.1.0.7", nil, "password", "short", "confirm", "short"),
		signup("password with a space", "10.1.0.8", nil, "password", "correct horse", "confirm", "correct horse"),
		signup("mismatch", "10.1.0.9", nil, "confirm", "correcthorsf"),
		signup("created", "10.2.0.1", nil),
		signup("created, padded fields", "10.2.0.2", nil, "email", "  padded@example.com\t", "battletag", "  Thrall2 "),
		signup("created in French", "10.2.0.3", [][2]string{{"Accept-Language", "fr"}}),
		signup("name full", "10.2.0.4", nil, "battletag", "Full"),
		signup("name fails", "10.2.0.5", nil, "battletag", "Fails"),
		signup("account exists", "10.2.0.6", nil, "email", "exists@example.com"),
		signup("server down", "10.2.0.7", nil, "email", "down@example.com"),
		signup("odd answer", "10.2.0.8", nil, "email", "odd@example.com"),
		{
			name:    "sign-up ?lang=es",
			method:  "POST",
			target:  "/register?lang=es",
			headers: [][2]string{urlencoded, {"X-Forwarded-For", "10.3.0.1"}},
			body:    form("email", "bad"),
		},
		{
			name:    "sign-up multipart",
			method:  "POST",
			target:  "/register",
			headers: [][2]string{{"Content-Type", mpType}, {"X-Forwarded-For", "10.3.0.2"}},
			body:    mp,
		},
		{
			name:    "sign-up JSON",
			method:  "POST",
			target:  "/register",
			headers: [][2]string{{"Content-Type", "application/json"}, {"X-Forwarded-For", "10.3.0.3"}},
			body:    `{"email": "json@example.com"}`,
		},
		{
			name:    "sign-up ; separated",
			method:  "POST",
			target:  "/register",
			headers: [][2]string{urlencoded, {"X-Forwarded-For", "10.3.0.4"}},
			body:    "email=semi%40example.com;password=correcthorse;confirm=correcthorse;battletag=Semi",
		},
		{
			name:    "sign-up repeated fields",
			method:  "POST",
			target:  "/register",
			headers: [][2]string{urlencoded, {"X-Forwarded-For", "10.3.0.5"}},
			body:    "email=first%40example.com&email=second%40example.com&password=correcthorse&confirm=correcthorse&battletag=A&battletag=Repeat",
		},
		{name: "sign-up no body", method: "POST", target: "/register", headers: [][2]string{{"X-Forwarded-For", "10.3.0.6"}}},
	}
	// the sign-up limit: three per visitor per hour, a visitor named by the CDN only with its secret
	for i := range 4 {
		out = append(
			out,
			signup(fmt.Sprintf("limit through the CDN #%d", i+1), "203.0.113.9, 10.0.0.5", cdn("s3cret", "198.51.100.7"),
				"email", fmt.Sprintf("cdn%d@example.com", i)),
		)
	}
	out = append(
		out,
		signup(
			"another visitor through the CDN",
			"203.0.113.9, 10.0.0.5",
			cdn("s3cret", "198.51.100.8"),
			"email",
			"other@example.com",
		),
		signup(
			"wrong secret: the edge's last hop",
			"203.0.113.9, 10.0.0.6",
			cdn("wrong", "198.51.100.7"),
			"email",
			"w1@example.com",
		),
		signup("no secret", "203.0.113.9, 10.0.0.6", cdn("", "198.51.100.7"), "email", "w3@example.com"),
		signup("over the limit by the last hop", "203.0.113.9, 10.0.0.6", nil, "email", "w4@example.com"),
		signup(
			"the visitor's bucket is still full",
			"203.0.113.9, 10.0.0.9",
			cdn("s3cret", "198.51.100.7"),
			"email",
			"w5@example.com",
		),
	)
	// Last, as it changes a bucket differently on each side. Go's net/http drops the whitespace around a header's
	// value (RFC 9110 5.5), uvicorn's httptools keeps a trailing space: "s3cret " is the secret to Go and not to Python.
	// Only a client that already knows the secret can send it, and CloudFront sends the header without one.
	known := signup(
		"secret with a trailing space",
		"203.0.113.9, 10.0.0.7",
		cdn("s3cret ", "198.51.100.7"),
		"email",
		"w2@example.com",
	)
	known.known = "net/http trims a header value's trailing whitespace; httptools keeps it"
	out = append(out, known)
	return out
}

func TestParity(t *testing.T) {
	env := fixtures(t)
	py, golang := servers(t, env)
	same := 0
	all := cases()
	for _, c := range all {
		if c.name == "" {
			c.name = c.method + " " + c.target
		}
		a, err := send(py.addr, c)
		if err != nil {
			t.Errorf("%s: python: %v", c.name, err)
			continue
		}
		b, err := send(golang.addr, c)
		if err != nil {
			t.Errorf("%s: go: %v", c.name, err)
			continue
		}
		if d := diff(a, b); d != "" && c.known != "" {
			t.Logf("KNOWN DIFFERENCE %s (%s):\n    %s", c.name, c.known, d)
			continue
		} else if d != "" {
			t.Errorf("%s (python %d):\n    %s", c.name, a.status, d)
			continue
		}
		if c.known != "" {
			t.Errorf("%s: answered the same, but is listed as a known difference (%s)", c.name, c.known)
			continue
		}
		same++
	}
	t.Logf("%d of %d requests answered identically", same, len(all))
	if testing.Verbose() {
		t.Logf("python log:\n%s", py.log)
	}
}

// Both refuse to start without the database's or SOAP's password.
func TestMissingConfigurationStopsBoth(t *testing.T) {
	for _, missing := range []string{"DB_PASSWORD", "SOAP_PASSWORD"} {
		env := fixtures(t)
		var kept []string
		for _, e := range env {
			if !strings.HasPrefix(e, missing+"=") {
				kept = append(kept, e)
			}
		}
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
		for _, args := range [][]string{
			{python, "-m", "uvicorn", "app.main:app", "--host", "127.0.0.1", "--port", "0"},
			{bin, "-addr", "127.0.0.1:0"},
		} {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			cmd := exec.CommandContext(ctx, args[0], args[1:]...) //nolint:gosec // the harness's own servers
			cmd.Dir, cmd.Env = "..", kept
			out, err := cmd.CombinedOutput()
			timedOut := ctx.Err() != nil
			cancel()
			if err == nil || timedOut {
				t.Errorf("%s without %s: did not stop (%v)\n%s", filepath.Base(args[0]), missing, err, out)
			} else if !bytes.Contains(out, []byte(missing)) {
				t.Errorf("%s without %s: does not name it\n%s", filepath.Base(args[0]), missing, out)
			}
		}
	}
}
