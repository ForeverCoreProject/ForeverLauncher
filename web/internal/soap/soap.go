// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: GPL-2.0-or-later

// Package soap runs console commands on a worldserver over SOAP, exactly like from its console. Accounts are created
// this way (bnetaccount create), so the server's own rules apply.
package soap

import (
	"context"
	"errors"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/closer"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/py"
)

// Error is the server refusing a command, or not answering; its text is the server's.
type Error struct{ Msg string }

func (e *Error) Error() string { return e.Msg }

var (
	result = regexp.MustCompile(`(?s)<result[` + py.SpaceClass + `]*/>|<result>(.*?)</result>`)
	fault  = regexp.MustCompile(`(?s)<faultstring>(.*?)</faultstring>`)
	detail = regexp.MustCompile(`(?s)<detail>(.*?)</detail>`)
)

// Client is a worldserver's SOAP endpoint and its admin account.
type Client struct {
	HTTP     *http.Client
	URL      string
	User     string
	Password string
}

// New is a client of url with the admin's name and password, waiting at most 15 seconds.
func New(url, user, password string) *Client {
	return &Client{URL: url, User: user, Password: password, HTTP: &http.Client{Timeout: 15 * time.Second}}
}

// errorName is the name the Python website gave a failure to reach the server (httpx's exception class).
func errorName(err error) string {
	var netErr net.Error
	var opErr *net.OpError
	switch {
	case errors.As(err, &opErr) && opErr.Op == "dial":
		if opErr.Timeout() {
			return "ConnectTimeout"
		}
		return "ConnectError"
	case errors.As(err, &netErr) && netErr.Timeout():
		return "ReadTimeout"
	}
	return "HTTPError"
}

// Command runs command on the website's realm, or on the world server at url when it is not empty, and returns its
// output.
func (c *Client) Command(ctx context.Context, command, url string) (string, error) {
	body := `<?xml version="1.0" encoding="utf-8"?>` +
		`<SOAP-ENV:Envelope xmlns:SOAP-ENV="http://schemas.xmlsoap.org/soap/envelope/" ` +
		`xmlns:ns1="urn:TC"><SOAP-ENV:Body><ns1:executeCommand>` +
		`<command>` + py.HTMLEscape(command, false) + `</command>` +
		`</ns1:executeCommand></SOAP-ENV:Body></SOAP-ENV:Envelope>`
	if url == "" {
		url = c.URL
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, strings.NewReader(body))
	if err != nil {
		return "", &Error{fmt.Sprintf("serveur injoignable (%s)", "UnsupportedProtocol")}
	}
	req.SetBasicAuth(c.User, c.Password)
	req.Header.Set("Content-Type", "text/xml; charset=utf-8")
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return "", &Error{fmt.Sprintf("serveur injoignable (%s)", errorName(err))}
	}
	defer func() { closer.Check(resp.Body.Close()) }()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", &Error{fmt.Sprintf("serveur injoignable (%s)", errorName(err))}
	}
	text := html.UnescapeString(strings.ToValidUTF8(string(raw), "\ufffd"))
	if m := result.FindStringSubmatch(text); resp.StatusCode == http.StatusOK && m != nil {
		return py.Strip(m[1]), nil
	}
	if m := detail.FindStringSubmatch(text); m != nil {
		return "", &Error{py.Strip(m[1])}
	}
	if m := fault.FindStringSubmatch(text); m != nil {
		return "", &Error{py.Strip(m[1])}
	}
	return "", &Error{fmt.Sprintf("HTTP %d", resp.StatusCode)}
}
