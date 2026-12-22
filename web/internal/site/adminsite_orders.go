// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: GPL-2.0-or-later

package site

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/accounts"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/adminapi"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/closer"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/py"
)

// What the admin page tells a world server, as the server's own commands (ForeverCore cs_ban.cpp, cs_misc.cpp,
// cs_server.cpp), each built from checked values: only the console tab sends what someone typed
// (web/app/admin_orders.py). Also the character and ban lists those orders are given from.

// durations are a ban's lengths, as the server's own command takes them, and their names.
var durations = [][2]string{{"1d", "1 day"}, {"7d", "7 days"}, {"30d", "30 days"}, {"-1", "For good"}}

func durationName(d string) (string, bool) {
	for _, e := range durations {
		if e[0] == d {
			return e[1], true
		}
	}
	return "", false
}

var countdownChoices = []int{1, 5, 10, 15, 30, 60}

// levels are the security levels and their names.
var levels = [][2]string{{"0", "Player"}, {"1", "Moderator"}, {"2", "Game master"}, {"3", "Administrator"}}

func levelName(n int64) (string, bool) {
	if n < 0 || n > 3 {
		return "", false
	}
	return levels[n][1], true
}

const (
	textMax    = 150
	maxResults = 50
)

// refused is why an order is not given, in words for the administrator (admin_orders.Refused).
type refused struct{ msg string }

func (r *refused) Error() string { return r.msg }

func refuse(format string, args ...any) error { return &refused{fmt.Sprintf(format, args...)} }

var oneLine = "Only plain text on one line."

// line is one line of chat: a control character could end the command, "|" starts the client's markup.
func line(text, missing string) (string, error) {
	if !py.IsPrintable(py.Strip(text)) {
		return "", refuse("%s", oneLine)
	}
	text = strings.Join(py.Split(text), " ")
	if text == "" {
		return "", refuse("%s", missing)
	}
	if utf8.RuneCountInString(text) > textMax || len(text) > 200 {
		return "", refuse("That is too long: up to %d letters.", textMax)
	}
	if !py.IsPrintable(text) || strings.Contains(text, "|") {
		return "", refuse("%s", oneLine)
	}
	return text, nil
}

func character(name string) (string, error) {
	if n := utf8.RuneCountInString(name); n < 2 || n > 12 || !py.IsAlpha(name) {
		return "", refuse("That is not a character's name.")
	}
	return name, nil
}

func gameAccount(name string) (string, error) {
	if !accounts.Username.MatchString(name) {
		return "", refuse("That is not a game account.")
	}
	return name, nil
}

func orderAnnounce(text string) (string, error) {
	t, err := line(text, "Write a message first.")
	return "announce " + t, err
}

func orderKick(player, reason string) (string, error) {
	p, err := character(player)
	if err != nil {
		return "", err
	}
	r, err := line(reason, "Give a reason.")
	return "kick " + p + " " + r, err
}

// orderBan bans the account the character is on.
func orderBan(player, duration, reason string) (string, error) {
	if _, ok := durationName(duration); !ok {
		return "", refuse("Choose how long.")
	}
	p, err := character(player)
	if err != nil {
		return "", err
	}
	r, err := line(reason, "Give a reason.")
	return "ban playeraccount " + p + " " + duration + " " + r, err
}

func orderUnban(account string) (string, error) {
	a, err := gameAccount(account)
	return "unban account " + a, err
}

var startsWithNumber = regexp.MustCompile(`^[-\p{Nd}]`)

// orderRestart: the server counts down in everyone's chat, saves them and ends; Kubernetes then starts it again.
func orderRestart(minutes int64, reason string) (string, error) {
	ok := false
	for _, m := range countdownChoices {
		ok = ok || int64(m) == minutes
	}
	if !ok {
		return "", refuse("Choose how long the countdown is.")
	}
	r, err := line(reason, "Give a reason: players see it.")
	if err != nil {
		return "", err
	}
	if startsWithNumber.MatchString(r) { // the server takes a number in front of the reason for its exit code
		return "", refuse("Start the reason with a word.")
	}
	return fmt.Sprintf("server restart %d %s", minutes*60, r), nil
}

const cancelRestart = "server restart cancel"

var databaseName = regexp.MustCompile(`^[A-Za-z0-9_]{1,64}\z`)

func database(name string) (string, error) {
	if !databaseName.MatchString(name) {
		return "", refuse("The realm has no characters database.")
	}
	return name, nil
}

type characterRow struct {
	Name, Account, Email, Realm, Key string
	Level                            int64
	Online                           bool
}

// findCharacters is the players' characters of one realm (no bots) whose name contains query; with online, only
// those in game.
func (a *AdminSite) findCharacters(
	ctx context.Context,
	charactersDB, query string,
	online bool,
) ([]characterRow, error) {
	db, err := database(charactersDB)
	if err != nil {
		return nil, err
	}
	only := ""
	if online {
		only = "AND c.online = 1"
	}
	stmt := func(bots string) string {
		return "SELECT c.name, c.level, c.online, a.username, b.email FROM `" + db + "`.characters c " +
			"JOIN auth.account a ON a.id = c.account LEFT JOIN auth.battlenet_accounts b ON b.id = a.battlenet_account " +
			"WHERE c.account <> ? AND COALESCE(a.email, '') NOT LIKE ? AND COALESCE(b.email, '') NOT LIKE ? AND c.name LIKE ? " +
			only + " " + bots + " ORDER BY c.online DESC, c.name LIMIT ?"
	}
	suffix := "%" + accounts.BotEmailSuffix
	args := []any{accounts.AHBotAccount, suffix, suffix, accounts.Like(query), maxResults}
	rows, err := a.DB.QueryContext(
		ctx,
		stmt("AND c.account NOT IN (SELECT account_id FROM `"+db+"`.playerbot_v2_account)"),
		args...,
	)
	if adminapi.ProgrammingError(err) { // a realm without the bots' table
		rows, err = a.DB.QueryContext(ctx, stmt(""), args...)
	}
	if err != nil {
		return nil, err
	}
	defer func() { closer.Check(rows.Close()) }()
	out := []characterRow{}
	for rows.Next() {
		var name, username, email any
		var level, inGame sql.NullInt64
		if err := rows.Scan(&name, &level, &inGame, &username, &email); err != nil {
			return nil, err
		}
		row := characterRow{
			Name: columnText(name), Level: level.Int64, Online: inGame.Int64 != 0,
			Account: columnText(username),
		}
		if email != nil {
			row.Email = columnText(email)
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

// owner is the character's exact name, its Battle.net account and that account's highest level, on any realm; ok
// false when there is no such character.
func (a *AdminSite) owner(ctx context.Context, charactersDB, player string) (name string, bnetID, level int64, ok bool,
	err error,
) {
	db, err := database(charactersDB)
	if err != nil {
		return "", 0, 0, false, err
	}
	var exact any
	var bnet sql.NullInt64
	err = a.DB.QueryRowContext(ctx, "SELECT c.name, a.battlenet_account FROM `"+db+"`.characters c JOIN auth.account a "+
		"ON a.id = c.account WHERE c.name = ?", player).Scan(&exact, &bnet)
	if errors.Is(err, sql.ErrNoRows) {
		return "", 0, 0, false, nil
	}
	if err != nil {
		return "", 0, 0, false, err
	}
	var bnetArg any // None when the character's account has no Battle.net account
	if bnet.Valid {
		bnetArg = bnet.Int64
	}
	err = a.DB.QueryRowContext(ctx, "SELECT COALESCE(MAX(aa.SecurityLevel), 0) FROM auth.account a JOIN auth.account_access "+
		"aa ON aa.AccountID = a.id WHERE a.battlenet_account = ?", bnetArg).
		Scan(&level)
	if err != nil {
		return "", 0, 0, false, err
	}
	return columnText(exact), bnet.Int64, level, true, nil
}

type banRow struct {
	Account, Email, Reason string
	Days                   int64
	Ends                   bool // days is not None
}

// bans is the game accounts banned now, newest first.
func (a *AdminSite) bans(ctx context.Context) ([]banRow, error) {
	rows, err := a.DB.QueryContext(ctx, "SELECT a.username, b.email, ab.bandate, ab.unbandate, ab.banreason, "+
		"UNIX_TIMESTAMP() FROM auth.account_banned ab JOIN auth.account a ON a.id = ab.id "+
		"LEFT JOIN auth.battlenet_accounts b ON b.id = a.battlenet_account "+
		"WHERE ab.active = 1 AND (ab.unbandate = ab.bandate OR ab.unbandate > UNIX_TIMESTAMP()) "+
		"ORDER BY ab.bandate DESC LIMIT ?", maxResults)
	if err != nil {
		return nil, err
	}
	defer func() { closer.Check(rows.Close()) }()
	out := []banRow{}
	for rows.Next() {
		var username, email, reason any
		var banned, unban, now int64
		if err := rows.Scan(&username, &email, &banned, &unban, &reason, &now); err != nil {
			return nil, err
		}
		row := banRow{Account: columnText(username), Reason: columnText(reason)}
		if email != nil {
			row.Email = columnText(email)
		}
		if unban != banned {
			row.Ends = true
			row.Days = max(1, ceilDiv(unban-now, 86400))
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

// ceilDiv is -(-a // b) for b > 0: the quotient rounded up.
func ceilDiv(a, b int64) int64 {
	q := a / b
	if a%b != 0 && a > 0 {
		q++
	}
	return q
}
