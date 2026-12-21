// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: GPL-2.0-or-later

// Package fakesql stands in for MySQL in tests: a database/sql driver whose every statement a function answers, and
// which records the statements and their arguments. The code under test keeps using *sql.DB, so the queries it runs
// are the real ones; nothing reaches a database.
package fakesql

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"strings"
	"sync"
)

// Answer is what a statement returns.
type Answer struct {
	Err     error
	Columns []string
	Rows    [][]driver.Value
	LastID  int64
	// Unchanged is an Exec that matched no row: RowsAffected 0 instead of 1.
	Unchanged bool
}

// Call is one statement the code ran.
type Call struct {
	Query string
	Args  []driver.Value
}

// DB is the fake database.
type DB struct {
	// Answer answers each statement; nil answers every statement with no rows.
	Answer   func(query string, args []driver.Value) Answer
	ConnErr  error // when set, connecting fails with it
	Calls    []Call
	Connects int
	mu       sync.Mutex
}

// Open is a *sql.DB on the fake.
func (d *DB) Open() *sql.DB { return sql.OpenDB(connector{d}) }

// Connector is the fake as a connector, for code that opens its own pools.
func (d *DB) Connector() driver.Connector { return connector{d} }

// Down makes every new connection fail, as an unreachable server does.
func (d *DB) Down(err error) {
	d.mu.Lock()
	d.ConnErr = err
	d.mu.Unlock()
}

// Queries is the statements run so far.
func (d *DB) Queries() []Call {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]Call(nil), d.Calls...)
}

type connector struct{ db *DB }

func (c connector) Connect(context.Context) (driver.Conn, error) {
	c.db.mu.Lock()
	defer c.db.mu.Unlock()
	c.db.Connects++
	if c.db.ConnErr != nil {
		return nil, c.db.ConnErr
	}
	return conn(c), nil
}

func (c connector) Driver() driver.Driver { return drv{} }

type drv struct{}

func (drv) Open(string) (driver.Conn, error) { return nil, errors.New("use the connector") }

type conn struct{ db *DB }

func (c conn) Prepare(query string) (driver.Stmt, error) { return stmt{c.db, query}, nil }
func (c conn) Close() error                              { return nil }
func (c conn) Begin() (driver.Tx, error)                 { return nil, errors.New("no transactions") }

type stmt struct {
	db    *DB
	query string
}

func (s stmt) Close() error  { return nil }
func (s stmt) NumInput() int { return strings.Count(s.query, "?") }

func (s stmt) answer(args []driver.Value) Answer {
	s.db.mu.Lock()
	s.db.Calls = append(s.db.Calls, Call{s.query, args})
	answer := s.db.Answer
	s.db.mu.Unlock()
	if answer == nil {
		return Answer{}
	}
	return answer(s.query, args)
}

func (s stmt) Exec(args []driver.Value) (driver.Result, error) {
	a := s.answer(args)
	if a.Err != nil {
		return nil, a.Err
	}
	return result{a.LastID, !a.Unchanged}, nil
}

func (s stmt) Query(args []driver.Value) (driver.Rows, error) {
	a := s.answer(args)
	if a.Err != nil {
		return nil, a.Err
	}
	return &rows{cols: a.Columns, rows: a.Rows}, nil
}

type result struct {
	id      int64
	changed bool
}

func (r result) LastInsertId() (int64, error) { return r.id, nil }

func (r result) RowsAffected() (int64, error) {
	if r.changed {
		return 1, nil
	}
	return 0, nil
}

type rows struct {
	cols []string
	rows [][]driver.Value
	at   int
}

func (r *rows) Columns() []string {
	if r.cols == nil && len(r.rows) > 0 {
		r.cols = make([]string, len(r.rows[0]))
		for i := range r.cols {
			r.cols[i] = string(rune('a' + i))
		}
	}
	return r.cols
}

func (r *rows) Close() error { return nil }

func (r *rows) Next(dest []driver.Value) error {
	if r.at >= len(r.rows) {
		return io.EOF
	}
	copy(dest, r.rows[r.at])
	r.at++
	return nil
}
