// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: GPL-2.0-or-later

package site

import (
	"context"
	"database/sql/driver"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"
	"text/template/parse"
	"time"

	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/config"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/fakehttp"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/fakesql"
)

const (
	copyFromList = "Forever,http://world-normal.wow-forever-live:7878/,characters"
	copyToList   = "PTR, http://world-normal.wow-forever-ptr:7878/ ,characters_ptr"
	playerLive   = "http://world-normal.wow-forever-live:7878/"
	playerPTR    = "http://world-normal.wow-forever-ptr:7878/"
)

// playerWorld is the website with the Copy character page open, on fakes: bnetserver knows player@example.com
// (no authenticator, game account 12) and guarded@example.com (authenticator code 123456, game account 13).
type playerWorld struct {
	now     time.Time
	s       *Site
	cookies map[string]string
	soap    []soapCall
	dbDown  bool
	mu      sync.Mutex
}

func newPlayerWorld(t *testing.T, open bool) *playerWorld {
	t.Helper()
	w := &playerWorld{now: time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC), cookies: map[string]string{}}
	w.s = testSite(t, func(c *config.Config) {
		if open {
			c.CopyFrom, c.CopyTo = copyFromList, copyToList
		}
		c.BNetRESTURL = "https://bnetserver:8081/bnetserver"
	})
	w.s.Now = func() time.Time {
		w.mu.Lock()
		defer w.mu.Unlock()
		return w.now
	}
	db := &fakesql.DB{Answer: w.answer}
	w.s.Admin.DB = db.Open()
	w.s.BNetHTTP = fakehttp.Client(w.bnet)
	tokens := 0
	w.s.NewToken = func() string {
		tokens++
		return fmt.Sprintf("tok%d", tokens)
	}
	w.s.SOAPAt = func(_ context.Context, command, url string) (string, error) {
		w.mu.Lock()
		w.soap = append(w.soap, soapCall{command, url})
		w.mu.Unlock()
		if strings.HasPrefix(command, "pdump export ") {
			return "PDUMP " + base64.StdEncoding.EncodeToString([]byte(testDump)), nil
		}
		return "Character imported.", nil
	}
	return w
}

func (w *playerWorld) answer(query string, args []driver.Value) fakesql.Answer {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.dbDown {
		return fakesql.Answer{Err: errors.New("down")}
	}
	switch {
	case strings.HasPrefix(query, "SELECT id, email FROM auth.battlenet_accounts WHERE LoginTicket"):
		switch args[0] {
		case "TC-P":
			return rows(2, []driver.Value{int64(5), "PLAYER@EXAMPLE.COM"})
		case "TC-G":
			return rows(2, []driver.Value{int64(6), "GUARDED@EXAMPLE.COM"})
		}
		return rows(2)
	case strings.HasPrefix(query, "SELECT battle_tag FROM auth.battlenet_accounts"):
		if args[0] == int64(5) {
			return rows(1, []driver.Value{"Thrall#1234"})
		}
		return rows(1, []driver.Value{nil})
	case strings.HasPrefix(query, "SELECT a.id, a.username, COALESCE(MAX(aa.SecurityLevel), 0) FROM auth.account a"):
		bnet, _ := args[0].(int64)
		return rows(3, []driver.Value{bnet + 7, "1#1", int64(0)})
	case strings.HasPrefix(query, "SELECT guid, name, class, level, online, account FROM `characters`"):
		all := map[int64][][]driver.Value{
			12: {
				{int64(5), "Jaina", int64(8), int64(60), int64(1), int64(12)},
				{int64(4), "Thrall", int64(7), int64(60), int64(0), int64(12)},
			},
			13: {{int64(8), "Uther", int64(2), int64(40), int64(0), int64(13)}},
		}
		var out [][]driver.Value
		account, _ := args[0].(int64)
		for _, row := range all[account] {
			if !strings.Contains(query, "guid = ?") || row[0] == args[len(args)-1] {
				out = append(out, row)
			}
		}
		return rows(6, out...)
	}
	return fakesql.Answer{Err: errors.New("unexpected query: " + query)}
}

func (w *playerWorld) bnet(r *http.Request) *http.Response {
	var body struct {
		Inputs []struct {
			ID    string `json:"input_id"`
			Value string `json:"value"`
		} `json:"inputs"`
	}
	_ = json.Unmarshal([]byte(fakehttp.Body(r)), &body)
	in := map[string]string{}
	for _, i := range body.Inputs {
		in[i.ID] = i.Value
	}
	if strings.HasSuffix(r.URL.Path, "/login/authenticator/") {
		if c, err := r.Cookie("JSESSIONID"); err != nil || c.Value != "g1" {
			return fakehttp.JSON(http.StatusOK, map[string]any{"authentication_state": "DONE"})
		}
		if in["authenticator_input"] == "123456" {
			return fakehttp.JSON(http.StatusOK, map[string]any{"authentication_state": "DONE", "login_ticket": "TC-G"})
		}
		return fakehttp.JSON(http.StatusOK, map[string]any{"authentication_state": "AUTHENTICATOR"})
	}
	switch in["account_name"] + ":" + in["password"] {
	case "player@example.com:right":
		return fakehttp.JSON(http.StatusOK, map[string]any{"authentication_state": "DONE", "login_ticket": "TC-P"})
	case "guarded@example.com:right":
		res := fakehttp.JSON(http.StatusOK, map[string]any{"authentication_state": "AUTHENTICATOR"})
		res.Header.Set("Set-Cookie", "JSESSIONID=g1; Path=/")
		return res
	}
	return fakehttp.JSON(http.StatusOK, map[string]any{"authentication_state": "LOGIN", "error_code": "UNABLE_TO_DECODE"})
}

func (w *playerWorld) send(method, target string, data url.Values) answer {
	h := map[string]string{}
	parts := make([]string, 0, len(w.cookies))
	for k, v := range w.cookies {
		parts = append(parts, k+"="+v)
	}
	if len(parts) > 0 {
		h["Cookie"] = strings.Join(parts, "; ")
	}
	var a answer
	if method == http.MethodPost {
		a = w.s.post(target, data, h)
	} else {
		a = w.s.get(target, h)
	}
	for _, c := range a.header.Values("Set-Cookie") {
		name, rest, _ := strings.Cut(c, "=")
		value, _, _ := strings.Cut(rest, ";")
		if strings.Contains(c, "Max-Age=0") {
			delete(w.cookies, name)
		} else {
			w.cookies[name] = value
		}
	}
	if a.code == http.StatusSeeOther {
		// a browser keeps the #fragment to itself
		location, _, _ := strings.Cut(a.header.Get("Location"), "#")
		return w.send(http.MethodGet, location, nil)
	}
	return a
}

func (w *playerWorld) signIn(t *testing.T, email string) answer {
	t.Helper()
	return w.send(http.MethodPost, "/characters/sign-in", url.Values{"email": {email}, "password": {"right"}})
}

var playerCSRF = regexp.MustCompile(`name="csrf" value="([^"]+)"`)

func (w *playerWorld) csrf(t *testing.T) string {
	t.Helper()
	m := playerCSRF.FindStringSubmatch(w.send(http.MethodGet, "/characters?lang=en", nil).body)
	if m == nil {
		t.Fatal("no CSRF token on the page")
	}
	return m[1]
}

// copyThrall copies Thrall to the PTR.
func (w *playerWorld) copyThrall(t *testing.T) answer {
	t.Helper()
	return w.send(http.MethodPost, "/characters/copy", url.Values{
		"csrf": {w.csrf(t)}, "character": {"0/4"}, "target": {"0"},
	})
}

func (w *playerWorld) sent() []soapCall {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]soapCall(nil), w.soap...)
}

func TestWithoutRealmsAPlayerStillLogsInButCopiesNothing(t *testing.T) {
	w := newPlayerWorld(t, false)
	if home := w.send(
		http.MethodGet,
		"/?lang=en",
		nil,
	).body; !strings.Contains(
		home,
		`<a class="btn primary big" href="/characters">Log in</a>`,
	) ||
		strings.Contains(home, "Copy to PTR") {
		t.Error("the home page's Account menu does not offer to log in, or offers copying, which is off")
	}
	if page := w.send(
		http.MethodGet,
		"/characters?lang=en",
		nil,
	).body; !strings.Contains(
		page,
		`action="/characters/sign-in"`,
	) {
		t.Error("the account page does not offer to log in")
	}
	r := w.signIn(t, "player@example.com")
	if !strings.Contains(r.body, "Logged in as <strong>PLAYER@EXAMPLE.COM</strong>") {
		t.Errorf("not the account overview: %s", r.body)
	}
	for _, unwanted := range []string{`action="/characters/copy"`, `href="#copy"`, `id="characters"`} {
		if strings.Contains(r.body, unwanted) {
			t.Errorf("%q, with copying off", unwanted)
		}
	}
}

func TestTheAccountMenuShowsWhoIsSignedIn(t *testing.T) {
	w := newPlayerWorld(t, true)
	if home := w.send(http.MethodGet, "/?lang=en", nil).body; strings.Contains(home, `class="acct-who"`) ||
		!strings.Contains(home, `<span>Account</span>`) {
		t.Error("signed out, the menu shows someone")
	}
	w.signIn(t, "player@example.com")
	for _, page := range []string{"/?lang=en", "/characters?lang=en"} {
		body := w.send(http.MethodGet, page, nil).body
		for _, want := range []string{
			`<span>Thrall</span>`,
			`<p class="acct-who"><strong>Thrall</strong><span>#1234</span><small>PLAYER@EXAMPLE.COM</small></p>`,
			`<form class="acct-band" method="post" action="/characters/sign-out">`,
		} {
			if !strings.Contains(body, want) {
				t.Errorf("%s: no %q", page, want)
			}
		}
	}
}

func TestTheHomePageLinksToTheCharactersPage(t *testing.T) {
	w := newPlayerWorld(t, true)
	if !strings.Contains(w.s.get("/?lang=en", nil).body, `<a href="/characters">Copy to PTR</a>`) {
		t.Error("no link")
	}
}

func TestAPlayerSignsInAndSeesTheirCharacters(t *testing.T) {
	w := newPlayerWorld(t, true)
	r := w.send(http.MethodGet, "/characters?lang=en", nil)
	for _, want := range []string{
		`<div class="login-box" id="account-card" data-mode="signin"`,
		`action="/characters/sign-in"`,
		`action="/register"`,
		`<a class="btn outline big login-create" href="/characters?create=1" data-mode-to="signup">Create an account</a>`,
		`<a class="link back-login" href="/characters" data-mode-to="signin">Back to log in</a>`,
	} {
		if !strings.Contains(r.body, want) {
			t.Errorf("no %q before sign-in", want)
		}
	}
	if created := w.send(
		http.MethodGet,
		"/characters?lang=en&create=1",
		nil,
	); !strings.Contains(
		created.body,
		`data-mode="signup"`,
	) {
		t.Error("?create=1 does not open the page on its Create an account side")
	}
	if strings.Contains(w.send(http.MethodGet, "/?lang=en", nil).body, `action="/register"`) {
		t.Error("the home page still has the sign-up form")
	}
	r = w.signIn(t, "player@example.com")
	for _, want := range []string{
		"Logged in as <strong>PLAYER@EXAMPLE.COM</strong>",
		`<option value="0/4">Thrall · level 60 Shaman · Forever</option>`,
		`<option value="0/5">Jaina · level 60 Mage · Forever (in game)</option>`,
		`<option value="0">PTR</option>`,
	} {
		if !strings.Contains(r.body, want) {
			t.Errorf("no %q in %s", want, r.body)
		}
	}
	if strings.Contains(r.body, "Uther") {
		t.Error("another account's character")
	}
	if c := w.cookies[playerCookie]; c == "" {
		t.Error("no session cookie")
	}
}

func TestTheSessionCookieIsStrict(t *testing.T) {
	w := newPlayerWorld(t, true)
	a := w.s.post("/characters/sign-in", url.Values{"email": {"player@example.com"}, "password": {"right"}},
		map[string]string{"X-Forwarded-Proto": "https"})
	c := a.header.Get("Set-Cookie")
	// Path=/, so that the home page's Account menu sees who is signed in
	for _, want := range []string{"HttpOnly", "SameSite=strict", "Path=/;", "Secure"} {
		if !strings.Contains(c, want) {
			t.Errorf("cookie %q has no %s", c, want)
		}
	}
}

func TestAPlayerWithAnAuthenticatorGivesTheCode(t *testing.T) {
	w := newPlayerWorld(t, true)
	r := w.signIn(t, "guarded@example.com")
	if !strings.Contains(r.body, `action="/characters/sign-in/code"`) {
		t.Fatalf("no code step: %s", r.body)
	}
	r = w.send(http.MethodPost, "/characters/sign-in/code?lang=en", url.Values{"code": {"000000"}})
	if !strings.Contains(r.body, "Wrong code: try the next one.") {
		t.Errorf("wrong code accepted: %s", r.body)
	}
	r = w.send(http.MethodPost, "/characters/sign-in/code", url.Values{"code": {"123 456"}})
	if !strings.Contains(r.body, "Uther") {
		t.Errorf("not signed in: %s", r.body)
	}
	if _, kept := w.cookies[playerPending]; kept {
		t.Error("the pending cookie is kept")
	}
}

func TestAWrongPasswordIsRefusedAndRepeatedOnesBlocked(t *testing.T) {
	w := newPlayerWorld(t, true)
	for range playerFailuresHour {
		r := w.send(http.MethodPost, "/characters/sign-in?lang=en",
			url.Values{"email": {"player@example.com"}, "password": {"wrong"}})
		if r.code != http.StatusUnauthorized || !strings.Contains(r.body, "Wrong e-mail or password.") {
			t.Fatalf("code %d", r.code)
		}
	}
	r := w.signIn(t, "player@example.com")
	if r.code != http.StatusTooManyRequests {
		t.Errorf("code %d", r.code)
	}
	w.mu.Lock()
	w.now = w.now.Add(61 * time.Minute)
	w.mu.Unlock()
	if r := w.signIn(t, "player@example.com"); !strings.Contains(r.body, "Thrall") {
		t.Error("still blocked an hour later")
	}
}

func TestAPlayerCopiesACharacterToThePTROnceADay(t *testing.T) {
	w := newPlayerWorld(t, true)
	w.signIn(t, "player@example.com")
	r := w.copyThrall(t)
	if !strings.Contains(r.body, "Thrall is copied to PTR.") {
		t.Errorf("page %s", r.body)
	}
	want := []soapCall{
		{"pdump export Thrall", playerLive},
		{"pdump import " + base64.StdEncoding.EncodeToString([]byte(testDump)) + " 12", playerPTR},
	}
	if got := w.sent(); len(got) != 2 || got[0] != want[0] || got[1] != want[1] {
		t.Errorf("sent %v", got)
	}
	r = w.copyThrall(t)
	if !strings.Contains(r.body, "Thrall was already copied today") || len(w.sent()) != 2 {
		t.Errorf("copied twice: %v", w.sent())
	}
	w.mu.Lock()
	w.now = w.now.Add(25 * time.Hour)
	w.mu.Unlock()
	w.signIn(t, "player@example.com")
	if r := w.copyThrall(t); !strings.Contains(r.body, "Thrall is copied to PTR.") || len(w.sent()) != 4 {
		t.Errorf("not copied the next day: %v", w.sent())
	}
}

func TestAFailedCopyCanBeTriedAgain(t *testing.T) {
	w := newPlayerWorld(t, true)
	w.signIn(t, "player@example.com")
	w.s.SOAPAt = func(context.Context, string, string) (string, error) { return "", errors.New("no answer") }
	if r := w.copyThrall(t); !strings.Contains(r.body, "The copy failed") {
		t.Errorf("page %s", r.body)
	}
	calls := 0
	w.s.SOAPAt = func(_ context.Context, command, _ string) (string, error) {
		calls++
		if strings.HasPrefix(command, "pdump export ") {
			return "PDUMP " + base64.StdEncoding.EncodeToString([]byte(testDump)), nil
		}
		return "ok", nil
	}
	if r := w.copyThrall(t); !strings.Contains(r.body, "Thrall is copied to PTR.") || calls != 2 {
		t.Errorf("a failure counted as today's copy: %s", r.body)
	}
}

func TestACopyIsRefusedForPlayers(t *testing.T) {
	for name, c := range map[string]struct{ character, target, csrf, want string }{
		"online":         {"0/5", "0", "", "Jaina is in game"},
		"not theirs":     {"0/8", "0", "", "Choose one of your characters"},
		"no such realm":  {"1/4", "0", "", "Choose one of your characters"},
		"no such target": {"0/4", "1", "", "Choose one of your characters"},
		"malformed":      {"4", "0", "", "Choose one of your characters"},
		"bad guid":       {"0/-4", "0", "", "Choose one of your characters"},
		"bad token":      {"0/4", "0", "wrong", "Your characters"},
	} {
		t.Run(name, func(t *testing.T) {
			w := newPlayerWorld(t, true)
			w.signIn(t, "player@example.com")
			csrf := c.csrf
			if csrf == "" {
				csrf = w.csrf(t)
			}
			r := w.send(http.MethodPost, "/characters/copy?lang=en",
				url.Values{"csrf": {csrf}, "character": {c.character}, "target": {c.target}})
			if !strings.Contains(r.body, c.want) || len(w.sent()) != 0 {
				t.Errorf("sent %v page %s", w.sent(), r.body)
			}
		})
	}
}

func TestSigningOutEndsTheSession(t *testing.T) {
	w := newPlayerWorld(t, true)
	w.signIn(t, "player@example.com")
	sid := w.cookies[playerCookie]
	r := w.send(http.MethodPost, "/characters/sign-out", url.Values{"csrf": {w.csrf(t)}})
	if !strings.Contains(r.body, `action="/characters/sign-in"`) {
		t.Error("still signed in")
	}
	w.cookies[playerCookie] = sid
	if r := w.send(http.MethodGet, "/characters", nil); strings.Contains(r.body, "Thrall") {
		t.Error("the old session still works")
	}
}

func TestTheCharactersPageWithoutTheDatabase(t *testing.T) {
	w := newPlayerWorld(t, true)
	w.signIn(t, "player@example.com")
	w.mu.Lock()
	w.dbDown = true
	w.mu.Unlock()
	r := w.send(http.MethodGet, "/characters?lang=en", nil)
	if r.code != http.StatusOK || !strings.Contains(r.body, "The database does not answer") {
		t.Errorf("code %d body %s", r.code, r.body)
	}
}

func TestCopyRealmsAreParsed(t *testing.T) {
	got, err := parseCopyRealms("K", "Forever PvP,http://a:7878/,characters_pvp;PTR,http://b:7878/,characters_ptr")
	if err != nil || len(got) != 2 || got[0] != (copyRealm{"Forever PvP", "http://a:7878/", "characters_pvp"}) ||
		got[1].Name != "PTR" {
		t.Errorf("%v %v", got, err)
	}
	for _, none := range []string{"", "none"} {
		if got, err := parseCopyRealms("K", none); err != nil || got != nil {
			t.Errorf("%q: %v %v", none, got, err)
		}
	}
}

func TestBadCopyRealmsStopTheStart(t *testing.T) {
	for _, text := range []string{"X", "X,http://a/", ",http://a/,c", "X,ftp://a/,c", "X,http://a/,a-b", "X,http://a/,c;"} {
		if _, err := parseCopyRealms("K", text); err == nil {
			t.Errorf("%s accepted", text)
		}
	}
}

func TestEveryCharactersPageActionIsEscaped(t *testing.T) {
	bad, checked := unescaped(charactersPage.Root, func(n parse.Node) string {
		loc, _ := charactersPage.ErrorContext(n)
		return loc
	}, charactersPage.Lookup)
	for _, b := range bad {
		t.Error(b)
	}
	if checked < 20 {
		t.Fatalf("only %d actions checked", checked)
	}
}
