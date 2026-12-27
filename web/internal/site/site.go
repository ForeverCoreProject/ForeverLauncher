// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: GPL-2.0-or-later

// Package site is the public website: the home page and sign-up, the server's status, the launcher's downloads,
// self-update and news, the Addons tab's sources, the game's Breaking News and the static files. It answers as the
// Python website (FastAPI) did, byte for byte where a client could tell: the same routes, statuses, headers, bodies
// and refusals.
//
// The launcher's admin API (/api/admin/..., /api/account/me) is package adminapi; its routes are here, after the
// website's own as FastAPI ordered them.
package site

import (
	"context"
	"crypto/sha1" //nolint:gosec // the stylesheet's version in its URL, not a security check
	"encoding/hex"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/addonindex"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/adminapi"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/closer"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/community"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/config"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/curseforge"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/patchnotes"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/py"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/updates"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/wowup"
)

// Site is the website.
type Site struct {
	// Players is the number of characters online, ok false when the database cannot say.
	Players func(ctx context.Context) (n int, ok bool)
	// WorldOnline reports whether the worldserver takes connections.
	WorldOnline func(ctx context.Context) bool
	// SOAP runs a console command on the worldserver.
	SOAP func(ctx context.Context, command string) (string, error)
	// Now is the wall clock, for the sign-up limit and the release cache.
	Now func() time.Time
	// HTTP asks GitHub for the launcher's release; it never follows redirects.
	HTTP       *http.Client
	Updates    *updates.Updates
	PatchNotes *patchnotes.PatchNotes
	Community  *community.Community
	WowUp      *wowup.HubSource
	Index      *addonindex.Remote
	CurseForge *curseforge.Client
	// Admin is the launcher's admin API; the caller sets its DB and SOAP.
	Admin *adminapi.API
	// SOAPAt runs a console command on the world server at a SOAP URL (the Copy character page's realms).
	SOAPAt func(ctx context.Context, command, url string) (string, error)
	// BNetHTTP reaches bnetserver's login REST; nil trusts the server's CA alone.
	BNetHTTP *http.Client
	// NewToken is a new random session token.
	NewToken func() string

	cfg          *config.Config
	signups      map[string][]time.Time
	players      playerState
	copyFrom     []copyRealm
	copyTo       []copyRealm
	release      releaseCache
	assetVersion string
	routes       []route
	mu           sync.Mutex
}

type releaseCache struct {
	at     time.Time
	assets any
	mu     sync.Mutex
}

// New is the website of cfg. The caller sets Players and SOAP, which need the database and the worldserver.
func New(cfg *config.Config) (*Site, error) {
	css, err := os.ReadFile(filepath.Join(cfg.StaticDir, "style.css"))
	if err != nil {
		return nil, err
	}
	sum := sha1.Sum(css) //nolint:gosec // a cache-busting version
	pins := map[string]string{"launcher": cfg.LauncherTag}
	copyFrom, err := parseCopyRealms("CHARACTER_COPY_FROM", cfg.CopyFrom)
	if err != nil {
		return nil, err
	}
	copyTo, err := parseCopyRealms("CHARACTER_COPY_TO", cfg.CopyTo)
	if err != nil {
		return nil, err
	}
	s := &Site{
		copyFrom: copyFrom,
		copyTo:   copyTo,
		players: playerState{
			sessions: map[string]*playerSession{}, pending: map[string]*playerPendingSignIn{},
			failures: map[string][]time.Time{}, copies: map[string]time.Time{},
		},
		NewToken:     func() string { return tokenURLSafe(32) },
		cfg:          cfg,
		assetVersion: hex.EncodeToString(sum[:])[:10],
		signups:      map[string][]time.Time{},
		Now:          time.Now,
		HTTP: &http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}},
		Updates: updates.FromEnv(cfg.DownloadsDir),
		PatchNotes: patchnotes.New([]patchnotes.Source{
			{Kind: "server", Repo: cfg.PatchNotesRepo}, {Kind: "launcher", Repo: cfg.LauncherRepo},
		}, cfg.GitHubToken, pins),
		Community:  community.New(cfg.AddonsDir, cfg.CommunityCache, community.NewGitHub(cfg.GitHubToken)),
		WowUp:      wowup.New(cfg.WowUpCache),
		Index:      addonindex.NewRemote(cfg.AddonsIndexURL, cfg.AddonsIndexCache),
		CurseForge: curseforge.New(curseforge.APIKey()),
	}
	s.WorldOnline = func(ctx context.Context) bool {
		d := net.Dialer{Timeout: 1500 * time.Millisecond}
		conn, err := d.DialContext(ctx, "tcp", net.JoinHostPort(cfg.WorldHost, strconv.Itoa(cfg.WorldPort)))
		if err != nil {
			return false
		}
		closer.Check(conn.Close())
		return true
	}
	s.Players = func(context.Context) (int, bool) { return 0, false }
	s.Admin = adminapi.New(cfg)
	s.Admin.ClientIP = s.clientIP
	s.Admin.WorldOnline = func(ctx context.Context) bool { return s.WorldOnline(ctx) }
	s.routes = append(append(s.characterRoutes(), s.table()...), s.adminRoutes()...)
	return s, nil
}

// Background runs the addon syncs until ctx ends: the community addons when sources.json lists any, the addon index
// when ADDONS_INDEX_URL names one, WowUp Hub unless WOWUP_HUB=0.
func (s *Site) Background(ctx context.Context) {
	if len(community.LoadSources(s.cfg.AddonsDir)) > 0 {
		go s.Community.RunForever(ctx)
	}
	if s.cfg.AddonsIndexURL != "" {
		go s.Index.RunForever(ctx)
	}
	if s.cfg.WowUpOn {
		go s.WowUp.RunForever(ctx)
	}
}

func (s *Site) fail(w http.ResponseWriter, what string, err error) {
	slog.Error("request failed", "in", what, "error", err)
	serverError(w)
}

// A route is a path and the one method it answers, as FastAPI matched them: {name} is one path segment, {name:path}
// the rest of the path. Like Python's $, the pattern's end also matches before a final newline.
type route struct {
	re     *regexp.Regexp
	handle func(w http.ResponseWriter, r *http.Request, params []string)
	method string
}

var param = regexp.MustCompile(`\{(\w+)(:path)?\}`)

func compile(path string) *regexp.Regexp {
	var b strings.Builder
	b.WriteString("^")
	rest := path
	for _, m := range param.FindAllStringSubmatchIndex(path, -1) {
		b.WriteString(regexp.QuoteMeta(path[len(path)-len(rest) : m[0]]))
		if m[4] >= 0 {
			b.WriteString("(.*)")
		} else {
			b.WriteString("([^/]+)")
		}
		rest = path[m[1]:]
	}
	b.WriteString(regexp.QuoteMeta(rest))
	b.WriteString(`\n?\z`)
	return regexp.MustCompile(b.String())
}

// staticMount is app.mount('/static', StaticFiles(...)): the first route.
var staticMount = regexp.MustCompile(`^/static/(.*)\n?\z`)

// match is the route answering path and method: full when the method is the route's too, else the first route of
// that path (a 405).
func match(routes []route, path, method string) (full *route, params []string, partial *route) {
	for i := range routes {
		rt := &routes[i]
		m := rt.re.FindStringSubmatch(path)
		if m == nil {
			continue
		}
		if rt.method == method {
			return rt, m[1:], partial
		}
		if partial == nil {
			partial = rt
		}
	}
	return nil, nil, partial
}

// ServeHTTP routes a request as Starlette did (dispatch).
func (s *Site) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	dispatch(w, r, s.routes, s.cfg.StaticDir, func() { serverError(w) })
}

// dispatch routes a request of a FastAPI app as Starlette did: the static files, then the routes in order, then a 405
// for a path whose route takes another method, then a redirect to the same path with or without its final slash when
// that one exists, then a 404. A handler that panics is answered with fail, Starlette's 500.
func dispatch(w http.ResponseWriter, r *http.Request, routes []route, staticDir string, fail func()) {
	defer func() {
		if v := recover(); v != nil {
			if v == http.ErrAbortHandler { //nolint:errorlint // the sentinel net/http panics with
				panic(v)
			}
			slog.Error("request panicked", "path", r.URL.Path, "panic", v)
			fail()
		}
	}()
	path := r.URL.Path
	if staticMount.MatchString(path) {
		static(w, r, staticDir, path[len("/static"):])
		return
	}
	if rt, params, partial := match(routes, path, r.Method); rt != nil {
		rt.handle(w, r, params)
		return
	} else if partial != nil {
		methodNotAllowed(w, partial.method)
		return
	}
	if path != "/" {
		other := path + "/"
		if strings.HasSuffix(path, "/") {
			other = strings.TrimRight(path, "/")
		}
		full, _, partial := match(routes, other, r.Method)
		if full != nil || partial != nil || staticMount.MatchString(other) {
			target := "http://" + r.Host + other
			if r.URL.RawQuery != "" {
				target += "?" + r.URL.RawQuery
			}
			redirect(w, target)
			return
		}
	}
	notFound(w)
}

// static is StaticFiles: a file of the static folder, GET and HEAD only, never outside the folder.
func static(w http.ResponseWriter, r *http.Request, staticDir, routePath string) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		methodNotAllowed(w, "")
		return
	}
	rel := filepath.Clean(strings.TrimLeft(routePath, "/"))
	dir, err := filepath.EvalSymlinks(staticDir)
	if err != nil {
		notFound(w)
		return
	}
	if dir, err = filepath.Abs(dir); err != nil {
		notFound(w)
		return
	}
	full, err := filepath.EvalSymlinks(filepath.Join(dir, rel))
	if err != nil {
		notFound(w)
		return
	}
	if full, err = filepath.Abs(full); err != nil {
		notFound(w)
		return
	}
	if inside, relErr := filepath.Rel(dir, full); relErr != nil || inside == ".." || strings.HasPrefix(inside, "../") {
		notFound(w)
		return
	}
	info, err := os.Stat(full)
	if err != nil || !info.Mode().IsRegular() {
		notFound(w)
		return
	}
	serveFile(w, r, full, fileOptions{static: true})
}

// clientIP is the visitor's address. Behind a CDN that names the visitor in a header of its own (CloudFront:
// CLIENT_IP_HEADER=cloudfront-viewer-address, "ip:port"), that header, but only on a request carrying
// CLIENT_IP_SECRET in x-forever-origin when a secret is set; else the last X-Forwarded-For hop (the proxy in front
// appends the real address there); else the connection's.
func (s *Site) clientIP(r *http.Request) string { return clientIPOf(s.cfg, r) }

// clientIPOf is main.client_ip with the settings of cfg; the admin page counted its sign-in failures with it too.
func clientIPOf(cfg *config.Config, r *http.Request) string {
	named := ""
	if viaCDN(cfg, r) {
		named = py.Strip(r.Header.Get(cfg.ClientIPHeader))
	}
	if named != "" {
		if cfg.ClientIPHeader == "cloudfront-viewer-address" && strings.Contains(named, ":") {
			return strings.Trim(named[:strings.LastIndex(named, ":")], "[]")
		}
		return named
	}
	if forwarded := r.Header.Get("X-Forwarded-For"); forwarded != "" {
		hops := strings.Split(forwarded, ",")
		return py.Strip(hops[len(hops)-1])
	}
	if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		return host
	}
	return "?"
}

// originHeader carries CLIENT_IP_SECRET on the CDN's requests (a CloudFront custom origin header).
const originHeader = "X-Forever-Origin"

func viaCDN(cfg *config.Config, r *http.Request) bool {
	if cfg.ClientIPHeader == "" {
		return false
	}
	if cfg.ClientIPSecret == "" {
		return true
	}
	return hmacEqual(r.Header.Get(originHeader), cfg.ClientIPSecret)
}
