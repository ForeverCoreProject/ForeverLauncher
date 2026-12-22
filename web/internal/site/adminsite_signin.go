// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: GPL-2.0-or-later

package site

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/adminapi"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/closer"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/py"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/pyjson"
)

// Sign-in with the game login: bnetserver's password step, then its authenticator step. An account without an
// authenticator is refused, and so is one below SecurityLevel 3. No launcher token is made.

const bnetTimeout = 15 * time.Second

// bnetUnreachableError is httpx.HTTPError or a ValueError of the answer: the login server cannot be reached.
type bnetUnreachableError struct{ err error }

func (e *bnetUnreachableError) Error() string { return e.err.Error() }

// bnetClient is admin_site.bnet_client: bnetserver's certificate is for the game's portal name, not the Service's,
// so it is verified against the server's own CA without the host name. A CA file that cannot be read is a server
// error, as ssl.create_default_context raised it.
func (a *AdminSite) bnetClient() (*http.Client, error) {
	return bnetClientFor(a.BNetHTTP, a.cfg.CACert)
}

// bnetClientFor is client when set, else a client of bnetserver that trusts the server's CA (caCert) alone.
func bnetClientFor(client *http.Client, caCert string) (*http.Client, error) {
	if client != nil {
		return client, nil
	}
	pem, err := os.ReadFile(caCert) //nolint:gosec // CA_CERT, the server's own setting
	if err != nil {
		return nil, err
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(pem) {
		return nil, errors.New("CA_CERT holds no certificate")
	}
	verify := func(cs tls.ConnectionState) error {
		if len(cs.PeerCertificates) == 0 {
			return errors.New("no certificate")
		}
		inter := x509.NewCertPool()
		for _, c := range cs.PeerCertificates[1:] {
			inter.AddCert(c)
		}
		_, err := cs.PeerCertificates[0].Verify(x509.VerifyOptions{Roots: pool, Intermediates: inter})
		return err
	}
	return &http.Client{
		Timeout:       bnetTimeout,
		CheckRedirect: noRedirects,
		Transport: &http.Transport{
			Proxy: http.ProxyFromEnvironment,
			TLSClientConfig: &tls.Config{
				InsecureSkipVerify: true, //nolint:gosec // verified in VerifyConnection, against our CA, without the name
				VerifyConnection:   verify,
				MinVersion:         tls.VersionTLS12,
			},
		},
	}, nil
}

// bnetPost is one step of bnetserver's REST login: the decoded answer and the cookies it set, the earlier steps'
// cookies sent with it.
func (a *AdminSite) bnetPost(ctx context.Context, path string, cookies [][2]string, inputs ...[2]string) (
	any, [][2]string, error,
) {
	client, err := a.bnetClient()
	if err != nil {
		return nil, nil, err
	}
	return bnetPostTo(ctx, client, a.opts.bnetURL+path, cookies, inputs...)
}

// bnetPostTo posts a login form step to bnetserver's REST at target: its answer, and the cookies to send with the
// next step.
func bnetPostTo(ctx context.Context, client *http.Client, target string, cookies [][2]string, inputs ...[2]string) (
	any, [][2]string, error,
) {
	list := make([]any, len(inputs))
	for i, in := range inputs {
		list[i] = pyjson.Obj("input_id", in[0], "value", in[1])
	}
	payload, err := pyjson.Marshal(pyjson.Obj("version", "1.0", "inputs", list))
	if err != nil {
		return nil, nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(payload))
	if err != nil {
		return nil, nil, &bnetUnreachableError{err}
	}
	req.Header.Set("Content-Type", "application/json")
	if len(cookies) > 0 {
		parts := make([]string, len(cookies))
		for i, c := range cookies {
			parts[i] = c[0] + "=" + c[1]
		}
		req.Header.Set("Cookie", strings.Join(parts, "; "))
	}
	res, err := client.Do(req)
	if err != nil {
		return nil, nil, &bnetUnreachableError{err}
	}
	defer func() { closer.Check(res.Body.Close()) }()
	data, err := io.ReadAll(res.Body)
	if err != nil {
		return nil, nil, &bnetUnreachableError{err}
	}
	answer, err := pyjson.Loads(data)
	if err != nil {
		return nil, nil, &bnetUnreachableError{err}
	}
	// the cookies httpx kept: earlier ones, then each the answer set (a later one of the same name replaces it)
	kept := append([][2]string(nil), cookies...)
	for _, c := range res.Cookies() {
		replaced := false
		for i := range kept {
			if kept[i][0] == c.Name {
				kept[i][1], replaced = c.Value, true
			}
		}
		if !replaced {
			kept = append(kept, [2]string{c.Name, c.Value})
		}
	}
	return answer, kept, nil
}

func (a *AdminSite) signInPage(w http.ResponseWriter, r *http.Request, _ []string) {
	a.render(w, "sign-in", http.StatusOK, &adminPage{Step: fieldPassword, Error: signInAgain[query(r)["why"]]})
}

func (a *AdminSite) signIn(w http.ResponseWriter, r *http.Request, _ []string) {
	f := form(r)
	ip := clientIPOf(a.cfg, r)
	email, password := py.Strip(f["email"]), f[fieldPassword]
	refuse := func(status int, message string) {
		a.render(w, "sign-in", status, &adminPage{Step: fieldPassword, Error: message})
	}
	if a.blocked(ip) {
		refuse(http.StatusTooManyRequests, "Too many failed sign-ins: try again later.")
		return
	}
	if n := py.Len(password); !emailRE.MatchString(email) || n < 1 || n > 128 {
		a.failed(ip, email, "malformed")
		refuse(http.StatusBadRequest, "Enter your account e-mail and password.")
		return
	}
	answer, cookies, err := a.bnetPost(r.Context(), "/login/", nil, [2]string{"account_name", email},
		[2]string{fieldPassword, password})
	var down *bnetUnreachableError
	if errors.As(err, &down) {
		slog.Warn("bnetserver login", "error", adminapi.ErrorName(down.err))
		refuse(http.StatusServiceUnavailable, "The login server cannot be reached.")
		return
	}
	if err != nil {
		a.fail(w, "sign-in", err)
		return
	}
	o, ok := answer.(*pyjson.Object)
	if !ok {
		a.fail(w, "sign-in", errors.New("bnetserver's answer is not an object")) // answer.get raised
		return
	}
	if state, _ := o.Get("authentication_state"); state != "AUTHENTICATOR" {
		// a ticket without the authenticator step: right password, but no authenticator on the account
		ticket, _ := o.Get("login_ticket")
		if pyjson.Truthy(ticket) {
			a.failed(ip, email, "no authenticator")
			refuse(http.StatusUnauthorized, "This account has no authenticator, which the admin page requires.")
		} else {
			a.failed(ip, email, "wrong e-mail or password")
			refuse(http.StatusUnauthorized, "Wrong e-mail or password.")
		}
		return
	}
	pid := a.NewToken(32)
	a.mu.Lock()
	a.pending[pid] = &pendingSignIn{email: email, cookies: cookies, created: a.now()}
	a.mu.Unlock()
	a.setCookie(w, r, pendingCookie, pid, pendingSeconds)
	a.render(w, "sign-in", http.StatusOK, &adminPage{Step: fieldCode, Email: email})
}

// ticketAccount is the Battle.net account (id, e-mail) of a login ticket still valid; ok false when none.
func (a *AdminSite) ticketAccount(ctx context.Context, ticket any) (id int64, email string, ok bool, err error) {
	return ticketAccountIn(ctx, a.DB, ticket)
}

// ticketAccountIn is the Battle.net account (id, e-mail) of a login ticket bnetserver just handed out.
func ticketAccountIn(ctx context.Context, db *sql.DB, ticket any) (id int64, email string, ok bool, err error) {
	var mail any
	err = db.QueryRowContext(ctx, "SELECT id, email FROM auth.battlenet_accounts WHERE LoginTicket = ? AND "+
		"LoginTicketExpiry > UNIX_TIMESTAMP()", ticket).Scan(&id, &mail)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, "", false, nil
	}
	if err != nil {
		return 0, "", false, err
	}
	return id, columnText(mail), true, nil
}

func (a *AdminSite) signInCode(w http.ResponseWriter, r *http.Request, _ []string) {
	f := form(r)
	ip := clientIPOf(a.cfg, r)
	pid := cookie(r, pendingCookie)
	a.mu.Lock()
	pending := a.pending[pid]
	a.mu.Unlock()
	if pending == nil || a.now()-pending.created > pendingSeconds || a.blocked(ip) {
		a.mu.Lock()
		delete(a.pending, pid)
		a.mu.Unlock()
		seeOther(w, "/sign-in?why=expired")
		return
	}
	code := notDigit.ReplaceAllString(f[fieldCode], "")
	if !codeRE.MatchString(code) {
		a.render(w, "sign-in", http.StatusBadRequest, &adminPage{
			Step: fieldCode, Email: pending.email,
			Error: "The code is six digits.",
		})
		return
	}
	answer, _, err := a.bnetPost(r.Context(), "/login/authenticator/", pending.cookies,
		[2]string{"authenticator_input", code})
	var down *bnetUnreachableError
	if errors.As(err, &down) {
		slog.Warn("bnetserver authenticator", "error", adminapi.ErrorName(down.err))
		a.render(w, "sign-in", http.StatusServiceUnavailable, &adminPage{
			Step: fieldCode, Email: pending.email,
			Error: "The login server cannot be reached.",
		})
		return
	}
	if err != nil {
		a.fail(w, "sign-in code", err)
		return
	}
	o, ok := answer.(*pyjson.Object)
	if !ok {
		a.fail(w, "sign-in code", errors.New("bnetserver's answer is not an object"))
		return
	}
	ticket, has := o.Get("login_ticket")
	if !has {
		ticket = ""
	}
	if !pyjson.Truthy(ticket) {
		a.failed(ip, pending.email, "wrong authenticator code")
		if state, _ := o.Get("authentication_state"); state == "AUTHENTICATOR" {
			a.render(w, "sign-in", http.StatusUnauthorized, &adminPage{
				Step: fieldCode, Email: pending.email,
				Error: "Wrong code: try the next one.",
			})
			return
		}
		a.mu.Lock()
		delete(a.pending, pid)
		a.mu.Unlock()
		seeOther(w, "/sign-in?why=codes")
		return
	}
	a.mu.Lock()
	delete(a.pending, pid)
	a.mu.Unlock()
	if n, isNumber := ticket.(interface{ String() string }); isNumber {
		ticket = n.String()
	}
	id, email, found, err := a.ticketAccount(r.Context(), ticket)
	var highest int64
	if err == nil && found {
		_, highest, err = a.Kube.GameAccounts(r.Context(), id)
	}
	if err != nil {
		slog.Warn("sign-in: database error", "error", adminapi.ErrorName(err))
		a.render(w, "sign-in", http.StatusServiceUnavailable, &adminPage{
			Step:  fieldPassword,
			Error: "The database cannot be reached.",
		})
		return
	}
	if !found || highest < adminapi.AdminLevel {
		a.failed(ip, pending.email, "not an administrator")
		a.render(w, "sign-in", http.StatusForbidden, &adminPage{
			Step:  fieldPassword,
			Error: "This account is not a server administrator.",
		})
		return
	}
	sid := a.NewToken(32)
	now := a.now()
	a.mu.Lock()
	a.sessions[sid] = &adminSession{bnetID: id, email: email, csrf: a.NewToken(24), created: now, seen: now}
	a.mu.Unlock()
	a.audit(email, "sign-in", "", "ok", "ip", ip)
	a.setCookie(w, r, sessionCookie, sid, int64(a.opts.sessionHours*3600))
	a.deleteCookie(w, pendingCookie)
	seeOther(w, "/")
}

func (a *AdminSite) signOut(w http.ResponseWriter, r *http.Request, _ []string) {
	csrf := form(r)["csrf"]
	if found := a.sessionOf(r); found != nil {
		if !isASCII(csrf) {
			// secrets.compare_digest of str refuses text that is not ASCII: a TypeError, Starlette's 500
			a.fail(w, "sign-out", errors.New("unsupported operand types for compare_digest"))
			return
		}
		if hmacEqual(csrf, found.csrf) {
			a.mu.Lock()
			delete(a.sessions, cookie(r, sessionCookie))
			a.mu.Unlock()
			a.audit(found.email, "sign-out", "", "ok")
		}
	}
	a.deleteCookie(w, sessionCookie)
	seeOther(w, "/sign-in")
}

func isASCII(s string) bool {
	for i := range len(s) {
		if s[i] >= 0x80 {
			return false
		}
	}
	return true
}
