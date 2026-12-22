// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: GPL-2.0-or-later

package adminapi

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/accounts"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/closer"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/logsafe"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/py"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/pyjson"
)

// token is a launcher token: 64 hex digits, nothing after them.
var token = regexp.MustCompile(`^[0-9A-Fa-f]{64}\z`)

// Admin is an authenticated administrator.
type Admin struct {
	Email    string
	Accounts []*pyjson.Object // {id, name, security}
	BnetID   int64
}

func (a *Admin) String() string { return fmt.Sprintf("%s (bnet %d)", a.Email, a.BnetID) }

// pyStr is str() of a column that may be NULL.
func pyStr(s sql.NullString) string {
	if !s.Valid {
		return "None"
	}
	return s.String
}

// lookupToken is the Battle.net account id, e-mail and stored hash of an unexpired launcher token; ok false when
// there is none.
func (a *API) lookupToken(ctx context.Context, hash string) (id int64, email, stored string, ok bool, err error) {
	var e, h sql.NullString
	err = a.DB.QueryRowContext(ctx, "SELECT t.account_id, ba.email, t.token_hash FROM auth.battlenet_launcher_tokens t "+
		"JOIN auth.battlenet_accounts ba ON ba.id = t.account_id "+
		"WHERE t.token_hash = ? AND t.expires > UNIX_TIMESTAMP()", hash).Scan(&id, &e, &h)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, "", "", false, nil
	}
	if err != nil {
		return 0, "", "", false, err
	}
	return id, pyStr(e), pyStr(h), true, nil
}

// gameAccounts is the game accounts of a Battle.net account with their SecurityLevel on every realm (RealmID -1), as
// bnetserver counts it for the realm list: a level on one realm only (an administrator of a test realm on the same
// login) is not the server's.
func (a *API) gameAccounts(ctx context.Context, bnetID int64) ([]*pyjson.Object, int64, error) {
	rows, err := a.DB.QueryContext(ctx, "SELECT a.id, a.username, COALESCE(MAX(aa.SecurityLevel), 0) FROM auth.account a "+
		"LEFT JOIN auth.account_access aa ON aa.AccountID = a.id AND aa.RealmID = -1 "+
		"WHERE a.battlenet_account = ? GROUP BY a.id, a.username ORDER BY a.id", bnetID)
	if err != nil {
		return nil, 0, err
	}
	defer func() { closer.Check(rows.Close()) }()
	out := []*pyjson.Object{}
	var highest int64
	for rows.Next() {
		var id, security int64
		var name sql.NullString
		if err := rows.Scan(&id, &name, &security); err != nil {
			return nil, 0, err
		}
		highest = max(highest, security)
		out = append(out, pyjson.Obj("id", id, "name", accounts.DisplayName(pyStr(name)), "security", security))
	}
	return out, highest, rows.Err()
}

// battleTag is the Battle.net account's BattleTag ("Name#1234"), or "" when it has none.
func (a *API) battleTag(ctx context.Context, bnetID int64) (string, error) {
	var tag sql.NullString
	err := a.DB.QueryRowContext(ctx, "SELECT battle_tag FROM auth.battlenet_accounts WHERE id = ?", bnetID).Scan(&tag)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return tag.String, err
}

func (a *API) authBlocked(ip string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	now, window := a.Now(), a.failures[ip]
	for len(window) > 0 && now.Sub(window[0]) > time.Hour {
		window = window[1:]
	}
	a.failures[ip] = window
	return len(window) >= a.cfg.AuthFailuresPerHour
}

// authFailed counts a refusal against ip and returns it; the reason is logged, never the token.
func (a *API) authFailed(ip string, status int, code, reason string) *Error {
	a.mu.Lock()
	a.failures[ip] = append(a.failures[ip], a.Now())
	a.mu.Unlock()
	slog.Warn("admin auth refused", "from", logsafe.Clean(ip), "reason", logsafe.Clean(reason))
	return fail(status, code)
}

// latin1 is a header value as Starlette read it: each byte the character of that code.
func latin1(s string) string {
	runes := make([]rune, len(s))
	for i := range len(s) {
		runes[i] = rune(s[i])
	}
	return string(runes)
}

func databaseDown(what string, err error) *Error {
	slog.Warn(what+": database error", "error", logsafe.Clean(err.Error()))
	return fail(http.StatusServiceUnavailable, "database_unavailable")
}

// AuthenticatePlayer is the Battle.net account id and e-mail behind the request's launcher token, whatever the
// account's level.
func (a *API) AuthenticatePlayer(r *http.Request) (int64, string, error) {
	ip := a.ClientIP(r)
	if a.authBlocked(ip) {
		return 0, "", fail(http.StatusTooManyRequests, "rate_limited")
	}
	scheme, tok, _ := strings.Cut(latin1(r.Header.Get("Authorization")), " ")
	tok = py.Strip(tok)
	if !strings.EqualFold(scheme, "bearer") || !token.MatchString(tok) {
		return 0, "", a.authFailed(ip, http.StatusUnauthorized, "unauthorized", "malformed token")
	}
	// bnetserver hashes the token text exactly as it handed it out (uppercase) and stores uppercase hex
	sum := sha256.Sum256([]byte(tok))
	hash := strings.ToUpper(hex.EncodeToString(sum[:]))
	id, email, stored, ok, err := a.lookupToken(r.Context(), hash)
	if err != nil {
		return 0, "", databaseDown("admin auth", err)
	}
	// the lookup is by hash (no secret to leak through timing), the comparison is constant-time anyway
	if !ok || subtle.ConstantTimeCompare([]byte(strings.ToUpper(stored)), []byte(hash)) != 1 {
		return 0, "", a.authFailed(ip, http.StatusUnauthorized, "unauthorized", "unknown or expired token")
	}
	return id, email, nil
}

// Authenticate is the administrator behind the request: a launcher token whose Battle.net account owns a game
// account at AdminLevel on every realm.
func (a *API) Authenticate(r *http.Request) (*Admin, error) {
	id, email, err := a.AuthenticatePlayer(r)
	if err != nil {
		return nil, err
	}
	owned, highest, err := a.gameAccounts(r.Context(), id)
	if err != nil {
		return nil, databaseDown("admin auth", err)
	}
	if highest < AdminLevel {
		return nil, a.authFailed(a.ClientIP(r), http.StatusForbidden, "forbidden",
			fmt.Sprintf("%s (bnet %d) is not an administrator", email, id))
	}
	return &Admin{BnetID: id, Email: email, Accounts: owned}, nil
}

// maxBody bounds a request's JSON; every body of this API is a few hundred bytes.
const maxBody = 1 << 20

// jsonBody is the request's JSON object, as Starlette's request.json() read it.
func jsonBody(r *http.Request) (*pyjson.Object, error) {
	data, err := io.ReadAll(io.LimitReader(r.Body, maxBody))
	if err != nil {
		return nil, fail(http.StatusBadRequest, "invalid_json")
	}
	v, err := pyjson.Loads(data)
	if err != nil {
		return nil, fail(http.StatusBadRequest, "invalid_json")
	}
	o, ok := v.(*pyjson.Object)
	if !ok {
		return nil, fail(http.StatusBadRequest, "invalid_json")
	}
	return o, nil
}
