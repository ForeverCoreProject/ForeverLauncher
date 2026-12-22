// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: GPL-2.0-or-later

package adminapi

import (
	"fmt"
	"log/slog"
	"math/big"
	"net/http"
	"sync"

	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/accounts"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/logsafe"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/py"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/pyjson"
)

// Find accounts and set their security levels, on every realm or on one. Reading is SQL on the auth database
// (package accounts); a level is set by the server itself (account set gmlevel over SOAP), so that its own rules
// apply. Two of them matter here: a level on one realm replaces the account's level on every realm (RealmID -1), and
// a level on every realm replaces the levels on single realms.

// Search is GET /api/admin/accounts?q=: the Battle.net accounts whose e-mail or BattleTag contains q, and the realms.
func (a *API) Search(r *http.Request, q string) (int, any, error) {
	if _, err := a.Authenticate(r); err != nil {
		return 0, nil, err
	}
	q = py.Strip(q)
	if py.Len(q) > accounts.MaxQuery {
		return 0, nil, fail(http.StatusBadRequest, "bad_request")
	}
	var found []*accounts.Account
	var more bool
	var known []accounts.Realm
	var findErr, realmsErr error
	var wg sync.WaitGroup
	wg.Go(func() { found, more, findErr = accounts.Find(r.Context(), a.DB, q) })
	wg.Go(func() { known, realmsErr = accounts.Realms(r.Context(), a.DB) })
	wg.Wait()
	if findErr != nil {
		return 0, nil, databaseDown("admin accounts", findErr)
	}
	if realmsErr != nil {
		return 0, nil, databaseDown("admin accounts", realmsErr)
	}
	list := make([]any, len(found))
	for i, f := range found {
		list[i] = f
	}
	realms := make([]any, len(known))
	for i, k := range known {
		realms[i] = k
	}
	return http.StatusOK, pyjson.Obj("accounts", list, "more", more, "realms", realms), nil
}

// SetLevel is PUT /api/admin/accounts/{account_id}/level: {"security": 0-3, "realm": -1 or a realm's id}.
func (a *API) SetLevel(r *http.Request, accountID *big.Int) (int, any, error) {
	admin, err := a.Authenticate(r)
	if err != nil {
		return 0, nil, err
	}
	body, err := jsonBody(r)
	if err != nil {
		return 0, nil, err
	}
	securityV, realmV := pyjson.Get(body, "security"), pyjson.Get(body, "realm")
	security, ok := levelOf(securityV)
	if !ok {
		return 0, nil, fail(http.StatusBadRequest, "invalid_security")
	}
	var username string
	var bnetID int64
	var exists bool
	var gameErr, realmsErr error
	var known []accounts.Realm
	var wg sync.WaitGroup
	wg.Go(func() {
		// an id past any column's range names no account, as MySQL would answer
		if accountID.IsInt64() {
			username, bnetID, exists, gameErr = accounts.Game(r.Context(), a.DB, accountID.Int64())
		}
	})
	wg.Go(func() { known, realmsErr = accounts.Realms(r.Context(), a.DB) })
	wg.Wait()
	if gameErr != nil {
		return 0, nil, databaseDown("admin accounts", gameErr)
	}
	if realmsErr != nil {
		return 0, nil, databaseDown("admin accounts", realmsErr)
	}
	if !isInt(realmV) {
		return 0, nil, fail(http.StatusBadRequest, "invalid_realm")
	}
	realm, _ := pyInt(realmV)
	if !knownRealm(realmV, known) {
		return 0, nil, fail(http.StatusBadRequest, "invalid_realm")
	}
	if !exists || !accounts.Username.MatchString(username) {
		return 0, nil, fail(http.StatusNotFound, "account_not_found")
	}
	// an administrator who lowers their own level has locked themselves out of this API
	if bnetID == admin.BnetID {
		return 0, nil, fail(http.StatusConflict, "own_account")
	}
	command := fmt.Sprintf("account set gmlevel %s %d %d", username, security, realm)
	who := logsafe.Clean(admin.String())
	slog.Info("admin command", "admin", who, "command", logsafe.Clean(command))
	if _, err := a.SOAP(r.Context(), command); err != nil {
		slog.Warn("admin command failed", "admin", who, "command", logsafe.Clean(command),
			"error", logsafe.Clean(soapText(err)))
		return 0, nil, fail(http.StatusBadRequest, soapText(err))
	}
	return http.StatusOK, pyjson.Obj("ok", true), nil
}

// knownRealm is realm == -1 or realm in the server's realm ids, compared exactly (an id past int64 is none of them).
func knownRealm(realm any, known []accounts.Realm) bool {
	n, ok := number(realm)
	if !ok {
		return false
	}
	if n.Cmp(big.NewFloat(accounts.AllRealms)) == 0 {
		return true
	}
	for _, k := range known {
		if n.Cmp(new(big.Float).SetInt64(k.ID)) == 0 {
			return true
		}
	}
	return false
}
