// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: GPL-2.0-or-later

package site

import (
	"bytes"
	"context"
	"crypto/subtle"
	_ "embed"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"text/template"
	"time"

	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/adminapi"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/i18n"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/logsafe"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/py"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/pyjson"
)

// The players' Copy character page (/characters): a player signs in with their account (bnetserver's own login,
// with its authenticator step when the account has one), or follows the link to create one, then copies one of their
// characters from a live realm to a test realm (the PTR) through the world servers' .pdump export and .pdump import,
// as the admin page does. The PTR shares the live login, so the copy goes to the same game account. Each character
// is copied at most once a day. The realms are CHARACTER_COPY_FROM and CHARACTER_COPY_TO; without them the page says
// copying is closed.

const (
	pathCharacters     = "/characters"
	playerCookie       = "forever_player"
	playerPending      = "forever_player_pending"
	playerSessionAge   = 2 * time.Hour
	playerIdle         = 30 * time.Minute
	playerPendingAge   = 5 * time.Minute
	playerFailuresHour = 10
	copyEvery          = 24 * time.Hour

	// the page's steps
	stepSignIn = "sign-in"
	// stepSignUp is the page on its Create an account side, and sign-up's answers
	stepSignUp = "sign-up"
	// whyExpired is /characters?why=, after a session or a pending log-in ran out
	whyExpired = "expired"
	stepCode   = fieldCode
	stepCopy   = "copy"
	// bnetserver's login state that asks for the authenticator's code
	stateAuthenticator = "AUTHENTICATOR"
)

//go:embed templates/characters.html.tmpl
var charactersSource string

var charactersPage = template.Must(template.Must(template.New("characters").Funcs(escFuncs).
	Parse(strings.TrimSuffix(charactersSource, "\n"))).Parse(accountMenuSource))

// copyRealm is a realm of CHARACTER_COPY_FROM or CHARACTER_COPY_TO.
type copyRealm struct{ Name, SOAP, Characters string }

// parseCopyRealms is a list of realms, "name,soap URL,characters database" each, separated by ";" (a plain YAML
// value, which a JSON list is not once a deployment's settings are filled in). "" or "none" is none. An entry without a
// name, a SOAP URL or a valid characters database is an error, so a typo shows at start rather than as an empty list.
func parseCopyRealms(key, text string) ([]copyRealm, error) {
	if text == "" || text == "none" {
		return nil, nil
	}
	var out []copyRealm
	for i, entry := range strings.Split(text, ";") {
		parts := strings.Split(entry, ",")
		if len(parts) != 3 {
			return nil, fmt.Errorf("%s: entry %d is not name,soap,characters", key, i)
		}
		r := copyRealm{py.Strip(parts[0]), py.Strip(parts[1]), py.Strip(parts[2])}
		if r.Name == "" || !strings.HasPrefix(r.SOAP, "http") || !charactersDBName(r.Characters) {
			return nil, fmt.Errorf("%s: entry %d needs a name, a soap URL and a characters database", key, i)
		}
		out = append(out, r)
	}
	return out, nil
}

type playerSession struct {
	created time.Time
	seen    time.Time
	flash   *playerFlash
	email   string
	csrf    string
	// battleTag is the account's "Name#1234", looked up at sign-in; "" without one
	battleTag string
	bnetID    int64
}

// playerFlash is what the last action did, shown once: a text key, its {name} and {realm}, and whether it went well.
type playerFlash struct {
	Key, Name, Realm string
	OK               bool
}

type playerPendingSignIn struct {
	created time.Time
	email   string
	cookies [][2]string
}

// playerState is the page's memory: sessions, sign-ins waiting for their code, failed sign-ins and copies made.
type playerState struct {
	sessions map[string]*playerSession
	pending  map[string]*playerPendingSignIn
	failures map[string][]time.Time
	copies   map[string]time.Time
}

// copyOption is a realm in the page's choice: its index in CHARACTER_COPY_TO, as text, and its name.
type copyOption struct{ Value, Name string }

// charactersView is what the page shows.
type charactersView struct {
	Flash      *playerFlash
	Lang       string
	Languages  []i18n.Language
	ServerName string
	Asset      string
	Step       string // "sign-in", "code" or "copy"
	Email      string
	CSRF       string
	Error      string
	Characters []copyRow
	Targets    []copyOption
	Open       bool
	Known      bool
	Menu       *accountMenu
	// the Create an account side: the form's values after a refusal, or the account made
	FormEmail, FormBattletag               string
	Created, CreatedTag, TagError, TagName string
	// SignupStep is the Create an account step the page opens on: 1 (e-mail), 2 (account name) or 3 (password),
	// the one a refusal is about
	SignupStep string
}

// signupStepOf is the Create an account step that a refusal's text key is about.
func signupStepOf(errKey string) string {
	switch errKey {
	case "err_battletag":
		return "2"
	case "err_password", "err_mismatch":
		return "3"
	}
	return "1"
}

// T is a text of the page's language, as HTML.
func (v *charactersView) T(key string, values ...any) string { return i18n.T(v.Lang, key, values...) }

func (s *Site) characterRoutes() []route {
	r := func(method, path string, h func(http.ResponseWriter, *http.Request, []string)) route {
		return route{re: compile(path), method: method, handle: h}
	}
	return []route{
		r(http.MethodGet, pathCharacters, s.charactersGet),
		r(http.MethodPost, pathCharacters+"/sign-in", s.playerSignIn),
		r(http.MethodPost, pathCharacters+"/sign-in/code", s.playerSignInCode),
		r(http.MethodPost, pathCharacters+"/sign-out", s.playerSignOut),
		r(http.MethodPost, pathCharacters+"/copy", s.playerCopy),
	}
}

func (s *Site) copyOpen() bool { return len(s.copyFrom) > 0 && len(s.copyTo) > 0 }

// playerSessionOf is the request's session while it is neither too old nor idle too long; seeing it keeps it alive.
func (s *Site) playerSessionOf(r *http.Request) *playerSession {
	sid := cookie(r, playerCookie)
	now := s.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	found := s.players.sessions[sid]
	if found == nil || now.Sub(found.created) > playerSessionAge || now.Sub(found.seen) > playerIdle {
		delete(s.players.sessions, sid)
		return nil
	}
	found.seen = now
	return found
}

// playerBlocked is whether ip failed to sign in too often in the last hour.
func (s *Site) playerBlocked(ip string) bool {
	now := s.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	window := s.players.failures[ip]
	for len(window) > 0 && now.Sub(window[0]) > time.Hour {
		window = window[1:]
	}
	s.players.failures[ip] = window
	return len(window) >= playerFailuresHour
}

func (s *Site) playerFailed(ip, why string) {
	s.mu.Lock()
	s.players.failures[ip] = append(s.players.failures[ip], s.Now())
	s.mu.Unlock()
	slog.Info("player sign-in refused", "reason", why)
}

// secure is whether the page's cookies are Secure: when the visitor's request was HTTPS, here or at a proxy in front.
func secure(r *http.Request) bool {
	return r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == schemeHTTPS ||
		r.Header.Get("CloudFront-Forwarded-Proto") == schemeHTTPS
}

func setPlayerCookie(w http.ResponseWriter, r *http.Request, name, value string, maxAge time.Duration) {
	// Path=/: the home page's Account menu shows who is signed in
	c := fmt.Sprintf("%s=%s; HttpOnly; Max-Age=%d; Path=/; SameSite=strict", name, value, int64(maxAge.Seconds()))
	if secure(r) {
		c += "; Secure"
	}
	w.Header().Add("Set-Cookie", c)
}

func clearPlayerCookie(w http.ResponseWriter, name string) {
	w.Header().Add("Set-Cookie", name+`=""; Max-Age=0; Path=/; SameSite=strict`)
	// and the cookie of before Path=/, if the browser still has it
	w.Header().Add("Set-Cookie", name+`=""; Max-Age=0; Path=`+pathCharacters+"; SameSite=strict")
}

// characters renders the page in the visitor's language.
func (s *Site) characters(w http.ResponseWriter, r *http.Request, code int, v *charactersView) {
	q := query(r)
	v.Lang = i18n.PickLanguage(q["lang"], cookie(r, "lang"), r.Header.Get("Accept-Language"))
	v.Languages, v.ServerName, v.Asset, v.Open = i18n.Languages, s.cfg.ServerName, s.assetVersion, s.copyOpen()
	v.SignupStep = signupStepOf(v.Error)
	v.Menu = s.menuOf(v.Lang, nil)
	if v.Step == stepCopy {
		v.Menu = s.menuOf(v.Lang, s.playerSessionOf(r))
	}
	var out bytes.Buffer
	if err := charactersPage.Execute(&out, v); err != nil {
		s.fail(w, "characters", err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("Referrer-Policy", "no-referrer")
	body(w, code, "text/html; charset=utf-8", out.Bytes())
}

func (s *Site) charactersGet(w http.ResponseWriter, r *http.Request, _ []string) {
	found := s.playerSessionOf(r)
	if found == nil {
		// logging in is the home page's account card; this page shows only why a session ended
		v := &charactersView{Step: stepSignIn}
		switch q := query(r); {
		case q["why"] == whyExpired:
			v.Error = "chars_err_expired"
		case q["create"] != "":
			v.Step = stepSignUp
		}
		s.characters(w, r, http.StatusOK, v)
		return
	}
	s.mu.Lock()
	v := &charactersView{Step: stepCopy, Email: found.email, CSRF: found.csrf, Flash: found.flash}
	for i, rl := range s.copyTo {
		v.Targets = append(v.Targets, copyOption{strconv.Itoa(i), rl.Name})
	}
	found.flash = nil
	s.mu.Unlock()
	v.Characters, v.Known = s.playerCharacters(r.Context(), found.bnetID)
	s.characters(w, r, http.StatusOK, v)
}

// gameAccountsOf is the ids of a Battle.net account's game accounts, lowest first.
func (s *Site) gameAccountsOf(ctx context.Context, bnetID int64) ([]int64, error) {
	games, _, err := s.Admin.GameAccounts(ctx, bnetID)
	if err != nil {
		return nil, err
	}
	ids := make([]int64, 0, len(games))
	for _, g := range games {
		if v, ok := g.Get("id"); ok {
			ids = append(ids, intOf(v))
		}
	}
	return ids, nil
}

// playerCharacters is the player's characters on the live realms; false when the database cannot say.
func (s *Site) playerCharacters(ctx context.Context, bnetID int64) ([]copyRow, bool) {
	ids, err := s.gameAccountsOf(ctx, bnetID)
	if err != nil {
		slog.Warn("characters: database error", "error", logsafe.Clean(err.Error()))
		return nil, false
	}
	var out []copyRow
	for i, rl := range s.copyFrom {
		found, _, err := charactersOf(ctx, s.Admin.DB, rl.Characters, rl.Name, strconv.Itoa(i)+"/", ids, 0)
		if err != nil {
			slog.Warn("characters: database error", "error", logsafe.Clean(err.Error()))
			return nil, false
		}
		out = append(out, found...)
	}
	return out, true
}

func (s *Site) playerSignIn(w http.ResponseWriter, r *http.Request, _ []string) {
	f := form(r)
	ip := s.clientIP(r)
	email, password := py.Strip(f["email"]), f[fieldPassword]
	refuse := func(status int, key string) {
		s.characters(w, r, status, &charactersView{Step: stepSignIn, Email: email, Error: key})
	}
	if s.playerBlocked(ip) {
		refuse(http.StatusTooManyRequests, "chars_err_blocked")
		return
	}
	if n := py.Len(password); !emailRE.MatchString(email) || n < 1 || n > 128 {
		s.playerFailed(ip, "malformed")
		refuse(http.StatusBadRequest, "chars_err_credentials")
		return
	}
	answer, cookies, err := s.bnetPost(r.Context(), "/login/", nil, [2]string{"account_name", email},
		[2]string{fieldPassword, password})
	if err != nil {
		slog.Warn("bnetserver login", "error", adminapi.ErrorName(err))
		refuse(http.StatusServiceUnavailable, "chars_err_bnet")
		return
	}
	o, ok := answer.(*pyjson.Object)
	if !ok {
		refuse(http.StatusServiceUnavailable, "chars_err_bnet")
		return
	}
	if state, _ := o.Get("authentication_state"); state == stateAuthenticator {
		pid := s.NewToken()
		s.mu.Lock()
		s.players.pending[pid] = &playerPendingSignIn{email: email, cookies: cookies, created: s.Now()}
		s.mu.Unlock()
		setPlayerCookie(w, r, playerPending, pid, playerPendingAge)
		s.characters(w, r, http.StatusOK, &charactersView{Step: stepCode, Email: email})
		return
	}
	ticket, _ := o.Get("login_ticket")
	if !pyjson.Truthy(ticket) {
		s.playerFailed(ip, "wrong e-mail or password")
		refuse(http.StatusUnauthorized, "chars_err_credentials")
		return
	}
	s.startPlayerSession(w, r, ticket)
}

func (s *Site) playerSignInCode(w http.ResponseWriter, r *http.Request, _ []string) {
	f := form(r)
	ip := s.clientIP(r)
	pid := cookie(r, playerPending)
	s.mu.Lock()
	pending := s.players.pending[pid]
	s.mu.Unlock()
	if pending == nil || s.Now().Sub(pending.created) > playerPendingAge || s.playerBlocked(ip) {
		s.mu.Lock()
		delete(s.players.pending, pid)
		s.mu.Unlock()
		seeOther(w, pathCharacters+"?why="+whyExpired)
		return
	}
	code := notDigit.ReplaceAllString(f[fieldCode], "")
	if !codeRE.MatchString(code) {
		s.characters(w, r, http.StatusBadRequest,
			&charactersView{Step: stepCode, Email: pending.email, Error: "chars_err_code"})
		return
	}
	answer, _, err := s.bnetPost(r.Context(), "/login/authenticator/", pending.cookies,
		[2]string{"authenticator_input", code})
	if err != nil {
		slog.Warn("bnetserver authenticator", "error", adminapi.ErrorName(err))
		s.characters(w, r, http.StatusServiceUnavailable,
			&charactersView{Step: stepCode, Email: pending.email, Error: "chars_err_bnet"})
		return
	}
	o, isObject := answer.(*pyjson.Object)
	var ticket any
	if isObject {
		ticket, _ = o.Get("login_ticket")
	}
	if !pyjson.Truthy(ticket) {
		s.playerFailed(ip, "wrong authenticator code")
		if isObject && pyjson.Get(o, "authentication_state") == stateAuthenticator {
			s.characters(w, r, http.StatusUnauthorized,
				&charactersView{Step: stepCode, Email: pending.email, Error: "chars_err_code_wrong"})
			return
		}
		s.mu.Lock()
		delete(s.players.pending, pid)
		s.mu.Unlock()
		seeOther(w, pathCharacters+"?why="+whyExpired)
		return
	}
	s.mu.Lock()
	delete(s.players.pending, pid)
	s.mu.Unlock()
	clearPlayerCookie(w, playerPending)
	s.startPlayerSession(w, r, ticket)
}

// startPlayerSession signs in the Battle.net account of a login ticket bnetserver just handed out.
func (s *Site) startPlayerSession(w http.ResponseWriter, r *http.Request, ticket any) {
	if n, isNumber := ticket.(interface{ String() string }); isNumber {
		ticket = n.String()
	}
	id, email, found, err := ticketAccountIn(r.Context(), s.Admin.DB, ticket)
	if err != nil || !found {
		if err != nil {
			slog.Warn("player sign-in: database error", "error", adminapi.ErrorName(err))
		}
		s.characters(w, r, http.StatusServiceUnavailable, &charactersView{Step: stepSignIn, Error: "chars_err_db"})
		return
	}
	tag, err := s.Admin.BattleTag(r.Context(), id)
	if err != nil {
		slog.Warn("player sign-in: no BattleTag", "error", adminapi.ErrorName(err))
	}
	sid, now := s.NewToken(), s.Now()
	s.mu.Lock()
	s.players.sessions[sid] = &playerSession{
		bnetID:    id,
		email:     email,
		battleTag: tag,
		csrf:      s.NewToken(),
		created:   now,
		seen:      now,
	}
	s.mu.Unlock()
	setPlayerCookie(w, r, playerCookie, sid, playerSessionAge)
	seeOther(w, pathCharacters)
}

// actingPlayer is the session of a request that changes something: its CSRF token must be the session's.
func (s *Site) actingPlayer(r *http.Request, csrf string) *playerSession {
	found := s.playerSessionOf(r)
	if found == nil || subtle.ConstantTimeCompare([]byte(csrf), []byte(found.csrf)) != 1 {
		return nil
	}
	return found
}

func (s *Site) playerSignOut(w http.ResponseWriter, r *http.Request, _ []string) {
	if found := s.actingPlayer(r, form(r)["csrf"]); found != nil {
		s.mu.Lock()
		delete(s.players.sessions, cookie(r, playerCookie))
		s.mu.Unlock()
	}
	clearPlayerCookie(w, playerCookie)
	seeOther(w, pathCharacters)
}

// playerBack is an action's answer: back to the page, with what it did shown there once.
func (s *Site) playerBack(w http.ResponseWriter, found *playerSession, ok bool, key string, nameRealm ...string) {
	f := &playerFlash{Key: key, OK: ok}
	if len(nameRealm) > 0 {
		f.Name = nameRealm[0]
	}
	if len(nameRealm) > 1 {
		f.Realm = nameRealm[1]
	}
	s.mu.Lock()
	found.flash = f
	s.mu.Unlock()
	seeOther(w, pathCharacters)
}

func (s *Site) playerCopy(w http.ResponseWriter, r *http.Request, _ []string) {
	f := form(r)
	found := s.actingPlayer(r, f["csrf"])
	if found == nil {
		seeOther(w, pathCharacters+"?why="+whyExpired)
		return
	}
	src, guid, ok := parseCopyKey(f["character"], len(s.copyFrom))
	dst, err := strconv.Atoi(f["target"])
	if !ok || err != nil || dst < 0 || dst >= len(s.copyTo) || !s.copyOpen() {
		s.playerBack(w, found, false, "chars_err_choose")
		return
	}
	from, to := s.copyFrom[src], s.copyTo[dst]
	ctx := r.Context()
	ids, err := s.gameAccountsOf(ctx, found.bnetID)
	if err != nil {
		s.playerBack(w, found, false, "chars_err_db")
		return
	}
	chars, accounts, err := charactersOf(ctx, s.Admin.DB, from.Characters, from.Name, "", ids, guid)
	if err != nil {
		s.playerBack(w, found, false, "chars_err_db")
		return
	}
	if len(chars) != 1 || !characterNameRE.MatchString(chars[0].Name) {
		s.playerBack(w, found, false, "chars_err_choose")
		return
	}
	c := chars[0]
	if c.Online {
		s.playerBack(w, found, false, "chars_err_online", c.Name)
		return
	}
	key := from.Name + "/" + strconv.FormatInt(guid, 10)
	now := s.Now()
	s.mu.Lock()
	last, copied := s.players.copies[key]
	if copied && now.Sub(last) < copyEvery {
		s.mu.Unlock()
		s.playerBack(w, found, false, "chars_err_once", c.Name)
		return
	}
	// taken before the copy, so two requests at once cannot both go through
	s.players.copies[key] = now
	s.mu.Unlock()
	tellAt := func(url string) func(string) (string, error) {
		return func(command string) (string, error) { return s.SOAPAt(ctx, command, url) }
	}
	dump, err := exportDump(tellAt(from.SOAP), c.Name)
	if err == nil {
		_, err = tellAt(to.SOAP)(importCommand(dump, accounts[0]))
	}
	if err != nil {
		s.mu.Lock()
		if copied {
			s.players.copies[key] = last
		} else {
			delete(s.players.copies, key)
		}
		s.mu.Unlock()
		slog.Warn("character copy failed", "from", from.Name, "to", to.Name, "error", logsafe.Clean(err.Error()))
		s.playerBack(w, found, false, "chars_err_failed")
		return
	}
	slog.Info("character copied", "bnet", found.bnetID, "character", c.Name, "from", from.Name, "to", to.Name)
	s.playerBack(w, found, true, "chars_copied", c.Name, to.Name)
}

// parseCopyKey is a character choice, "<realm index>/<guid>", with the index under n.
func parseCopyKey(key string, n int) (realm int, guid int64, ok bool) {
	i, g, found := strings.Cut(key, "/")
	realm, err := strconv.Atoi(i)
	if !found || err != nil || realm < 0 || realm >= n {
		return 0, 0, false
	}
	guid, err = strconv.ParseInt(g, 10, 64)
	if err != nil || guid <= 0 {
		return 0, 0, false
	}
	return realm, guid, true
}

// bnetPost posts a login step to bnetserver's REST.
func (s *Site) bnetPost(ctx context.Context, path string, cookies [][2]string, inputs ...[2]string) (
	any, [][2]string, error,
) {
	client, err := bnetClientFor(s.BNetHTTP, s.cfg.CACert)
	if err != nil {
		return nil, nil, err
	}
	answer, kept, err := bnetPostTo(ctx, client, s.cfg.BNetRESTURL+path, cookies, inputs...)
	var down *bnetUnreachableError
	if errors.As(err, &down) {
		return nil, nil, down.err
	}
	return answer, kept, err
}
