// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: GPL-2.0-or-later

package site

import (
	"context"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/closer"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/py"
)

// Copy character: an administrator's own character, from a live realm to a test realm (the PTR, or the LTR).
//
// The world servers move it themselves (ForeverCore's .pdump export and .pdump import), so each makes its own GUIDs
// while it runs. The PTR shares the live login, so the character goes to the same game account there. The LTR has a
// login and databases of its own, out of this page's reach: its character is downloaded here as a dump file, then
// imported on the admin page that manages the LTR, into the account signed in there.

const (
	pageCopy = "copy"
	pathCopy = "/copy"
	// targetDownload is the copy's target that downloads the dump instead (for the LTR).
	targetDownload = "download"
	// maxDump bounds an uploaded dump; a character with full bags and bank is a few hundred kilobytes.
	maxDump = 8 << 20
)

var (
	// a character's name, as the server allows it: letters only
	characterNameRE = regexp.MustCompile(`^\p{L}{2,12}\z`)
	exportLine      = regexp.MustCompile(`(?m)^PDUMP ([A-Za-z0-9+/=]+)\r?$`)
)

// classNames are the classes' names, by id.
var classNames = map[int64]string{
	1: "Warrior", 2: "Paladin", 3: "Hunter", 4: "Rogue", 5: "Priest", 6: "Death Knight", 7: "Shaman", 8: "Mage",
	9: "Warlock", 10: "Monk", 11: "Druid", 12: "Demon Hunter", 13: "Evoker",
}

// charactersDBName is whether name can be a characters database's, written into a query between backquotes.
func charactersDBName(name string) bool { return charactersDB.MatchString(name) }

// testRealm is whether a realm group is a test one (the PTR or the LTR), the only ones a copy writes into.
func testRealm(group string) bool {
	return strings.HasSuffix(group, "-ptr") || strings.HasSuffix(group, "-ltr")
}

// copyRow is one of the administrator's characters on a live realm.
type copyRow struct {
	Name, Class, Realm, Key string
	Level                   int64
	Online                  bool
}

// gameAccountIDs is the ids of the session's game accounts on this login, lowest first.
func (a *AdminSite) gameAccountIDs(ctx context.Context, s *adminSession) ([]int64, error) {
	games, _, err := a.Kube.GameAccounts(ctx, s.bnetID)
	if err != nil {
		return nil, err
	}
	ids := make([]int64, 0, len(games))
	for _, g := range games {
		if v, ok := g.Get("id"); ok {
			ids = append(ids, intOf(v))
		}
	}
	return ids, nil
}

// ownCharacters is the characters of the given game accounts on one realm, by name. guid, when not 0, keeps that one
// alone.
func (a *AdminSite) ownCharacters(
	ctx context.Context,
	rl *realmInfo,
	ids []int64,
	guid int64,
) ([]copyRow, []int64, error) {
	return charactersOf(ctx, a.DB, rl.CharactersDB, rl.Realm, rl.Group+"/"+rl.Name+"/", ids, guid)
}

// charactersOf is the characters of the given game accounts in one characters database, by name, and each one's
// game account; each row's Key is keyPrefix and its GUID. guid, when not 0, keeps that one alone.
func charactersOf(
	ctx context.Context,
	db *sql.DB,
	charactersDB, realm, keyPrefix string,
	ids []int64,
	guid int64,
) ([]copyRow, []int64, error) {
	if len(ids) == 0 || !charactersDBName(charactersDB) {
		return nil, nil, nil
	}
	marks := strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")
	args := make([]any, 0, len(ids)+1)
	for _, id := range ids {
		args = append(args, id)
	}
	query := "SELECT guid, name, class, level, online, account FROM `" + charactersDB +
		"`.characters WHERE account IN (" + marks + ")"
	if guid != 0 {
		query += " AND guid = ?"
		args = append(args, guid)
	}
	rows, err := db.QueryContext(ctx, query+" ORDER BY name", args...)
	if err != nil {
		return nil, nil, err
	}
	defer func() { closer.Check(rows.Close()) }()
	var out []copyRow
	var accounts []int64
	for rows.Next() {
		var g, class, level, online, account int64
		var name any
		if err := rows.Scan(&g, &name, &class, &level, &online, &account); err != nil {
			return nil, nil, err
		}
		out = append(out, copyRow{
			Name: columnText(name), Class: classNames[class], Level: level, Online: online != 0, Realm: realm,
			Key: keyPrefix + strconv.FormatInt(g, 10),
		})
		accounts = append(accounts, account)
	}
	return out, accounts, rows.Err()
}

func (a *AdminSite) copyPage(w http.ResponseWriter, r *http.Request, _ []string) {
	s := a.signedIn(r, false)
	if s == nil {
		seeOther(w, "/sign-in")
		return
	}
	all, err := a.realms(r.Context())
	if err != nil {
		a.fail(w, pageCopy, err)
		return
	}
	known := true
	var chars []copyRow
	var targets []*realmInfo
	ids, err := a.gameAccountIDs(r.Context(), s)
	if err != nil {
		known = false
	}
	for _, rl := range all {
		if testRealm(rl.Group) {
			targets = append(targets, rl)
			continue
		}
		if !known {
			continue
		}
		found, _, err := a.ownCharacters(r.Context(), rl, ids, 0)
		if err != nil {
			known = false
			continue
		}
		chars = append(chars, found...)
	}
	a.view(w, pageCopy, s, &adminPage{Copyable: chars, Realms: targets, AccountsKnown: known})
}

// findRealm is the realm of group and name among all, or nil.
func findRealm(all []*realmInfo, group, name string) *realmInfo {
	for _, rl := range all {
		if rl.Group == group && rl.Name == name {
			return rl
		}
	}
	return nil
}

// exportCharacter is the character's dump, from its world server.
func (a *AdminSite) exportCharacter(ctx context.Context, rl *realmInfo, name string) ([]byte, error) {
	return exportDump(func(command string) (string, error) { return a.tell(ctx, rl.Group, rl.Name, command) }, name)
}

// exportDump is a character's dump, from the world server that tell runs commands on.
func exportDump(tell func(command string) (string, error), name string) ([]byte, error) {
	out, err := tell("pdump export " + name)
	if err != nil {
		return nil, err
	}
	m := exportLine.FindStringSubmatch(out)
	if m == nil {
		return nil, &soapFailedError{"the world server gave no dump: it needs a server release with .pdump export"}
	}
	dump, err := base64.StdEncoding.DecodeString(m[1])
	if err != nil {
		return nil, &soapFailedError{"the world server's dump is not base64"}
	}
	return dump, nil
}

// importCharacter loads a dump into a game account on a test realm's world server.
func (a *AdminSite) importCharacter(ctx context.Context, rl *realmInfo, dump []byte, account int64) (string, error) {
	return a.tell(ctx, rl.Group, rl.Name, importCommand(dump, account))
}

// importCommand is the console command that loads dump into a game account.
func importCommand(dump []byte, account int64) string {
	return "pdump import " + base64.StdEncoding.EncodeToString(dump) + " " + strconv.FormatInt(account, 10)
}

func (a *AdminSite) copyCharacter(w http.ResponseWriter, r *http.Request, _ []string) {
	f := form(r)
	s := a.acting(r, f["csrf"])
	if s == nil {
		toSignIn(w)
		return
	}
	parts := strings.Split(f["character"], "/")
	guid, err := strconv.ParseInt(parts[len(parts)-1], 10, 64)
	if len(parts) != 3 || err != nil || guid <= 0 || testRealm(parts[0]) || !a.validRealm(parts[0], parts[1]) {
		a.back(w, s, "", "Choose one of your characters.", pathCopy)
		return
	}
	target := f["target"]
	tGroup, tName, _ := strings.Cut(target, "/")
	if target != targetDownload && (!testRealm(tGroup) || !a.validRealm(tGroup, tName)) {
		a.back(w, s, "", "Choose a PTR realm, or the download for the LTR.", pathCopy)
		return
	}
	ctx := r.Context()
	all, err := a.realms(ctx)
	if err != nil {
		a.fail(w, pageCopy, err)
		return
	}
	source, dest := findRealm(all, parts[0], parts[1]), findRealm(all, tGroup, tName)
	if source == nil || (target != targetDownload && dest == nil) {
		a.back(w, s, "", "No such realm.", pathCopy)
		return
	}
	ids, err := a.gameAccountIDs(ctx, s)
	if err != nil {
		a.fail(w, pageCopy, err)
		return
	}
	found, accounts, err := a.ownCharacters(ctx, source, ids, guid)
	if err != nil {
		a.fail(w, pageCopy, err)
		return
	}
	if len(found) != 1 || !characterNameRE.MatchString(found[0].Name) {
		a.back(w, s, "", "Choose one of your characters.", pathCopy)
		return
	}
	c, what := found[0], found[0].Name+" ("+source.Realm+")"
	if c.Online {
		a.audit(s.email, "copy character", what, "refused", "reason", "online")
		a.back(w, s, "", c.Name+" is online: log out first, so the copy has everything.", pathCopy)
		return
	}
	dump, err := a.exportCharacter(ctx, source, c.Name)
	if err != nil {
		a.audit(s.email, "copy character", what, "failed", "reason", err.Error())
		a.back(w, s, "", "Not copied: "+err.Error(), pathCopy)
		return
	}
	if target == targetDownload {
		a.audit(s.email, "copy character", what, "ok", "to", targetDownload)
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment",
			map[string]string{"filename": c.Name + ".pdump"}))
		body(w, http.StatusOK, "", dump)
		return
	}
	out, err := a.importCharacter(ctx, dest, dump, accounts[0])
	if err != nil {
		a.audit(s.email, "copy character", what, "failed", "to", target, "reason", err.Error())
		a.back(w, s, "", "Not copied: "+err.Error(), pathCopy)
		return
	}
	a.audit(s.email, "copy character", what, "ok", "to", target)
	a.back(w, s, copiedMessage(c.Name, dest.Realm, out), "", pathCopy)
}

// copiedMessage is what a copy says it did.
func copiedMessage(name, realm, out string) string {
	msg := name + " is copied to " + realm + "."
	if out = py.Strip(out); out != "" {
		msg += " The server said: " + out
	}
	return msg + " If the name was taken there, the game asks for a new one at login."
}

// uploadedDump is a multipart form's fields and its "dump" file, the file at most maxDump bytes.
func uploadedDump(r *http.Request) (map[string]string, []byte, error) {
	mediaType, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "multipart/form-data" {
		return nil, nil, errors.New("not a file upload")
	}
	fields := map[string]string{}
	var dump []byte
	mr := multipart.NewReader(io.LimitReader(r.Body, maxDump+maxForm), params["boundary"])
	for {
		part, err := mr.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, nil, err
		}
		data, err := io.ReadAll(io.LimitReader(part, maxDump+1))
		if err != nil {
			return nil, nil, err
		}
		switch {
		case part.FormName() == "dump":
			dump = data
		case part.FileName() == "":
			fields[part.FormName()] = strings.ToValidUTF8(string(data), "\ufffd")
		}
	}
	return fields, dump, nil
}

func (a *AdminSite) importDump(w http.ResponseWriter, r *http.Request, _ []string) {
	f, dump, upErr := uploadedDump(r)
	s := a.acting(r, f["csrf"])
	if s == nil {
		toSignIn(w)
		return
	}
	target := f["target"]
	tGroup, tName, _ := strings.Cut(target, "/")
	if !testRealm(tGroup) || !a.validRealm(tGroup, tName) {
		a.back(w, s, "", "Choose a test realm.", pathCopy)
		return
	}
	if upErr != nil || len(dump) == 0 || len(dump) > maxDump || !utf8.Valid(dump) {
		a.back(w, s, "", fmt.Sprintf("Choose a .pdump file of up to %d MB.", maxDump>>20), pathCopy)
		return
	}
	ctx := r.Context()
	all, err := a.realms(ctx)
	if err != nil {
		a.fail(w, pageCopy, err)
		return
	}
	dest := findRealm(all, tGroup, tName)
	if dest == nil {
		a.back(w, s, "", "No such realm.", pathCopy)
		return
	}
	ids, err := a.gameAccountIDs(ctx, s)
	if err != nil {
		a.fail(w, pageCopy, err)
		return
	}
	if len(ids) == 0 {
		a.back(w, s, "", "Your account has no game account on this login.", pathCopy)
		return
	}
	out, err := a.importCharacter(ctx, dest, dump, ids[0])
	if err != nil {
		a.audit(s.email, "import character", dest.Realm, "failed", "reason", err.Error())
		a.back(w, s, "", "Not imported: "+err.Error(), pathCopy)
		return
	}
	a.audit(s.email, "import character", dest.Realm, "ok")
	a.back(w, s, copiedMessage("The character", dest.Realm, out), "", pathCopy)
}
