// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: GPL-2.0-or-later

package site

import (
	"context"
	"crypto/rand"
	"crypto/sha1" //nolint:gosec // the stylesheet's version in its URL, not a security check
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/adminapi"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/config"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/logsafe"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/py"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/pyjson"
)

// AdminSite is Forever Admin, the server administrators' web page (web/app/admin_site.py): a second app, run as a
// Deployment of its own (k8s/admin) with a ServiceAccount of its own; the public website gets no rights from it.
//
//   - Sign-in with the game login: bnetserver's own password step, then its authenticator step. An account without an
//     authenticator is refused, and so is one without SecurityLevel 3 on all realms (RealmID -1). No launcher token
//     is made.
//   - Reads the realm groups (ADMIN_GROUPS: their world servers, who is online), the Argo CD applications and the
//     Kargo stages and freight.
//   - Acts at run time only: start, stop and restart a world server (at once, or with a countdown players see),
//     announce, kick, ban and unban, find, create and level accounts, run a console command, and promote a freight
//     through Kargo (a Promotion object, which commits to git). It never applies manifests.
//   - Audits every action and every sign-in, with the account, one JSON line each.
//
// It answers byte for byte as the Python page did; its pages are text/template with every value escaped by esc, as
// the public page is.
type AdminSite struct {
	Audit        io.Writer
	countdowns   map[[2]string]float64
	failures     map[string][]float64
	BNetHTTP     *http.Client
	DB           *sql.DB
	Now          func() time.Time
	SOAP         func(ctx context.Context, command, url string) (string, error)
	NewToken     func(n int) string
	cfg          *config.Config
	Kube         *adminapi.API
	pending      map[string]*pendingSignIn
	GitHubHTTP   *http.Client
	sessions     map[string]*adminSession
	assetVersion string
	githubURL    string
	settingsRepo string
	routes       []route
	recent       []*pyjson.Object
	opts         adminOptions
	mu           sync.Mutex
}

// adminOptions are the admin page's own settings, read once at start as Python read them at import.
type adminOptions struct {
	bnetURL         string
	argoNamespace   string
	kargoProject    string
	liveStage       string
	secureCookies   string
	settingsBranch  string
	githubToken     string
	groups          []string
	sessionHours    float64
	idleMinutes     float64
	failuresPerHour int64
}

const (
	sessionCookie  = "forever_admin"
	pendingCookie  = "forever_admin_pending"
	pendingSeconds = 300
	consoleMax     = 1000
	consoleKept    = 20
	recentKept     = 200
	// a session's administrator level is read again this often, and before every action
	recheckSeconds = 60

	stateRunning  = "running"
	pathPlayers   = "/players"
	fieldRealm    = "realm"
	fieldPassword = "password"
	fieldCode     = "code"
	schemeHTTP    = "http"
	schemeHTTPS   = "https"
	fileEnv       = "forever-env"
)

var (
	nameRE    = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?\z`)
	codeRE    = regexp.MustCompile(`^\p{Nd}{6}\z`)
	notDigit  = regexp.MustCompile(`\P{Nd}`)
	freightRE = regexp.MustCompile(`^[0-9a-f]{40}\z`)
)

func envOr(key, def string) string {
	if v, ok := os.LookupEnv(key); ok {
		return v
	}
	return def
}

func readAdminOptions() (adminOptions, error) {
	o := adminOptions{
		bnetURL:        strings.TrimRight(envOr("BNET_REST_URL", "https://bnetserver:8081/bnetserver"), "/"),
		argoNamespace:  envOr("ARGOCD_NAMESPACE", "argocd"),
		kargoProject:   envOr("KARGO_PROJECT", "forever-releases"),
		liveStage:      envOr("KARGO_LIVE_STAGE", "live"),
		secureCookies:  py.Lower(py.Strip(envOr("ADMIN_SECURE_COOKIES", "1"))),
		settingsBranch: envOr("SETTINGS_BRANCH", "main"),
		githubToken:    envOr("GITHUB_TOKEN", ""),
	}
	for g := range strings.SplitSeq(envOr("ADMIN_GROUPS", ""), ",") {
		if g = py.Strip(g); g != "" {
			o.groups = append(o.groups, g)
		}
	}
	var ok bool
	if o.sessionHours, ok = py.Float(envOr("ADMIN_SESSION_HOURS", "8")); !ok {
		return o, errors.New("ADMIN_SESSION_HOURS: could not convert string to float")
	}
	if o.idleMinutes, ok = py.Float(envOr("ADMIN_IDLE_MINUTES", "30")); !ok {
		return o, errors.New("ADMIN_IDLE_MINUTES: could not convert string to float")
	}
	n, ok := py.Int(envOr("ADMIN_SIGN_IN_FAILURES_PER_IP_PER_HOUR", "10"))
	if !ok || !n.IsInt64() {
		return o, errors.New("ADMIN_SIGN_IN_FAILURES_PER_IP_PER_HOUR: invalid literal for int()")
	}
	o.failuresPerHour = n.Int64()
	return o, nil
}

// NewAdminSite is the admin page of cfg and the environment. The caller sets DB and SOAP.
func NewAdminSite(cfg *config.Config) (*AdminSite, error) {
	opts, err := readAdminOptions()
	if err != nil {
		return nil, err
	}
	css, err := os.ReadFile(filepath.Join(cfg.StaticDir, "style.css"))
	if err != nil {
		return nil, err
	}
	sum := sha1.Sum(css) //nolint:gosec // a cache-busting version, as the public page's
	a := &AdminSite{
		cfg:          cfg,
		opts:         opts,
		assetVersion: hex.EncodeToString(sum[:])[:10],
		Kube:         adminapi.New(cfg),
		Now:          time.Now,
		NewToken:     tokenURLSafe,
		sessions:     map[string]*adminSession{},
		pending:      map[string]*pendingSignIn{},
		failures:     map[string][]float64{},
		countdowns:   map[[2]string]float64{},
		githubURL:    "https://api.github.com",
		settingsRepo: envOr("SETTINGS_REPO", ""),
	}
	a.routes = a.table()
	return a, nil
}

// tokenURLSafe is secrets.token_urlsafe(n): n random bytes, base64url without padding.
func tokenURLSafe(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err) // crypto/rand does not fail
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

// now is time.time().
func (a *AdminSite) now() float64 { return float64(a.Now().UnixNano()) / 1e9 }

// ServeHTTP answers as the Python page did, with its middleware's headers on every answer but a server error.
func (a *AdminSite) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	hw := &securityHeaders{ResponseWriter: w}
	dispatch(hw, r, a.routes, a.cfg.StaticDir, func() { serverError(w) })
}

// securityHeaders is the page's middleware: no caching, no framing, no referrer, and a content policy that allows
// only the page's own files and forms.
type securityHeaders struct {
	http.ResponseWriter
	wrote bool
}

func (s *securityHeaders) WriteHeader(code int) {
	if !s.wrote {
		s.wrote = true
		h := s.Header()
		h.Set("Cache-Control", "no-store")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Content-Security-Policy", "default-src 'self'; frame-ancestors 'none'; form-action 'self'")
	}
	s.ResponseWriter.WriteHeader(code)
}

func (s *securityHeaders) Write(b []byte) (int, error) {
	if !s.wrote {
		s.WriteHeader(http.StatusOK)
	}
	return s.ResponseWriter.Write(b)
}

// fail answers a server error as Starlette's outermost middleware did: without the page's own headers, which an
// exception never reached.
func (a *AdminSite) fail(w http.ResponseWriter, what string, err error) {
	slog.Error("request failed", "in", what, "error", logsafe.Clean(err.Error()))
	if s, ok := w.(*securityHeaders); ok {
		w = s.ResponseWriter
	}
	serverError(w)
}

// seeOther is RedirectResponse(url, status_code=303).
func seeOther(w http.ResponseWriter, url string) {
	w.Header().Set("Location", py.Quote(url, ":/%#?=@[]!$&'()*+,;"))
	body(w, http.StatusSeeOther, "", nil)
}

// ---------------- sessions ----------------

type consoleEntry struct {
	Realm, Command, Output string
	OK                     bool
}

type adminSession struct {
	flash   *[2]string // {"ok" | "ko", text}: what the last action did, shown once
	email   string
	csrf    string
	lastPR  string // the pull request its last settings change opened
	console []consoleEntry
	bnetID  int64
	created float64
	seen    float64
	checked float64 // when its level was last read
}

type pendingSignIn struct {
	email   string
	cookies [][2]string // bnetserver's, for its authenticator step
	created float64
}

// audit writes one audit record: on the page's Activity tab (the last 200) and on the audit log, one JSON line
// whatever an administrator typed (ensure_ascii escapes every line break JSON would keep).
func (a *AdminSite) audit(who, action, target, result string, extra ...any) {
	line := pyjson.Obj(append([]any{
		"time", a.Now().UTC().Format("2006-01-02T15:04:05Z"), "who", who, "action", action, "target", target,
		"result", result,
	}, extra...)...)
	a.mu.Lock()
	a.recent = append(a.recent, line)
	if len(a.recent) > recentKept {
		a.recent = a.recent[len(a.recent)-recentKept:]
	}
	a.mu.Unlock()
	text, err := pyjson.Dumps(line)
	if err != nil {
		slog.Error("audit record", "error", err)
		return
	}
	text = strings.NewReplacer("\r", "", "\n", "").Replace(text)
	out := a.Audit
	if out == nil {
		out = os.Stderr
	}
	// the Python page's logging.basicConfig format: "%(asctime)s %(levelname)s %(message)s"
	stamp := a.Now().Format("2006-01-02 15:04:05,000")
	if _, err := fmt.Fprintf(out, "%s INFO %s\n", stamp, text); err != nil {
		slog.Error("audit record", "error", err)
	}
}

// sessionOf is the request's session while it is neither too old nor idle too long; seeing it keeps it alive.
func (a *AdminSite) sessionOf(r *http.Request) *adminSession {
	sid := cookie(r, sessionCookie)
	now := a.now()
	a.mu.Lock()
	defer a.mu.Unlock()
	found := a.sessions[sid]
	if found == nil || now-found.created > a.opts.sessionHours*3600 || now-found.seen > a.opts.idleMinutes*60 {
		delete(a.sessions, sid)
		return nil
	}
	found.seen = now
	return found
}

// signedIn is the request's session while its account is still an administrator: one who lost the level is out
// within a minute, and before their next action. A database that cannot be reached signs nobody out: it is when a
// restart is needed.
func (a *AdminSite) signedIn(r *http.Request, acting bool) *adminSession {
	found := a.sessionOf(r)
	if found == nil {
		return nil
	}
	a.mu.Lock()
	fresh := a.now()-found.checked < recheckSeconds
	a.mu.Unlock()
	if !acting && fresh {
		return found
	}
	_, highest, err := a.Kube.GameAccounts(r.Context(), found.bnetID)
	if err != nil {
		slog.Warn("level not read", "bnet", found.bnetID, "error", logsafe.Clean(err.Error()))
		return found
	}
	if highest < adminapi.AdminLevel {
		a.mu.Lock()
		delete(a.sessions, cookie(r, sessionCookie))
		a.mu.Unlock()
		a.audit(found.email, "signed out", "", "refused", "reason", "no longer an administrator")
		return nil
	}
	a.mu.Lock()
	found.checked = a.now()
	a.mu.Unlock()
	return found
}

// acting is the session of a request that changes something: its CSRF token must be the session's.
func (a *AdminSite) acting(r *http.Request, csrf string) *adminSession {
	found := a.sessionOf(r)
	if found == nil || subtle.ConstantTimeCompare([]byte(csrf), []byte(found.csrf)) != 1 {
		return nil
	}
	return a.signedIn(r, true)
}

func (a *AdminSite) blocked(ip string) bool {
	now := a.now()
	a.mu.Lock()
	defer a.mu.Unlock()
	window := a.failures[ip]
	for len(window) > 0 && now-window[0] > 3600 {
		window = window[1:]
	}
	a.failures[ip] = window
	return int64(len(window)) >= a.opts.failuresPerHour
}

func (a *AdminSite) failed(ip, email, reason string) {
	a.mu.Lock()
	a.failures[ip] = append(a.failures[ip], a.now())
	a.mu.Unlock()
	if email == "" {
		email = "?"
	}
	a.audit(email, "sign-in", "", "refused", "reason", reason, "ip", ip)
}

// secureRequest is whether the page's cookies are Secure. ADMIN_SECURE_COOKIES 1: always; 0: never (a port-forward on
// http://localhost); auto: when the visitor's request was HTTPS at a proxy in front.
func (a *AdminSite) secureRequest(r *http.Request) bool {
	if a.opts.secureCookies == "auto" {
		scheme := schemeHTTP // request.url.scheme: uvicorn ran with --no-proxy-headers
		if r.TLS != nil {
			scheme = schemeHTTPS
		}
		for _, proto := range []string{
			r.Header.Get("CloudFront-Forwarded-Proto"), r.Header.Get("X-Forwarded-Proto"), scheme,
		} {
			if proto == schemeHTTPS {
				return true
			}
		}
		return false
	}
	return a.opts.secureCookies != "0"
}

// setCookie is Starlette's set_cookie with the page's flags: HttpOnly, SameSite=strict, Path=/, Secure as above.
func (a *AdminSite) setCookie(w http.ResponseWriter, r *http.Request, name, value string, maxAge int64) {
	c := fmt.Sprintf("%s=%s; HttpOnly; Max-Age=%d; Path=/; SameSite=strict", name, value, maxAge)
	if a.secureRequest(r) {
		c += "; Secure"
	}
	w.Header().Add("Set-Cookie", c)
}

// deleteCookie is Starlette's delete_cookie(name, path='/').
func (a *AdminSite) deleteCookie(w http.ResponseWriter, name string) {
	w.Header().Add("Set-Cookie", name+`=""; expires=`+a.Now().UTC().Format(http.TimeFormat)+
		"; Max-Age=0; Path=/; SameSite=lax")
}

// back is an action's answer: a redirect to `to`, with what it did shown there once.
func back(w http.ResponseWriter, s *adminSession, message, failure, to string) {
	if failure != "" {
		s.flash = &[2]string{"ko", failure}
	} else {
		s.flash = &[2]string{"ok", message}
	}
	if to == "" {
		to = "/"
	}
	seeOther(w, to)
}

func flashOK(s *adminSession) bool { return s.flash != nil && s.flash[0] == "ok" }

// pyRound is Python's round(): half to even.
func pyRound(f float64) int64 { return int64(math.RoundToEven(f)) }
