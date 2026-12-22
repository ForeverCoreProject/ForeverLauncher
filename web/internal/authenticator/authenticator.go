// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: GPL-2.0-or-later

// Package authenticator is `forever-web authenticator`: what ForeverDeploy's `forever authenticator` asks the
// website's pod, which holds the login database's settings, when it adds an authenticator to an administrator's
// account. It replaces the Python lines that command ran in the pod (`python -c` with ForeverDeploy's
// authenticator.Remote), with the same input and output:
//
// It reads {"email": ..., "secret": ...} on stdin. With no secret it only checks the account; with one it also saves
// it, only on an administrator on every realm (security level 3, RealmID -1) without an authenticator. It prints one
// line, "RESULT <answer>": missing, has-one, not-admin or ok when checking; saved or has-one when saving. The key
// arrives on stdin only, never on a command line, and is never printed or logged.
package authenticator

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/closer"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/pyjson"
)

// param is a JSON value as the database parameter pymysql made of it.
func param(v any) (any, error) {
	switch t := v.(type) {
	case nil, string, bool:
		return t, nil
	case json.Number:
		if pyjson.IsInt(t) {
			return t.Int64()
		}
		return t.Float64()
	}
	return nil, fmt.Errorf("not a value the database takes: %s", pyjson.Repr(v))
}

// Run answers the question on in with one line on out.
func Run(ctx context.Context, db *sql.DB, in io.Reader, out io.Writer) error {
	data, err := io.ReadAll(in)
	if err != nil {
		return err
	}
	decoded, err := pyjson.Loads(data)
	if err != nil {
		return fmt.Errorf("the question is not JSON: %w", err)
	}
	ask, ok := decoded.(*pyjson.Object)
	if !ok {
		return errors.New("the question is not a JSON object")
	}
	emailV, ok := ask.Get("email")
	if !ok {
		return errors.New(`the question has no "email"`)
	}
	email, err := param(emailV)
	if err != nil {
		return err
	}
	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer func() { closer.Check(conn.Close()) }()
	var id, hasOne, level int64
	err = conn.QueryRowContext(ctx, "SELECT b.id, COALESCE(b.authenticator_secret, '') <> '', "+
		"COALESCE(MAX(aa.SecurityLevel), 0) "+
		"FROM auth.battlenet_accounts b LEFT JOIN auth.account a ON a.battlenet_account = b.id "+
		"LEFT JOIN auth.account_access aa ON aa.AccountID = a.id AND aa.RealmID = -1 "+
		"WHERE b.email = ? GROUP BY b.id, b.authenticator_secret", email).Scan(&id, &hasOne, &level)
	answer := "ok"
	switch {
	case errors.Is(err, sql.ErrNoRows):
		answer = "missing"
	case err != nil:
		return err
	case hasOne != 0:
		answer = "has-one"
	case level < 3:
		answer = "not-admin"
	}
	if secretV, _ := ask.Get("secret"); answer == "ok" && pyjson.Truthy(secretV) {
		secret, perr := param(secretV)
		if perr != nil {
			return perr
		}
		var res sql.Result
		res, err = conn.ExecContext(ctx, "UPDATE auth.battlenet_accounts SET authenticator_secret = ? "+
			"WHERE id = ? AND (authenticator_secret IS NULL OR authenticator_secret = '')", secret, id)
		if err != nil {
			return err
		}
		saved, rerr := res.RowsAffected()
		if rerr != nil {
			return rerr
		}
		answer = "has-one"
		if saved == 1 {
			answer = "saved"
		}
	}
	_, err = fmt.Fprintln(out, "RESULT "+answer)
	return err
}
