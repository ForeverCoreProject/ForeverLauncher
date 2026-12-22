// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: GPL-2.0-or-later

package store

import (
	"bytes"
	"context"
	"database/sql/driver"
	"encoding/hex"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/go-sql-driver/mysql"

	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/fakesql"
)

// test_status.py's database half: the player count on the home page and at /api/status. A database that cannot be
// reached costs visitors a moment at most, and is asked again soon after.

type fakes struct {
	main, quick *fakesql.DB
	configs     []*mysql.Config
}

func open(t *testing.T) (*Store, *fakes) {
	t.Helper()
	f := &fakes{main: &fakesql.DB{}, quick: &fakesql.DB{}}
	count := func(string, []driver.Value) fakesql.Answer {
		return fakesql.Answer{Columns: []string{"n"}, Rows: [][]driver.Value{{int64(7)}}}
	}
	f.quick.Answer = count
	s, err := Open(
		Config{Host: "mysql", Port: 3306, User: "trinity", Password: "pw"},
		func(m *mysql.Config) (driver.Connector, error) {
			f.configs = append(f.configs, m)
			if len(f.configs) == 1 {
				return f.main.Connector(), nil
			}
			return f.quick.Connector(), nil
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s, f
}

var ctx = context.Background()

func TestTheCountIsAskedForWithAShortLimit(t *testing.T) {
	s, f := open(t)
	if n, ok := s.PlayersOnline(ctx); !ok || n != 7 {
		t.Fatalf("%d %v", n, ok)
	}
	q := f.configs[1]
	if q.Timeout != time.Second || q.ReadTimeout != time.Second || q.WriteTimeout != time.Second {
		t.Errorf("player count config %+v", q)
	}
	if f.main.Connects != 0 || f.quick.Connects != 1 {
		t.Errorf("connects main %d quick %d", f.main.Connects, f.quick.Connects)
	}
}

func TestTheOptionsReachTheConnection(t *testing.T) {
	_, f := open(t)
	m := f.configs[0]
	if m.Timeout != 5*time.Second || m.Addr != "mysql:3306" || m.User != "trinity" || m.Passwd != "pw" ||
		m.ReadTimeout != 0 {
		t.Errorf("main config %+v", m)
	}
}

func TestAFailureIsRememberedThenAskedAgain(t *testing.T) {
	s, f := open(t)
	now := time.Unix(1000, 0)
	s.Now = func() time.Time { return now }
	f.quick.Down(errors.New("timed out"))
	for range 3 {
		if _, ok := s.PlayersOnline(ctx); ok {
			t.Fatal("answered while down")
		}
	}
	if f.quick.Connects == 0 {
		t.Fatal("never asked")
	}
	asked := f.quick.Connects

	f.quick.Down(nil)
	now = now.Add(PlayersRetry - 100*time.Millisecond)
	if _, ok := s.PlayersOnline(ctx); ok {
		t.Error("asked again inside the retry window")
	}
	if f.quick.Connects != asked {
		t.Errorf("connected inside the retry window: %d -> %d", asked, f.quick.Connects)
	}
	now = now.Add(200 * time.Millisecond)
	for range 2 {
		if n, ok := s.PlayersOnline(ctx); !ok || n != 7 {
			t.Errorf("%d %v", n, ok)
		}
	}
}

func TestTheVerifierIsThePythonWebsites(t *testing.T) {
	// captured from web/app/main.py's grunt_registration with the salt fixed
	salt := make([]byte, 32)
	for i := range salt {
		salt[i] = byte(i)
	}
	if got := hex.EncodeToString(
		Verifier("foreverweb", "S3cret!pw", salt),
	); got != "23771cb1c0f18f2af959af56e4e79cfc0baa1d091cd5fae915c74106f08bef1f" {
		t.Error(got)
	}
	if got := hex.EncodeToString(
		Verifier("ADMIN", "x", bytes.Repeat([]byte{0xff}, 32)),
	); got != "25138c0af6ef872567336e3058252b1087b6b1fd4d17c71995a87212d0d9ec87" {
		t.Error(got)
	}
}

func TestTheSOAPAdminIsCreatedWithLevelThreeEverywhere(t *testing.T) {
	s, f := open(t)
	f.main.Answer = func(q string, _ []driver.Value) fakesql.Answer {
		if strings.HasPrefix(q, "SELECT") {
			return fakesql.Answer{Columns: []string{"id"}}
		}
		return fakesql.Answer{LastID: 42}
	}
	id, err := s.EnsureSOAPAdmin(ctx, "FOREVERWEB", "pw")
	if err != nil || id != 42 {
		t.Fatalf("%d %v", id, err)
	}
	calls := f.main.Queries()
	want := []string{
		"SELECT id FROM auth.account",
		"INSERT INTO auth.account ",
		"DELETE FROM auth.account_access",
		"INSERT INTO auth.account_access",
	}
	if len(calls) != len(want) {
		t.Fatalf("calls %v", calls)
	}
	for i, c := range calls {
		if !strings.HasPrefix(c.Query, want[i]) || strings.Count(c.Query, "?") != len(c.Args) {
			t.Errorf("call %d: %q %v", i, c.Query, c.Args)
		}
	}
	salt, saltOK := calls[1].Args[1].([]byte)
	verifier, verifierOK := calls[1].Args[2].([]byte)
	if !saltOK || !verifierOK {
		t.Fatalf("salt and verifier are not bytes: %v", calls[1].Args)
	}
	if calls[1].Args[0] != "FOREVERWEB" || !bytes.Equal(verifier, Verifier("FOREVERWEB", "pw", salt)) {
		t.Error("the stored verifier is not the password's")
	}
	if calls[3].Args[0] != int64(42) {
		t.Errorf("access for %v", calls[3].Args)
	}
}

func TestAnExistingSOAPAdminIsRefreshed(t *testing.T) {
	s, f := open(t)
	f.main.Answer = func(q string, _ []driver.Value) fakesql.Answer {
		if strings.HasPrefix(q, "SELECT") {
			return fakesql.Answer{Columns: []string{"id"}, Rows: [][]driver.Value{{int64(9)}}}
		}
		return fakesql.Answer{}
	}
	if id, err := s.EnsureSOAPAdmin(ctx, "FOREVERWEB", "pw"); err != nil || id != 9 {
		t.Fatalf("%d %v", id, err)
	}
	if c := f.main.Queries()[1]; !strings.HasPrefix(
		c.Query,
		"UPDATE auth.account SET salt = ?, verifier = ? WHERE id = ?",
	) ||
		c.Args[2] != int64(9) {
		t.Errorf("%q %v", c.Query, c.Args)
	}
}
