// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: GPL-2.0-or-later

// Package accounts reads the server's accounts for the admin API: find accounts and their security levels, on every
// realm or on one (docs/ADMIN_API.md).
//
// This is the data half of web/app/accounts.py. Its routes (/api/admin/accounts...) belong to the admin API, which
// the website still serves from Python until it is ported; a level is set by the server itself (account set gmlevel
// over SOAP), so that its own rules apply.
package accounts

import (
	"context"
	"database/sql"
	"regexp"
	"strings"

	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/closer"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/pyjson"
)

const (
	// AllRealms is the realm id of a level on every realm.
	AllRealms = -1
	// MaxResults is the most accounts a search returns.
	MaxResults = 50
	// MaxQuery is the longest search.
	MaxQuery = 100
	// AHBotAccount is the auction house bot's game account, never listed.
	AHBotAccount = 2000000001
	// BotEmailSuffix ends the e-mail of the server's bot accounts, never listed.
	BotEmailSuffix = "@PLAYERBOT-V2.LOCAL"
	// AdminLevel is the highest security level.
	AdminLevel = 3
)

// Username is a game account of a Battle.net account ("42#1"): the only names that may reach the console command.
var Username = regexp.MustCompile(`^\d{1,10}#\d{1,3}\z`)

// Like is text as a LIKE pattern that matches it anywhere, its own wildcards taken literally.
func Like(text string) string {
	return "%" + strings.NewReplacer(`\`, `\\`, "%", `\%`, "_", `\_`).Replace(text) + "%"
}

// DisplayName is a game account's name as bnetserver shows it: "1#1" -> "WoW1".
func DisplayName(username string) string {
	if i := strings.Index(username, "#"); i >= 0 {
		return "WoW" + username[i+1:]
	}
	return username
}

// Level is a security level on a realm.
type Level struct {
	Realm    int64 `json:"realm"`
	Security int64 `json:"security"`
}

// GameAccount is a game account of a Battle.net account.
type GameAccount struct {
	Name   string  `json:"name"`
	Levels []Level `json:"levels"`
	ID     int64   `json:"id"`
}

// Account is a Battle.net account and its game accounts.
type Account struct {
	Email        string         `json:"email"`
	BattleTag    string         `json:"battleTag"`
	GameAccounts []*GameAccount `json:"gameAccounts"`
	ID           int64          `json:"id"`
}

// Realm is a realm of the server.
type Realm struct {
	Name string `json:"name"`
	ID   int64  `json:"id"`
}

// Find is the Battle.net accounts whose e-mail or BattleTag contains query (all when empty), administrators first,
// with their game accounts and levels; and whether there are more than MaxResults. Bots are left out.
func Find(ctx context.Context, db *sql.DB, query string) ([]*Account, bool, error) {
	rows, err := db.QueryContext(
		ctx,
		"SELECT ba.id, ba.email, ba.battle_tag, COALESCE(MAX(aa.SecurityLevel), 0) AS level "+
			"FROM auth.battlenet_accounts ba LEFT JOIN auth.account a ON a.battlenet_account = ba.id "+
			"LEFT JOIN auth.account_access aa ON aa.AccountID = a.id "+
			"WHERE ba.email NOT LIKE ? AND (ba.email LIKE ? OR ba.battle_tag LIKE ?) "+
			"GROUP BY ba.id, ba.email, ba.battle_tag ORDER BY level DESC, ba.email LIMIT ?",
		"%"+BotEmailSuffix,
		Like(query),
		Like(query),
		MaxResults+1,
	)
	if err != nil {
		return nil, false, err
	}
	var found []*Account
	byID := map[int64]*Account{}
	for rows.Next() {
		var a Account
		var tag sql.NullString
		var level int64
		if rowsErr := rows.Scan(&a.ID, &a.Email, &tag, &level); rowsErr != nil {
			closer.Check(rows.Close())
			return nil, false, rowsErr
		}
		a.BattleTag, a.GameAccounts = tag.String, []*GameAccount{}
		found = append(found, &a)
	}
	if rowsErr := rows.Close(); rowsErr != nil {
		return nil, false, rowsErr
	}
	if rowsErr := rows.Err(); rowsErr != nil {
		return nil, false, rowsErr
	}
	more := len(found) > MaxResults
	if more {
		found = found[:MaxResults]
	}
	if len(found) == 0 {
		return []*Account{}, false, nil
	}
	marks := make([]string, len(found))
	args := make([]any, 0, len(found)+1)
	for i, a := range found {
		marks[i] = "?"
		args = append(args, a.ID)
		byID[a.ID] = a
	}
	args = append(args, AHBotAccount)
	// Only "?" placeholders are joined into the query; the ids go as parameters.
	in := strings.Join(marks, ", ")
	gameQuery := "SELECT a.battlenet_account, a.id, a.username, aa.RealmID, aa.SecurityLevel " + //nolint:gosec // G202
		"FROM auth.account a LEFT JOIN auth.account_access aa ON aa.AccountID = a.id " +
		"WHERE a.battlenet_account IN (" + in + ") AND a.id <> ? ORDER BY a.id, aa.RealmID"
	rows, err = db.QueryContext(ctx, gameQuery, args...)
	if err != nil {
		return nil, false, err
	}
	defer func() { closer.Check(rows.Close()) }()
	games := map[int64]*GameAccount{}
	for rows.Next() {
		var bnet, id int64
		var username string
		var realm, level sql.NullInt64
		if rowsErr := rows.Scan(&bnet, &id, &username, &realm, &level); rowsErr != nil {
			return nil, false, rowsErr
		}
		g, ok := games[id]
		if !ok {
			g = &GameAccount{ID: id, Name: DisplayName(username), Levels: []Level{}}
			games[id] = g
			if a := byID[bnet]; a != nil {
				a.GameAccounts = append(a.GameAccounts, g)
			}
		}
		if level.Valid {
			g.Levels = append(g.Levels, Level{Realm: realm.Int64, Security: level.Int64})
		}
	}
	return found, more, rows.Err()
}

// Realms is the server's realms by id.
func Realms(ctx context.Context, db *sql.DB) ([]Realm, error) {
	rows, err := db.QueryContext(ctx, "SELECT id, name FROM auth.realmlist ORDER BY id")
	if err != nil {
		return nil, err
	}
	defer func() { closer.Check(rows.Close()) }()
	out := []Realm{}
	for rows.Next() {
		var r Realm
		if rowsErr := rows.Scan(&r.ID, &r.Name); rowsErr != nil {
			return nil, rowsErr
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// Game is a game account's username and Battle.net account id; ok is false when there is none.
func Game(ctx context.Context, db *sql.DB, accountID int64) (username string, bnetID int64, ok bool, err error) {
	var bnet sql.NullInt64
	err = db.QueryRowContext(ctx, "SELECT username, battlenet_account FROM auth.account WHERE id = ?", accountID).
		Scan(&username, &bnet)
	if err == sql.ErrNoRows { //nolint:errorlint // Scan returns it unwrapped
		return "", 0, false, nil
	}
	if err != nil {
		return "", 0, false, err
	}
	return username, bnet.Int64, true, nil
}

// MarshalJSON writes the account with the Python website's key order.
func (a *Account) MarshalJSON() ([]byte, error) {
	return pyjson.Marshal(
		pyjson.Obj("id", a.ID, "email", a.Email, "battleTag", a.BattleTag, "gameAccounts", a.GameAccounts),
	)
}

// MarshalJSON writes the game account with the Python website's key order.
func (g *GameAccount) MarshalJSON() ([]byte, error) {
	return pyjson.Marshal(pyjson.Obj("id", g.ID, "name", g.Name, "levels", g.Levels))
}

// MarshalJSON writes the realm with the Python website's key order.
func (r Realm) MarshalJSON() ([]byte, error) {
	return pyjson.Marshal(pyjson.Obj("id", r.ID, "name", r.Name))
}
