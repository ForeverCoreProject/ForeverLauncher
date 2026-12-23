// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: GPL-2.0-or-later

package site

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"text/template"
	"text/template/parse"

	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/config"
)

// testSite is the website with every outside call faked: no database, no worldserver, no network.
func testSite(t *testing.T, change ...func(*config.Config)) *Site {
	t.Helper()
	tmp := t.TempDir()
	t.Setenv("CURSEFORGE_API_KEY", "")
	t.Setenv("LAUNCHER_UPDATE_URL", "")
	t.Setenv("LAUNCHER_REPO", "")
	cfg := &config.Config{
		ServerName: "Forever", GameVersion: "1.60.1", CACert: filepath.Join(tmp, "ca.crt"),
		DownloadsDir: filepath.Join(tmp, "downloads"), AddonsDir: filepath.Join(tmp, "addons"),
		NewsDir: filepath.Join(tmp, "news"), GamesFile: filepath.Join(tmp, "games.json"),
		CommunityCache: filepath.Join(tmp, "community.json"), WowUpCache: filepath.Join(tmp, "wowup.json"),
		StaticDir: filepath.Join("..", "..", "static"), RatePerHour: 3, WorldPort: 8085,
	}
	for _, c := range change {
		c(cfg)
	}
	s, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	s.WorldOnline = func(context.Context) bool { return false }
	s.SOAP = func(_ context.Context, command string) (string, error) {
		t.Errorf("unexpected command %s", command)
		return "", nil
	}
	return s
}

type answer struct {
	header http.Header
	body   string
	code   int
}

func (s *Site) do(method, target string, body io.Reader, headers map[string]string) answer {
	r := httptest.NewRequest(method, target, body)
	r.RemoteAddr = "192.0.2.1:1234"
	for k, v := range headers {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	return answer{w.Header(), w.Body.String(), w.Code}
}

func (s *Site) get(target string, headers map[string]string) answer {
	return s.do(http.MethodGet, target, nil, headers)
}

func (s *Site) post(target string, data url.Values, headers map[string]string) answer {
	h := map[string]string{"Content-Type": "application/x-www-form-urlencoded"}
	for k, v := range headers {
		h[k] = v
	}
	return s.do(http.MethodPost, target, strings.NewReader(data.Encode()), h)
}

func decode(t *testing.T, a answer) any {
	t.Helper()
	var v any
	if err := json.Unmarshal([]byte(a.body), &v); err != nil {
		t.Fatalf("%q: %v", a.body, err)
	}
	return v
}

// unescaped walks a template's parse tree and returns every output that is not escaped, and how many actions it
// checked. It descends into every node that holds others ({{if}}, {{range}}, {{with}}) and into the templates that
// {{template}} names (lookup finds them), refusing one it cannot find.
func unescaped(
	root parse.Node,
	where func(parse.Node) string,
	lookup ...func(string) *template.Template,
) (bad []string, checked int) {
	var walk func(parse.Node)
	walk = func(n parse.Node) {
		switch n := n.(type) {
		case *parse.ListNode:
			if n != nil {
				for _, c := range n.Nodes {
					walk(c)
				}
			}
		case *parse.IfNode:
			walk(n.List)
			walk(n.ElseList)
		case *parse.RangeNode:
			walk(n.List)
			walk(n.ElseList)
		case *parse.WithNode:
			walk(n.List)
			walk(n.ElseList)
		case *parse.TemplateNode:
			var found *template.Template
			if len(lookup) > 0 {
				found = lookup[0](n.Name)
			}
			if found == nil || found.Tree == nil {
				bad = append(bad, fmt.Sprintf("another template %s at %s", n, where(n)))
				return
			}
			walk(found.Root)
		case *parse.ActionNode:
			checked++
			cmds := n.Pipe.Cmds
			first := cmds[0].Args[0]
			switch {
			case len(cmds) == 1 && first.String() == "esc":
			case len(cmds) == 1 && (first.String() == "$.T" || first.String() == ".T" || first.String() == ".JSTexts"):
			default:
				bad = append(bad, fmt.Sprintf("unescaped output %s at %s", n, where(n)))
			}
		}
	}
	walk(root)
	return bad, checked
}

// TestEveryActionIsEscaped keeps the page as safe as Jinja's autoescape made it: text/template escapes nothing, so
// every value written must go through esc, except the page's own HTML texts ($.T) and the script's JSON (JSTexts,
// escaped for a <script> as tojson did).
func TestEveryActionIsEscaped(t *testing.T) {
	bad, checked := unescaped(index.Root, func(n parse.Node) string {
		loc, _ := index.ErrorContext(n)
		return loc
	}, index.Lookup)
	for _, b := range bad {
		t.Error(b)
	}
	if checked < 50 {
		t.Fatalf("only %d actions checked: the walk is not reaching the page", checked)
	}
}

// The guard fires on an unescaped action, wherever it hides: proof it is able to fail.
func TestTheEscapeGuardFires(t *testing.T) {
	for text, want := range map[string][]string{
		`{{esc .A}}{{.A}}`:                            {"unescaped output {{.A}}"},
		`{{if .A}}{{esc .A}}{{else}}{{.B}}{{end}}`:    {"unescaped output {{.B}}"},
		`{{range .A}}{{.}}{{end}}`:                    {"unescaped output {{.}}"},
		`{{with .A}}{{esc .}}{{.B}}{{end}}`:           {"unescaped output {{.B}}"},
		`{{with .A}}{{esc .}}{{else}}{{.C}}{{end}}`:   {"unescaped output {{.C}}"},
		`{{define "y"}}{{.A}}{{end}}{{template "y"}}`: {`another template {{template "y"}}`},
		`{{esc .A}}{{$.T "k"}}`:                       nil,
	} {
		trees, err := parse.Parse("x", text, "{{", "}}", map[string]any{"esc": strings.ToUpper})
		if err != nil {
			t.Fatal(err)
		}
		bad, _ := unescaped(trees["x"].Root, func(parse.Node) string { return "" })
		for i := range bad {
			bad[i] = strings.TrimSuffix(bad[i], " at ")
		}
		if !reflect.DeepEqual(bad, want) {
			t.Errorf("%s: %q, want %q", text, bad, want)
		}
	}
}

func TestTheFinalNewlineIsDropped(t *testing.T) {
	a := testSite(t).get("/?lang=en", nil)
	if !strings.HasSuffix(a.body, "</html>") {
		t.Errorf("page ends %q", a.body[len(a.body)-10:])
	}
}

func TestTheLanguageIsRememberedOnlyWhenAsked(t *testing.T) {
	s := testSite(t)
	a := s.get("/?lang=fr", nil)
	if got := a.header.Get("Set-Cookie"); got != "lang=fr; Max-Age=31536000; Path=/; SameSite=lax" {
		t.Errorf("cookie %q", got)
	}
	if !strings.Contains(a.body, `<html lang="fr">`) {
		t.Error("not French")
	}
	for _, target := range []string{"/", "/?lang=xx"} {
		if c := s.get(target, nil).header.Get("Set-Cookie"); c != "" {
			t.Errorf("%s set %q", target, c)
		}
	}
	if !strings.Contains(s.get("/", map[string]string{"Cookie": `a=1; lang="es"`}).body, `<html lang="es">`) {
		t.Error("the cookie's language")
	}
	if !strings.Contains(s.get("/", map[string]string{"Accept-Language": "pt-BR,en;q=0.5"}).body, `<html lang="pt">`) {
		t.Error("Accept-Language")
	}
}

func TestRoutingAnswersAsFastAPI(t *testing.T) {
	s := testSite(t)
	for _, c := range []struct {
		method, target, allow, location, body string
		code                                  int
	}{
		{"GET", "/nope", "", "", `{"detail":"Not Found"}`, 404},
		{"POST", "/api/status", "GET", "", `{"detail":"Method Not Allowed"}`, 405},
		{"HEAD", "/healthz", "GET", "", `{"detail":"Method Not Allowed"}`, 405},
		{"GET", "/register", "POST", "", `{"detail":"Method Not Allowed"}`, 405},
		{"POST", "/static/style.css", "", "", `{"detail":"Method Not Allowed"}`, 405},
		{"GET", "/healthz/?a=1", "", "http://example.com/healthz?a=1", "", 307},
		{"GET", "/static", "", "http://example.com/static/", "", 307},
		{"GET", "/static/", "", "", `{"detail":"Not Found"}`, 404},
		{"GET", "/static/../cmd/forever-web/main.go", "", "", `{"detail":"Not Found"}`, 404},
		{"GET", "/healthz", "", "", `{"ok":true}`, 200},
		{"GET", "/healthz%0A", "", "", `{"ok":true}`, 200},
		{"GET", "/api/curseforge/mod/abc", "", "", `{"detail":[{"type":"int_parsing","loc":["path","mod_id"],"msg":"Input should be a valid integer, unable to parse string as an integer","input":"abc"}]}`, 422},
		{"GET", "/api/curseforge/download/x/1.5", "", "", `{"detail":[{"type":"int_parsing","loc":["path","mod_id"],"msg":"Input should be a valid integer, unable to parse string as an integer","input":"x"},{"type":"int_parsing","loc":["path","file_id"],"msg":"Input should be a valid integer, unable to parse string as an integer","input":"1.5"}]}`, 422},
		{"GET", "/api/curseforge/search?page=", "", "", `{"detail":[{"type":"int_parsing","loc":["query","page"],"msg":"Input should be a valid integer, unable to parse string as an integer","input":""}]}`, 422},
		{"GET", "/api/curseforge/mod/1_0", "", "", `{"error":"CurseForge is not set up on this server"}`, 503},
		{"GET", "/download/plan9", "", "", `{"error":"unknown platform"}`, 404},
		{"GET", "/download/linux", "", "", `{"error":"launcher not available yet"}`, 404},
		{"GET", "/forever_root_ca.crt", "", "", `{"error":"no CA certificate"}`, 404},
		{"GET", "/addons/..zip", "", "", `{"error":"not found"}`, 404},
	} {
		a := s.do(c.method, c.target, nil, nil)
		if c.method == "HEAD" {
			a.body = c.body // the server, not the handler, drops a HEAD answer's body
		}
		if a.code != c.code || a.header.Get("Allow") != c.allow || a.header.Get("Location") != c.location ||
			a.body != c.body {
			t.Errorf(
				"%s %s: %d allow %q location %q %s",
				c.method,
				c.target,
				a.code,
				a.header.Get("Allow"),
				a.header.Get("Location"),
				a.body,
			)
		}
	}
}

func TestStaticFilesCarryTheirValidators(t *testing.T) {
	s := testSite(t)
	a := s.get("/static/style.css", nil)
	if a.code != 200 || a.header.Get("Content-Type") != "text/css; charset=utf-8" || a.header.Get("Etag") == "" ||
		a.header.Get("Accept-Ranges") != "bytes" {
		t.Fatalf("%d %v", a.code, a.header)
	}
	again := s.get("/static/style.css", map[string]string{"If-None-Match": `W/` + a.header.Get("Etag")})
	if again.code != 304 || again.body != "" || again.header.Get("Content-Type") != "" {
		t.Errorf("revalidation: %d %v", again.code, again.header)
	}
	part := s.get("/static/style.css", map[string]string{"Range": "bytes=0-9"})
	if part.code != 206 || len(part.body) != 10 || !strings.HasPrefix(part.header.Get("Content-Range"), "bytes 0-9/") {
		t.Errorf("range: %d %v", part.code, part.header)
	}
	if bad := s.get(
		"/static/style.css",
		map[string]string{"Range": "lines=1-2"},
	); bad.code != 400 ||
		bad.body != "Only support bytes range" {
		t.Errorf("bad range: %d %q", bad.code, bad.body)
	}
}

func TestStatusAnswersWithoutTheDatabase(t *testing.T) {
	s := testSite(t)
	s.WorldOnline = func(context.Context) bool { return true }
	s.Players = func(context.Context) (int, bool) { return 0, false } // the database is down
	a := s.get("/api/status", nil)
	if a.code != 200 || a.body != `{"online":true,"players":null}` || a.header.Get("Content-Type") != "application/json" {
		t.Errorf("%d %s %v", a.code, a.body, a.header)
	}
}
