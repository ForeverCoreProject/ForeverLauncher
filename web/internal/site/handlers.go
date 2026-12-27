// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: GPL-2.0-or-later

package site

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/big"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/addons"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/breakingnews"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/closer"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/community"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/curseforge"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/games"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/i18n"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/launchernews"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/logsafe"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/py"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/pyjson"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/soap"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/updates"
)

func hmacEqual(a, b string) bool { return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1 }

// table is the routes, in the Python website's order.
func (s *Site) table() []route {
	get := func(path string, h func(w http.ResponseWriter, r *http.Request, p []string)) route {
		return route{re: compile(path), method: http.MethodGet, handle: h}
	}
	return []route{
		get("/", func(w http.ResponseWriter, r *http.Request, _ []string) {
			st := s.status(r.Context())
			s.page(r.Context(), w, r, http.StatusOK, &pageData{Status: st})
		}),
		get("/api/status", func(w http.ResponseWriter, r *http.Request, _ []string) {
			jsonResponse(w, http.StatusOK, statusJSON(s.status(r.Context())))
		}),
		get("/download/{platform}", s.download),
		get("/api/launcher/update/{target}/{arch}/{current_version}", s.launcherUpdate),
		get("/api/launcher/files/{name}", s.launcherFile),
		get("/forever_root_ca.crt", func(w http.ResponseWriter, r *http.Request, _ []string) {
			if !isFile(s.cfg.CACert) {
				jsonResponse(w, http.StatusNotFound, pyjson.Obj("error", "no CA certificate"))
				return
			}
			serveFile(w, r, s.cfg.CACert, fileOptions{mediaType: "application/x-x509-ca-cert", filename: "forever_root_ca.crt"})
		}),
		get("/api/addons", s.addons),
		get("/api/news", func(w http.ResponseWriter, r *http.Request, _ []string) {
			lang := i18n.PickLanguage(query(r)["lang"], "", r.Header.Get("Accept-Language"))
			posts := launchernews.Load(s.cfg.NewsDir, lang)
			if posts == nil {
				posts = []launchernews.Post{}
			}
			w.Header().Set("Cache-Control", "no-store")
			jsonResponse(w, http.StatusOK, posts)
		}),
		get("/api/games", func(w http.ResponseWriter, _ *http.Request, _ []string) {
			// read on every request, so an edit of the mounted file shows without a restart
			w.Header().Set("Cache-Control", "no-store")
			jsonResponse(w, http.StatusOK, games.Load(s.cfg.GamesFile))
		}),
		get("/api/patchnotes", func(w http.ResponseWriter, r *http.Request, _ []string) {
			notes := s.PatchNotes.Get(r.Context())
			if notes == nil {
				jsonResponse(w, http.StatusOK, []any{})
				return
			}
			jsonResponse(w, http.StatusOK, notes)
		}),
		get("/addons/{name}", s.addonFile),
		get("/api/curseforge/status", func(w http.ResponseWriter, _ *http.Request, _ []string) {
			jsonResponse(w, http.StatusOK, pyjson.Obj("enabled", curseforge.Enabled()))
		}),
		get("/api/curseforge/search", func(w http.ResponseWriter, r *http.Request, _ []string) {
			q := query(r)
			page := big.NewInt(0)
			if text, ok := q["page"]; ok {
				var valid bool
				if page, valid = parseInt(text); !valid {
					unprocessable(w, invalidInt{"query", "page", text})
					return
				}
			}
			text, sortBy := "", "popular"
			if v, ok := q["q"]; ok {
				text = v
			}
			if v, ok := q["sort"]; ok {
				sortBy = v
			}
			s.curseForge(
				r.Context(),
				w,
				func(ctx context.Context) (any, error) { return s.CurseForge.Search(ctx, text, sortBy, page) },
			)
		}),
		get("/api/curseforge/featured", func(w http.ResponseWriter, r *http.Request, _ []string) {
			s.curseForge(r.Context(), w, func(ctx context.Context) (any, error) { return s.CurseForge.Featured(ctx) })
		}),
		get("/api/curseforge/mod/{mod_id}", func(w http.ResponseWriter, r *http.Request, p []string) {
			ids, ok := pathInts(w, []string{"mod_id"}, p)
			if !ok {
				return
			}
			s.curseForge(r.Context(), w, func(ctx context.Context) (any, error) { return s.CurseForge.Mod(ctx, ids[0]) })
		}),
		get("/api/curseforge/download/{mod_id}/{file_id}", s.curseForgeDownload),
		get("/service/{_path:path}", func(w http.ResponseWriter, _ *http.Request, _ []string) {
			// The game's Breaking News download (breaking-news.support.blizzard.com/service/<product>/<branch>/
			// <region>/<locale>), when the player's PC points that name here; never cached, so an edit shows the next
			// time a player opens the login or character screen.
			w.Header().Set("Cache-Control", "no-store")
			body(w, http.StatusOK, "text/html; charset=UTF-8", breakingnews.Render(s.cfg.NewsDir))
		}),
		get("/healthz", func(w http.ResponseWriter, _ *http.Request, _ []string) {
			jsonResponse(w, http.StatusOK, pyjson.Obj("ok", true))
		}),
		{re: compile("/register"), method: http.MethodPost, handle: s.register},
	}
}

func isFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

// status is the worldserver's state and the players online, asked at the same time.
func (s *Site) status(ctx context.Context) *status {
	var st status
	var wg sync.WaitGroup
	wg.Go(func() { st.Online = s.WorldOnline(ctx) })
	wg.Go(func() { st.Players, st.Counted = s.Players(ctx) })
	wg.Wait()
	st.PlayersKey = "players_many"
	if st.Counted && st.Players == 1 {
		st.PlayersKey = "players_one"
	}
	return &st
}

func statusJSON(st *status) *pyjson.Object {
	var players any
	if st.Counted {
		players = st.Players
	}
	return pyjson.Obj("online", st.Online, "players", players)
}

// invalidInt is a path or query value that is not an integer: FastAPI's 422.
type invalidInt struct{ where, name, input string }

func unprocessable(w http.ResponseWriter, errs ...invalidInt) {
	detail := make([]any, len(errs))
	for i, e := range errs {
		detail[i] = pyjson.Obj("type", "int_parsing", "loc", []any{e.where, e.name},
			"msg", "Input should be a valid integer, unable to parse string as an integer", "input", e.input)
	}
	jsonResponse(w, http.StatusUnprocessableEntity, pyjson.Obj("detail", detail))
}

// pathInts is the integer path parameters, or false after answering FastAPI's 422 listing every invalid one.
func pathInts(w http.ResponseWriter, names, values []string) ([]*big.Int, bool) {
	out := make([]*big.Int, len(names))
	var bad []invalidInt
	for i, name := range names {
		n, ok := parseInt(values[i])
		if !ok {
			bad = append(bad, invalidInt{"path", name, values[i]})
		}
		out[i] = n
	}
	if len(bad) > 0 {
		unprocessable(w, bad...)
		return nil, false
	}
	return out, true
}

var notSetUp = pyjson.Obj("error", "CurseForge is not set up on this server")

func (s *Site) curseForge(ctx context.Context, w http.ResponseWriter, call func(context.Context) (any, error)) {
	if !curseforge.Enabled() {
		jsonResponse(w, http.StatusServiceUnavailable, notSetUp)
		return
	}
	result, err := call(ctx)
	var cfErr *curseforge.Error
	switch {
	case errors.As(err, &cfErr):
		jsonResponse(w, http.StatusBadGateway, pyjson.Obj("error", cfErr.Msg))
	case err != nil:
		s.fail(w, "curseforge", err)
	default:
		jsonResponse(w, http.StatusOK, result)
	}
}

func (s *Site) curseForgeDownload(w http.ResponseWriter, r *http.Request, p []string) {
	ids, ok := pathInts(w, []string{"mod_id", "file_id"}, p)
	if !ok {
		return
	}
	if !curseforge.Enabled() {
		jsonResponse(w, http.StatusServiceUnavailable, notSetUp)
		return
	}
	data, err := s.CurseForge.Download(r.Context(), ids[0], ids[1])
	var cfErr *curseforge.Error
	switch {
	case errors.As(err, &cfErr):
		jsonResponse(w, http.StatusBadGateway, pyjson.Obj("error", cfErr.Msg))
	case err != nil:
		s.fail(w, "curseforge download", err)
	default:
		body(w, http.StatusOK, "application/zip", data)
	}
}

func (s *Site) addons(w http.ResponseWriter, _ *http.Request, _ []string) {
	// the server's own first, then the curated GitHub list, the addon index, then WowUp Hub; a folder already listed
	// isn't repeated
	listed, err := community.Merged(addons.LoadCatalog(s.cfg.AddonsDir), s.Community.Entries())
	if err != nil {
		s.fail(w, "addons", err)
		return
	}
	if s.cfg.AddonsIndexURL != "" {
		if listed, err = community.Merged(listed, s.Index.Entries()); err != nil {
			s.fail(w, "addons", err)
			return
		}
	}
	hub := []any{}
	if s.cfg.WowUpOn {
		hub = s.WowUp.Entries()
	}
	all, err := community.Merged(listed, hub)
	if err != nil {
		s.fail(w, "addons", err)
		return
	}
	jsonResponse(w, http.StatusOK, all)
}

func (s *Site) addonFile(w http.ResponseWriter, r *http.Request, p []string) {
	name := p[0]
	path := filepath.Join(s.cfg.AddonsDir, name)
	if !addons.SafeFile(name) || !isFile(path) {
		jsonResponse(w, http.StatusNotFound, pyjson.Obj("error", "not found"))
		return
	}
	media := ""
	if strings.HasSuffix(name, ".zip") {
		media = "application/zip"
	}
	serveFile(w, r, path, fileOptions{mediaType: media, filename: name})
}

// platforms are the download buttons: the name shown and the preferred file suffixes.
var platforms = []struct {
	id, name string
	suffixes []string
}{
	{"windows", "Windows", []string{"-setup.exe", ".exe"}},
	{"linux", "Linux", []string{".appimage"}},
	{"macos", "macOS", []string{".dmg"}},
}

func suffixesOf(platform string) ([]string, bool) {
	for _, p := range platforms {
		if p.id == platform {
			return p.suffixes, true
		}
	}
	return nil, false
}

func (s *Site) urlOverride(platform string) string {
	switch platform {
	case "windows":
		return s.cfg.LauncherWindowsURL
	case "linux":
		return s.cfg.LauncherLinuxURL
	}
	return s.cfg.LauncherMacURL
}

// pick is the last name, in sorted order, of the first suffix any name ends with.
func pick(names, suffixes []string) string {
	for _, suffix := range suffixes {
		var found []string
		for _, n := range names {
			if strings.HasSuffix(strings.ToLower(n), suffix) {
				found = append(found, n)
			}
		}
		if len(found) > 0 {
			sort.Strings(found)
			return found[len(found)-1]
		}
	}
	return ""
}

// localFile is the launcher file for platform dropped in DOWNLOADS_DIR, or "".
func (s *Site) localFile(platform string) string {
	entries, err := os.ReadDir(s.cfg.DownloadsDir)
	if err != nil {
		return ""
	}
	var names []string
	for _, e := range entries {
		if isFile(filepath.Join(s.cfg.DownloadsDir, e.Name())) {
			names = append(names, e.Name())
		}
	}
	suffixes, _ := suffixesOf(platform)
	if name := pick(names, suffixes); name != "" {
		return filepath.Join(s.cfg.DownloadsDir, name)
	}
	return ""
}

func (s *Site) githubRequest(ctx context.Context, url, accept string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, http.NoBody)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", accept)
	if s.cfg.GitHubToken != "" {
		req.Header.Set("Authorization", "Bearer "+s.cfg.GitHubToken)
	}
	return s.HTTP.Do(req)
}

// errBadRelease is a release answer the Python website failed on (not an object, or assets without names).
var errBadRelease = errors.New("the launcher release is not what GitHub answers")

// releaseAssets is the assets of the launcher's latest release (or the LAUNCHER_TAG one), cached five minutes.
func (s *Site) releaseAssets(ctx context.Context) (any, error) {
	if s.cfg.LauncherRepo == "" {
		return []any{}, nil
	}
	c := &s.release
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.at.IsZero() && s.Now().Sub(c.at) < 300*time.Second {
		return c.assets, nil
	}
	assets, err := s.fetchAssets(ctx)
	if errors.Is(err, errBadRelease) {
		return nil, err
	}
	if err != nil {
		slog.Warn("launcher release", "repo", s.cfg.LauncherRepo, "error", err)
		assets = c.assets
		if assets == nil {
			assets = []any{}
		}
	}
	c.at, c.assets = s.Now(), assets
	return assets, nil
}

func (s *Site) fetchAssets(ctx context.Context) (any, error) {
	res, err := s.githubRequest(
		ctx,
		updates.ReleaseURL(s.cfg.LauncherRepo, s.cfg.LauncherTag),
		"application/vnd.github+json",
	)
	if err != nil {
		return nil, err
	}
	defer func() { closer.Check(res.Body.Close()) }()
	data, err := io.ReadAll(res.Body)
	if err != nil {
		return nil, err
	}
	release, err := pyjson.Decode(data)
	if err != nil {
		return nil, err // ValueError in Python: the last list stays
	}
	if res.StatusCode != http.StatusOK {
		slog.Warn("launcher release", "repo", s.cfg.LauncherRepo, "status", res.StatusCode)
		return []any{}, nil
	}
	o, ok := release.(*pyjson.Object)
	if !ok {
		return nil, errBadRelease
	}
	if a, ok := o.Get("assets"); ok {
		return a, nil
	}
	return []any{}, nil
}

// releaseAsset is the release's file for platform, or nil.
func (s *Site) releaseAsset(ctx context.Context, platform string) (any, error) {
	assets, err := s.releaseAssets(ctx)
	if err != nil {
		return nil, err
	}
	list, ok := assets.([]any)
	if !ok {
		return nil, errBadRelease
	}
	byName := map[string]any{}
	var names []string
	for _, a := range list {
		name, ok := pyjson.Get(a, "name").(string)
		if !ok {
			return nil, errBadRelease
		}
		if _, seen := byName[name]; !seen {
			names = append(names, name)
		}
		byName[name] = a
	}
	suffixes, _ := suffixesOf(platform)
	if name := pick(names, suffixes); name != "" {
		return byName[name], nil
	}
	return nil, nil //nolint:nilnil // no file for that system
}

// downloads is the download buttons: which systems have a launcher.
func (s *Site) downloads(ctx context.Context) ([]download, error) {
	out := make([]download, 0, len(platforms))
	for _, p := range platforms {
		available := s.urlOverride(p.id) != "" || s.localFile(p.id) != ""
		if !available {
			asset, err := s.releaseAsset(ctx, p.id)
			if err != nil {
				return nil, err
			}
			available = asset != nil
		}
		out = append(out, download{ID: p.id, Name: p.name, Available: available})
	}
	return out, nil
}

func (s *Site) download(w http.ResponseWriter, r *http.Request, p []string) {
	platform := p[0]
	if _, ok := suffixesOf(platform); !ok {
		jsonResponse(w, http.StatusNotFound, pyjson.Obj("error", "unknown platform"))
		return
	}
	if u := s.urlOverride(platform); u != "" {
		redirect(w, u)
		return
	}
	if f := s.localFile(platform); f != "" {
		serveFile(w, r, f, fileOptions{mediaType: octetStream, filename: filepath.Base(f)})
		return
	}
	asset, err := s.releaseAsset(r.Context(), platform)
	if err != nil {
		s.fail(w, "download", err)
		return
	}
	if asset != nil {
		// GitHub answers with a short-lived signed link to the file: send the browser there
		name := pyjson.Str(pyjson.Get(asset, "name"))
		res, err := s.githubRequest(r.Context(), pyjson.Str(pyjson.Get(asset, "url")), octetStream)
		if err == nil {
			closer.Check(res.Body.Close())
			loc := res.Header.Get("Location")
			switch res.StatusCode {
			case 301, 302, 303, 307:
				if loc != "" {
					redirect(w, loc)
					return
				}
			}
			slog.Warn("download", "file", logsafe.Clean(name), "status", res.StatusCode)
		} else {
			slog.Warn("download", "file", logsafe.Clean(name), "error", err)
		}
	}
	jsonResponse(w, http.StatusNotFound, pyjson.Obj("error", "launcher not available yet"))
}

// publicBase is this website's address as the launcher reached it: https when the proxy in front says so in
// X-Forwarded-Proto, and the host the launcher asked for.
func publicBase(r *http.Request) string {
	proto := "http"
	if v, ok := r.Header["X-Forwarded-Proto"]; ok && len(v) > 0 {
		proto = v[0]
	}
	proto, _, _ = strings.Cut(proto, ",")
	scheme := "http"
	if py.Strip(proto) == "https" {
		scheme = "https"
	}
	host := r.Header.Get("X-Forwarded-Host")
	if host == "" {
		host = r.Host
	}
	host, _, _ = strings.Cut(host, ",")
	return scheme + "://" + py.Strip(host)
}

func (s *Site) launcherUpdate(w http.ResponseWriter, r *http.Request, p []string) {
	// Tauri's updater asks here: the newest launcher for this system, or 204 when there is none. The launcher
	// compares the versions and checks the signature itself.
	entry, err := s.Updates.Entry(r.Context(), p[0], p[1], publicBase(r))
	if err != nil {
		s.fail(w, "launcher update", err)
		return
	}
	if entry == nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	jsonResponse(w, http.StatusOK, entry)
}

func (s *Site) launcherFile(w http.ResponseWriter, r *http.Request, p []string) {
	path, to, err := s.Updates.File(r.Context(), p[0])
	switch {
	case err != nil:
		s.fail(w, "launcher file", err)
	case path != "":
		serveFile(w, r, path, fileOptions{mediaType: octetStream, filename: filepath.Base(path)})
	case to != "":
		redirect(w, to)
	default:
		jsonResponse(w, http.StatusNotFound, pyjson.Obj("error", "not found"))
	}
}

// The sign-up's rules, as the server takes them.
var (
	emailRE = regexp.MustCompile(`^[A-Za-z0-9._%+-]{1,64}@[A-Za-z0-9.-]{1,190}\.[A-Za-z]{2,24}\z`)
	// TrinityCore splits console arguments on spaces: passwords are printable ASCII without spaces
	passwordRE = regexp.MustCompile(`^[\x21-\x7E]{8,64}\z`)
	// the name of the account's BattleTag (Trinity::BattleTag::IsValidName): 2-12 ASCII letters and digits, starting
	// with a letter; the server adds a free number (Name#1234)
	battleTagNameRE = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9]{1,11}\z`)
	battleTagSet    = regexp.MustCompile(`is now ([^` + py.SpaceClass + `]+?)\.?[` + py.SpaceClass + `]*\z`)
)

// rateLimited reports whether ip has used up its sign-ups of the last hour.
func (s *Site) rateLimited(ip string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	now, window := s.Now(), s.signups[ip]
	for len(window) > 0 && now.Sub(window[0]) > time.Hour {
		window = window[1:]
	}
	s.signups[ip] = window
	return len(window) >= s.cfg.RatePerHour
}

func (s *Site) signedUp(ip string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.signups[ip] = append(s.signups[ip], s.Now())
}

func (s *Site) register(w http.ResponseWriter, r *http.Request, _ []string) {
	f := form(r)
	email, battletag := py.Strip(f["email"]), py.Strip(f["battletag"])
	password, confirm := f["password"], f["confirm"]
	ctx := r.Context()
	fail := func(message string, code int) {
		s.characters(
			w,
			r,
			code,
			&charactersView{Step: stepSignUp, Error: message, FormEmail: email, FormBattletag: battletag},
		)
	}
	switch {
	case f["website"] != "": // honeypot field, invisible to humans
		fail("err_refused", http.StatusBadRequest)
		return
	case !emailRE.MatchString(email) || py.Len(email) > 320:
		fail("err_email", http.StatusBadRequest)
		return
	case !battleTagNameRE.MatchString(battletag):
		fail("err_battletag", http.StatusBadRequest)
		return
	case !passwordRE.MatchString(password):
		fail("err_password", http.StatusBadRequest)
		return
	case password != confirm:
		fail("err_mismatch", http.StatusBadRequest)
		return
	}
	ip := s.clientIP(r)
	if s.rateLimited(ip) {
		fail("err_rate", http.StatusTooManyRequests)
		return
	}
	result, err := s.SOAP(ctx, "bnetaccount create "+email+" "+password)
	if err != nil {
		slog.Warn(
			"signup failed",
			"email",
			logsafe.Clean(email),
			"ip",
			logsafe.Clean(ip),
			"error",
			logsafe.Clean(err.Error()),
		)
		if strings.Contains(strings.ToLower(err.Error()), "already exist") {
			fail("err_exists", http.StatusConflict)
		} else {
			fail("err_server", http.StatusServiceUnavailable)
		}
		return
	}
	if !strings.Contains(strings.ToLower(result), "created") {
		slog.Warn(
			"signup: unexpected answer",
			"email",
			logsafe.Clean(email),
			"ip",
			logsafe.Clean(ip),
			"answer",
			logsafe.Clean(fmt.Sprintf("%q", result)),
		)
		fail("err_server", http.StatusServiceUnavailable)
		return
	}
	s.signedUp(ip)
	slog.Info("account created", "email", logsafe.Clean(email), "ip", logsafe.Clean(ip))
	tag, tagError := s.setBattleTag(ctx, email, battletag)
	s.characters(w, r, http.StatusOK, &charactersView{
		Step: stepSignUp, Created: email, CreatedTag: tag, TagError: tagError,
		TagName: battletag,
	})
}

// setBattleTag names the new account (bnetaccount set battletag, which adds a free number): its BattleTag, or the
// error's text key. The account exists either way, so a failure here is reported, never a failed sign-up.
func (s *Site) setBattleTag(ctx context.Context, email, name string) (tag, errKey string) {
	result, err := s.SOAP(ctx, "bnetaccount set battletag "+email+" "+name)
	if err != nil {
		var soapErr *soap.Error
		if errors.As(err, &soapErr) {
			result = soapErr.Msg
		} else {
			result = err.Error()
		}
	}
	if m := battleTagSet.FindStringSubmatch(result); len(m) > 1 && strings.Contains(m[1], "#") {
		slog.Info("battletag set", "email", logsafe.Clean(email), "tag", logsafe.Clean(m[1]))
		return m[1], ""
	}
	slog.Warn(
		"battletag not set",
		"name",
		logsafe.Clean(name),
		"email",
		logsafe.Clean(email),
		"answer",
		logsafe.Clean(result),
	)
	if strings.Contains(strings.ToLower(result), "no free numbers") {
		return "", "tag_full"
	}
	return "", "tag_failed"
}
