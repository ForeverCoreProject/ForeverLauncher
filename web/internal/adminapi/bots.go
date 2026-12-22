// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: GPL-2.0-or-later

package adminapi

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/netip"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/closer"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/logsafe"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/py"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/pyjson"
)

// The bots' chat model (/api/admin/bots/...). The bot-bridge sidecar (in the worldserver pod) asks an OpenAI-compatible
// server at BOT_BRIDGE_URL for model BOT_BRIDGE_MODEL, both from the ConfigMap forever-env. In the cluster that
// server is the bot-chat Deployment and Service (Ollama). From here the launcher lists, pulls and deletes Ollama's
// models, starts and stops Ollama, and picks the model the bots use.
//
// Ollama is reached at OLLAMA_URL, by default BOT_BRIDGE_URL without its /v1, else http://bot-chat:11434.

const (
	ollamaDeployment = "bot-chat"
	ollamaContainer  = "ollama"
	// gpuDeployment is llama.cpp serving the active model from Ollama's store on the GPU; Ollama stays for downloads.
	gpuDeployment    = "llama-gpu"
	defaultOllamaURL = "http://bot-chat:11434"
)

// pullState is the current (or last) pull, kept until the next one starts.
type pullState struct {
	err       any // nil or the error's text
	model     string
	status    string
	started   string
	completed int64
	total     int64
	done      bool
}

func (p *pullState) json() *pyjson.Object {
	return pyjson.Obj("model", p.model, "status", p.status, "completed", p.completed, "total", p.total,
		"done", p.done, "error", p.err, "started", p.started)
}

func (a *API) now() string { return a.Now().UTC().Format("2006-01-02T15:04:05Z") }

var ipv6Future = regexp.MustCompile(`\Av[a-fA-F0-9]+\..+\z`)

// bridgeHost is urlsplit(url).hostname, lowercased; "" where urlsplit raised ValueError.
func bridgeHost(raw string) string {
	netloc := py.URLSplit(raw, "").Netloc
	if strings.Contains(netloc, "[") != strings.Contains(netloc, "]") {
		return ""
	}
	if _, after, ok := strings.Cut(netloc, "["); ok {
		bracketed, _, _ := strings.Cut(after, "]")
		if strings.HasPrefix(bracketed, "v") {
			if !ipv6Future.MatchString(bracketed) {
				return ""
			}
		} else if ip, err := netip.ParseAddr(bracketed); err != nil || ip.Is4() {
			return ""
		}
	}
	hostinfo := netloc
	if i := strings.LastIndex(netloc, "@"); i >= 0 {
		hostinfo = netloc[i+1:]
	}
	var host string
	if _, after, ok := strings.Cut(hostinfo, "["); ok {
		host, _, _ = strings.Cut(after, "]")
	} else {
		host, _, _ = strings.Cut(hostinfo, ":")
	}
	name, zone, hasZone := strings.Cut(host, "%")
	if hasZone {
		return strings.ToLower(name) + "%" + zone
	}
	return strings.ToLower(name)
}

func (a *API) serviceHosts(name string) []string {
	service := name + "." + a.botsNamespace()
	return []string{name, service, service + ".svc", service + ".svc.cluster.local"}
}

func hostIn(host string, hosts []string) bool {
	for _, h := range hosts {
		if h == host {
			return true
		}
	}
	return false
}

// bridgeOnGPU reports whether the bridge talks to the in-cluster llama-gpu Service.
func (a *API) bridgeOnGPU(bridgeURL string) bool {
	return hostIn(bridgeHost(bridgeURL), a.serviceHosts(gpuDeployment))
}

// bridgeInCluster reports whether the bridge talks to a model server in the cluster: the Ollama Service, or
// llama-gpu (which serves models from Ollama's store).
func (a *API) bridgeInCluster(bridgeURL string) bool {
	host := bridgeHost(bridgeURL)
	return hostIn(host, a.serviceHosts(ollamaDeployment)) || hostIn(host, a.serviceHosts(gpuDeployment))
}

func (a *API) ollamaURL() string {
	if explicit := py.Strip(os.Getenv("OLLAMA_URL")); explicit != "" {
		return strings.TrimRight(explicit, "/")
	}
	bridge := strings.TrimRight(py.Strip(os.Getenv("BOT_BRIDGE_URL")), "/")
	// llama-gpu is not Ollama: models are still managed by the Ollama Service
	if bridge != "" && !a.bridgeOnGPU(bridge) {
		return strings.TrimSuffix(bridge, "/v1")
	}
	return defaultOllamaURL
}

// fullName is Ollama's name for a model: without a tag it means :latest.
func fullName(model string) string {
	last := model
	if i := strings.LastIndex(model, "/"); i >= 0 {
		last = model[i+1:]
	}
	if strings.Contains(last, ":") {
		return model
	}
	return model + ":latest"
}

func validModel(v any) (string, error) {
	text, bad := validate(ByKey[modelKey], v)
	if bad != nil {
		return "", fail(http.StatusBadRequest, "invalid_model")
	}
	return text, nil
}

// bridgeEnv is forever-env's data in Kubernetes, else this process's environment (Docker Compose).
func (a *API) bridgeEnv(ctx context.Context) (map[string]string, error) {
	if !inCluster() {
		env := map[string]string{}
		for _, kv := range os.Environ() {
			k, v, _ := strings.Cut(kv, "=")
			env[k] = v
		}
		return env, nil
	}
	cm, err := a.kube(ctx, http.MethodGet, a.configMapPath(a.cfg.RealmEnvConfigMap), nil, nil)
	if err != nil {
		return nil, orchestratorError(err, "bots: reading "+a.cfg.RealmEnvConfigMap+" failed")
	}
	return envMap(data(cm)), nil
}

func activeModel(env map[string]string) string {
	if m := env[modelKey]; m != "" {
		return m
	}
	return pyjson.Str(ByKey[modelKey].Default)
}

// ollamaError is a call Ollama refused (status) or that did not reach it (status 0).
type ollamaError struct {
	msg    string
	status int
}

func (e *ollamaError) Error() string { return e.msg }

func (a *API) ollamaClient(timeout time.Duration) *http.Client {
	if a.OllamaHTTP != nil {
		return a.OllamaHTTP
	}
	return &http.Client{Timeout: timeout}
}

// errorText is Ollama's {"error": ...}, else "HTTP <status>".
func errorText(status int, body []byte) string {
	v, err := pyjson.Loads(body)
	if o, ok := v.(*pyjson.Object); err == nil && ok {
		if e := pyjson.Get(o, "error"); pyjson.Truthy(e) {
			return pyjson.Str(e)
		}
	}
	return fmt.Sprintf("HTTP %d", status)
}

func (a *API) ollamaRequest(ctx context.Context, method, path string, body any) (*http.Request, error) {
	var reader io.Reader
	if body != nil {
		data, err := pyjson.Marshal(body)
		if err != nil {
			return nil, err
		}
		reader = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, a.ollamaURL()+path, reader)
	if err != nil {
		return nil, &ollamaError{msg: "UnsupportedProtocol"}
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	return req, nil
}

func (a *API) ollama(ctx context.Context, method, path string, body any, timeout time.Duration) (any, error) {
	req, err := a.ollamaRequest(ctx, method, path, body)
	if err != nil {
		return nil, err
	}
	client := a.ollamaClient(timeout)
	if a.OllamaHTTP != nil {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
		req = req.WithContext(ctx)
	}
	res, err := client.Do(req)
	if err != nil {
		return nil, &ollamaError{msg: errorName(err)}
	}
	defer func() { closer.Check(res.Body.Close()) }()
	raw, err := io.ReadAll(res.Body)
	if err != nil {
		return nil, &ollamaError{msg: errorName(err)}
	}
	if res.StatusCode >= 300 {
		return nil, &ollamaError{msg: errorText(res.StatusCode, raw), status: res.StatusCode}
	}
	v, err := pyjson.Loads(raw)
	if err != nil {
		return pyjson.NewObject(), nil
	}
	return v, nil
}

// installedModels is Ollama's models: name, size and modified.
func (a *API) installedModels(ctx context.Context) ([]*pyjson.Object, error) {
	tags, err := a.ollama(ctx, http.MethodGet, "/api/tags", nil, 5*time.Second)
	if err != nil {
		return nil, err
	}
	list := pyjson.As[[]any](pyjson.Get(tags, "models"))
	out := []*pyjson.Object{}
	for _, m := range list {
		name := pyjson.Or(pyjson.Get(m, "name"), pyjson.Get(m, "model"))
		if !pyjson.Truthy(name) {
			continue
		}
		size, _ := pyInt(pyjson.Or(pyjson.Get(m, "size"), int64(0)))
		out = append(out, pyjson.Obj("name", pyjson.Str(name), "size", size, "modified", pyjson.Get(m, "modified_at")))
	}
	return out, nil
}

func (a *API) ollamaVersion(ctx context.Context) any {
	v, err := a.ollama(ctx, http.MethodGet, "/api/version", nil, 5*time.Second)
	if err != nil {
		return nil
	}
	return pyjson.Get(v, "version")
}

// modelMissing is true only when the bridge uses the in-cluster Ollama, Ollama answers, and model is not installed.
// A stopped or unreachable Ollama never blocks: it cannot say, and the model can be pulled once it runs.
func (a *API) modelMissing(ctx context.Context, env map[string]string, model string) (bool, error) {
	if !a.bridgeInCluster(env["BOT_BRIDGE_URL"]) {
		return false, nil
	}
	models, err := a.installedModels(ctx)
	if err != nil {
		var oe *ollamaError
		if !errors.As(err, &oe) {
			return false, err
		}
		slog.Info("bots: Ollama unreachable, model not checked", "error", err.Error(), "model", logsafe.Clean(model))
		return false, nil
	}
	for _, m := range models {
		if fullName(pyjson.Text(pyjson.Get(m, "name"))) == fullName(model) {
			return false, nil
		}
	}
	return true, nil
}

// splitLines splits a stream as httpx's aiter_lines did: on every line end of Python's str.splitlines.
func splitLines(data []byte, atEOF bool) (int, []byte, error) {
	for i := 0; i < len(data); {
		r, size := utf8.DecodeRune(data[i:])
		if r == utf8.RuneError && size <= 1 && !atEOF && !utf8.FullRune(data[i:]) {
			return 0, nil, nil
		}
		switch r {
		case '\r':
			if i+1 >= len(data) && !atEOF {
				return 0, nil, nil // a \n may follow
			}
			if i+1 < len(data) && data[i+1] == '\n' {
				return i + 2, data[:i], nil
			}
			return i + 1, data[:i], nil
		case '\n', '\v', '\f', 0x1c, 0x1d, 0x1e, 0x85, 0x2028, 0x2029:
			return i + size, data[:i], nil
		}
		i += size
	}
	if atEOF && len(data) > 0 {
		return len(data), data, nil
	}
	return 0, nil, nil
}

// pullIdle is how long a pull waits for Ollama's next line.
const pullIdle = 300 * time.Second

// runPull pulls model with Ollama's streamed /api/pull, keeping the pull's state up to date line by line.
func (a *API) runPull(state *pullState, model string) {
	set := func(f func()) {
		a.pullMu.Lock()
		f()
		a.pullMu.Unlock()
	}
	defer func() {
		set(func() {
			state.done = true
			a.pulling = false
		})
		slog.Info("bots: pull finished", "model", logsafe.Clean(model), "error", state.err, "status", state.status)
	}()
	fail := func(text string) { set(func() { state.err = text }) }
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req, err := a.ollamaRequest(ctx, http.MethodPost, "/api/pull", pyjson.Obj("model", model, "stream", true))
	if err != nil {
		fail(err.Error())
		return
	}
	client := a.OllamaHTTP
	if client == nil {
		client = &http.Client{Transport: &http.Transport{
			ResponseHeaderTimeout: pullIdle, TLSHandshakeTimeout: 10 * time.Second,
		}}
	}
	watchdog := time.AfterFunc(pullIdle, cancel)
	defer watchdog.Stop()
	res, err := client.Do(req)
	if err != nil {
		fail(errorName(err))
		return
	}
	defer func() { closer.Check(res.Body.Close()) }()
	if res.StatusCode >= 300 {
		raw, rerr := io.ReadAll(res.Body)
		if rerr != nil {
			fail(errorName(rerr))
			return
		}
		fail(errorText(res.StatusCode, raw))
		return
	}
	lines := bufio.NewScanner(res.Body)
	lines.Buffer(make([]byte, 64*1024), 16<<20)
	lines.Split(splitLines)
	for lines.Scan() {
		watchdog.Reset(pullIdle)
		line := strings.ToValidUTF8(lines.Text(), "\ufffd")
		if py.Strip(line) == "" {
			continue
		}
		event, err := pyjson.Loads([]byte(line))
		if err != nil {
			continue
		}
		if _, ok := event.(*pyjson.Object); !ok {
			fail("AttributeError") // event.get on a list or a number
			return
		}
		if e := pyjson.Get(event, "error"); pyjson.Truthy(e) {
			fail(pyjson.Str(e))
			return
		}
		var failed string
		set(func() {
			state.status = pyjson.Str(orDefault(event, "status", state.status))
			if pyjson.Has(event, "total") {
				var total, completed int64
				if total, failed = pyInt(pyjson.Or(pyjson.Get(event, "total"), int64(0))); failed != "" {
					return
				}
				state.total = total
				if completed, failed = pyInt(pyjson.Or(pyjson.Get(event, "completed"), int64(0))); failed == "" {
					state.completed = completed
				}
			}
		})
		if failed != "" {
			fail(failed)
			return
		}
		if state.status == "success" {
			set(func() { state.completed = state.total })
			return
		}
	}
	if err := lines.Err(); err != nil {
		fail(errorName(err))
		return
	}
	fail("incomplete")
}

// GetModel is GET /api/admin/bots/model.
func (a *API) GetModel(r *http.Request) (int, any, error) {
	if _, err := a.Authenticate(r); err != nil {
		return 0, nil, err
	}
	ctx := r.Context()
	env, err := a.bridgeEnv(ctx)
	if err != nil {
		return 0, nil, err
	}
	bridgeURL := env["BOT_BRIDGE_URL"]
	var deployment *pyjson.Object
	var deployErr error
	var models []*pyjson.Object
	var reachable bool
	var version any
	var modelsErr error
	var wg sync.WaitGroup
	wg.Go(func() { deployment, deployErr = a.ollamaDeployment(ctx) })
	wg.Go(func() {
		models, modelsErr = a.installedModels(ctx)
		var oe *ollamaError
		if errors.As(modelsErr, &oe) {
			models, modelsErr = []*pyjson.Object{}, nil
			return
		}
		reachable = modelsErr == nil
	})
	wg.Go(func() { version = a.ollamaVersion(ctx) })
	wg.Wait()
	if err := errors.Join(deployErr, modelsErr); err != nil {
		return 0, nil, err
	}
	if !reachable {
		version = nil
	}
	ollama := deployment.Copy()
	ollama.Set("reachable", reachable)
	ollama.Set("version", version)
	list := make([]any, len(models))
	for i, m := range models {
		list[i] = m
	}
	var pull any
	a.pullMu.Lock()
	if a.pull != nil {
		pull = a.pull.json()
	}
	a.pullMu.Unlock()
	var bridgeText *string
	if v, ok := env["BOT_BRIDGE"]; ok {
		bridgeText = &v
	}
	return http.StatusOK, pyjson.Obj(
		"in_cluster", a.bridgeInCluster(bridgeURL),
		"bridge_on", parse(ByKey["BOT_BRIDGE"], bridgeText) == true,
		"bridge_url", bridgeURL,
		"active_model", activeModel(env),
		"ollama", ollama,
		"models", list,
		"pull", pull,
	), nil
}

func (a *API) ollamaDeployment(ctx context.Context) (*pyjson.Object, error) {
	result := pyjson.Obj("replicas", 0, "ready", false, "image", "")
	if !inCluster() {
		return result, nil
	}
	_, dep, err := a.workload(ctx, ollamaDeployment)
	if err != nil {
		if _, ok := kubeStatus(err); !ok {
			return nil, err
		}
		slog.Warn("bots: reading the bot-chat workload failed", "error", err.Error())
		return result, nil
	}
	spec, status := pyjson.Get(dep, "spec"), pyjson.Get(dep, "status")
	replicas := intOr(spec, "replicas", 1)
	main := mainContainer(dep, ollamaContainer)
	result.Set("replicas", replicas)
	result.Set("ready", replicas > 0 && intOf(pyjson.Get(status, "readyReplicas")) >= replicas)
	result.Set("image", orDefault(main, "image", ""))
	return result, nil
}

// Pull is POST /api/admin/bots/model/pull: it starts pulling a model in the background; one at a time.
func (a *API) Pull(r *http.Request) (int, any, error) {
	who, err := a.Authenticate(r)
	if err != nil {
		return 0, nil, err
	}
	body, err := jsonBody(r)
	if err != nil {
		return 0, nil, err
	}
	model, err := validModel(pyjson.Get(body, "model"))
	if err != nil {
		return 0, nil, err
	}
	a.pullMu.Lock()
	if a.pulling {
		a.pullMu.Unlock()
		return 0, nil, fail(http.StatusConflict, "pull_running")
	}
	state := &pullState{model: model, status: "starting", started: a.now()}
	a.pull, a.pulling = state, true
	a.pullMu.Unlock()
	a.pulls.Go(func() { a.runPull(state, model) })
	slog.Info("admin bots: pull", "admin", logsafe.Clean(who.String()), "model", logsafe.Clean(model))
	return http.StatusAccepted, pyjson.Obj("ok", true), nil
}

// DeleteModel is DELETE /api/admin/bots/model/{name}: never the model the bots use.
func (a *API) DeleteModel(r *http.Request, name string) (int, any, error) {
	who, err := a.Authenticate(r)
	if err != nil {
		return 0, nil, err
	}
	model, err := validModel(name)
	if err != nil {
		return 0, nil, err
	}
	ctx := r.Context()
	env, err := a.bridgeEnv(ctx)
	if err != nil {
		return 0, nil, err
	}
	if fullName(model) == fullName(activeModel(env)) {
		return 0, nil, fail(http.StatusConflict, "model_active")
	}
	ollamaFailed := func(err error) error {
		var oe *ollamaError
		if !errors.As(err, &oe) {
			return err
		}
		if oe.status == http.StatusNotFound {
			return fail(http.StatusNotFound, "model_not_installed")
		}
		slog.Warn("admin bots: delete failed", "admin", logsafe.Clean(who.String()), "model", logsafe.Clean(model),
			"error", err.Error())
		return fail(http.StatusBadGateway, "ollama_unavailable")
	}
	models, err := a.installedModels(ctx)
	if err != nil {
		return 0, nil, ollamaFailed(err)
	}
	var installed string
	found := false
	for _, m := range models {
		n := pyjson.Text(pyjson.Get(m, "name"))
		if fullName(n) == fullName(model) {
			installed, found = n, true // the last of a name, as a dict built from the list keeps
		}
	}
	if !found {
		return 0, nil, fail(http.StatusNotFound, "model_not_installed")
	}
	if _, err := a.ollama(
		ctx,
		http.MethodDelete,
		"/api/delete",
		pyjson.Obj("model", installed),
		30*time.Second,
	); err != nil {
		return 0, nil, ollamaFailed(err)
	}
	slog.Info("admin bots: deleted", "admin", logsafe.Clean(who.String()), "model", logsafe.Clean(model))
	return http.StatusOK, pyjson.Obj("ok", true), nil
}

// ScaleOllama is POST /api/admin/bots/ollama: {"on": bool} starts or stops Ollama, and llama-gpu with it when the
// bots are served on the GPU.
func (a *API) ScaleOllama(r *http.Request) (int, any, error) {
	who, err := a.Authenticate(r)
	if err != nil {
		return 0, nil, err
	}
	body, err := jsonBody(r)
	if err != nil {
		return 0, nil, err
	}
	on, ok := pyjson.Get(body, "on").(bool)
	if !ok {
		return 0, nil, fail(http.StatusBadRequest, "bad_request")
	}
	if !inCluster() {
		return 0, nil, fail(http.StatusNotImplemented, "not_supported")
	}
	action := actStop
	if on {
		action = actStart
	}
	slog.Info("admin bots: ollama", "admin", logsafe.Clean(who.String()), "action", action)
	ctx := r.Context()
	err = a.act(ctx, action, ollamaDeployment)
	if err == nil {
		var cm any
		if cm, err = a.kube(ctx, http.MethodGet, a.configMapPath(a.cfg.RealmEnvConfigMap), nil, nil); err == nil &&
			a.bridgeOnGPU(pyjson.Str(orDefault(data(cm), "BOT_BRIDGE_URL", ""))) {
			err = a.act(ctx, action, gpuDeployment)
		}
	}
	if err != nil {
		return 0, nil, orchestratorError(err, "admin "+who.String()+": bots: scaling ollama failed")
	}
	return http.StatusAccepted, pyjson.Obj("ok", true), nil
}

// SelectModel is POST /api/admin/bots/model/select: the model the bots use, which must be installed when the bridge
// uses the in-cluster Ollama and Ollama answers.
func (a *API) SelectModel(r *http.Request) (int, any, error) {
	who, err := a.Authenticate(r)
	if err != nil {
		return 0, nil, err
	}
	body, err := jsonBody(r)
	if err != nil {
		return 0, nil, err
	}
	model, err := validModel(pyjson.Get(body, "model"))
	if err != nil {
		return 0, nil, err
	}
	if !inCluster() {
		return 0, nil, fail(http.StatusNotImplemented, "not_supported")
	}
	ctx := r.Context()
	envCM, err := a.kube(ctx, http.MethodGet, a.configMapPath(a.cfg.RealmEnvConfigMap), nil, nil)
	if err != nil {
		return 0, nil, orchestratorError(err, "admin "+who.String()+": bots: reading forever-env failed")
	}
	env := envMap(data(envCM))
	if cur, ok := env[modelKey]; ok && cur == model {
		return http.StatusOK, pyjson.Obj("ok", true, "restart", []any{}), nil
	}
	missing, err := a.modelMissing(ctx, env, model)
	if err != nil {
		return 0, nil, err
	}
	if missing {
		return 0, nil, fail(http.StatusBadRequest, "model_not_installed")
	}
	build := func(cm any) (*pyjson.Object, []string) {
		if p := lookup(data(cm), modelKey); p != nil && *p == model {
			return pyjson.NewObject(), nil
		}
		return pyjson.Obj(modelKey, model), []string{modelKey}
	}
	changed, err := a.patchConfigMap(ctx, a.cfg.RealmEnvConfigMap, envCM, build)
	if err != nil {
		return 0, nil, orchestratorError(err, "admin "+who.String()+": bots: writing "+modelKey+" failed")
	}
	restart := []any{}
	if len(changed) > 0 {
		slog.Info("admin bots: model", "admin", logsafe.Clean(who.String()), "model", logsafe.Clean(model))
		// llama-gpu loads the model named in forever-env when it starts: restart it so it serves the new one
		if a.bridgeOnGPU(env["BOT_BRIDGE_URL"]) {
			if err := a.act(ctx, actRestart, gpuDeployment); err != nil {
				return 0, nil, orchestratorError(err, "admin "+who.String()+": bots: restarting llama-gpu failed")
			}
		}
		restart = []any{worldserver}
	}
	return http.StatusOK, pyjson.Obj("ok", true, "restart", restart), nil
}
