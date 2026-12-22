// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: GPL-2.0-or-later

// Package adminapi is the launcher's admin API (web/app/admin.py, accounts.py, settings.py and bots_model.py):
// server status, start/stop/restart, account creation, account levels, the worldserver console, server settings and
// the bots' chat model, all under /api/admin/, plus /api/account/me for any logged-in player. See docs/ADMIN_API.md.
//
// It answers JSON with machine codes (no prose): the launcher translates them. The caller authenticates with its
// launcher token (Authorization: Bearer <64 hex>), the one bnetserver hands out at /bnetserver/launcher/remember/.
// bnetserver stores SHA-256(token) as uppercase hex in auth.battlenet_launcher_tokens; for the admin routes the
// Battle.net account behind it must own a game account with SecurityLevel >= 3 on every realm.
//
// The routes themselves are in package site, which parses paths and queries as Starlette did and writes what these
// handlers return.
package adminapi

import (
	"context"
	"database/sql"
	"net"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/closer"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/config"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/pyjson"
)

// AdminLevel is the security level of an administrator.
const AdminLevel = 3

// API is the admin API.
type API struct {
	// DB is the server's database (the auth and characters schemas).
	DB *sql.DB
	// SOAP runs a console command on the worldserver.
	SOAP func(ctx context.Context, command string) (string, error)
	// ClientIP names the caller, as the sign-up limit does.
	ClientIP func(*http.Request) string
	// WorldOnline reports whether the worldserver takes connections.
	WorldOnline func(ctx context.Context) bool
	// PortOpen reports whether host:port takes a TCP connection (Docker Compose's status).
	PortOpen func(ctx context.Context, host string, port int) bool
	// Now is the wall clock: the failure count's hour, the restart stamp and a pull's start.
	Now func() time.Time
	// KubeHTTP reaches the Kubernetes API at KubeURL; nil builds a client from the pod's ServiceAccount (SADir) on
	// every call, as its token is projected and rotated.
	KubeHTTP *http.Client
	// OllamaHTTP reaches Ollama; nil is a plain client.
	OllamaHTTP *http.Client
	cfg        *config.Config
	failures   map[string][]time.Time
	pull       *pullState
	KubeURL    string
	SADir      string
	pulls      sync.WaitGroup
	mu         sync.Mutex
	pullMu     sync.Mutex
	pulling    bool
}

// New is the admin API of cfg. The caller sets DB and SOAP.
func New(cfg *config.Config) *API {
	return &API{
		cfg:      cfg,
		failures: map[string][]time.Time{},
		Now:      time.Now,
		KubeURL:  "https://kubernetes.default.svc",
		SADir:    "/var/run/secrets/kubernetes.io/serviceaccount",
		PortOpen: func(ctx context.Context, host string, port int) bool {
			d := net.Dialer{Timeout: 1500 * time.Millisecond}
			conn, err := d.DialContext(ctx, "tcp", net.JoinHostPort(host, strconv.Itoa(port)))
			if err != nil {
				return false
			}
			closer.Check(conn.Close())
			return true
		},
	}
}

// Error is an answer other than success: its status and JSON body, {"error": code, ...}.
type Error struct {
	Body   *pyjson.Object
	Status int
}

func (e *Error) Error() string { return pyjson.Text(pyjson.Get(e.Body, "error")) }

// fail is admin.error(status, code, **extra).
func fail(status int, code string, extra ...any) *Error {
	return &Error{Status: status, Body: pyjson.Obj(append([]any{"error", code}, extra...)...)}
}

// Wait waits for a background model pull to end; tests use it.
func (a *API) Wait() { a.pulls.Wait() }

// Words of the API that several files share.
const (
	worldserver = "worldserver"
	bnetserver  = "bnetserver"
	everything  = "all" // both components
	actStart    = "start"
	actStop     = "stop"
)

const actRestart = "restart"
