// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: GPL-2.0-or-later

package site

import (
	"encoding/json"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"testing"
)

// Ported from web/tests/test_settings.py: GET/PUT /api/admin/settings against a fake Kubernetes API holding the two
// ConfigMaps.

const (
	cmNS      = "/api/v1/namespaces/forever/configmaps/"
	overrides = "# Fill a capital fast: 10 bots per second while a player is in one (default 2)\n" +
		"Playerbot.World.CitySpawnPerTick = 10\n"
	example = "# Copy to worldserver.conf (same folder)\n# Rate.XP.Kill = 2\n"
)

// liveEnv is forever-env as on the live cluster, trimmed.
func liveEnv() map[string]any {
	return map[string]any{
		"BOT_BRIDGE": "1", "BOT_BRIDGE_MODEL": "forevercore-bots", "BOT_BRIDGE_URL": "http://host.lima.internal:11434/v1",
		"BOT_SWEARING": "0", "CLIENT_BUILD": "71346", "DB_HOST": "mysql", "MMAP_PATHFINDING": "1",
		"REALM_NAME": "Forever", "TZ": "UTC",
	}
}

// configMaps is the Kubernetes API with the Role of k8s/rbac.yaml: get and patch of forever-env and overrides only,
// everything else 403.
type configMaps struct {
	maps map[string]map[string]any
	fakeAPI
	conflicts int
}

func (c *configMaps) data(name string) map[string]any {
	c.mu.Lock()
	defer c.mu.Unlock()
	d, _ := c.maps[name]["data"].(map[string]any)
	return d
}

func newConfigMaps(t *testing.T, w *world) *configMaps {
	t.Helper()
	c := &configMaps{maps: map[string]map[string]any{
		"forever-env": {"metadata": map[string]any{"name": "forever-env", "resourceVersion": "10"}, "data": liveEnv()},
		"overrides": {
			"metadata": map[string]any{"name": "overrides", "resourceVersion": "20"},
			"data":     map[string]any{"worldserver.conf": overrides, "worldserver.conf.example": example},
		},
	}}
	c.answer = func(method, path string, _ map[string]string, body any) *http.Response {
		c.mu.Lock()
		defer c.mu.Unlock()
		name, ok := strings.CutPrefix(path, cmNS)
		cm := c.maps[name]
		if !ok || cm == nil || method != http.MethodGet && method != http.MethodPatch {
			return jsonResp(403, map[string]any{"reason": "Forbidden"})
		}
		meta, _ := cm["metadata"].(map[string]any)
		bump := func() {
			n, _ := strconv.Atoi(meta["resourceVersion"].(string)) //nolint:forcetypeassert // the fake's own
			meta["resourceVersion"] = strconv.Itoa(n + 1)
		}
		if method == http.MethodPatch {
			if c.conflicts > 0 {
				c.conflicts--
				bump()
				return jsonResp(409, map[string]any{"reason": "Conflict"})
			}
			b, _ := body.(map[string]any)
			m, _ := b["metadata"].(map[string]any)
			if want, _ := m["resourceVersion"].(string); want != "" && want != meta["resourceVersion"] {
				return jsonResp(409, map[string]any{"reason": "Conflict"})
			}
			d, _ := cm["data"].(map[string]any)
			patch, _ := b["data"].(map[string]any)
			for k, v := range patch {
				if v == nil {
					delete(d, k)
				} else {
					d[k] = v
				}
			}
			bump()
		}
		raw, _ := json.Marshal(cm)
		return jsonResp(200, string(raw))
	}
	t.Setenv("KUBERNETES_SERVICE_HOST", "10.96.0.1")
	w.s.Admin.KubeHTTP = c.client()
	return c
}

// byKey is the settings of a GET's answer by key.
func byKey(t *testing.T, a answer) map[string]map[string]any {
	t.Helper()
	out := map[string]map[string]any{}
	groups, _ := field(t, a, "groups").([]any)
	for _, g := range groups {
		list, _ := g.(map[string]any)["settings"].([]any)
		for _, s := range list {
			m, _ := s.(map[string]any)
			out[m["key"].(string)] = m //nolint:forcetypeassert // every setting has its key
		}
	}
	return out
}

func putSettings(w *world, values any) answer {
	return w.call(http.MethodPut, "/api/admin/settings", map[string]any{"values": values}, auth(adminToken))
}

func cmPatches(c *configMaps) [][2]any {
	patches := c.patches()
	out := make([][2]any, 0, len(patches))
	for _, p := range patches {
		out = append(out, [2]any{strings.TrimPrefix(p[0].(string), cmNS), p[1]}) //nolint:forcetypeassert // a path
	}
	return out
}

// ---------------- GET ----------------

func TestGetShape(t *testing.T) {
	w := newWorld(t)
	newConfigMaps(t, w)
	a := w.get("/api/admin/settings", auth(adminToken))
	expect(t, a, http.StatusOK, "")
	if field(t, a, "orchestrator") != "kubernetes" {
		t.Errorf("orchestrator %v", field(t, a, "orchestrator"))
	}
	keys := map[string][]string{}
	groups, _ := field(t, a, "groups").([]any)
	order := make([]string, 0, len(groups))
	for _, g := range groups {
		m, _ := g.(map[string]any)
		id, _ := m["id"].(string)
		order = append(order, id)
		list, _ := m["settings"].([]any)
		for _, s := range list {
			keys[id] = append(keys[id], s.(map[string]any)["key"].(string)) //nolint:forcetypeassert // checked below
		}
	}
	if !reflect.DeepEqual(order, []string{"bots", "rates", "realm"}) {
		t.Errorf("groups %v", order)
	}
	want := map[string][]string{
		"bots": {
			"Playerbot.World.Enable", "Playerbot.World.MaxBots", "Playerbot.World.BotsPerPlayer",
			"Playerbot.World.CityBots", "Playerbot.World.ZoneBots", "Playerbot.World.CitySpawnPerTick",
			"AuctionHouseBot.Seller.Enabled", "BOT_BRIDGE", "BOT_SWEARING", "BOT_BRIDGE_MODEL",
		},
		"rates": {"Rate.XP.Kill", "Rate.XP.Quest", "Rate.XP.Explore", "Rate.Drop.Money", "Rate.Reputation.Gain"},
		"realm": {"REALM_NAME", "CLIENT_BUILD", "MMAP_PATHFINDING"},
	}
	if !reflect.DeepEqual(keys, want) {
		t.Errorf("keys %v", keys)
	}
	for _, s := range byKey(t, a) {
		if len(s) != 9 || !strings.HasPrefix(s["label_key"].(string), "settings.") { //nolint:forcetypeassert // shape
			t.Errorf("setting %v", s)
		}
	}
	s := byKey(t, a)
	if !reflect.DeepEqual(s["Playerbot.World.MaxBots"], obj(`{"key": "Playerbot.World.MaxBots",
		"label_key": "settings.bots.maxBots", "type": "int", "value": null, "default": 220, "min": 0, "max": 3000,
		"restart": "worldserver", "source": "override"}`)) {
		t.Errorf("MaxBots %v", s["Playerbot.World.MaxBots"])
	}
	if s["REALM_NAME"]["restart"] != "all" || s["REALM_NAME"]["source"] != "env" {
		t.Errorf("REALM_NAME %v", s["REALM_NAME"])
	}
	// the float settings' numbers are written as Python wrote floats
	if !strings.Contains(a.body, `"default":1.0,"min":0.1,"max":20.0`) {
		t.Errorf("rates as %s", a.body)
	}
}

func TestGetTypedValuesNullWhenUnset(t *testing.T) {
	w := newWorld(t)
	c := newConfigMaps(t, w)
	s := byKey(t, w.get("/api/admin/settings", auth(adminToken)))
	for key, want := range map[string]any{
		"Playerbot.World.CitySpawnPerTick": 10.0, // set in overrides
		"Rate.XP.Kill":                     nil,  // only in a comment of another key: not set
		"BOT_BRIDGE":                       true, "BOT_SWEARING": false, "MMAP_PATHFINDING": true,
		"BOT_BRIDGE_MODEL": "forevercore-bots", "CLIENT_BUILD": "71346", "REALM_NAME": "Forever",
	} {
		if s[key]["value"] != want {
			t.Errorf("%s = %v, want %v", key, s[key]["value"], want)
		}
	}
	c.data("overrides")["worldserver.conf"] = "Rate.XP.Kill = 2.5\nPlayerbot.World.Enable = 0\n"
	delete(c.data("forever-env"), "BOT_BRIDGE")
	s = byKey(t, w.get("/api/admin/settings", auth(adminToken)))
	for key, want := range map[string]any{
		"Rate.XP.Kill": 2.5, "Playerbot.World.Enable": false, "BOT_BRIDGE": nil,
		"Playerbot.World.CitySpawnPerTick": nil,
	} {
		if s[key]["value"] != want {
			t.Errorf("%s = %v, want %v", key, s[key]["value"], want)
		}
	}
	if s["BOT_BRIDGE"]["default"] != false {
		t.Errorf("BOT_BRIDGE default %v", s["BOT_BRIDGE"]["default"])
	}
}

// Stored text is read as Python's int(), float() and the bool words read it.
func TestStoredValuesAreReadAsPythonReadThem(t *testing.T) {
	w := newWorld(t)
	c := newConfigMaps(t, w)
	c.data("overrides")["worldserver.conf"] = "Playerbot.World.MaxBots = 1_000\nPlayerbot.World.ZoneBots =  +7 \n" +
		"Playerbot.World.CityBots = 10.0\nRate.XP.Kill = 1e1\nRate.XP.Quest = inf\nRate.Drop.Money = nan\n" +
		"Playerbot.World.Enable = YES\nAuctionHouseBot.Seller.Enabled = on\nRate.XP.Explore = \u0663.5\n"
	s := byKey(t, w.get("/api/admin/settings", auth(adminToken)))
	for key, want := range map[string]any{
		"Playerbot.World.MaxBots": 1000.0, "Playerbot.World.ZoneBots": 7.0, "Playerbot.World.CityBots": nil,
		"Rate.XP.Kill": 10.0, "Rate.XP.Quest": nil, "Rate.Drop.Money": nil, "Playerbot.World.Enable": true,
		"AuctionHouseBot.Seller.Enabled": nil, "Rate.XP.Explore": 3.5,
	} {
		if s[key]["value"] != want {
			t.Errorf("%s = %v, want %v", key, s[key]["value"], want)
		}
	}
}

func TestGetReadsOnlyTheTwoConfigMaps(t *testing.T) {
	w := newWorld(t)
	c := newConfigMaps(t, w)
	w.get("/api/admin/settings", auth(adminToken))
	all := c.all()
	calls := make([]string, 0, len(all))
	for _, call := range all {
		calls = append(calls, call.method+" "+call.path)
	}
	if want := []string{"GET " + cmNS + "forever-env", "GET " + cmNS + "overrides"}; !reflect.DeepEqual(calls, want) {
		t.Errorf("calls %v", calls)
	}
}

func TestGetComposeHasNoValues(t *testing.T) {
	w := newWorld(t)
	a := w.get("/api/admin/settings", auth(adminToken))
	if field(t, a, "orchestrator") != "none" {
		t.Errorf("orchestrator %v", field(t, a, "orchestrator"))
	}
	for k, s := range byKey(t, a) {
		if s["value"] != nil {
			t.Errorf("%s = %v", k, s["value"])
		}
	}
}

func TestSettingsAdminOnly(t *testing.T) {
	w := newWorld(t)
	c := newConfigMaps(t, w)
	expect(t, w.get("/api/admin/settings", auth(playerToken)), http.StatusForbidden, "")
	expect(t, w.call(http.MethodPut, "/api/admin/settings", map[string]any{"values": map[string]any{"Rate.XP.Kill": 2}},
		auth(playerToken)), http.StatusForbidden, "")
	expect(t, w.get("/api/admin/settings", nil), http.StatusUnauthorized, "")
	if len(c.all()) != 0 {
		t.Errorf("calls %v", c.all())
	}
}

func TestGetK8sFailureIs502(t *testing.T) {
	w := newWorld(t)
	c := newConfigMaps(t, w)
	c.answer = func(string, string, map[string]string, any) *http.Response { return jsonResp(403, map[string]any{}) }
	expect(t, w.get("/api/admin/settings", auth(adminToken)), http.StatusBadGateway, `{"error": "orchestrator_error"}`)
}

// ---------------- PUT validation ----------------

func TestPutInvalidWritesNothing(t *testing.T) {
	for _, c := range []struct {
		value  any
		key    string
		reason string
	}{
		{1, "Nope.Key", "unknown_key"},
		{"x", "DB_PASSWORD", "unknown_key"},
		{1, "Playerbot.World.Enable", "not_bool"},
		{"true", "Playerbot.World.Enable", "not_bool"},
		{0, "BOT_BRIDGE", "not_bool"},
		{3001, "Playerbot.World.MaxBots", "out_of_range"},
		{-1, "Playerbot.World.MaxBots", "out_of_range"},
		{json.Number("10.5"), "Playerbot.World.MaxBots", "not_int"},
		{json.Number("10.0"), "Playerbot.World.MaxBots", "not_int"},
		{json.Number("1e1"), "Playerbot.World.MaxBots", "not_int"},
		{true, "Playerbot.World.MaxBots", "not_int"},
		{"10", "Playerbot.World.MaxBots", "not_int"},
		{json.Number("99999999999999999999999"), "Playerbot.World.MaxBots", "out_of_range"},
		{51, "Playerbot.World.CitySpawnPerTick", "out_of_range"},
		{0.05, "Rate.XP.Kill", "out_of_range"},
		{20.5, "Rate.XP.Kill", "out_of_range"},
		{json.Number("1e400"), "Rate.XP.Kill", "not_float"},
		{"2", "Rate.XP.Kill", "not_float"},
		{false, "Rate.XP.Kill", "not_float"},
		{"", "REALM_NAME", "bad_length"},
		{strings.Repeat("x", 33), "REALM_NAME", "bad_length"},
		{" Forever", "REALM_NAME", "bad_format"},
		{`For\ever`, "REALM_NAME", "bad_format"},
		{"For\never", "REALM_NAME", "bad_format"},
		{"Forever\n", "REALM_NAME", "bad_format"},
		{7, "REALM_NAME", "not_string"},
		{"71346,abc", "CLIENT_BUILD", "bad_format"},
		{"71346,", "CLIENT_BUILD", "bad_format"},
		{"0", "CLIENT_BUILD", "bad_format"},
		{"71346,00", "CLIENT_BUILD", "bad_format"},
		{"1234567890", "CLIENT_BUILD", "bad_format"},
		{71346, "CLIENT_BUILD", "not_string"},
		{"a model", "BOT_BRIDGE_MODEL", "bad_format"},
		{"gemma4:12b\n", "BOT_BRIDGE_MODEL", "bad_format"},
		{"", "BOT_BRIDGE_MODEL", "bad_length"},
	} {
		w := newWorld(t)
		cm := newConfigMaps(t, w)
		// a valid change first in the same request: it must not be written either
		body := `{"values": {"Rate.XP.Quest": 2, ` + quoteJSON(c.key) + `: ` + valueJSON(c.value) + `}}`
		expect(t, w.call(http.MethodPut, "/api/admin/settings", body, auth(adminToken)), http.StatusBadRequest,
			`{"error": "invalid_setting", "key": `+quoteJSON(c.key)+`, "reason": "`+c.reason+`"}`)
		if p := cm.patches(); len(p) != 0 {
			t.Errorf("%s=%v: wrote %v", c.key, c.value, p)
		}
	}
}

// NaN and the infinities are JSON numbers to Python, and refused as numbers.
func TestPutNonFiniteNumbers(t *testing.T) {
	w := newWorld(t)
	newConfigMaps(t, w)
	for body, reason := range map[string]string{
		`{"values": {"Rate.XP.Kill": NaN}}`:                 "not_float",
		`{"values": {"Rate.XP.Kill": -Infinity}}`:           "not_float",
		`{"values": {"Playerbot.World.MaxBots": Infinity}}`: "not_int",
	} {
		expect(
			t,
			w.call(http.MethodPut, "/api/admin/settings", body, auth(adminToken)),
			http.StatusBadRequest,
			`{"error": "invalid_setting", "key": "`+map[bool]string{true: "Rate.XP.Kill", false: "Playerbot.World.MaxBots"}[strings.Contains(body, "Kill")]+`", "reason": "`+reason+`"}`,
		)
	}
}

func quoteJSON(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

func valueJSON(v any) string {
	if n, ok := v.(json.Number); ok {
		return string(n)
	}
	b, _ := json.Marshal(v)
	return string(b)
}

func TestPutBadBody(t *testing.T) {
	for _, body := range []any{map[string]any{}, map[string]any{"values": []any{}}, map[string]any{"values": "x"}, []any{}} {
		w := newWorld(t)
		c := newConfigMaps(t, w)
		expect(t, w.call(http.MethodPut, "/api/admin/settings", body, auth(adminToken)), http.StatusBadRequest, "")
		if len(c.patches()) != 0 {
			t.Errorf("%v: wrote", body)
		}
	}
}

func TestPutComposeIs501(t *testing.T) {
	w := newWorld(t)
	expect(t, putSettings(w, map[string]any{"Rate.XP.Kill": 2}), http.StatusNotImplemented, `{"error": "not_supported"}`)
}

// ---------------- PUT writes ----------------

func TestPutEnvOneMergePatchTypedToStrings(t *testing.T) {
	w := newWorld(t)
	c := newConfigMaps(t, w)
	expect(t, putSettings(w, map[string]any{
		"BOT_SWEARING": true, "MMAP_PATHFINDING": false, "BOT_BRIDGE_MODEL": "llama3.2:3b", "CLIENT_BUILD": "71346, 71309",
	}), http.StatusOK, `{"ok": true, "restart": ["worldserver", "bnetserver"]}`)
	if p := cmPatches(c); !reflect.DeepEqual(p, [][2]any{{"forever-env", obj(`{"metadata": {"resourceVersion": "10"},
		"data": {"BOT_SWEARING": "1", "MMAP_PATHFINDING": "0", "BOT_BRIDGE_MODEL": "llama3.2:3b",
		"CLIENT_BUILD": "71346,71309"}}`)}}) {
		t.Errorf("patches %v", p)
	}
	for _, call := range c.all() {
		if call.method == http.MethodPatch && call.contentType != "application/merge-patch+json" {
			t.Errorf("PATCH as %s", call.contentType)
		}
	}
	if c.data("forever-env")["DB_HOST"] != "mysql" {
		t.Error("an untouched key changed")
	}
}

func TestPutEnvNullRemovesKey(t *testing.T) {
	w := newWorld(t)
	c := newConfigMaps(t, w)
	expect(t, putSettings(w, map[string]any{"BOT_BRIDGE": nil, "REALM_NAME": nil}), http.StatusOK,
		`{"ok": true, "restart": ["worldserver", "bnetserver"]}`)
	p := cmPatches(c)
	if len(p) != 1 || !reflect.DeepEqual(p[0][1], obj(`{"metadata": {"resourceVersion": "10"},
		"data": {"BOT_BRIDGE": null, "REALM_NAME": null}}`)) {
		t.Errorf("patches %v", p)
	}
	if _, ok := c.data("forever-env")["BOT_BRIDGE"]; ok {
		t.Error("BOT_BRIDGE kept")
	}
}

func TestPutNullModelWritesDefaultNotRemoval(t *testing.T) {
	w := newWorld(t)
	c := newConfigMaps(t, w)
	c.data("forever-env")["BOT_BRIDGE_MODEL"] = "other"
	putSettings(w, map[string]any{"BOT_BRIDGE_MODEL": nil})
	if got := c.data("forever-env")["BOT_BRIDGE_MODEL"]; got != "forevercore-bots" {
		t.Errorf("model %v", got)
	}
}

func TestPutOverridesKeepsCommentsAndUnknownLines(t *testing.T) {
	w := newWorld(t)
	c := newConfigMaps(t, w)
	c.data("overrides")["worldserver.conf"] = "# my notes\n" +
		"Rate.XP.Kill = 2\n" +
		"\n" +
		"# Rate.XP.Quest = 9\n" +
		"GM.StartLevel = 1\n" +
		"Playerbot.World.CitySpawnPerTick = 10\n" +
		"Rate.Drop.Money = 3\n" +
		"Rate.XP.Kill = 4\n" // duplicate: the last one is what the server uses
	if v := byKey(t, w.get("/api/admin/settings", auth(adminToken)))["Rate.XP.Kill"]["value"]; v != 4.0 {
		t.Errorf("Rate.XP.Kill %v", v)
	}
	body := `{"values": {"Rate.XP.Kill": 1.5, "Rate.Drop.Money": null, "Rate.XP.Quest": 2,
		"Playerbot.World.MaxBots": 100, "Playerbot.World.CitySpawnPerTick": 10}}`
	expect(t, w.call(http.MethodPut, "/api/admin/settings", body, auth(adminToken)), http.StatusOK,
		`{"ok": true, "restart": ["worldserver"]}`)
	p := cmPatches(c)
	if len(p) != 1 || p[0][0] != "overrides" {
		t.Fatalf("patches %v", p)
	}
	sent, _ := p[0][1].(map[string]any)
	if !reflect.DeepEqual(sent["metadata"], obj(`{"resourceVersion": "20"}`)) {
		t.Errorf("metadata %v", sent["metadata"])
	}
	want := "# my notes\n" +
		"Rate.XP.Kill = 1.5\n" +
		"\n" +
		"# Rate.XP.Quest = 9\n" +
		"GM.StartLevel = 1\n" +
		"Playerbot.World.CitySpawnPerTick = 10\n" +
		"Rate.XP.Quest = 2\n" +
		"Playerbot.World.MaxBots = 100\n"
	// the .example key is not sent
	if !reflect.DeepEqual(sent["data"], map[string]any{"worldserver.conf": want}) {
		t.Errorf("data %q", sent["data"])
	}
	if c.data("overrides")["worldserver.conf.example"] != example {
		t.Error("the example changed")
	}
}

func TestPutOverridesLiveExample(t *testing.T) {
	w := newWorld(t)
	c := newConfigMaps(t, w)
	expect(
		t,
		putSettings(w, map[string]any{"Playerbot.World.CitySpawnPerTick": nil, "AuctionHouseBot.Seller.Enabled": false}),
		http.StatusOK,
		`{"ok": true, "restart": ["worldserver"]}`,
	)
	if got := c.data("overrides")["worldserver.conf"]; got != "# Fill a capital fast: 10 bots per second while a player is in one (default 2)\n"+
		"AuctionHouseBot.Seller.Enabled = 0\n" {
		t.Errorf("overrides %q", got)
	}
}

func TestPutUnchangedValuesWriteNothingAndRestartNothing(t *testing.T) {
	w := newWorld(t)
	c := newConfigMaps(t, w)
	expect(t, putSettings(w, map[string]any{
		"Playerbot.World.CitySpawnPerTick": 10, "BOT_BRIDGE": true, "REALM_NAME": "Forever", "Rate.XP.Kill": nil,
		"BOT_SWEARING": false,
	}), http.StatusOK, `{"ok": true, "restart": []}`)
	if p := c.patches(); len(p) != 0 {
		t.Errorf("patches %v", p)
	}
}

func TestPutFloatWrittenCompactly(t *testing.T) {
	w := newWorld(t)
	c := newConfigMaps(t, w)
	putSettings(w, map[string]any{"Rate.Reputation.Gain": 2, "Rate.XP.Explore": 0.1, "Rate.XP.Quest": 1.23456789})
	text, _ := c.data("overrides")["worldserver.conf"].(string)
	for _, line := range []string{"Rate.Reputation.Gain = 2\n", "Rate.XP.Explore = 0.1\n", "Rate.XP.Quest = 1.23457\n"} {
		if !strings.Contains(text, line) {
			t.Errorf("%q not in %q", line, text)
		}
	}
}

func TestRestartList(t *testing.T) {
	for _, c := range []struct {
		values  map[string]any
		restart string
	}{
		{map[string]any{"Rate.XP.Kill": 2}, `["worldserver"]`},
		{map[string]any{"BOT_BRIDGE": false}, `["worldserver"]`},
		{map[string]any{"REALM_NAME": "Azeroth"}, `["worldserver", "bnetserver"]`},
		{map[string]any{"CLIENT_BUILD": ""}, `["worldserver", "bnetserver"]`},
		{map[string]any{"MMAP_PATHFINDING": false, "Rate.XP.Kill": 2}, `["worldserver"]`},
		{map[string]any{}, `[]`},
	} {
		w := newWorld(t)
		newConfigMaps(t, w)
		expect(t, putSettings(w, c.values), http.StatusOK, `{"ok": true, "restart": `+c.restart+`}`)
	}
}

func TestPutRetriesOnConflict(t *testing.T) {
	w := newWorld(t)
	c := newConfigMaps(t, w)
	c.conflicts = 1
	expect(t, putSettings(w, map[string]any{"Rate.XP.Kill": 2}), http.StatusOK, "")
	p := c.patches()
	var second map[string]any
	if len(p) == 2 {
		second, _ = p[1][1].(map[string]any)
	}
	if !reflect.DeepEqual(second["metadata"], obj(`{"resourceVersion": "21"}`)) {
		t.Errorf("patches %v", p)
	}
	if text, _ := c.data("overrides")["worldserver.conf"].(string); !strings.Contains(text, "Rate.XP.Kill = 2\n") {
		t.Errorf("overrides %q", text)
	}
}

func TestPutGivesUpAfterRepeatedConflicts(t *testing.T) {
	w := newWorld(t)
	c := newConfigMaps(t, w)
	c.conflicts = 99
	expect(t, putSettings(w, map[string]any{"Rate.XP.Kill": 2}), http.StatusBadGateway, `{"error": "orchestrator_error"}`)
	if n := len(c.patches()); n != 3 {
		t.Errorf("%d attempts, want 3", n)
	}
}

func TestPutOnlyTouchesTheTwoConfigMaps(t *testing.T) {
	w := newWorld(t)
	c := newConfigMaps(t, w)
	putSettings(w, map[string]any{"Rate.XP.Kill": 2, "REALM_NAME": "Azeroth", "BOT_BRIDGE": nil})
	paths, methods := map[string]bool{}, map[string]bool{}
	for _, call := range c.all() {
		paths[call.path], methods[call.method] = true, true
	}
	if !reflect.DeepEqual(paths, map[string]bool{cmNS + "forever-env": true, cmNS + "overrides": true}) ||
		!reflect.DeepEqual(methods, map[string]bool{"GET": true, "PATCH": true}) {
		t.Errorf("paths %v, methods %v", paths, methods)
	}
}
