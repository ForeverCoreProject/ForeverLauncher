// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: GPL-2.0-or-later

package site

import (
	"bytes"
	"database/sql/driver"
	"encoding/base64"
	"errors"
	"mime/multipart"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

const testDump = "IMPORTANT NOTE: THIS DUMPFILE IS MADE FOR USE WITH THE 'PDUMP' COMMAND ONLY\n\nINSERT INTO `characters` VALUES (1);\n"

const (
	liveURL = "http://world-normal.wow-forever-live:7878/"
	ptrURL  = "http://world-normal.wow-forever-ptr:7878/"
)

// copyWorld is the admin page signed in, with Thrall (offline) and Jaina (online) on the live realm and Sylvanas on
// the PTR, and world servers that know .pdump export and import.
func copyWorld(t *testing.T) (*adminWorld, *browser) {
	t.Helper()
	w := newAdminWorld(t)
	w.copyChars = map[string][][]driver.Value{
		"characters": {
			{int64(5), "Jaina", int64(8), int64(60), int64(1), int64(2)},
			{int64(4), "Thrall", int64(7), int64(60), int64(0), int64(2)},
		},
		"characters_ptr": {{int64(9), "Sylvanas", int64(3), int64(60), int64(0), int64(2)}},
	}
	w.soapAnswer = func(command string) (string, error) {
		if strings.HasPrefix(command, "pdump export ") {
			return "PDUMP " + base64.StdEncoding.EncodeToString([]byte(testDump)), nil
		}
		return "Character imported.", nil
	}
	b := w.browser()
	b.signInAdmin()
	return w, b
}

func TestTheCopyPageListsLiveCharactersAndTestRealms(t *testing.T) {
	_, b := copyWorld(t)
	r := b.get(pathCopy, true)
	if r.code != http.StatusOK {
		t.Fatalf("code %d", r.code)
	}
	for _, want := range []string{
		`value="wow-forever-live/world-normal/4">Thrall, level 60 Shaman, Forever</option>`,
		"Jaina, level 60 Mage, Forever (online)",
		`<option value="wow-forever-ptr/world-normal">PTR</option>`,
		`<option value="download">`,
	} {
		if !strings.Contains(r.body, want) {
			t.Errorf("no %q in the page", want)
		}
	}
	if strings.Contains(r.body, "Sylvanas") || strings.Contains(r.body, `value="wow-forever-live/world-normal">`) {
		t.Error("a test realm's character, or a live realm as a target")
	}
}

func TestACopyToThePTRExportsOnLiveAndImportsIntoTheSameAccount(t *testing.T) {
	w, b := copyWorld(t)
	r := b.post(pathCopy, url.Values{
		"csrf": {b.csrf(t)}, "character": {"wow-forever-live/world-normal/4"}, "target": {"wow-forever-ptr/world-normal"},
	}, true)
	if !strings.Contains(r.body, "Thrall is copied to PTR.") {
		t.Errorf("page %s", r.body)
	}
	want := []soapCall{
		{"pdump export Thrall", liveURL},
		{"pdump import " + base64.StdEncoding.EncodeToString([]byte(testDump)) + " 2", ptrURL},
	}
	if len(w.soap) != 2 || w.soap[0] != want[0] || w.soap[1] != want[1] {
		t.Errorf("sent %v", w.soap)
	}
	if w.lastText("action") != "copy character" || w.lastText("result") != "ok" ||
		w.lastText("to") != "wow-forever-ptr/world-normal" {
		t.Errorf("audit %v", w.last())
	}
}

func TestACopyForTheLTRDownloadsTheDump(t *testing.T) {
	w, b := copyWorld(t)
	r := b.post(pathCopy, url.Values{
		"csrf": {b.csrf(t)}, "character": {"wow-forever-live/world-normal/4"}, "target": {"download"},
	}, false)
	if r.code != http.StatusOK || r.body != testDump {
		t.Fatalf("code %d body %q", r.code, r.body)
	}
	if got := r.header.Get("Content-Disposition"); got != `attachment; filename=Thrall.pdump` {
		t.Errorf("disposition %q", got)
	}
	if got := w.sent(); len(got) != 1 || got[0] != "pdump export Thrall" {
		t.Errorf("sent %v", got)
	}
}

func TestACopyIsRefused(t *testing.T) {
	for name, form := range map[string][2]string{
		"online":            {"wow-forever-live/world-normal/5", "wow-forever-ptr/world-normal"},
		"to live":           {"wow-forever-live/world-normal/4", "wow-forever-live/world-normal"},
		"from the PTR":      {"wow-forever-ptr/world-normal/9", "wow-forever-ptr/world-normal"},
		"not theirs":        {"wow-forever-live/world-normal/77", "wow-forever-ptr/world-normal"},
		"no such group":     {"elsewhere/world-normal/4", "wow-forever-ptr/world-normal"},
		"no such target":    {"wow-forever-live/world-normal/4", "other-ptr/world-normal"},
		"malformed":         {"wow-forever-live/4", "wow-forever-ptr/world-normal"},
		"not a number guid": {"wow-forever-live/world-normal/x", "wow-forever-ptr/world-normal"},
	} {
		t.Run(name, func(t *testing.T) {
			w, b := copyWorld(t)
			r := b.post(pathCopy, url.Values{"csrf": {b.csrf(t)}, "character": {form[0]}, "target": {form[1]}}, true)
			if len(w.soap) != 0 {
				t.Errorf("sent %v", w.soap)
			}
			if !strings.Contains(r.body, `toast ko`) {
				t.Errorf("no failure shown")
			}
		})
	}
}

func TestACopyWithoutTheServerCommandSaysSo(t *testing.T) {
	w, b := copyWorld(t)
	w.soapAnswer = func(string) (string, error) { return "", soapError("There is no such subcommand") }
	r := b.post(pathCopy, url.Values{
		"csrf": {b.csrf(t)}, "character": {"wow-forever-live/world-normal/4"}, "target": {"wow-forever-ptr/world-normal"},
	}, true)
	if !strings.Contains(r.body, "Not copied: There is no such subcommand") || len(w.soap) != 1 {
		t.Errorf("sent %v page %s", w.soap, r.body)
	}
	if w.lastText("result") != "failed" {
		t.Errorf("audit %v", w.last())
	}
}

func TestACopyNeedsTheSessionsToken(t *testing.T) {
	w, b := copyWorld(t)
	r := b.post(pathCopy, url.Values{
		"csrf": {"wrong"}, "character": {"wow-forever-live/world-normal/4"}, "target": {"wow-forever-ptr/world-normal"},
	}, false)
	if r.code != http.StatusSeeOther || len(w.soap) != 0 {
		t.Errorf("code %d sent %v", r.code, w.soap)
	}
}

func uploadDump(t *testing.T, b *browser, csrf, target string, dump []byte) answer {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	for k, v := range map[string]string{"csrf": csrf, "target": target} {
		if err := mw.WriteField(k, v); err != nil {
			t.Fatal(err)
		}
	}
	if dump != nil {
		fw, err := mw.CreateFormFile("dump", "Thrall.pdump")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := fw.Write(dump); err != nil {
			t.Fatal(err)
		}
	}
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}
	a := b.send(http.MethodPost, "/copy/import", &buf, mw.FormDataContentType(), nil)
	if a.code == http.StatusSeeOther {
		return b.get(a.header.Get("Location"), true)
	}
	return a
}

func TestAnUploadedDumpIsImportedIntoTheFirstGameAccount(t *testing.T) {
	w, b := copyWorld(t)
	r := uploadDump(t, b, b.csrf(t), "wow-forever-ptr/world-normal", []byte(testDump))
	if !strings.Contains(r.body, "The character is copied to PTR.") {
		t.Errorf("page %s", r.body)
	}
	want := soapCall{"pdump import " + base64.StdEncoding.EncodeToString([]byte(testDump)) + " 2", ptrURL}
	if len(w.soap) != 1 || w.soap[0] != want {
		t.Errorf("sent %v", w.soap)
	}
	if w.lastText("action") != "import character" || w.lastText("result") != "ok" {
		t.Errorf("audit %v", w.last())
	}
}

func TestAnUploadIsRefused(t *testing.T) {
	for name, c := range map[string]struct {
		target string
		dump   []byte
	}{
		"into live":  {"wow-forever-live/world-normal", []byte(testDump)},
		"no file":    {"wow-forever-ptr/world-normal", nil},
		"empty":      {"wow-forever-ptr/world-normal", []byte{}},
		"not text":   {"wow-forever-ptr/world-normal", []byte{0xff, 0xfe}},
		"too big":    {"wow-forever-ptr/world-normal", bytes.Repeat([]byte("a"), maxDump+1)},
		"no target":  {"", []byte(testDump)},
		"other ptr":  {"other-ptr/world-normal", []byte(testDump)},
		"bad realm":  {"wow-forever-ptr/bnetserver", []byte(testDump)},
		"no realm /": {"wow-forever-ptr", []byte(testDump)},
	} {
		t.Run(name, func(t *testing.T) {
			w, b := copyWorld(t)
			r := uploadDump(t, b, b.csrf(t), c.target, c.dump)
			if len(w.soap) != 0 || !strings.Contains(r.body, "toast ko") {
				t.Errorf("sent %v", w.soap)
			}
		})
	}
}

func TestTheCopyPageWithoutTheDatabase(t *testing.T) {
	w, b := copyWorld(t)
	b.get("/", true)
	w.mu.Lock()
	w.dbDown = errors.New("down")
	w.mu.Unlock()
	r := b.get(pathCopy, true)
	if r.code != http.StatusOK || !strings.Contains(r.body, "reached.") || strings.Contains(r.body, "Thrall") {
		t.Errorf("code %d body %s", r.code, r.body)
	}
}
