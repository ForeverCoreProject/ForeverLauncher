// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: GPL-2.0-or-later

// Package store is the website's MySQL access: the server's auth and characters databases, always through
// parameterized statements.
//
// The SOAP admin (a plain game account with GM level 3) is created or updated here at startup, directly in the auth
// database, with the password from SOAP_PASSWORD; accounts themselves are created by the worldserver over SOAP.
package store

import (
	"context"
	"crypto/rand"
	"crypto/sha1" //nolint:gosec // GruntSRP6 is SHA-1 by protocol
	"database/sql"
	"database/sql/driver"
	"math/big"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-sql-driver/mysql"

	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/closer"
)

// Config is where the database is and who the website is there.
type Config struct {
	Host     string
	User     string
	Password string
	Port     int
}

// MySQL is the driver's configuration with the given connect, read and write timeouts (0: none), autocommit as
// pymysql had it.
func (c Config) MySQL(connect, rw time.Duration) *mysql.Config {
	m := mysql.NewConfig()
	m.Net = "tcp"
	m.Addr = net.JoinHostPort(c.Host, strconv.Itoa(c.Port))
	m.User = c.User
	m.Passwd = c.Password
	m.Timeout = connect
	m.ReadTimeout = rw
	m.WriteTimeout = rw
	return m
}

// The connect timeout of every use, and the shorter one of the player count.
const (
	ConnectTimeout = 5 * time.Second
	PlayersTimeout = 1 * time.Second
	// PlayersRetry is how long no visitor waits for the player count again after a failure.
	PlayersRetry = 10 * time.Second
)

// Store is the database.
type Store struct {
	retryAt time.Time
	// Now is the monotonic clock; tests move it.
	Now   func() time.Time
	main  *sql.DB
	quick *sql.DB
	mu    sync.Mutex
}

// Connector makes a connection pool's connector from a driver configuration; tests stand in for MySQL with it.
type Connector func(*mysql.Config) (driver.Connector, error)

// Open is the store of cfg. connector is nil for MySQL itself.
func Open(cfg Config, connector Connector) (*Store, error) {
	if connector == nil {
		connector = mysql.NewConnector
	}
	main, err := connector(cfg.MySQL(ConnectTimeout, 0))
	if err != nil {
		return nil, err
	}
	quick, err := connector(cfg.MySQL(PlayersTimeout, PlayersTimeout))
	if err != nil {
		return nil, err
	}
	s := &Store{main: sql.OpenDB(main), quick: sql.OpenDB(quick), Now: time.Now}
	// connections are opened as they are needed, like the Python website's one per use, and not kept long
	for _, db := range []*sql.DB{s.main, s.quick} {
		db.SetConnMaxIdleTime(time.Minute)
		db.SetMaxIdleConns(2)
	}
	return s, nil
}

// DB is the pool for every use but the player count.
func (s *Store) DB() *sql.DB { return s.main }

// Close closes the pools.
func (s *Store) Close() error {
	err := s.main.Close()
	if qerr := s.quick.Close(); err == nil {
		err = qerr
	}
	return err
}

// PlayersOnline is the number of characters online, or ok false when the database cannot say. The home page and
// /api/status wait for it, so it gets less time than the database's other uses, and after a failure no visitor waits
// for it again until PlayersRetry has passed.
func (s *Store) PlayersOnline(ctx context.Context) (n int, ok bool) {
	s.mu.Lock()
	wait := s.Now().Before(s.retryAt)
	s.mu.Unlock()
	if wait {
		return 0, false
	}
	ctx, cancel := context.WithTimeout(ctx, 3*PlayersTimeout)
	defer cancel()
	if err := s.quick.QueryRowContext(ctx, "SELECT COUNT(*) FROM characters.characters WHERE online = 1").
		Scan(&n); err != nil {
		s.mu.Lock()
		s.retryAt = s.Now().Add(PlayersRetry)
		s.mu.Unlock()
		return 0, false
	}
	return n, true
}

// GruntSRP6: v = g ^ SHA1(salt || SHA1(UPPER(user) ":" UPPER(pass))) mod N, little-endian (AccountMgr game accounts).
var (
	srpN, _ = new(big.Int).SetString("894B645E89E1535BBDAD5B8B290650530801B18EBFBF5E8FAB3C82872A3E9BB7", 16)
	srpG    = big.NewInt(7)
)

func reversed(b []byte) []byte {
	out := make([]byte, len(b))
	for i, c := range b {
		out[len(b)-1-i] = c
	}
	return out
}

// Verifier is the GruntSRP6 verifier of a name and password with salt, as the server stores it.
func Verifier(username, password string, salt []byte) []byte {
	inner := sha1.Sum([]byte(strings.ToUpper(username) + ":" + strings.ToUpper(password))) //nolint:gosec // protocol
	outer := sha1.Sum(append(append([]byte{}, salt...), inner[:]...))                      //nolint:gosec // protocol
	x := new(big.Int).SetBytes(reversed(outer[:]))
	v := new(big.Int).Exp(srpG, x, srpN).Bytes() // big-endian, without leading zeros
	out := make([]byte, 32)
	copy(out[32-len(v):], v)
	return reversed(out)
}

// GruntRegistration is a new random salt and the verifier of the name and password.
func GruntRegistration(username, password string) (salt, verifier []byte, err error) {
	salt = make([]byte, 32)
	if _, err := rand.Read(salt); err != nil {
		return nil, nil, err
	}
	return salt, Verifier(username, password, salt), nil
}

// EnsureSOAPAdmin creates or refreshes the SOAP admin game account (GM level 3 on all realms) and returns its id.
func (s *Store) EnsureSOAPAdmin(ctx context.Context, user, password string) (int64, error) {
	salt, verifier, err := GruntRegistration(user, password)
	if err != nil {
		return 0, err
	}
	conn, err := s.main.Conn(ctx)
	if err != nil {
		return 0, err
	}
	defer func() { closer.Check(conn.Close()) }()
	var id int64
	err = conn.QueryRowContext(ctx, "SELECT id FROM auth.account WHERE username = ?", user).Scan(&id)
	switch err {
	case nil:
		if _, err = conn.ExecContext(
			ctx,
			"UPDATE auth.account SET salt = ?, verifier = ? WHERE id = ?",
			salt,
			verifier,
			id,
		); err != nil {
			return 0, err
		}
	case sql.ErrNoRows: //nolint:errorlint // Scan returns it unwrapped
		var res sql.Result
		res, err = conn.ExecContext(ctx, `INSERT INTO auth.account (username, salt, verifier, email, reg_mail, joindate) `+
			`VALUES (?, ?, ?, "", "", NOW())`, user, salt, verifier)
		if err != nil {
			return 0, err
		}
		if id, err = res.LastInsertId(); err != nil {
			return 0, err
		}
	default:
		return 0, err
	}
	if _, err := conn.ExecContext(ctx, "DELETE FROM auth.account_access WHERE AccountID = ?", id); err != nil {
		return 0, err
	}
	if _, err := conn.ExecContext(
		ctx,
		"INSERT INTO auth.account_access (AccountID, SecurityLevel, RealmID) VALUES (?, 3, -1)",
		id,
	); err != nil {
		return 0, err
	}
	return id, nil
}
