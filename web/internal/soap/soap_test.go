// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: GPL-2.0-or-later

package soap

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestTheCommandIsEscapedAndAuthenticated(t *testing.T) {
	var got, user, pass string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got = string(b)
		user, pass, _ = r.BasicAuth()
		_, _ = io.WriteString(
			w,
			`<SOAP-ENV:Envelope><ns1:executeCommandResponse><result>Battle.net account created: A&amp;B&#xD;
</result></ns1:executeCommandResponse></SOAP-ENV:Envelope>`,
		)
	}))
	defer srv.Close()
	out, err := New(srv.URL, "FOREVERWEB", "pw").Command(context.Background(), `bnetaccount create a&b@x.y <p>"`, "")
	if err != nil || out != "Battle.net account created: A&B" {
		t.Fatalf("%q %v", out, err)
	}
	if !strings.Contains(got, `<command>bnetaccount create a&amp;b@x.y &lt;p&gt;"</command>`) || user != "FOREVERWEB" ||
		pass != "pw" {
		t.Errorf("sent %s as %s:%s", got, user, pass)
	}
}

func TestAnEmptyResultIsNoOutput(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `<x><result/></x>`)
	}))
	defer srv.Close()
	if out, err := New(srv.URL, "u", "p").Command(context.Background(), "announce hi", ""); err != nil || out != "" {
		t.Fatalf("%q %v", out, err)
	}
}

func TestFaultsAreTheServersText(t *testing.T) {
	for body, want := range map[string]string{
		`<faultstring>Account exists</faultstring>`:                            "Account exists",
		`<faultstring>x</faultstring><detail> Account already exist </detail>`: "Account already exist",
		`nothing`: "HTTP 500",
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(500)
			_, _ = io.WriteString(w, body)
		}))
		_, err := New(srv.URL, "u", "p").Command(context.Background(), "x", "")
		srv.Close()
		var soapErr *Error
		if !errors.As(err, &soapErr) || soapErr.Msg != want {
			t.Errorf("%s: %v, want %q", body, err, want)
		}
	}
}

func TestAnUnreachableServerSaysSo(t *testing.T) {
	l, _ := net.Listen("tcp", "127.0.0.1:0")
	addr := l.Addr().String()
	_ = l.Close()
	_, err := New("http://"+addr+"/", "u", "p").Command(context.Background(), "x", "")
	if err == nil || err.Error() != "serveur injoignable (ConnectError)" {
		t.Errorf("err = %v", err)
	}
}
