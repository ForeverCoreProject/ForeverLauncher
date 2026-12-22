// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: GPL-2.0-or-later

package site

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math/big"
	"net/http"
	"strings"
	"sync"

	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/accounts"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/adminapi"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/py"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/pyjson"
)

// table is the admin page's routes, in FastAPI's order.
func (a *AdminSite) table() []route {
	r := func(method, path string, h func(http.ResponseWriter, *http.Request, []string)) route {
		return route{re: compile(path), method: method, handle: h}
	}
	return []route{
		r(http.MethodGet, "/healthz", func(w http.ResponseWriter, _ *http.Request, _ []string) {
			jsonResponse(w, http.StatusOK, pyjson.Obj("ok", true))
		}),
		r(http.MethodGet, "/sign-in", a.signInPage),
		r(http.MethodPost, "/sign-in", a.signIn),
		r(http.MethodPost, "/sign-in/code", a.signInCode),
		r(http.MethodPost, "/sign-out", a.signOut),
		r(http.MethodGet, "/", a.realmsPage),
		r(http.MethodGet, "/releases", a.releasesPage),
		r(http.MethodGet, "/activity", a.activityPage),
		r(http.MethodPost, "/realms/{group}/{name}/restart", a.restart),
		r(http.MethodPost, "/realms/{group}/{name}/cancel-restart", a.cancelRestart),
		r(http.MethodPost, "/realms/{group}/{name}/stop", a.stop),
		r(http.MethodPost, "/realms/{group}/{name}/start", a.start),
		r(http.MethodPost, "/realms/{group}/{name}/announce", a.announce),
		r(http.MethodGet, pathPlayers, a.playersPage),
		r(http.MethodPost, "/players/kick", a.kick),
		r(http.MethodPost, "/players/ban", a.ban),
		r(http.MethodPost, "/players/unban", a.unban),
		r(http.MethodGet, "/accounts", a.accountsPage),
		r(http.MethodPost, "/accounts/create", a.createAccount),
		r(http.MethodPost, "/accounts/level", a.accountLevel),
		r(http.MethodGet, "/settings", a.settingsPage),
		r(http.MethodPost, "/settings", a.proposeSettings),
		r(http.MethodPost, "/releases/sync", a.syncApplication),
		r(http.MethodGet, pathCopy, a.copyPage),
		r(http.MethodPost, pathCopy, a.copyCharacter),
		r(http.MethodPost, "/copy/import", a.importDump),
		r(http.MethodGet, "/console", a.consolePage),
		r(http.MethodPost, "/console", a.console),
		r(http.MethodPost, "/promote", a.promote),
	}
}

// formInts is FastAPI's int Form fields: each name's value, or its default when absent or empty; false after
// answering the 422 that lists every one that is not an integer.
func formInts(w http.ResponseWriter, f map[string]string, names []string, defaults []int64) ([]*big.Int, bool) {
	out := make([]*big.Int, len(names))
	var bad []invalidInt
	for i, name := range names {
		raw, ok := f[name]
		if !ok || raw == "" {
			out[i] = big.NewInt(defaults[i])
			continue
		}
		n, valid := parseInt(raw)
		if !valid {
			bad = append(bad, invalidInt{"body", name, raw})
			continue
		}
		out[i] = n
	}
	if len(bad) > 0 {
		unprocessable(w, bad...)
		return nil, false
	}
	return out, true
}

func number(n *big.Int) json.Number { return json.Number(n.String()) }

func toSignIn(w http.ResponseWriter) { seeOther(w, "/sign-in") }

func (a *AdminSite) validRealm(group, name string) bool {
	known := false
	for _, g := range a.opts.groups {
		known = known || g == group
	}
	return known && nameRE.MatchString(name) && strings.HasPrefix(name, "world-")
}

// realmPlayers is the real players online on one world server; known false when that cannot be told.
func (a *AdminSite) realmPlayers(ctx context.Context, group, name string) (players []string, known bool, err error) {
	all, err := a.realms(ctx)
	if err != nil {
		return nil, false, err
	}
	for _, r := range all {
		if r.Group == group && r.Name == name {
			return r.Players, r.PlayersKnown, nil
		}
	}
	return nil, false, nil
}

func firstN(list []string, n int) []string {
	if len(list) > n {
		return list[:n]
	}
	return list
}

// playersAllow is (who is online, "") when a world server may go away at once, else why not: with players online,
// or when that cannot be told, its name has to be typed.
func (a *AdminSite) playersAllow(ctx context.Context, s *adminSession, group, name, confirm, action string) (
	[]string, string, error,
) {
	players, known, err := a.realmPlayers(ctx, group, name)
	if err != nil {
		return nil, "", err
	}
	if confirm == name || (known && len(players) == 0) {
		if !known || players == nil {
			players = []string{}
		}
		return players, "", nil
	}
	target := group + "/" + name
	if !known {
		a.audit(s.email, action, target, "refused", "reason", "players unknown")
		return []string{}, fmt.Sprintf("Who is online on %s is unknown: type its name to %s anyway.", name, action), nil
	}
	a.audit(s.email, action, target, "refused", "players", players)
	return []string{}, fmt.Sprintf("%d player(s) online on %s (%s): type its name to %s anyway.", len(players), name,
		strings.Join(firstN(players, 10), ", "), action), nil
}

// soapFailedError is main.SoapError: the world server's answer, or why there was none.
type soapFailedError struct{ msg string }

func (e *soapFailedError) Error() string { return e.msg }

// tell runs a command on a world server; the shared helper's own words are the website's (French) when the server
// does not answer at all.
func (a *AdminSite) tell(ctx context.Context, group, name, command string) (string, error) {
	out, err := a.SOAP(ctx, command, "http://"+name+"."+group+":7878/")
	if err != nil {
		if strings.Contains(err.Error(), "injoignable") {
			return "", &soapFailedError{name + " does not answer: it is stopped or still starting."}
		}
		return "", &soapFailedError{err.Error()}
	}
	return out, nil
}

// order gives a world server one of our own commands, audits it and says how it went.
func (a *AdminSite) order(ctx context.Context, w http.ResponseWriter, s *adminSession, action, group, name, command,
	done, to string, extra ...any,
) {
	target := group + "/" + name
	if _, err := a.tell(ctx, group, name, command); err != nil {
		a.audit(s.email, action, target, "failed", append([]any{"reason", err.Error()}, extra...)...)
		a.back(w, s, "", "Not done: "+err.Error(), to)
		return
	}
	a.audit(s.email, action, target, "ok", extra...)
	a.back(w, s, done, "", to)
}

// back is an action's answer, under the lock that guards sessions.
func (a *AdminSite) back(w http.ResponseWriter, s *adminSession, message, failure, to string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	back(w, s, message, failure, to)
}

func (a *AdminSite) flashOK(s *adminSession) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return flashOK(s)
}

func utcStamp(a *AdminSite) string { return a.Now().UTC().Format("2006-01-02T15:04:05Z") }

func (a *AdminSite) restart(w http.ResponseWriter, r *http.Request, p []string) {
	f := form(r)
	ints, ok := formInts(w, f, []string{"minutes"}, []int64{0})
	if !ok {
		return
	}
	s := a.acting(r, f["csrf"])
	if s == nil {
		toSignIn(w)
		return
	}
	group, name := p[0], p[1]
	if !a.validRealm(group, name) {
		a.back(w, s, "", "No such realm.", "")
		return
	}
	to := realmURL(group, name)
	minutes := ints[0]
	if minutes.Sign() != 0 {
		m := int64(0)
		if minutes.IsInt64() {
			m = minutes.Int64()
		}
		command, err := orderRestart(m, f["reason"])
		var no *refused
		if errors.As(err, &no) {
			a.back(w, s, "", no.msg, to)
			return
		}
		a.order(r.Context(), w, s, "restart", group, name, command,
			fmt.Sprintf("%s restarts in %s minutes: players see the countdown.", name, minutes.String()), to,
			"minutes", number(minutes), "text", py.Strip(f["reason"]))
		if a.flashOK(s) {
			a.mu.Lock()
			a.countdowns[[2]string{group, name}] = a.now() + float64(m*60)
			a.mu.Unlock()
		}
		return
	}
	players, whyNot, err := a.playersAllow(r.Context(), s, group, name, f["confirm"], "restart")
	if err != nil {
		a.fail(w, "restart", err)
		return
	}
	if whyNot != "" {
		a.back(w, s, "", whyNot, to)
		return
	}
	a.patchWorld(r.Context(), w, s, "restart", group, name, players, name+" is restarting.",
		pyjson.Obj("spec", pyjson.Obj("template", pyjson.Obj("metadata", pyjson.Obj("annotations",
			pyjson.Obj("kubectl.kubernetes.io/restartedAt", utcStamp(a)))))))
}

func (a *AdminSite) patchWorld(ctx context.Context, w http.ResponseWriter, s *adminSession, action, group, name string,
	players []string, done string, body *pyjson.Object,
) {
	to := realmURL(group, name)
	target := group + "/" + name
	_, err := a.Kube.Kube(ctx, http.MethodPatch, "/apis/apps/v1/namespaces/"+group+"/deployments/"+name, body, nil)
	if adminapi.IsKubeError(err) {
		a.audit(s.email, action, target, "failed", "reason", err.Error())
		a.back(w, s, "", "Not done: "+err.Error(), to)
		return
	}
	if err != nil {
		a.fail(w, action, err)
		return
	}
	a.mu.Lock()
	delete(a.countdowns, [2]string{group, name})
	a.mu.Unlock()
	a.audit(s.email, action, target, "ok", "players", players)
	a.back(w, s, done, "", to)
}

func (a *AdminSite) cancelRestart(w http.ResponseWriter, r *http.Request, p []string) {
	f := form(r)
	s := a.acting(r, f["csrf"])
	if s == nil {
		toSignIn(w)
		return
	}
	group, name := p[0], p[1]
	if !a.validRealm(group, name) {
		a.back(w, s, "", "No such realm.", "")
		return
	}
	a.order(r.Context(), w, s, "cancel restart", group, name, cancelRestart, "The restart of "+name+" is canceled.",
		realmURL(group, name))
	if a.flashOK(s) {
		a.mu.Lock()
		delete(a.countdowns, [2]string{group, name})
		a.mu.Unlock()
	}
}

func (a *AdminSite) stop(w http.ResponseWriter, r *http.Request, p []string) {
	f := form(r)
	s := a.acting(r, f["csrf"])
	if s == nil {
		toSignIn(w)
		return
	}
	group, name := p[0], p[1]
	if !a.validRealm(group, name) {
		a.back(w, s, "", "No such realm.", "")
		return
	}
	players, whyNot, err := a.playersAllow(r.Context(), s, group, name, f["confirm"], "stop")
	if err != nil {
		a.fail(w, "stop", err)
		return
	}
	if whyNot != "" {
		a.back(w, s, "", whyNot, realmURL(group, name))
		return
	}
	a.patchWorld(r.Context(), w, s, "stop", group, name, players, name+" is stopping. It stays off until you start it.",
		pyjson.Obj("spec", pyjson.Obj("replicas", 0)))
}

func (a *AdminSite) start(w http.ResponseWriter, r *http.Request, p []string) {
	f := form(r)
	s := a.acting(r, f["csrf"])
	if s == nil {
		toSignIn(w)
		return
	}
	group, name := p[0], p[1]
	if !a.validRealm(group, name) {
		a.back(w, s, "", "No such realm.", "")
		return
	}
	a.patchWorld(r.Context(), w, s, "start", group, name, []string{}, name+" is starting: it takes a few minutes.",
		pyjson.Obj("spec", pyjson.Obj("replicas", 1)))
}

func (a *AdminSite) announce(w http.ResponseWriter, r *http.Request, p []string) {
	f := form(r)
	s := a.acting(r, f["csrf"])
	if s == nil {
		toSignIn(w)
		return
	}
	group, name := p[0], p[1]
	if !a.validRealm(group, name) {
		a.back(w, s, "", "No such realm.", "")
		return
	}
	command, err := orderAnnounce(f["text"])
	if err != nil {
		a.back(w, s, "", err.Error(), realmURL(group, name))
		return
	}
	a.order(r.Context(), w, s, "announce", group, name, command, "Announced on "+name+".", realmURL(group, name),
		"text", py.Strip(f["text"]))
}

// ---------------- players ----------------

func (a *AdminSite) playersPage(w http.ResponseWriter, r *http.Request, _ []string) {
	found := a.signedIn(r, false)
	if found == nil {
		toSignIn(w)
		return
	}
	q := py.Head(py.Strip(query(r)["q"]), accounts.MaxQuery)
	all, err := a.realms(r.Context())
	if err != nil {
		a.fail(w, pageRealms, err)
		return
	}
	characters, unknown := []characterRow{}, []string{}
	for _, rl := range all {
		rows, findErr := a.findCharacters(r.Context(), rl.CharactersDB, q, q == "")
		if findErr != nil {
			slog.Warn("characters", "of", rl.Group+"/"+rl.Name, "error", adminapi.ErrorName(findErr))
			unknown = append(unknown, rl.Realm)
			continue
		}
		for _, c := range rows {
			c.Realm, c.Key = rl.Realm, rl.Group+"/"+rl.Name
			characters = append(characters, c)
		}
	}
	banned, err := a.bans(r.Context())
	if err != nil {
		slog.Warn("bans", "error", adminapi.ErrorName(err))
	}
	unbanOn := ""
	for _, rl := range all {
		if rl.State == stateRunning {
			unbanOn = rl.Group + "/" + rl.Name
			break
		}
	}
	a.view(w, pagePlayers, found, &adminPage{
		Q: q, Characters: characters, Unknown: unknown, Banned: banned,
		BannedKnown: err == nil, Durations: durations, UnbanOn: unbanOn,
	})
}

// charTarget is a character an order is about: its world server, its exact name, its Battle.net account and that
// account's level.
type charTarget struct {
	group, name, exact string
	bnetID, level      int64
}

// playerTarget is the target of a form's realm and player; *refused says why there is none.
func (a *AdminSite) playerTarget(ctx context.Context, realm, player string) (charTarget, error) {
	var none charTarget
	group, name, _ := strings.Cut(realm, "/")
	if !a.validRealm(group, name) {
		return none, refuse("No such realm.")
	}
	if _, err := character(player); err != nil {
		return none, err
	}
	all, err := a.realms(ctx)
	if err != nil {
		return none, err
	}
	var world *realmInfo
	for _, rl := range all {
		if rl.Group == group && rl.Name == name {
			world = rl
			break
		}
	}
	if world == nil {
		return none, refuse("No such realm.")
	}
	exact, bnetID, level, ok, err := a.owner(ctx, world.CharactersDB, player)
	var no *refused
	if errors.As(err, &no) {
		return none, err
	}
	if err != nil {
		return none, refuse("The database cannot be reached.")
	}
	if !ok {
		return none, refuse("No character is called %s on %s.", player, world.Realm)
	}
	return charTarget{group: group, name: name, exact: exact, bnetID: bnetID, level: level}, nil
}

func (a *AdminSite) kick(w http.ResponseWriter, r *http.Request, _ []string) {
	f := form(r)
	s := a.acting(r, f["csrf"])
	if s == nil {
		toSignIn(w)
		return
	}
	tg, err := a.playerTarget(r.Context(), f[fieldRealm], py.Strip(f["player"]))
	group, name, exact := tg.group, tg.name, tg.exact
	command := ""
	if err == nil {
		command, err = orderKick(exact, f["reason"])
	}
	var no *refused
	if errors.As(err, &no) {
		a.back(w, s, "", no.msg, pathPlayers)
		return
	}
	if err != nil {
		a.fail(w, "kick", err)
		return
	}
	to := pathPlayers
	if f["to"] == fieldRealm {
		to = realmURL(group, name)
	}
	a.order(r.Context(), w, s, "kick", group, name, command, exact+" was kicked.", to,
		"player", exact, "text", py.Strip(f["reason"]))
}

func (a *AdminSite) ban(w http.ResponseWriter, r *http.Request, _ []string) {
	f := form(r)
	s := a.acting(r, f["csrf"])
	if s == nil {
		toSignIn(w)
		return
	}
	tg, err := a.playerTarget(r.Context(), f[fieldRealm], py.Strip(f["player"]))
	group, name, exact, bnetID, level := tg.group, tg.name, tg.exact, tg.bnetID, tg.level
	command := ""
	switch {
	case err != nil:
	case bnetID == s.bnetID:
		err = refuse("That is your own account.")
	case level >= adminapi.AdminLevel:
		err = refuse("%s is an administrator: take the level away first (Accounts).", exact)
	default:
		command, err = orderBan(exact, f["duration"], f["reason"])
	}
	var no *refused
	if errors.As(err, &no) {
		a.back(w, s, "", no.msg, pathPlayers)
		return
	}
	if err != nil {
		a.fail(w, "ban", err)
		return
	}
	to := pathPlayers
	if f["to"] == fieldRealm {
		to = realmURL(group, name)
	}
	how, _ := durationName(f["duration"])
	a.order(r.Context(), w, s, "ban", group, name, command,
		fmt.Sprintf("The account of %s is banned (%s).", exact, py.Lower(how)), to,
		"player", exact, "duration", f["duration"], "text", py.Strip(f["reason"]))
}

// unban: bans are on the login's accounts, so any running world server lifts one.
func (a *AdminSite) unban(w http.ResponseWriter, r *http.Request, _ []string) {
	f := form(r)
	s := a.acting(r, f["csrf"])
	if s == nil {
		toSignIn(w)
		return
	}
	account := f["account"]
	group, name, _ := strings.Cut(f[fieldRealm], "/")
	if !a.validRealm(group, name) {
		a.back(w, s, "", "A ban is lifted by a world server, and none is running.", pathPlayers)
		return
	}
	command, err := orderUnban(account)
	if err != nil {
		a.back(w, s, "", err.Error(), pathPlayers)
		return
	}
	a.order(r.Context(), w, s, "unban", group, name, command, account+" is no longer banned.", pathPlayers,
		"account", account)
	// the server answers a ban it could not lift as a success, with the reason as text
	if a.flashOK(s) {
		if list, err := a.bans(r.Context()); err == nil {
			for _, b := range list {
				if b.Account == account {
					a.mu.Lock()
					s.flash = &[2]string{"ko", account + " is still banned."}
					a.mu.Unlock()
					break
				}
			}
		}
	}
}

// ---------------- accounts ----------------

// aWorld is a running world server: accounts are the login's, and any of them has the commands.
func (a *AdminSite) aWorld(ctx context.Context) (string, string, error) {
	all, err := a.realms(ctx)
	if err != nil {
		return "", "", err
	}
	for _, rl := range all {
		if rl.State == stateRunning {
			return rl.Group, rl.Name, nil
		}
	}
	return "", "", refuse("Accounts are changed by a world server, and none is running.")
}

func accountsURL(q string) string {
	if q == "" {
		return "/accounts"
	}
	return "/accounts?" + py.URLEncode("q", q)
}

type shownLevel struct {
	Level, Realm string
	Security     int64
}

type gameLine struct {
	Name  string
	Shown []shownLevel
	ID    int64
}

type accountRow struct {
	Email, BattleTag string
	Rows             []*gameLine // nil for an account without a game account
	ID               int64
}

// both2 runs two database reads at once, as asyncio.gather of two threads did.
func both2(f, g func() error) error {
	var wg sync.WaitGroup
	var errF error
	wg.Add(1)
	go func() { defer wg.Done(); errF = f() }()
	errG := g()
	wg.Wait()
	if errF != nil {
		return errF
	}
	return errG
}

func (a *AdminSite) accountsPage(w http.ResponseWriter, r *http.Request, _ []string) {
	found := a.signedIn(r, false)
	if found == nil {
		toSignIn(w)
		return
	}
	q := py.Head(py.Strip(query(r)["q"]), accounts.MaxQuery)
	var list []*accounts.Account
	var more bool
	var known []accounts.Realm
	err := both2(
		func() (err error) { list, more, err = accounts.Find(r.Context(), a.DB, q); return err },
		func() (err error) { known, err = accounts.Realms(r.Context(), a.DB); return err },
	)
	if err != nil {
		slog.Warn("accounts", "error", adminapi.ErrorName(err))
		list, more, known = nil, false, []accounts.Realm{}
	}
	names := map[int64]string{}
	for _, rl := range known {
		names[rl.ID] = rl.Name
	}
	rows := []accountRow{}
	for _, acc := range list {
		row := accountRow{ID: acc.ID, Email: acc.Email, BattleTag: acc.BattleTag}
		for _, g := range acc.GameAccounts {
			game := &gameLine{ID: g.ID, Name: g.Name}
			for _, lv := range g.Levels {
				if lv.Security <= 0 {
					continue
				}
				levelText, ok := levelName(lv.Security)
				if !ok {
					levelText = fmt.Sprint(lv.Security)
				}
				realm, ok := names[lv.Realm]
				switch {
				case lv.Realm == accounts.AllRealms:
					realm = "all realms"
				case !ok:
					realm = fmt.Sprintf("realm %d", lv.Realm)
				}
				game.Shown = append(game.Shown, shownLevel{Level: levelText, Security: lv.Security, Realm: realm})
			}
			row.Rows = append(row.Rows, game)
		}
		if len(row.Rows) == 0 {
			row.Rows = []*gameLine{nil}
		}
		rows = append(rows, row)
	}
	a.view(w, pageAccounts, found, &adminPage{
		Q: q, Accounts: rows, AccountsKnown: err == nil, More: more,
		Known: known, Levels: levels,
	})
}

func (a *AdminSite) createAccount(w http.ResponseWriter, r *http.Request, _ []string) {
	f := form(r)
	s := a.acting(r, f["csrf"])
	if s == nil {
		toSignIn(w)
		return
	}
	email, battletag := py.Strip(f["email"]), py.Strip(f["battletag"])
	var group, name string
	err := func() error {
		if !emailRE.MatchString(email) {
			return refuse("That is not an e-mail address.")
		}
		if !passwordRE.MatchString(f["password"]) {
			return refuse("A password is 8 to 64 letters, digits or signs, without spaces.")
		}
		if battletag != "" && !battleTagNameRE.MatchString(battletag) {
			return refuse("A name is 2 to 12 letters or digits and starts with a letter.")
		}
		var err error
		if group, name, err = a.aWorld(r.Context()); err != nil {
			return err
		}
		result, err := a.tell(r.Context(), group, name, "bnetaccount create "+email+" "+f["password"])
		if err != nil {
			return err
		}
		if !strings.Contains(py.Lower(result), "created") {
			if result == "" {
				result = "no answer"
			}
			return refuse("Not created: %s", result)
		}
		return nil
	}()
	var no *refused
	var soapErr *soapFailedError
	switch {
	case errors.As(err, &no):
		a.audit(s.email, "create account", py.Head(email, 320), "failed", "reason", no.msg)
		a.back(w, s, "", no.msg, "/accounts")
		return
	case errors.As(err, &soapErr):
		a.audit(s.email, "create account", email, "failed", "reason", soapErr.msg)
		a.back(w, s, "", "Not created: "+soapErr.msg, "/accounts")
		return
	case err != nil:
		a.fail(w, "create account", err)
		return
	}
	a.audit(s.email, "create account", email, "ok")
	message := email + " can log in now."
	if battletag != "" {
		if _, err := a.tell(r.Context(), group, name, "bnetaccount set battletag "+email+" "+battletag); err != nil {
			message += " Its name was not set: " + err.Error()
		}
	}
	a.back(w, s, message, "", accountsURL(email))
}

func (a *AdminSite) accountLevel(w http.ResponseWriter, r *http.Request, _ []string) {
	f := form(r)
	ints, ok := formInts(w, f, []string{"account", "security", fieldRealm}, []int64{0, -1, -2})
	if !ok {
		return
	}
	s := a.acting(r, f["csrf"])
	if s == nil {
		toSignIn(w)
		return
	}
	account, security, realm := ints[0], ints[1], ints[2]
	target := account.String()
	err := func() error {
		levelText, ok := "", false
		if security.IsInt64() {
			levelText, ok = levelName(security.Int64())
		}
		if !ok {
			return refuse("Choose a level.")
		}
		var known []accounts.Realm
		var username string
		var bnetID int64
		var found bool
		id := int64(0)
		if account.IsInt64() {
			id = account.Int64()
		}
		err := both2(
			func() (err error) { known, err = accounts.Realms(r.Context(), a.DB); return err },
			func() (err error) { username, bnetID, found, err = accounts.Game(r.Context(), a.DB, id); return err },
		)
		if err != nil {
			return refuse("The database cannot be reached.")
		}
		listed := false
		for _, rl := range known {
			listed = listed || (realm.IsInt64() && rl.ID == realm.Int64())
		}
		if (!realm.IsInt64() || realm.Int64() != accounts.AllRealms) && !listed {
			return refuse("Choose the realms.")
		}
		if !found {
			return refuse("No such account.")
		}
		// a refused name leaves the target as the account number, as the exception left Python's
		checked, err := gameAccount(username)
		if err != nil {
			return err
		}
		target = checked
		if bnetID == s.bnetID {
			return refuse("Your own level is not changed here: you could lock yourself out.")
		}
		if security.Int64() >= adminapi.AdminLevel && f["confirm"] != py.Lower(levelText) {
			return refuse("Type %q to give someone full control.", py.Lower(levelText))
		}
		group, name, err := a.aWorld(r.Context())
		if err != nil {
			return err
		}
		_, err = a.tell(
			r.Context(),
			group,
			name,
			fmt.Sprintf("account set gmlevel %s %s %s", target, security.String(), realm.String()),
		)
		return err
	}()
	var no *refused
	var soapErr *soapFailedError
	if errors.As(err, &no) || errors.As(err, &soapErr) {
		a.audit(s.email, "set level", target, "failed", "level", number(security), fieldRealm, number(realm),
			"reason", err.Error())
		a.back(w, s, "", err.Error(), accountsURL(f["q"]))
		return
	}
	if err != nil {
		a.fail(w, "set level", err)
		return
	}
	levelText, _ := levelName(security.Int64())
	a.audit(s.email, "set level", target, "ok", "level", number(security), fieldRealm, number(realm))
	a.back(w, s, fmt.Sprintf("%s is now: %s.", target, py.Lower(levelText)), "", accountsURL(f["q"]))
}

// ---------------- settings ----------------

func (a *AdminSite) realmConfigMaps(ctx context.Context, group, world string) (any, any, error) {
	ruleset := strings.TrimPrefix(world, "world-")
	env, err := a.Kube.Kube(ctx, http.MethodGet, "/api/v1/namespaces/"+group+"/configmaps/forever-env-"+ruleset, nil, nil)
	if err != nil {
		return nil, nil, err
	}
	over, err := a.Kube.Kube(ctx, http.MethodGet, "/api/v1/namespaces/"+group+"/configmaps/overrides-"+ruleset, nil, nil)
	return env, over, err
}

func (a *AdminSite) settingsPage(w http.ResponseWriter, r *http.Request, _ []string) {
	found := a.signedIn(r, false)
	if found == nil {
		toSignIn(w)
		return
	}
	all, err := a.realms(r.Context())
	if err != nil {
		a.fail(w, pageRealms, err)
		return
	}
	var chosen *realmInfo
	want := query(r)[fieldRealm]
	for _, rl := range all {
		if rl.Key == want {
			chosen = rl
			break
		}
	}
	if chosen == nil && len(all) > 0 {
		chosen = all[0]
	}
	if _, err := a.applications(r.Context()); err != nil { // the site repo is Argo CD's
		a.fail(w, "applications", err)
		return
	}
	var groups []settingGroup
	failure := ""
	appName := ""
	if chosen != nil {
		appName = appOf(chosen.Group, chosen.Name)
		env, over, err := a.realmConfigMaps(r.Context(), chosen.Group, chosen.Name)
		switch {
		case adminapi.IsKubeError(err):
			failure = "The settings cannot be read: " + err.Error()
		case err != nil:
			a.fail(w, pageSettings, err)
			return
		default:
			groups = currentSettings(env, over)
		}
	}
	a.view(w, pageSettings, found, &adminPage{
		Realms: all, Groups: groupBy(all), Realm: chosen,
		SettingGroups: groups, Error: failure, Enabled: a.settingsEnabled(), Repo: a.repo(), AppName: appName,
	})
}

func (a *AdminSite) proposeSettings(w http.ResponseWriter, r *http.Request, _ []string) {
	f := form(r)
	s := a.acting(r, f["csrf"])
	if s == nil {
		toSignIn(w)
		return
	}
	realm := f[fieldRealm]
	group, name, _ := strings.Cut(realm, "/")
	to := "/settings?" + py.URLEncode(fieldRealm, realm)
	if !a.validRealm(group, name) {
		a.back(w, s, "", "No such realm.", "/settings")
		return
	}
	if _, err := a.applications(r.Context()); err != nil {
		a.fail(w, "applications", err)
		return
	}
	if !a.settingsEnabled() {
		a.back(w, s, "", "Changing settings needs the forever-admin-github token and Argo CD: see the README.", to)
		return
	}
	all, err := a.realms(r.Context())
	if err != nil {
		a.fail(w, pageRealms, err)
		return
	}
	realmName := name
	for _, rl := range all {
		if rl.Group == group && rl.Name == name {
			realmName = rl.Realm
			break
		}
	}
	appName := appOf(group, name)
	var changes []settingChange
	url, err := func() (string, error) {
		env, over, readErr := a.realmConfigMaps(r.Context(), group, name)
		if readErr != nil {
			return "", readErr
		}
		var wantErr error
		if changes, wantErr = wanted(f, currentSettings(env, over)); wantErr != nil {
			return "", wantErr
		}
		if len(changes) == 0 {
			return "", nil
		}
		live := pyjson.Text(pyjson.Get(pyjson.Get(over, "data"), adminapi.OverridesKey))
		return a.propose(r.Context(), appName, realmName, s.email, changes, live)
	}()
	var bad *adminapi.InvalidError
	var failed *settingError
	switch {
	case errors.As(err, &bad):
		a.back(w, s, "", fmt.Sprintf("%s: %s.", label(bad.Key), strings.ReplaceAll(bad.Reason, "_", " ")), to)
		return
	case adminapi.IsKubeError(err) || errors.As(err, &failed):
		a.audit(s.email, "settings", appName, "failed", "reason", err.Error())
		a.back(w, s, "", err.Error(), to)
		return
	case err != nil:
		a.fail(w, pageSettings, err)
		return
	case len(changes) == 0:
		a.back(w, s, "", "Nothing was changed.", to)
		return
	}
	parts := make([]string, len(changes))
	for i, c := range changes {
		parts[i] = c.key + "=" + c.value
	}
	a.audit(s.email, "settings", appName, "ok", "text", strings.Join(parts, ", "), "pull_request", url)
	a.mu.Lock()
	s.lastPR = url
	a.mu.Unlock()
	a.back(w, s, "Pull request opened. Merge it, sync the application, then restart the realm.", "", to)
}

// syncApplication: Argo CD applies what is in git for one application, what its own Sync button does.
func (a *AdminSite) syncApplication(w http.ResponseWriter, r *http.Request, _ []string) {
	f := form(r)
	s := a.acting(r, f["csrf"])
	if s == nil {
		toSignIn(w)
		return
	}
	app := f["application"]
	if !nameRE.MatchString(app) {
		a.back(w, s, "", "No such application.", "/releases")
		return
	}
	body := pyjson.Obj("operation", pyjson.Obj("initiatedBy", pyjson.Obj("username", "admin page: "+py.Lower(s.email)),
		"sync", pyjson.Obj("prune", true)))
	_, err := a.Kube.Kube(r.Context(), http.MethodPatch,
		"/apis/argoproj.io/v1alpha1/namespaces/"+a.opts.argoNamespace+"/applications/"+app, body, nil)
	if adminapi.IsKubeError(err) {
		a.audit(s.email, "sync", app, "failed", "reason", err.Error())
		a.back(w, s, "", "Not synced: "+err.Error(), "/releases")
		return
	}
	if err != nil {
		a.fail(w, "sync", err)
		return
	}
	a.audit(s.email, "sync", app, "ok")
	a.back(w, s, app+" is syncing.", "", "/releases")
}

// ---------------- console ----------------

// console runs any command, as typed: the one place where that is allowed. Passwords in it are not logged or kept.
func (a *AdminSite) console(w http.ResponseWriter, r *http.Request, _ []string) {
	f := form(r)
	s := a.acting(r, f["csrf"])
	if s == nil {
		toSignIn(w)
		return
	}
	realm := f[fieldRealm]
	group, name, _ := strings.Cut(realm, "/")
	to := "/console?" + py.URLEncode(fieldRealm, realm)
	if !a.validRealm(group, name) {
		a.back(w, s, "", "No such realm.", "/console")
		return
	}
	command := py.Strip(f["command"])
	if command == "" || py.Len(command) > consoleMax || !py.IsPrintable(command) {
		a.back(w, s, "", fmt.Sprintf("A command is one line of up to %d characters.", consoleMax), to)
		return
	}
	shown := adminapi.Redact(command)
	output, err := a.tell(r.Context(), group, name, command)
	result := "ok"
	if err != nil {
		output, result = err.Error(), "failed"
	}
	a.audit(s.email, "console", realm, result, "text", shown)
	a.mu.Lock()
	s.console = append(s.console, consoleEntry{
		Realm: realm, Command: shown,
		Output: strings.ReplaceAll(output, "\r", ""), OK: result == "ok",
	})
	if len(s.console) > consoleKept {
		s.console = s.console[len(s.console)-consoleKept:]
	}
	a.mu.Unlock()
	seeOther(w, to)
}

func (a *AdminSite) promote(w http.ResponseWriter, r *http.Request, _ []string) {
	f := form(r)
	s := a.acting(r, f["csrf"])
	if s == nil {
		toSignIn(w)
		return
	}
	stage, freight := f["stage"], f["freight"]
	if !nameRE.MatchString(stage) || !freightRE.MatchString(freight) {
		a.back(w, s, "", "Choose a stage and a release.", "/releases")
		return
	}
	target := stage + ":" + freight[:7]
	if stage == a.opts.liveStage && f["confirm"] != stage {
		all, err := a.realms(r.Context())
		if err != nil {
			a.fail(w, pageRealms, err)
			return
		}
		var live []*realmInfo
		online := []string{}
		allKnown := true
		for _, rl := range all {
			if !strings.HasSuffix(rl.Group, "-ptr") {
				live = append(live, rl)
				online = append(online, rl.Players...)
				allKnown = allKnown && rl.PlayersKnown
			}
		}
		if len(live) == 0 || !allKnown {
			a.audit(s.email, "promote", target, "refused", "reason", "players unknown")
			a.back(w, s, "", fmt.Sprintf("Who is online on live is unknown: type %q to promote anyway.", stage),
				"/releases")
			return
		}
		if len(online) > 0 {
			a.audit(s.email, "promote", target, "refused", "players", online)
			a.back(w, s, "", fmt.Sprintf("%d player(s) online on live (%s): type %q to promote anyway.", len(online),
				strings.Join(firstN(online, 10), ", "), stage), "/releases")
			return
		}
	}
	body := pyjson.Obj("apiVersion", "kargo.akuity.io/v1alpha1", "kind", "Promotion",
		"metadata", pyjson.Obj("generateName", stage+"-", "namespace", a.opts.kargoProject,
			"annotations", pyjson.Obj("forever.game/requested-by", s.email)),
		"spec", pyjson.Obj("stage", stage, "freight", freight))
	_, err := a.Kube.Kube(r.Context(), http.MethodPost,
		"/apis/kargo.akuity.io/v1alpha1/namespaces/"+a.opts.kargoProject+"/promotions", body, nil)
	if adminapi.IsKubeError(err) {
		a.audit(s.email, "promote", target, "failed", "reason", err.Error())
		a.back(w, s, "", "Not promoted: "+err.Error(), "/releases")
		return
	}
	if err != nil {
		a.fail(w, "promote", err)
		return
	}
	a.audit(s.email, "promote", target, "ok")
	a.back(w, s, "Promotion to "+stage+" started: Kargo commits it and Argo CD applies it.", "", "/releases")
}
