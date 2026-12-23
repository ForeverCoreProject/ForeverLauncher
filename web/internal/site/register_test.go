// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: GPL-2.0-or-later

package site

import (
	"context"
	"fmt"
	"net/url"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/config"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/i18n"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/soap"
)

// test_register.py: the player names the account (its BattleTag) along with the e-mail and password. The worldserver
// creates the account (bnetaccount create) and then names it (bnetaccount set battletag); naming can fail after the
// account exists, which the page reports without calling the sign-up failed.

const created = "Battle.net account created: PLAYER@EXAMPLE.COM"

// fakeSOAP records the commands; replies maps a command's first words to its reply (an error is returned).
type fakeSOAP struct {
	replies map[string]any
	sent    []string
}

func withSOAP(t *testing.T, s *Site) *fakeSOAP {
	t.Helper()
	f := &fakeSOAP{replies: map[string]any{
		"bnetaccount create":        created,
		"bnetaccount set battletag": "BattleTag of player@example.com is now Arthas#4821.",
	}}
	s.SOAP = func(_ context.Context, command string) (string, error) {
		f.sent = append(f.sent, command)
		for prefix, reply := range f.replies {
			if strings.HasPrefix(command, prefix) {
				if err, ok := reply.(error); ok {
					return "", err
				}
				return fmt.Sprint(reply), nil
			}
		}
		t.Errorf("unexpected command %s", command)
		return "", nil
	}
	return f
}

func signupForm(over ...string) url.Values {
	data := url.Values{
		"email": {"player@example.com"}, "password": {"correcthorse"}, "confirm": {"correcthorse"},
		"battletag": {"Arthas"}, "website": {""},
	}
	for i := 0; i+1 < len(over); i += 2 {
		data.Set(over[i], over[i+1])
	}
	return data
}

var english = map[string]string{"Accept-Language": "en"}

func (s *Site) buckets() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for ip, w := range s.signups {
		if len(w) > 0 {
			out = append(out, ip)
		}
	}
	sort.Strings(out)
	return out
}

func TestSignupNamesTheAccountAfterCreatingIt(t *testing.T) {
	s := testSite(t)
	soap := withSOAP(t, s)
	r := s.post("/register", signupForm(), english)
	if r.code != 200 {
		t.Fatal(r.code)
	}
	if !reflect.DeepEqual(soap.sent, []string{
		"bnetaccount create player@example.com correcthorse",
		"bnetaccount set battletag player@example.com Arthas",
	}) {
		t.Error(soap.sent)
	}
	if !strings.Contains(r.body, "Your BattleTag is <strong>Arthas#4821</strong>.") ||
		strings.Contains(r.body, `role="alert"`) {
		t.Error(r.body)
	}
}

func TestANameTheServerWouldRefuseIsRefusedBeforeAnythingIsCreated(t *testing.T) {
	for _, name := range []string{"", "A", "1abc", "Abcdefghijklm", "Ab cd", "Ab#12", "Ébc", "Ab\nc", "Ab;x"} {
		s := testSite(t)
		soap := withSOAP(t, s)
		r := s.post("/register", signupForm("battletag", name), english)
		if r.code != 400 || !strings.Contains(r.body, "The account name must be 2 to 12 letters or digits") ||
			len(soap.sent) != 0 {
			t.Errorf("%q: %d %v", name, r.code, soap.sent)
		}
	}
}

func TestNamesTheServerTakesPass(t *testing.T) {
	for _, name := range []string{"Ab", "Z9", "abcdefghijkl", "Thrall2"} {
		s := testSite(t)
		soap := withSOAP(t, s)
		if r := s.post("/register", signupForm("battletag", "  "+name+" "), nil); r.code != 200 {
			t.Errorf("%q: %d", name, r.code)
		}
		if soap.sent[1] != "bnetaccount set battletag player@example.com "+name {
			t.Error(soap.sent)
		}
	}
}

func TestAFullNameStillCreatesTheAccountAndSaysSo(t *testing.T) {
	s := testSite(t)
	f := withSOAP(t, s)
	f.replies["bnetaccount set battletag"] = &soap.Error{Msg: "That name has no free numbers left, pick another one."}
	r := s.post("/register", signupForm(), english)
	if r.code != 200 || !strings.Contains(r.body, "Account created") ||
		!strings.Contains(r.body, "the name <strong>Arthas</strong> has no free numbers left") || len(f.sent) != 2 {
		t.Errorf("%d %v", r.code, f.sent)
	}
}

func TestAnyOtherNamingFailureStillCreatesTheAccountAndSaysSo(t *testing.T) {
	for _, reply := range []any{
		&soap.Error{Msg: "There is no such subcommand"}, // a server without the command
		&soap.Error{Msg: "serveur injoignable (ConnectError)"},
		"There is no Battle.net account player@example.com.",
		"",
	} {
		s := testSite(t)
		f := withSOAP(t, s)
		f.replies["bnetaccount set battletag"] = reply
		r := s.post("/register", signupForm(), english)
		if r.code != 200 || !strings.Contains(r.body, "Account created") ||
			!strings.Contains(r.body, "its name could not be saved") ||
			strings.Contains(r.body, "BattleTag is") {
			t.Errorf("%v: %d", reply, r.code)
		}
	}
}

func TestTheNameErrorIsInEveryLanguage(t *testing.T) {
	s := testSite(t)
	withSOAP(t, s)
	for _, l := range i18n.Languages {
		r := s.post("/register?lang="+l.Code, signupForm("battletag", "x"), nil)
		if !strings.Contains(r.body, i18n.Texts[l.Code]["err_battletag"]) {
			t.Error(l.Code)
		}
	}
}

func TestTheFormAsksForTheNameWithTheServersRule(t *testing.T) {
	page := testSite(t).get("/characters?lang=en&create=1", nil).body
	if !strings.Contains(page, `name="battletag" required minlength="2" maxlength="12"`) ||
		!strings.Contains(page, `pattern="[A-Za-z][A-Za-z0-9]{1,11}"`) {
		t.Error("the form's rule")
	}
}

// edge is the ALB appending CloudFront's own address.
var edge = map[string]string{"X-Forwarded-For": "203.0.113.9, 10.0.0.5"}

func with(base map[string]string, more ...string) map[string]string {
	out := map[string]string{}
	for k, v := range base {
		out[k] = v
	}
	for i := 0; i+1 < len(more); i += 2 {
		out[more[i]] = more[i+1]
	}
	return out
}

// throughCDN is the website behind CloudFront, its ALB also public (ForeverDeploy edge.tf): a CloudFront Function
// names the visitor in x-forever-viewer, and a custom origin header carries the secret.
func throughCDN(c *config.Config) { c.ClientIPHeader, c.ClientIPSecret = "x-forever-viewer", "s3cret" }

func TestBehindCloudFrontTheSignUpLimitCountsEachVisitorNotTheEdge(t *testing.T) {
	s := testSite(t, throughCDN)
	withSOAP(t, s)
	for n, visitor := range []string{"198.51.100.7", "198.51.100.8"} {
		for i := range s.cfg.RatePerHour {
			h := with(edge, "X-Forever-Origin", "s3cret", "X-Forever-Viewer", visitor)
			if r := s.post("/register", signupForm("email", fmt.Sprintf("p%d-%d@example.com", n, i)), h); r.code != 200 {
				t.Fatalf("%s #%d: %d", visitor, i, r.code)
			}
		}
	}
	if got := s.buckets(); !reflect.DeepEqual(got, []string{"198.51.100.7", "198.51.100.8"}) {
		t.Errorf("another visitor through the same edge is not refused: %v", got)
	}
	r := s.post("/register", signupForm(), with(edge, "X-Forever-Origin", "s3cret", "X-Forever-Viewer", "198.51.100.7"))
	if r.code != 429 {
		t.Error(r.code)
	}
}

func TestWithoutTheCDNSecretAVisitorCannotChooseTheirBucket(t *testing.T) {
	for _, origin := range []*string{nil, ptr(""), ptr("wrong"), ptr("s3cret ")} {
		s := testSite(t, throughCDN)
		withSOAP(t, s)
		h := with(edge, "X-Forever-Viewer", "198.51.100.7")
		if origin != nil {
			h["X-Forever-Origin"] = *origin
		}
		s.post("/register", signupForm(), h)
		if got := s.buckets(); !reflect.DeepEqual(got, []string{"10.0.0.5"}) {
			t.Errorf("%v: a direct request is named by the address the ALB appended, got %v", origin, got)
		}
	}
}

func ptr(s string) *string { return &s }

func TestABareIPv6ViewerAddressIsKeptWhole(t *testing.T) {
	s := testSite(t, throughCDN)
	withSOAP(t, s)
	s.post("/register", signupForm(), with(edge, "X-Forever-Origin", "s3cret", "X-Forever-Viewer", "2001:db8::1"))
	if got := s.buckets(); !reflect.DeepEqual(got, []string{"2001:db8::1"}) {
		t.Error(got)
	}
}

func TestWithoutASecretTheHeaderIsTrustedAsBefore(t *testing.T) {
	s := testSite(t, func(c *config.Config) { c.ClientIPHeader = "cloudfront-viewer-address" })
	withSOAP(t, s)
	s.post("/register", signupForm(), with(edge, "Cloudfront-Viewer-Address", "2001:db8::1:46532"))
	if got := s.buckets(); !reflect.DeepEqual(got, []string{"2001:db8::1"}) {
		t.Error(got)
	}
}

// test_validators.py's sign-up cases: every allowlist regex rejects a trailing newline.
func TestTheSignUpValidatorsRefuseATrailingNewline(t *testing.T) {
	for _, c := range []struct {
		re   interface{ MatchString(string) bool }
		good string
	}{{emailRE, "player@example.com"}, {passwordRE, "correcthorse"}, {battleTagNameRE, "Arthas"}} {
		if !c.re.MatchString(c.good) {
			t.Errorf("%q refused", c.good)
		}
		for _, bad := range []string{c.good + "\n", c.good + "\r\n"} {
			if c.re.MatchString(bad) {
				t.Errorf("%q passed", bad)
			}
		}
	}
}

// Each refusal of the sign-up's checks, in the order the Python website made them, before anything is sent.
func TestEachSignUpCheckRefuses(t *testing.T) {
	for _, c := range []struct {
		key  string
		over []string
		code int
	}{
		{"err_refused", []string{"website", "http://spam"}, 400},
		{"err_email", []string{"email", "player@example"}, 400},
		{"err_email", []string{"email", "a b@example.com"}, 400},
		{"err_email", []string{"email", strings.Repeat("a", 65) + "@example.com"}, 400},
		{"err_password", []string{"password", "short", "confirm", "short"}, 400},
		{"err_password", []string{"password", "with space", "confirm", "with space"}, 400},
		{"err_password", []string{"password", strings.Repeat("p", 65), "confirm", strings.Repeat("p", 65)}, 400},
		{"err_password", []string{"password", "pässwörd1", "confirm", "pässwörd1"}, 400},
		{"err_mismatch", []string{"confirm", "correcthorsf"}, 400},
	} {
		s := testSite(t)
		f := withSOAP(t, s)
		r := s.post("/register", signupForm(c.over...), english)
		if r.code != c.code || !strings.Contains(r.body, i18n.Texts["en"][c.key]) || len(f.sent) != 0 {
			t.Errorf("%v: %d, want %s", c.over, r.code, c.key)
		}
	}
}

func TestTheServersRefusalsAreThePages(t *testing.T) {
	for _, c := range []struct {
		reply any
		key   string
		code  int
	}{
		{&soap.Error{Msg: "Battle.net account already exists"}, "err_exists", 409},
		{&soap.Error{Msg: "serveur injoignable (ConnectError)"}, "err_server", 503},
		{"Something else", "err_server", 503},
	} {
		s := testSite(t)
		f := withSOAP(t, s)
		f.replies["bnetaccount create"] = c.reply
		r := s.post("/register", signupForm(), english)
		if r.code != c.code || !strings.Contains(r.body, i18n.Texts["en"][c.key]) || len(s.buckets()) != 0 {
			t.Errorf("%v: %d", c.reply, r.code)
		}
		if !strings.Contains(r.body, `value="player@example.com"`) {
			t.Error("the form keeps the e-mail")
		}
	}
}

func TestARefusalOpensTheFormOnItsStep(t *testing.T) {
	s := testSite(t)
	for _, c := range []struct {
		step string
		over []string
	}{
		{over: []string{"email", "not-an-address"}, step: "1"},
		{over: []string{"battletag", "1abc"}, step: "2"},
		{over: []string{"confirm", "something-else"}, step: "3"},
	} {
		r := s.post("/register", signupForm(c.over...), map[string]string{"Accept-Language": "en"})
		if !strings.Contains(
			r.body,
			`<form class="signup" method="post" action="/register" autocomplete="on" data-step="`+c.step+`">`,
		) {
			t.Errorf("%v: not on step %s", c.over, c.step)
		}
	}
}
