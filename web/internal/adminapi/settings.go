// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: GPL-2.0-or-later

package adminapi

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"math"
	"math/big"
	"net/http"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/logsafe"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/py"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/pyjson"
)

// Server settings (GET/PUT /api/admin/settings): a fixed whitelist, each kept in one of the two ConfigMaps of the
// ForeverCore server:
//
//   - forever-env ("env"): environment of worldserver, bnetserver and the bot-bridge sidecar; the entrypoint turns it
//     into the generated configs on every start. Values are strings ("1"/"0" for booleans).
//   - overrides, key worldserver.conf ("override"): "Key = Value" lines the entrypoint applies last, so they win over
//     every other file. Only the lines of whitelisted keys are ever rewritten; comments and every other line stay.
//
// Nothing restarts here: a change takes effect when the component restarts (POST /api/admin/server), and the answer
// says which components that is.

const (
	overridesKey = "worldserver.conf"
	// patchAttempts: a 409 from the API means someone else changed the ConfigMap between our read and our patch.
	patchAttempts  = 3
	modelKey       = "BOT_BRIDGE_MODEL"
	typeBool       = "bool"
	typeInt        = "int"
	typeFloat      = "float"
	groupBots      = "bots"
	groupRealm     = "realm"
	badFormat      = "bad_format"
	sourceEnv      = "env"
	sourceOverride = "override"
)

// Setting is one setting the API may read and write.
type Setting struct {
	Default any // bool, int, float64 or string
	Min     any // nil, int or float64
	Max     any
	Key     string
	Group   string
	Label   string
	Type    string // bool | int | float | string | builds
	Source  string // env | override
	Restart string // worldserver | bnetserver | all
	// Required (env only): a key whose absence breaks a component; null writes Default instead of removing it.
	Required bool
}

func (s *Setting) describe(value any) *pyjson.Object {
	return pyjson.Obj("key", s.Key, "label_key", s.Label, "type", s.Type, "value", value, "default", s.Default,
		"min", s.Min, "max", s.Max, "restart", s.Restart, "source", s.Source)
}

func bot(key, label, typ string, def, lo, hi any) *Setting {
	return &Setting{
		Key: key, Group: groupBots, Label: "settings.bots." + label, Type: typ, Source: sourceOverride,
		Restart: worldserver, Default: def, Min: lo, Max: hi,
	}
}

func rate(key, label string) *Setting {
	// core default 1 (World.cpp / worldserver.conf.dist)
	return &Setting{
		Key: key, Group: "rates", Label: "settings.rates." + label, Type: typeFloat, Source: sourceOverride,
		Restart: worldserver, Default: 1.0, Min: 0.1, Max: 20.0,
	}
}

// Settings are the whitelist, in the order the API lists them. Defaults are what the server uses when nothing is set:
// the forever-bots image's zz-forever-bots.conf, worldserver.conf.dist, and the entrypoint's ${VAR:-...}.
var Settings = []*Setting{
	bot("Playerbot.World.Enable", "enable", typeBool, true, nil, nil),
	bot("Playerbot.World.MaxBots", "maxBots", typeInt, 220, 0, 3000),
	bot("Playerbot.World.BotsPerPlayer", "botsPerPlayer", typeInt, 160, 0, 3000),
	bot("Playerbot.World.CityBots", "cityBots", typeInt, 160, 0, 3000),
	bot("Playerbot.World.ZoneBots", "zoneBots", typeInt, 60, 0, 3000),
	bot("Playerbot.World.CitySpawnPerTick", "citySpawnPerTick", typeInt, 0, 0, 50),
	bot("AuctionHouseBot.Seller.Enabled", "auctionSeller", typeBool, true, nil, nil),
	{
		Key: "BOT_BRIDGE", Group: groupBots, Label: "settings.bots.botChat", Type: typeBool, Source: sourceEnv,
		Restart: worldserver, Default: false,
	},
	{
		Key: "BOT_SWEARING", Group: groupBots, Label: "settings.bots.swearing", Type: typeBool, Source: sourceEnv,
		Restart: worldserver, Default: false,
	},
	// the sidecar's args are "--model $(BOT_BRIDGE_MODEL)": without the variable it would get that text literally
	{
		Key: modelKey, Group: groupBots, Label: "settings.bots.chatModel", Type: "string", Source: sourceEnv,
		Restart: worldserver, Default: "forevercore-bots", Min: 1, Max: 128, Required: true,
	},
	rate("Rate.XP.Kill", "xpKill"),
	rate("Rate.XP.Quest", "xpQuest"),
	rate("Rate.XP.Explore", "xpExplore"),
	rate("Rate.Drop.Money", "dropMoney"),
	rate("Rate.Reputation.Gain", "reputation"),
	{
		Key: "REALM_NAME", Group: groupRealm, Label: "settings.realm.realmName", Type: "string", Source: sourceEnv,
		Restart: everything, Default: "Forever", Min: 1, Max: 32,
	},
	{
		Key: "CLIENT_BUILD", Group: groupRealm, Label: "settings.realm.clientBuilds", Type: "builds", Source: sourceEnv,
		Restart: everything, Default: "",
	},
	{
		Key: "MMAP_PATHFINDING", Group: groupRealm, Label: "settings.realm.pathfinding", Type: typeBool, Source: sourceEnv,
		Restart: worldserver, Default: false,
	},
}

// ByKey is the settings by key.
var ByKey = func() map[string]*Setting {
	m := map[string]*Setting{}
	for _, s := range Settings {
		m[s.Key] = s
	}
	return m
}()

var groups = []string{groupBots, "rates", groupRealm}

var (
	// the realm name goes into a MySQL string with only ' doubled, so a backslash would escape; no control characters
	realmNameRE = regexp.MustCompile(`^[^\\\x00-\x1f\x7f]+\z`)
	modelRE     = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/@+-]*\z`)
	// Python's \d is any Unicode decimal digit
	buildsRE = regexp.MustCompile(`^(\p{Nd}{1,9}(,\p{Nd}{1,9})*)?\z`)
	spaces   = regexp.MustCompile(`[` + py.SpaceClass + `]+`)
	// "Key = Value" (comments and blank lines are not); the entrypoint trims both sides the same way
	lineRE = regexp.MustCompile(`^[` + py.SpaceClass + `]*([^#` + py.SpaceClass + `=][^=]*?)[` + py.SpaceClass +
		`]*=(.*)\z`)
)

// invalid is a value refused: its key and why.
type invalid struct{ key, reason string }

// parse is the typed value of what is stored (bool, *big.Int, float64 or string), or nil when nothing, or nothing
// readable, is stored.
func parse(s *Setting, text *string) any {
	if text == nil {
		return nil
	}
	t := py.Strip(*text)
	switch s.Type {
	case typeBool:
		switch strings.ToLower(t) {
		case "1", "true", "yes":
			return true
		case "0", "false", "no":
			return false
		}
		return nil
	case typeInt:
		n, ok := py.Int(t)
		if !ok {
			return nil
		}
		return n
	case typeFloat:
		f, ok := py.Float(t)
		if !ok || math.IsInf(f, 0) || math.IsNaN(f) {
			return nil
		}
		return f
	}
	return t
}

// same is Python's == of two parsed values.
func same(a, b any) bool {
	switch x := a.(type) {
	case nil:
		return b == nil
	case bool:
		y, ok := b.(bool)
		return ok && x == y
	case *big.Int:
		y, ok := b.(*big.Int)
		return ok && x.Cmp(y) == 0
	case float64:
		y, ok := b.(float64)
		return ok && x == y
	case string:
		y, ok := b.(string)
		return ok && x == y
	}
	return false
}

// below is a < limit, for a JSON number a and an int or float64 limit, compared exactly as Python does.
func cmpNumber(v, limit any) int {
	var l *big.Float
	switch t := limit.(type) {
	case int:
		l = new(big.Float).SetInt64(int64(t))
	case float64:
		l = new(big.Float).SetFloat64(t)
	}
	var x *big.Float
	switch t := v.(type) {
	case json.Number:
		if pyjson.IsInt(t) {
			n, _ := new(big.Int).SetString(string(t), 10)
			x = new(big.Float).SetInt(n)
		} else {
			f := floatOf(t)
			x = new(big.Float).SetFloat64(f)
		}
	case float64:
		x = new(big.Float).SetFloat64(t)
	}
	return x.Cmp(l)
}

// validate is the text to store for a JSON value, or why it is refused.
func validate(s *Setting, value any) (string, *invalid) {
	key := s.Key
	switch s.Type {
	case typeBool:
		b, ok := value.(bool)
		if !ok {
			return "", &invalid{key, "not_bool"}
		}
		if b {
			return "1", nil
		}
		return "0", nil
	case typeInt, typeFloat:
		num, isNum := value.(json.Number)
		f, isFloat := value.(float64) // NaN and the infinities
		if !isNum && !isFloat {
			return "", &invalid{key, "not_" + s.Type}
		}
		isInteger := isNum && pyjson.IsInt(num)
		if s.Type == typeInt && !isInteger {
			return "", &invalid{key, "not_int"}
		}
		if isNum && !isInteger {
			f = floatOf(num) // past float64: an infinity, as float() gives
		}
		if !isInteger && (math.IsInf(f, 0) || math.IsNaN(f)) {
			return "", &invalid{key, "not_float"}
		}
		if !isInteger {
			value = f
		}
		if s.Min != nil && cmpNumber(value, s.Min) < 0 || s.Max != nil && cmpNumber(value, s.Max) > 0 {
			return "", &invalid{key, "out_of_range"}
		}
		if s.Type == typeInt {
			n, _ := new(big.Int).SetString(string(num), 10)
			return n.String(), nil
		}
		if isInteger {
			f = floatOf(num)
		}
		return strconv.FormatFloat(f, 'g', 6, 64), nil // Python's "g" format: 6 significant digits
	}
	text, ok := value.(string)
	if !ok {
		return "", &invalid{key, "not_string"}
	}
	if s.Type == "builds" {
		compact := spaces.ReplaceAllString(text, "")
		if !buildsRE.MatchString(compact) {
			return "", &invalid{key, badFormat}
		}
		for b := range strings.SplitSeq(compact, ",") {
			if n, ok := py.Int(b); b != "" && ok && n.Sign() == 0 {
				return "", &invalid{key, badFormat}
			}
		}
		return compact, nil
	}
	if n := utf8.RuneCountInString(text); n < pyjson.As[int](s.Min) || n > pyjson.As[int](s.Max) {
		return "", &invalid{key, "bad_length"}
	}
	if text != py.Strip(text) {
		return "", &invalid{key, badFormat}
	}
	if key == "REALM_NAME" && !realmNameRE.MatchString(text) || key == modelKey && !modelRE.MatchString(text) {
		return "", &invalid{key, badFormat}
	}
	return text, nil
}

// splitLinesKeep is Python's str.splitlines(keepends=True).
func splitLinesKeep(s string) []string {
	var lines []string
	start := 0
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		switch r {
		case '\n', '\r', '\v', '\f', 0x1c, 0x1d, 0x1e, 0x85, 0x2028, 0x2029:
			if r == '\r' && i+1 < len(s) && s[i+1] == '\n' {
				size++
			}
			lines = append(lines, s[start:i+size])
			start = i + size
		}
		i += size
	}
	if start < len(s) {
		lines = append(lines, s[start:])
	}
	return lines
}

// overrideValues is key -> raw value of the "Key = Value" lines; the last line of a key wins, as when the
// entrypoint applies them.
func overrideValues(text string) map[string]string {
	found := map[string]string{}
	for _, line := range py.SplitLines(text) {
		if m := lineRE.FindStringSubmatch(strings.TrimRight(line, "\r")); m != nil {
			found[m[1]] = py.Strip(m[2])
		}
	}
	return found
}

// change is one key's new value; remove deletes its line.
type change struct {
	key, value string
	remove     bool
}

// editOverrides is text with each changed key's line replaced (the first one; later duplicates dropped), removed or
// appended. Every other line, comments included, is kept byte for byte.
func editOverrides(text string, changes []change) string {
	byKey := map[string]change{}
	for _, c := range changes {
		byKey[c.key] = c
	}
	var out []string
	done := map[string]bool{}
	for _, line := range splitLinesKeep(text) {
		body := strings.TrimRight(line, "\r\n")
		m := lineRE.FindStringSubmatch(body)
		c, changed := change{}, false
		if m != nil {
			c, changed = byKey[m[1]]
		}
		if !changed {
			out = append(out, line)
			continue
		}
		if !c.remove && !done[c.key] {
			end := line[len(body):]
			if end == "" {
				end = "\n"
			}
			out = append(out, c.key+" = "+c.value+end)
		}
		done[c.key] = true
	}
	var added []string
	for _, c := range changes {
		if !c.remove && !done[c.key] {
			added = append(added, c.key+" = "+c.value+"\n")
		}
	}
	if len(added) > 0 && len(out) > 0 && !strings.HasSuffix(out[len(out)-1], "\n") {
		out[len(out)-1] += "\n"
	}
	return strings.Join(append(out, added...), "")
}

func (a *API) configMapPath(name string) string {
	// the settings are the realm's: its forever-env and overrides
	return "/api/v1/namespaces/" + a.realmNamespace() + "/configmaps/" + name
}

// data is cm.get('data') or {}.
func data(cm any) *pyjson.Object {
	d := pyjson.As[*pyjson.Object](pyjson.Get(cm, "data"))
	if d == nil {
		return pyjson.NewObject()
	}
	return d
}

// lookup is d.get(key) of a ConfigMap's data: the text, or nil.
func lookup(d *pyjson.Object, key string) *string {
	v, ok := d.Get(key)
	if !ok || v == nil {
		return nil
	}
	s := pyjson.Str(v)
	return &s
}

func storedValues(envCM, overridesCM any) map[string]*string {
	env := data(envCM)
	over := overrideValues(pyjson.Text(pyjson.Get(data(overridesCM), overridesKey)))
	out := map[string]*string{}
	for _, s := range Settings {
		if s.Source == sourceEnv {
			out[s.Key] = lookup(env, s.Key)
		} else if v, ok := over[s.Key]; ok {
			out[s.Key] = &v
		}
	}
	return out
}

func describeAll(stored map[string]*string) []any {
	out := make([]any, 0, len(groups))
	for _, g := range groups {
		var list []any
		for _, s := range Settings {
			if s.Group != g {
				continue
			}
			var value any
			if stored != nil {
				value = parse(s, stored[s.Key])
			}
			list = append(list, s.describe(value))
		}
		out = append(out, pyjson.Obj("id", g, "settings", list))
	}
	return out
}

func (a *API) readConfigMaps(ctx context.Context) (envCM, overridesCM any, err error) {
	if envCM, err = a.kube(ctx, http.MethodGet, a.configMapPath(a.cfg.RealmEnvConfigMap), nil, nil); err != nil {
		return nil, nil, err
	}
	overridesCM, err = a.kube(ctx, http.MethodGet, a.configMapPath(a.cfg.RealmOverridesConfigMap), nil, nil)
	return envCM, overridesCM, err
}

// patchConfigMap merge-patches ConfigMap name with build(current), guarded by its resourceVersion; it reads again and
// rebuilds when someone else changed it in between (409). It returns the keys actually written.
func (a *API) patchConfigMap(ctx context.Context, name string, current any,
	build func(cm any) (*pyjson.Object, []string),
) ([]string, error) {
	for attempt := range patchAttempts {
		if attempt > 0 {
			var err error
			if current, err = a.kube(ctx, http.MethodGet, a.configMapPath(name), nil, nil); err != nil {
				return nil, err
			}
		}
		d, keys := build(current)
		if d.Len() == 0 {
			return nil, nil
		}
		body := pyjson.Obj("data", d)
		if version := get(current, "metadata", "resourceVersion"); pyjson.Truthy(version) {
			body = pyjson.Obj("metadata", pyjson.Obj("resourceVersion", version), "data", d)
		}
		_, err := a.kube(ctx, http.MethodPatch, a.configMapPath(name), body, nil)
		if err == nil {
			return keys, nil
		}
		if status, ok := kubeStatus(err); !ok || status != http.StatusConflict || attempt == patchAttempts-1 {
			return nil, err
		}
	}
	return nil, nil
}

// orchestratorError is the 502 of a failed Kubernetes call, or the call's own error when it was not one (a 500).
func orchestratorError(err error, what string) error {
	if _, ok := kubeStatus(err); !ok {
		return err
	}
	slog.Warn(what, "error", logsafe.Clean(err.Error()))
	return fail(http.StatusBadGateway, "orchestrator_error")
}

// GetSettings is GET /api/admin/settings.
func (a *API) GetSettings(r *http.Request) (int, any, error) {
	if _, err := a.Authenticate(r); err != nil {
		return 0, nil, err
	}
	if !inCluster() {
		return http.StatusOK, pyjson.Obj("orchestrator", "none", "groups", describeAll(nil)), nil
	}
	envCM, overridesCM, err := a.readConfigMaps(r.Context())
	if err != nil {
		return 0, nil, orchestratorError(err, "settings: reading the ConfigMaps failed")
	}
	return http.StatusOK, pyjson.Obj("orchestrator", "kubernetes",
		"groups", describeAll(storedValues(envCM, overridesCM))), nil
}

// wanted is a key and the text to store, nil to remove it.
type wanted struct {
	value *string
	key   string
}

// PutSettings is PUT /api/admin/settings: {"values": {key: value or null}}. Every value is checked before anything
// is written; the answer names the components to restart.
func (a *API) PutSettings(r *http.Request) (int, any, error) {
	who, err := a.Authenticate(r)
	if err != nil {
		return 0, nil, err
	}
	body, err := jsonBody(r)
	if err != nil {
		return 0, nil, err
	}
	values, ok := pyjson.Get(body, "values").(*pyjson.Object)
	if !ok {
		return 0, nil, fail(http.StatusBadRequest, "bad_request")
	}
	var want []wanted
	wantedOf := map[string]*string{}
	for _, key := range values.Keys() {
		value, _ := values.Get(key)
		s := ByKey[key]
		if s == nil {
			return 0, nil, fail(http.StatusBadRequest, "invalid_setting", "key", key, "reason", "unknown_key")
		}
		var text *string
		switch {
		case value == nil && s.Required:
			d := pyjson.Str(s.Default)
			text = &d
		case value != nil:
			v, bad := validate(s, value)
			if bad != nil {
				return 0, nil, fail(http.StatusBadRequest, "invalid_setting", "key", bad.key, "reason", bad.reason)
			}
			text = &v
		}
		want = append(want, wanted{key: key, value: text})
		wantedOf[key] = text
	}
	if !inCluster() {
		return 0, nil, fail(http.StatusNotImplemented, "not_supported")
	}
	ctx := r.Context()
	envCM, overridesCM, err := a.readConfigMaps(ctx)
	if err != nil {
		return 0, nil, orchestratorError(err, "admin "+who.String()+": settings: reading the ConfigMaps failed")
	}

	// a new chat model must be one the in-cluster Ollama has (not checked when it does not answer)
	if merr := a.checkModel(ctx, data(envCM), wantedOf[modelKey]); merr != nil {
		return 0, nil, merr
	}

	envPatch := func(cm any) (*pyjson.Object, []string) {
		env := data(cm)
		d := pyjson.NewObject()
		for _, w := range want {
			if ByKey[w.key].Source != sourceEnv {
				continue
			}
			if cur := lookup(env, w.key); !samePtr(cur, w.value) {
				if w.value == nil {
					d.Set(w.key, nil)
				} else {
					d.Set(w.key, *w.value)
				}
			}
		}
		keys := d.Keys()
		return d, keys
	}
	overridesPatch := func(cm any) (*pyjson.Object, []string) {
		text := pyjson.Text(pyjson.Get(data(cm), overridesKey))
		stored := overrideValues(text)
		var todo []change
		var keys []string
		for _, w := range want {
			s := ByKey[w.key]
			if s.Source != sourceOverride {
				continue
			}
			cur, has := stored[w.key]
			var differs bool
			if w.value != nil {
				var curPtr *string
				if has {
					curPtr = &cur
				}
				differs = !same(parse(s, curPtr), parse(s, w.value))
			} else {
				differs = has
			}
			if differs {
				c := change{key: w.key, remove: w.value == nil}
				if w.value != nil {
					c.value = *w.value
				}
				todo = append(todo, c)
				keys = append(keys, w.key)
			}
		}
		updated := editOverrides(text, todo)
		if len(todo) == 0 || updated == text {
			return pyjson.NewObject(), keys
		}
		return pyjson.Obj(overridesKey, updated), keys
	}

	changed, err := a.patchConfigMap(ctx, a.cfg.RealmEnvConfigMap, envCM, envPatch)
	if err == nil {
		var more []string
		more, err = a.patchConfigMap(ctx, a.cfg.RealmOverridesConfigMap, overridesCM, overridesPatch)
		changed = append(changed, more...)
	}
	if err != nil {
		return 0, nil, orchestratorError(err, "admin "+who.String()+": settings: writing failed")
	}

	restart := map[string]bool{}
	for _, key := range changed {
		if r := ByKey[key].Restart; r == everything {
			restart[worldserver], restart[bnetserver] = true, true
		} else {
			restart[r] = true
		}
	}
	if len(changed) > 0 {
		sorted := slices.Clone(changed)
		sort.Strings(sorted)
		sorted = slices.Compact(sorted)
		parts := make([]string, len(sorted))
		for i, k := range sorted {
			v := "None"
			if p := wantedOf[k]; p != nil {
				v = *p
			}
			parts[i] = k + "=" + v
		}
		slog.Info("admin settings", "admin", logsafe.Clean(who.String()), "set", logsafe.Clean(strings.Join(parts, ", ")))
	}
	list := []any{}
	for _, c := range components {
		if restart[c] {
			list = append(list, c)
		}
	}
	return http.StatusOK, pyjson.Obj("ok", true, "restart", list), nil
}

func samePtr(a, b *string) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

// envMap is a ConfigMap's data as text values.
func envMap(d *pyjson.Object) map[string]string {
	out := map[string]string{}
	for _, k := range d.Keys() {
		if p := lookup(d, k); p != nil {
			out[k] = *p
		}
	}
	return out
}

// floatOf is float() of a JSON number: past float64's range it is an infinity, as in Python.
func floatOf(n json.Number) float64 {
	f, err := strconv.ParseFloat(string(n), 64)
	if err != nil && !errors.Is(err, strconv.ErrRange) {
		return math.NaN()
	}
	return f
}

// checkModel refuses a new chat model the in-cluster Ollama does not have (not checked when it does not answer).
func (a *API) checkModel(ctx context.Context, env *pyjson.Object, model *string) error {
	if model == nil {
		return nil
	}
	if current := lookup(env, modelKey); current != nil && *current == *model {
		return nil
	}
	missing, err := a.modelMissing(ctx, envMap(env), *model)
	if err != nil {
		return err
	}
	if missing {
		return fail(http.StatusBadRequest, "invalid_setting", "key", modelKey, "reason", "model_not_installed")
	}
	return nil
}
