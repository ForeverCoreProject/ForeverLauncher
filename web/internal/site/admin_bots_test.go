// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: GPL-2.0-or-later

package site

import (
	"encoding/json"
	"io"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/fakehttp"
)

// Ported from web/tests/test_bots_model.py: /api/admin/bots/... against a fake Ollama and a fake Kubernetes API with
// the Role of k8s/rbac.yaml.

const deploy = "/apis/apps/v1/namespaces/forever/deployments/"

// botsK8s is the Kubernetes API with the Role of k8s/rbac.yaml: forever-env and overrides get/patch; the bot-chat and
// llama-gpu Deployments and their scale get/patch. Everything else 403.
type botsK8s struct {
	env map[string]any
	fakeAPI
	version  int
	replicas int
	ready    int
}

func newBotsK8s(t *testing.T, w *world) *botsK8s {
	t.Helper()
	k := &botsK8s{
		env: map[string]any{
			"BOT_BRIDGE": "1", "BOT_BRIDGE_URL": "http://bot-chat:11434/v1", "BOT_BRIDGE_MODEL": "llama3.2:3b",
			"DB_HOST": "mysql", "REALM_NAME": "Forever",
		},
		version: 10, replicas: 1, ready: 1,
	}
	k.answer = func(method, path string, _ map[string]string, body any) *http.Response {
		k.mu.Lock()
		defer k.mu.Unlock()
		if method != http.MethodGet && method != http.MethodPatch {
			return jsonResp(403, map[string]any{"reason": "Forbidden"})
		}
		b, _ := body.(map[string]any)
		switch {
		case path == cmNS+"forever-env":
			if method == http.MethodPatch {
				data, _ := b["data"].(map[string]any)
				for key, v := range data {
					k.env[key] = v
				}
				k.version++
			}
			return jsonResp(200, map[string]any{
				"metadata": map[string]any{"resourceVersion": itoa(k.version)}, "data": k.env,
			})
		case path == cmNS+"overrides":
			return jsonResp(200, obj(`{"metadata": {"resourceVersion": "20"}, "data": {"worldserver.conf": ""}}`))
		case path == deploy+"llama-gpu" || path == deploy+"llama-gpu/scale":
			if method == http.MethodGet {
				return jsonResp(200, obj(`{"spec": {"replicas": 1}}`))
			}
			return jsonResp(200, obj(`{}`))
		case path == deploy+"bot-chat/scale":
			if method == http.MethodPatch {
				spec, _ := b["spec"].(map[string]any)
				n, _ := spec["replicas"].(float64)
				k.replicas = int(n)
			}
			return jsonResp(200, map[string]any{"spec": map[string]any{"replicas": k.replicas}})
		case path == deploy+"bot-chat" && method == http.MethodGet:
			return jsonResp(200, map[string]any{
				"spec": map[string]any{"replicas": k.replicas, "template": map[string]any{"spec": map[string]any{
					"containers": []any{map[string]any{"name": "ollama", "image": "ollama/ollama:0.40.18"}},
				}}},
				"status": map[string]any{"readyReplicas": k.ready},
			})
		}
		return jsonResp(403, map[string]any{"reason": "Forbidden"})
	}
	t.Setenv("KUBERNETES_SERVICE_HOST", "10.96.0.1")
	w.s.Admin.KubeHTTP = k.client()
	return k
}

func (k *botsK8s) setEnv(key string, value any) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if value == nil {
		delete(k.env, key)
	} else {
		k.env[key] = value
	}
}

func (k *botsK8s) envOf(key string) any {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.env[key]
}

func itoa(n int) string { b, _ := json.Marshal(n); return string(b) }

// The models of the live ollama/ollama:0.40.18's GET /api/tags, trimmed.
func llama() map[string]any {
	return map[string]any{
		"name": "llama3.2:3b", "model": "llama3.2:3b", "modified_at": "2026-12-12T19:16:44.919878915Z",
		"size": 2019393189, "digest": "a80c4f17acd5", "details": map[string]any{"format": "gguf", "family": "llama"},
	}
}

func qwen() map[string]any {
	return map[string]any{
		"name":        "qwen2.5:0.5b",
		"model":       "qwen2.5:0.5b",
		"modified_at": "2026-12-01T08:00:00Z",
		"size":        397821319,
	}
}

var pullLines = []string{
	`{"status": "pulling manifest"}`,
	`{"status": "pulling 6a0746a1ec1a", "digest": "sha256:6a07", "total": 1000, "completed": 0}`,
	`{"status": "pulling 6a0746a1ec1a", "digest": "sha256:6a07", "total": 1000, "completed": 400}`,
	`{"status": "pulling 6a0746a1ec1a", "digest": "sha256:6a07", "total": 1000, "completed": 1000}`,
	`{"status": "verifying sha256 digest"}`,
	`{"status": "writing manifest"}`,
	`{"status": "success"}`,
}

// fakeOllama is Ollama: its models, pulls streamed line by line, and the calls it got.
type fakeOllama struct {
	models     map[string]map[string]any
	order      []string
	gate       chan struct{} // set: hold a pull's stream after its first line until closed
	firstLine  chan struct{}
	calls      []apiCall
	pullLines  []string
	pullStatus int
	up         bool
	mu         sync.Mutex
}

func newOllama(w *world) *fakeOllama {
	o := &fakeOllama{
		models: map[string]map[string]any{
			"llama3.2:3b":  llama(),
			"qwen2.5:0.5b": qwen(),
		},
		order:      []string{"llama3.2:3b", "qwen2.5:0.5b"},
		pullLines:  pullLines,
		pullStatus: 200,
		up:         true,
		firstLine:  make(chan struct{}),
	}
	w.s.Admin.OllamaHTTP = &http.Client{Transport: o}
	return o
}

func (o *fakeOllama) add(name string, m map[string]any) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if _, ok := o.models[name]; !ok {
		o.order = append(o.order, name)
	}
	o.models[name] = m
}

func (o *fakeOllama) has(name string) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	_, ok := o.models[name]
	return ok
}

func (o *fakeOllama) all() []apiCall {
	o.mu.Lock()
	defer o.mu.Unlock()
	return append([]apiCall{}, o.calls...)
}

func (o *fakeOllama) RoundTrip(r *http.Request) (*http.Response, error) {
	var body any
	if r.Body != nil {
		data, _ := io.ReadAll(r.Body)
		if len(data) > 0 {
			_ = json.Unmarshal(data, &body)
		}
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	o.calls = append(o.calls, apiCall{method: r.Method, path: r.URL.Path, body: body})
	if !o.up {
		return nil, &netOpError{}
	}
	b, _ := body.(map[string]any)
	respond := func(resp *http.Response) (*http.Response, error) {
		resp.Request = r
		return resp, nil
	}
	switch {
	case r.URL.Path == "/api/tags" && r.Method == http.MethodGet:
		list := []any{}
		for _, name := range o.order {
			if m, ok := o.models[name]; ok {
				list = append(list, m)
			}
		}
		return respond(jsonResp(200, map[string]any{"models": list}))
	case r.URL.Path == "/api/version":
		return respond(jsonResp(200, map[string]any{"version": "0.40.18"}))
	case r.URL.Path == "/api/delete" && r.Method == http.MethodDelete:
		name, _ := b["model"].(string)
		if _, ok := o.models[name]; !ok {
			return respond(jsonResp(404, map[string]any{"error": "model '" + name + "' not found"}))
		}
		delete(o.models, name)
		return respond(fakehttp.Text(200, ""))
	case r.URL.Path == "/api/pull" && r.Method == http.MethodPost:
		if o.pullStatus != 200 {
			return respond(jsonResp(o.pullStatus, map[string]any{"error": "pull model manifest: file does not exist"}))
		}
		lines, gate, first := o.pullLines, o.gate, o.firstLine
		pr, pw := io.Pipe()
		go func() {
			for i, line := range lines {
				if i == 1 {
					close(first)
					if gate != nil {
						<-gate
					}
				}
				if _, err := pw.Write([]byte(line + "\n")); err != nil {
					return
				}
			}
			_ = pw.Close()
		}()
		resp := fakehttp.Text(200, "")
		resp.Body, resp.ContentLength = pr, -1
		return respond(resp)
	}
	return respond(fakehttp.Text(404, ""))
}

// netOpError is a refused connection.
type netOpError struct{}

func (*netOpError) Error() string { return "connection refused" }

func modelGet(w *world) answer { return w.get("/api/admin/bots/model", auth(adminToken)) }

// ---------------- GET ----------------

func TestGetModel(t *testing.T) {
	w := newWorld(t)
	newBotsK8s(t, w)
	newOllama(w)
	expect(t, modelGet(w), http.StatusOK, `{
		"in_cluster": true, "bridge_on": true, "bridge_url": "http://bot-chat:11434/v1", "active_model": "llama3.2:3b",
		"ollama": {"replicas": 1, "ready": true, "image": "ollama/ollama:0.40.18", "reachable": true, "version": "0.40.18"},
		"models": [{"name": "llama3.2:3b", "size": 2019393189, "modified": "2026-12-12T19:16:44.919878915Z"},
		           {"name": "qwen2.5:0.5b", "size": 397821319, "modified": "2026-12-01T08:00:00Z"}],
		"pull": null}`)
}

func TestGetModelOllamaStopped(t *testing.T) {
	w := newWorld(t)
	k := newBotsK8s(t, w)
	o := newOllama(w)
	k.replicas, k.ready, o.up = 0, 0, false
	a := modelGet(w)
	if !reflect.DeepEqual(field(t, a, "ollama"), obj(`{"replicas": 0, "ready": false, "image": "ollama/ollama:0.40.18",
		"reachable": false, "version": null}`)) || !reflect.DeepEqual(field(t, a, "models"), []any{}) ||
		field(t, a, "active_model") != "llama3.2:3b" {
		t.Errorf("model %s", a.body)
	}
}

func TestInCluster(t *testing.T) {
	for url, inside := range map[string]bool{
		"http://bot-chat:11434/v1": true, "http://bot-chat.forever.svc.cluster.local:11434/v1": true,
		"http://bot-chat.forever:11434/v1": true, "http://host.lima.internal:11434/v1": false,
		"http://ollama.other:11434/v1": false, "": false, "http://[bad": false,
		"http://llama-gpu:8080/v1": true, "http://llama-gpu.forever.svc:8080/v1": true,
		"http://BOT-CHAT:11434/v1": true, "http://user@bot-chat:11434/v1": true, "http://[::1]:11434/v1": false,
	} {
		w := newWorld(t)
		k := newBotsK8s(t, w)
		newOllama(w)
		k.setEnv("BOT_BRIDGE_URL", url)
		if got := field(t, modelGet(w), "in_cluster"); got != inside {
			t.Errorf("%q: in_cluster %v", url, got)
		}
	}
}

func TestGetModelBridgeOffAndDefaultModel(t *testing.T) {
	w := newWorld(t)
	k := newBotsK8s(t, w)
	newOllama(w)
	k.setEnv("BOT_BRIDGE", "0")
	k.setEnv("BOT_BRIDGE_MODEL", nil)
	a := modelGet(w)
	if field(t, a, "bridge_on") != false || field(t, a, "active_model") != "forevercore-bots" {
		t.Errorf("model %s", a.body)
	}
}

func TestGetModelComposeUsesEnvironment(t *testing.T) {
	w := newWorld(t)
	newOllama(w)
	t.Setenv("BOT_BRIDGE_URL", "http://bot-chat:11434/v1")
	t.Setenv("BOT_BRIDGE_MODEL", "qwen2.5:0.5b")
	t.Setenv("BOT_BRIDGE", "1")
	a := modelGet(w)
	if field(t, a, "active_model") != "qwen2.5:0.5b" || field(t, a, "bridge_on") != true ||
		!reflect.DeepEqual(field(t, a, "ollama"), obj(`{"replicas": 0, "ready": false, "image": "", "reachable": true,
		"version": "0.40.18"}`)) {
		t.Errorf("model %s", a.body)
	}
}

func TestGetModelConfigMapFailureIs502(t *testing.T) {
	w := newWorld(t)
	k := newBotsK8s(t, w)
	newOllama(w)
	k.answer = func(string, string, map[string]string, any) *http.Response { return fakehttp.Text(500, "") }
	expect(t, modelGet(w), http.StatusBadGateway, `{"error": "orchestrator_error"}`)
}

func TestBotsAdminOnly(t *testing.T) {
	for _, c := range []struct {
		body         any
		method, path string
	}{
		{nil, http.MethodGet, "/api/admin/bots/model"},
		{map[string]any{"model": "x"}, http.MethodPost, "/api/admin/bots/model/pull"},
		{nil, http.MethodDelete, "/api/admin/bots/model/qwen2.5:0.5b"},
		{map[string]any{"on": false}, http.MethodPost, "/api/admin/bots/ollama"},
		{map[string]any{"model": "qwen2.5:0.5b"}, http.MethodPost, "/api/admin/bots/model/select"},
	} {
		w := newWorld(t)
		k := newBotsK8s(t, w)
		o := newOllama(w)
		expect(t, w.call(c.method, c.path, c.body, auth(playerToken)), http.StatusForbidden, "")
		expect(t, w.call(c.method, c.path, c.body, nil), http.StatusUnauthorized, "")
		if len(k.all()) != 0 || len(o.all()) != 0 {
			t.Errorf("%s %s reached Kubernetes or Ollama", c.method, c.path)
		}
	}
}

// ---------------- the Ollama URL ----------------

func TestOllamaURL(t *testing.T) {
	for _, c := range []struct {
		env map[string]string
		url string
	}{
		{map[string]string{"OLLAMA_URL": "http://x:1/", "BOT_BRIDGE_URL": "http://y:2/v1"}, "http://x:1"},
		{map[string]string{"BOT_BRIDGE_URL": "http://host.lima.internal:11434/v1"}, "http://host.lima.internal:11434"},
		{map[string]string{"BOT_BRIDGE_URL": "http://bot-chat:11434/v1/"}, "http://bot-chat:11434"},
		{map[string]string{}, "http://bot-chat:11434"},
		{map[string]string{"BOT_BRIDGE_URL": "http://llama-gpu:8080/v1"}, "http://bot-chat:11434"},
	} {
		w := newWorld(t)
		for k, v := range c.env {
			t.Setenv(k, v)
		}
		var (
			asked string
			mu    sync.Mutex
		)
		w.s.Admin.OllamaHTTP = fakehttp.Client(func(r *http.Request) *http.Response {
			mu.Lock()
			defer mu.Unlock()
			asked = r.URL.Scheme + "://" + r.URL.Host
			return jsonResp(200, map[string]any{"models": []any{}})
		})
		modelGet(w)
		mu.Lock()
		got := asked
		mu.Unlock()
		if got != c.url {
			t.Errorf("%v: asked %s, want %s", c.env, got, c.url)
		}
	}
}

// ---------------- pull ----------------

func pullOf(t *testing.T, w *world) map[string]any {
	t.Helper()
	p, _ := field(t, modelGet(w), "pull").(map[string]any)
	return p
}

func TestPullProgressThenSuccess(t *testing.T) {
	w := newWorld(t)
	newBotsK8s(t, w)
	o := newOllama(w)
	o.gate = make(chan struct{})
	expect(
		t,
		post(w, "/api/admin/bots/model/pull", map[string]any{"model": "qwen2.5:1.5b"}),
		http.StatusAccepted,
		`{"ok": true}`,
	)
	select {
	case <-o.firstLine:
	case <-time.After(10 * time.Second):
		t.Fatal("the pull did not start")
	}
	// the first line is read once the second is on its way: wait for it to show
	deadline := time.Now().Add(10 * time.Second)
	for pullOf(t, w)["status"] != "pulling manifest" && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	p := pullOf(t, w)
	if p["model"] != "qwen2.5:1.5b" || p["done"] != false || p["error"] != nil || p["status"] != "pulling manifest" ||
		len(p) != 7 || !strings.HasSuffix(p["started"].(string), "Z") { //nolint:forcetypeassert // checked by its suffix
		t.Errorf("pull %v", p)
	}
	// a second pull, even of another model, waits for the first
	expect(t, post(w, "/api/admin/bots/model/pull", map[string]any{"model": "llama3.2:1b"}), http.StatusConflict,
		`{"error": "pull_running"}`)
	close(o.gate)
	w.s.Admin.Wait()
	p = pullOf(t, w)
	if p["status"] != "success" || p["completed"] != 1000.0 || p["total"] != 1000.0 || p["done"] != true ||
		p["error"] != nil {
		t.Errorf("pull %v", p)
	}
	// the finished pull is kept, and a new one may start; it replaces it
	o.mu.Lock()
	o.gate, o.firstLine, o.pullLines = nil, make(
		chan struct{},
	), []string{
		`{"error": "pull model manifest: file does not exist"}`,
	}
	o.mu.Unlock()
	expect(t, post(w, "/api/admin/bots/model/pull", map[string]any{"model": "nope:1"}), http.StatusAccepted, "")
	w.s.Admin.Wait()
	p = pullOf(t, w)
	if p["model"] != "nope:1" || p["done"] != true || p["error"] != "pull model manifest: file does not exist" {
		t.Errorf("pull %v", p)
	}
	var pulls []any
	for _, c := range o.all() {
		if c.path == "/api/pull" {
			pulls = append(pulls, c.body)
		}
	}
	if !reflect.DeepEqual(
		pulls,
		[]any{obj(`{"model": "qwen2.5:1.5b", "stream": true}`), obj(`{"model": "nope:1", "stream": true}`)},
	) {
		t.Errorf("pulls %v", pulls)
	}
}

func TestPullErrors(t *testing.T) {
	for _, c := range []struct {
		err    string
		lines  []string
		status int
		up     bool
	}{
		{"pull model manifest: file does not exist", []string{`{"status": "pulling manifest"}`, `{"error": "pull model manifest: file does not exist"}`}, 200, true},
		{"pull model manifest: file does not exist", nil, 500, true},
		{"incomplete", []string{`{"status": "pulling manifest"}`}, 200, true},
		{"ConnectError", nil, 200, false},
		{"incomplete", []string{"", "not json", `{"status": "x"}`}, 200, true},
		{"AttributeError", []string{`[1]`}, 200, true},
		{"ValueError", []string{`{"status": "x", "total": "lots"}`}, 200, true},
	} {
		w := newWorld(t)
		o := newOllama(w)
		o.pullLines, o.pullStatus, o.up = c.lines, c.status, c.up
		expect(t, post(w, "/api/admin/bots/model/pull", map[string]any{"model": "nope"}), http.StatusAccepted, "")
		w.s.Admin.Wait()
		p := pullOf(t, w)
		if p["done"] != true || p["error"] != c.err {
			t.Errorf("%v: pull %v", c.lines, p)
		}
	}
}

// Ollama's lines end as Python's splitlines() ends them, \r\n and \r included.
func TestPullReadsEveryLineEnd(t *testing.T) {
	w := newWorld(t)
	o := newOllama(w)
	o.pullLines = []string{
		`{"status": "a", "total": 5, "completed": 1}` + "\r\n" + `{"status": "b"}` + "\r" + `{"status": "success"}`,
	}
	post(w, "/api/admin/bots/model/pull", map[string]any{"model": "m"})
	w.s.Admin.Wait()
	if p := pullOf(t, w); p["status"] != "success" || p["completed"] != 5.0 || p["error"] != nil {
		t.Errorf("pull %v", p)
	}
}

func TestPullBadModel(t *testing.T) {
	for _, body := range []any{
		map[string]any{},
		map[string]any{"model": ""},
		map[string]any{"model": "a model"},
		map[string]any{"model": 7},
		map[string]any{"model": strings.Repeat("x", 129)},
		map[string]any{"model": "-x"},
	} {
		w := newWorld(t)
		o := newOllama(w)
		expect(t, post(w, "/api/admin/bots/model/pull", body), http.StatusBadRequest, `{"error": "invalid_model"}`)
		if len(o.all()) != 0 || pullOf(t, w) != nil {
			t.Errorf("%v: pulled", body)
		}
	}
}

// ---------------- delete ----------------

func deleteModel(w *world, name string) answer {
	return w.call(http.MethodDelete, "/api/admin/bots/model/"+name, nil, auth(adminToken))
}

func TestDeleteModel(t *testing.T) {
	w := newWorld(t)
	newBotsK8s(t, w)
	o := newOllama(w)
	expect(t, deleteModel(w, "qwen2.5:0.5b"), http.StatusOK, `{"ok": true}`)
	found := false
	for _, c := range o.all() {
		found = found || c.method == http.MethodDelete && c.path == "/api/delete" &&
			reflect.DeepEqual(c.body, obj(`{"model": "qwen2.5:0.5b"}`))
	}
	if !found || o.has("qwen2.5:0.5b") {
		t.Errorf("calls %v", o.all())
	}
}

func TestDeleteActiveModelIs409(t *testing.T) {
	for _, name := range []string{"llama3.2:3b", "llama3.2"} {
		w := newWorld(t)
		k := newBotsK8s(t, w)
		o := newOllama(w)
		k.setEnv("BOT_BRIDGE_MODEL", name)
		m := llama()
		m["name"] = "llama3.2:latest"
		o.add("llama3.2:latest", m)
		expect(t, deleteModel(w, name), http.StatusConflict, `{"error": "model_active"}`)
		for _, c := range o.all() {
			if c.method == http.MethodDelete {
				t.Errorf("%s: deleted", name)
			}
		}
	}
}

func TestDeleteActiveModelByLatestTagIs409(t *testing.T) {
	w := newWorld(t)
	k := newBotsK8s(t, w)
	newOllama(w)
	k.setEnv("BOT_BRIDGE_MODEL", "mistral")
	expect(t, deleteModel(w, "mistral:latest"), http.StatusConflict, `{"error": "model_active"}`)
}

func TestDeleteNotInstalledIs404(t *testing.T) {
	w := newWorld(t)
	newBotsK8s(t, w)
	o := newOllama(w)
	expect(t, deleteModel(w, "mistral:7b"), http.StatusNotFound, `{"error": "model_not_installed"}`)
	for _, c := range o.all() {
		if c.method == http.MethodDelete {
			t.Error("deleted")
		}
	}
}

func TestDeleteNamespacedModelName(t *testing.T) {
	w := newWorld(t)
	newBotsK8s(t, w)
	o := newOllama(w)
	o.add("library/foo:1", map[string]any{"name": "library/foo:1", "size": 1, "modified_at": "x"})
	expect(t, deleteModel(w, "library/foo:1"), http.StatusOK, `{"ok": true}`)
	if o.has("library/foo:1") {
		t.Error("kept")
	}
}

func TestDeleteOllamaDownIs502(t *testing.T) {
	w := newWorld(t)
	newBotsK8s(t, w)
	o := newOllama(w)
	o.up = false
	expect(t, deleteModel(w, "qwen2.5:0.5b"), http.StatusBadGateway, `{"error": "ollama_unavailable"}`)
}

// ---------------- Ollama on/off ----------------

func TestScaleOllama(t *testing.T) {
	for on, replicas := range map[bool]int{true: 1, false: 0} {
		w := newWorld(t)
		k := newBotsK8s(t, w)
		expect(t, post(w, "/api/admin/bots/ollama", map[string]any{"on": on}), http.StatusAccepted, `{"ok": true}`)
		checkPatches(t, k.patches(), [2]any{deploy + "bot-chat/scale", obj(`{"spec": {"replicas": ` + itoa(replicas) + `}}`)})
		for _, c := range k.all() {
			if c.method == http.MethodPatch && c.contentType != "application/merge-patch+json" {
				t.Errorf("PATCH as %s", c.contentType)
			}
		}
	}
}

func TestScaleOllamaStatefulSet(t *testing.T) {
	// kind-compose runs bot-chat as a StatefulSet: there is no Deployment, so the scale goes to the StatefulSet
	for on, replicas := range map[bool]int{true: 1, false: 0} {
		w := newWorld(t)
		strategy := "OnDelete"
		f := newStatefulSets(t, w, &strategy)
		expect(t, post(w, "/api/admin/bots/ollama", map[string]any{"on": on}), http.StatusAccepted, `{"ok": true}`)
		checkPatches(t, f.patches(), [2]any{
			"/apis/apps/v1/namespaces/forever/statefulsets/bot-chat/scale",
			obj(`{"spec": {"replicas": ` + itoa(replicas) + `}}`),
		})
	}
}

func TestScaleOllamaBadRequest(t *testing.T) {
	for _, body := range []any{map[string]any{}, map[string]any{"on": 1}, map[string]any{"on": "true"}, map[string]any{"on": nil}} {
		w := newWorld(t)
		k := newBotsK8s(t, w)
		expect(t, post(w, "/api/admin/bots/ollama", body), http.StatusBadRequest, `{"error": "bad_request"}`)
		if len(k.all()) != 0 {
			t.Errorf("%v: called Kubernetes", body)
		}
	}
}

func TestScaleOllamaComposeIs501(t *testing.T) {
	w := newWorld(t)
	expect(
		t,
		post(w, "/api/admin/bots/ollama", map[string]any{"on": true}),
		http.StatusNotImplemented,
		`{"error": "not_supported"}`,
	)
}

func TestScaleOllamaK8sFailureIs502(t *testing.T) {
	w := newWorld(t)
	k := newBotsK8s(t, w)
	k.answer = func(string, string, map[string]string, any) *http.Response { return jsonResp(403, map[string]any{}) }
	expect(
		t,
		post(w, "/api/admin/bots/ollama", map[string]any{"on": true}),
		http.StatusBadGateway,
		`{"error": "orchestrator_error"}`,
	)
}

// ---------------- select ----------------

func selectModel(w *world, model any) answer {
	return post(w, "/api/admin/bots/model/select", map[string]any{"model": model})
}

func TestSelectInstalledModel(t *testing.T) {
	w := newWorld(t)
	k := newBotsK8s(t, w)
	newOllama(w)
	expect(t, selectModel(w, "qwen2.5:0.5b"), http.StatusOK, `{"ok": true, "restart": ["worldserver"]}`)
	checkPatches(t, k.patches(), [2]any{cmNS + "forever-env", obj(`{"metadata": {"resourceVersion": "10"},
		"data": {"BOT_BRIDGE_MODEL": "qwen2.5:0.5b"}}`)})
	if k.envOf("DB_HOST") != "mysql" {
		t.Error("an untouched key changed")
	}
}

func TestSelectUnchangedRestartsNothing(t *testing.T) {
	w := newWorld(t)
	k := newBotsK8s(t, w)
	newOllama(w)
	expect(t, selectModel(w, "llama3.2:3b"), http.StatusOK, `{"ok": true, "restart": []}`)
	checkPatches(t, k.patches())
}

func TestSelectMissingModelIs400(t *testing.T) {
	w := newWorld(t)
	k := newBotsK8s(t, w)
	newOllama(w)
	expect(t, selectModel(w, "mistral:7b"), http.StatusBadRequest, `{"error": "model_not_installed"}`)
	checkPatches(t, k.patches())
}

func TestSelectUntaggedMeansLatest(t *testing.T) {
	w := newWorld(t)
	newBotsK8s(t, w)
	o := newOllama(w)
	expect(t, selectModel(w, "qwen2.5"), http.StatusBadRequest, "")
	m := qwen()
	m["name"] = "qwen2.5:latest"
	o.add("qwen2.5:latest", m)
	expect(t, selectModel(w, "qwen2.5"), http.StatusOK, `{"ok": true, "restart": ["worldserver"]}`)
}

func TestSelectNotCheckedOutsideClusterOrWhenOllamaDown(t *testing.T) {
	w := newWorld(t)
	k := newBotsK8s(t, w)
	o := newOllama(w)
	o.up = false
	expect(t, selectModel(w, "mistral:7b"), http.StatusOK, `{"ok": true, "restart": ["worldserver"]}`)
	o.up = true
	k.setEnv("BOT_BRIDGE_URL", "http://host.lima.internal:11434/v1")
	expect(t, selectModel(w, "forevercore-bots"), http.StatusOK, `{"ok": true, "restart": ["worldserver"]}`)
	if k.envOf("BOT_BRIDGE_MODEL") != "forevercore-bots" {
		t.Errorf("model %v", k.envOf("BOT_BRIDGE_MODEL"))
	}
}

func TestSelectBadModelAndCompose(t *testing.T) {
	w := newWorld(t)
	newOllama(w)
	expect(t, selectModel(w, "a b"), http.StatusBadRequest, `{"error": "invalid_model"}`)
	expect(t, selectModel(w, "qwen2.5:0.5b"), http.StatusNotImplemented, `{"error": "not_supported"}`)
}

// ---------------- settings PUT of BOT_BRIDGE_MODEL ----------------

func putModel(w *world, model string) answer {
	return putSettings(w, map[string]any{"BOT_BRIDGE_MODEL": model})
}

func TestSettingsPutMissingModelIs400(t *testing.T) {
	w := newWorld(t)
	k := newBotsK8s(t, w)
	newOllama(w)
	expect(t, putModel(w, "mistral:7b"), http.StatusBadRequest,
		`{"error": "invalid_setting", "key": "BOT_BRIDGE_MODEL", "reason": "model_not_installed"}`)
	checkPatches(t, k.patches())
}

func TestSettingsPutInstalledModel(t *testing.T) {
	w := newWorld(t)
	k := newBotsK8s(t, w)
	newOllama(w)
	expect(t, putModel(w, "qwen2.5:0.5b"), http.StatusOK, `{"ok": true, "restart": ["worldserver"]}`)
	if k.envOf("BOT_BRIDGE_MODEL") != "qwen2.5:0.5b" {
		t.Errorf("model %v", k.envOf("BOT_BRIDGE_MODEL"))
	}
}

func TestSettingsPutModelOllamaUnreachableIsAllowed(t *testing.T) {
	w := newWorld(t)
	k := newBotsK8s(t, w)
	o := newOllama(w)
	o.up = false
	expect(t, putModel(w, "mistral:7b"), http.StatusOK, `{"ok": true, "restart": ["worldserver"]}`)
	if k.envOf("BOT_BRIDGE_MODEL") != "mistral:7b" {
		t.Errorf("model %v", k.envOf("BOT_BRIDGE_MODEL"))
	}
}

func TestSettingsPutModelNotCheckedOutsideCluster(t *testing.T) {
	w := newWorld(t)
	k := newBotsK8s(t, w)
	o := newOllama(w)
	k.setEnv("BOT_BRIDGE_URL", "http://host.lima.internal:11434/v1")
	expect(t, putModel(w, "forevercore-bots"), http.StatusOK, `{"ok": true, "restart": ["worldserver"]}`)
	if len(o.all()) != 0 {
		t.Errorf("asked Ollama %v", o.all())
	}
}

func TestSettingsPutUnchangedModelNotChecked(t *testing.T) {
	w := newWorld(t)
	newBotsK8s(t, w)
	o := newOllama(w)
	o.mu.Lock()
	delete(o.models, "llama3.2:3b")
	o.mu.Unlock()
	expect(t, putModel(w, "llama3.2:3b"), http.StatusOK, `{"ok": true, "restart": []}`)
	if len(o.all()) != 0 {
		t.Errorf("asked Ollama %v", o.all())
	}
}

// ---------------- RBAC ----------------

func TestOnlyOllamaAndForeverEnvAreTouched(t *testing.T) {
	w := newWorld(t)
	k := newBotsK8s(t, w)
	newOllama(w)
	modelGet(w)
	post(w, "/api/admin/bots/ollama", map[string]any{"on": false})
	post(w, "/api/admin/bots/ollama", map[string]any{"on": true})
	selectModel(w, "qwen2.5:0.5b")
	deleteModel(w, "llama3.2:3b")
	putModel(w, "llama3.2:3b")
	paths, methods, deployments := map[string]bool{}, map[string]bool{}, map[string]bool{}
	for _, c := range k.all() {
		paths[c.path], methods[c.method] = true, true
		if strings.HasPrefix(c.path, deploy) {
			deployments[c.method+" "+c.path] = true
		}
	}
	allowed := map[string]bool{
		cmNS + "forever-env":      true,
		cmNS + "overrides":        true,
		deploy + "bot-chat":       true,
		deploy + "bot-chat/scale": true,
	}
	for p := range paths {
		if !allowed[p] {
			t.Errorf("touched %s", p)
		}
	}
	for _, p := range []string{deploy + "bot-chat", deploy + "bot-chat/scale", cmNS + "forever-env"} {
		if !paths[p] {
			t.Errorf("never touched %s", p)
		}
	}
	if !reflect.DeepEqual(methods, map[string]bool{"GET": true, "PATCH": true}) {
		t.Errorf("methods %v", methods)
	}
	if !reflect.DeepEqual(
		deployments,
		map[string]bool{"GET " + deploy + "bot-chat": true, "PATCH " + deploy + "bot-chat/scale": true},
	) {
		t.Errorf("deployment calls %v", deployments)
	}
}

// ---------------- llama-gpu (llama.cpp on the GPU, models from Ollama's store) ----------------

func TestScaleAlsoScalesGPUServer(t *testing.T) {
	w := newWorld(t)
	k := newBotsK8s(t, w)
	k.setEnv("BOT_BRIDGE_URL", "http://llama-gpu:8080/v1")
	expect(t, post(w, "/api/admin/bots/ollama", map[string]any{"on": false}), http.StatusAccepted, "")
	checkPatches(t, k.patches(),
		[2]any{deploy + "bot-chat/scale", obj(`{"spec": {"replicas": 0}}`)},
		[2]any{deploy + "llama-gpu/scale", obj(`{"spec": {"replicas": 0}}`)})
}

func TestSelectRestartsGPUServer(t *testing.T) {
	w := newWorld(t)
	k := newBotsK8s(t, w)
	newOllama(w)
	k.setEnv("BOT_BRIDGE_URL", "http://llama-gpu:8080/v1")
	expect(t, selectModel(w, "qwen2.5:0.5b"), http.StatusOK, `{"ok": true, "restart": ["worldserver"]}`)
	p := k.patches()
	if len(p) != 2 || p[0][0] != cmNS+"forever-env" || p[1][0] != deploy+"llama-gpu" || restartedAt(t, p[1][1]) == "" {
		t.Errorf("patches %v", p)
	}
}

func TestSelectUnchangedDoesNotRestartGPUServer(t *testing.T) {
	w := newWorld(t)
	k := newBotsK8s(t, w)
	newOllama(w)
	k.setEnv("BOT_BRIDGE_URL", "http://llama-gpu:8080/v1")
	expect(t, selectModel(w, "llama3.2:3b"), http.StatusOK, `{"ok": true, "restart": []}`)
	checkPatches(t, k.patches())
}
