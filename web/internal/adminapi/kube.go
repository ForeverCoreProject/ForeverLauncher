// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: GPL-2.0-or-later

package adminapi

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/closer"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/py"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/pyjson"
)

// Start, stop and restart talk to the Kubernetes API with the pod's ServiceAccount (k8s/rbac.yaml grants exactly
// that); outside Kubernetes (Docker Compose) they answer 501.

var components = []string{worldserver, bnetserver}

// botsWorkloads run in the bots' namespace.
var botsWorkloads = []string{"bot-chat", "llama-gpu"}

func inCluster() bool { return os.Getenv("KUBERNETES_SERVICE_HOST") != "" }

func (a *API) namespace() string {
	data, err := os.ReadFile(filepath.Join(a.SADir, "namespace"))
	if err != nil {
		return "forever"
	}
	if ns := py.Strip(string(data)); ns != "" {
		return ns
	}
	return "forever"
}

// The realm and the bots' chat model can run in namespaces of their own (ForeverDeploy: realm-forever, bots); each
// defaults to the website's own. The realm's world server may run under another workload name (world-normal); the API
// still calls it worldserver.

func (a *API) realmNamespace() string {
	if ns := os.Getenv("REALM_NAMESPACE"); ns != "" {
		return ns
	}
	return a.namespace()
}

func (a *API) botsNamespace() string {
	if ns := os.Getenv("BOTS_NAMESPACE"); ns != "" {
		return ns
	}
	return a.namespace()
}

func (a *API) workloadName(name string) string {
	if name == worldserver {
		return a.cfg.WorldWorkload
	}
	return name
}

// namespaceOf is the namespace a service the API names runs in.
func (a *API) namespaceOf(name string) string {
	switch name {
	case worldserver:
		return a.realmNamespace()
	case botsWorkloads[0], botsWorkloads[1]:
		return a.botsNamespace()
	}
	return a.namespace()
}

// kubeError is a call the Kubernetes API refused (status) or that did not reach it (status 0).
type kubeError struct {
	msg    string
	status int
}

func (e *kubeError) Error() string { return e.msg }

// kubeStatus is the status of a failed Kubernetes call, and whether err is one.
func kubeStatus(err error) (int, bool) {
	var k *kubeError
	if errors.As(err, &k) {
		return k.status, true
	}
	return 0, false
}

// kubeClient is the client of one call: the test's, or one with the ServiceAccount's token and CA read now.
func (a *API) kubeClient() (*http.Client, string, error) {
	if a.KubeHTTP != nil {
		return a.KubeHTTP, "", nil
	}
	tok, err := os.ReadFile(filepath.Join(a.SADir, "token"))
	if err != nil {
		return nil, "", err
	}
	ca, err := os.ReadFile(filepath.Join(a.SADir, "ca.crt"))
	if err != nil {
		return nil, "", err
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(ca) {
		return nil, "", errors.New("SSLError")
	}
	// trust_env, as httpx: HTTPS_PROXY and NO_PROXY apply
	transport := &http.Transport{
		Proxy:           http.ProxyFromEnvironment,
		TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12},
	}
	return &http.Client{Transport: transport, Timeout: 10 * time.Second}, "Bearer " + py.Strip(string(tok)), nil
}

// kube is one call of the Kubernetes API: the decoded answer, a *kubeError when it fails, or another error when its
// answer is not JSON (which the Python website did not catch: a 500).
func (a *API) kube(ctx context.Context, method, path string, body any, params url.Values) (any, error) {
	client, auth, err := a.kubeClient()
	if err != nil {
		return nil, &kubeError{msg: errorName(err)}
	}
	var reader io.Reader
	if body != nil {
		data, merr := pyjson.Marshal(body)
		if merr != nil {
			return nil, merr
		}
		reader = bytes.NewReader(data)
	}
	target := strings.TrimRight(a.KubeURL, "/") + path
	if len(params) > 0 {
		target += "?" + params.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, method, target, reader)
	if err != nil {
		return nil, &kubeError{msg: errorName(err)}
	}
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	if method == http.MethodPatch {
		req.Header.Set("Content-Type", "application/merge-patch+json")
	} else if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := client.Do(req)
	if err != nil {
		return nil, &kubeError{msg: errorName(err)}
	}
	defer func() { closer.Check(res.Body.Close()) }()
	data, err := io.ReadAll(res.Body)
	if err != nil {
		return nil, &kubeError{msg: errorName(err)}
	}
	if res.StatusCode >= 300 {
		return nil, &kubeError{msg: fmt.Sprintf("HTTP %d %s %s", res.StatusCode, method, path), status: res.StatusCode}
	}
	return pyjson.Loads(data)
}

func (a *API) workloadPath(kind, name, sub string) string {
	return "/apis/apps/v1/namespaces/" + a.namespaceOf(name) + "/" + kind + "/" + a.workloadName(name) + sub
}

func (a *API) podsPath(name, pod string) string {
	p := "/api/v1/namespaces/" + a.namespaceOf(name) + "/pods"
	if pod != "" {
		p += "/" + pod
	}
	return p
}

// workload is the workload that runs name: its Deployment (the kustomize manifests), or its StatefulSet when there is
// no Deployment (kind-compose runs every service as a StatefulSet). It returns the API's resource name and the object.
func (a *API) workload(ctx context.Context, name string) (string, any, error) {
	dep, err := a.kube(ctx, http.MethodGet, a.workloadPath("deployments", name, ""), nil, nil)
	if err == nil {
		return "deployments", dep, nil
	}
	if status, ok := kubeStatus(err); !ok || status != http.StatusNotFound {
		return "", nil, err
	}
	sts, err := a.kube(ctx, http.MethodGet, a.workloadPath("statefulsets", name, ""), nil, nil)
	return "statefulsets", sts, err
}

// get is v.get(key, {}) along a path of keys.
func get(v any, keys ...string) any {
	for _, k := range keys {
		v = pyjson.Get(v, k)
	}
	return v
}

// podSelector is the label selector of the workload's pods, from its own spec.selector (kind-compose labels its pods
// kind-compose/service=<name>, the kustomize manifests app=<name>).
func podSelector(workload any, name string) string {
	labels := pyjson.As[*pyjson.Object](get(workload, "spec", "selector", "matchLabels"))
	if labels.Len() == 0 {
		return "app=" + name
	}
	keys := append([]string(nil), labels.Keys()...)
	sort.Strings(keys)
	parts := make([]string, len(keys))
	for i, k := range keys {
		v, _ := labels.Get(k)
		parts[i] = k + "=" + pyjson.Str(v)
	}
	return strings.Join(parts, ",")
}

// intOf is int(v or 0) of a decoded value.
func intOf(v any) int64 {
	if !pyjson.Truthy(v) {
		return 0
	}
	n, _ := pyInt(v)
	return n
}

// intOr is int(obj.get(key, def) or 0).
func intOr(obj any, key string, def int64) int64 {
	if !pyjson.Has(obj, key) {
		return def
	}
	return intOf(pyjson.Get(obj, key))
}

func workloadReady(kind string, workload any) bool {
	spec, status := pyjson.Get(workload, "spec"), pyjson.Get(workload, "status")
	replicas := intOr(spec, "replicas", 1)
	ready := replicas > 0 && intOf(pyjson.Get(status, "readyReplicas")) >= replicas
	// a StatefulSet that updates OnDelete keeps updatedReplicas behind until its pods are recreated: readiness is
	// what counts there
	if kind == "deployments" {
		ready = ready && intOf(pyjson.Get(status, "updatedReplicas")) >= replicas
	}
	return ready
}

// mainContainer is the workload's container of that name, else its first, else none.
func mainContainer(workload any, names ...string) any {
	list := pyjson.As[[]any](get(workload, "spec", "template", "spec", "containers"))
	for _, c := range list {
		for _, n := range names {
			if eqStr(pyjson.Get(c, "name"), n) {
				return c
			}
		}
	}
	if len(list) > 0 {
		return list[0]
	}
	return pyjson.NewObject()
}

func component(name string) *pyjson.Object {
	return pyjson.Obj("name", name, "state", "unknown", "ready", false, "replicas", 0, "image", "", "restarts", 0,
		"since", nil)
}

func (a *API) kubeComponent(ctx context.Context, name string) (*pyjson.Object, error) {
	result := component(name)
	kind, dep, err := a.workload(ctx, name)
	var pods any
	if err == nil {
		pods, err = a.kube(
			ctx,
			http.MethodGet,
			a.podsPath(name, ""),
			nil,
			url.Values{"labelSelector": {podSelector(dep, name)}},
		)
	}
	if err != nil {
		if _, ok := kubeStatus(err); !ok {
			return nil, err
		}
		slog.Warn("kubernetes status", "of", name, "error", err.Error())
		return result, nil
	}
	spec := pyjson.Get(dep, "spec")
	replicas := intOr(spec, "replicas", 1)
	main := mainContainer(dep, name, a.workloadName(name))
	mainName := pyjson.Get(main, "name")
	ready := workloadReady(kind, dep)
	var restarts int64
	var since any
	items := pyjson.As[[]any](pyjson.Get(pods, "items"))
	for _, pod := range items {
		if pyjson.Truthy(get(pod, "metadata", "deletionTimestamp")) {
			continue
		}
		statuses := pyjson.As[[]any](get(pod, "status", "containerStatuses"))
		for _, cs := range statuses {
			if !equal(pyjson.Get(cs, "name"), mainName) {
				continue
			}
			n, _ := pyInt(orDefault(cs, "restartCount", int64(0)))
			restarts += n
			started := get(cs, "state", "running", "startedAt")
			if s, ok := started.(string); ok && s != "" {
				if prev, ok := since.(string); !ok || s > prev {
					since = s
				}
			}
		}
	}
	state := "starting"
	switch {
	case replicas == 0:
		state = "stopped"
	case ready:
		state = "running"
	}
	image := orDefault(main, "image", "")
	result.Set("state", state)
	result.Set("ready", ready)
	result.Set("replicas", replicas)
	result.Set("image", image)
	result.Set("restarts", restarts)
	result.Set("since", since)
	return result, nil
}

// orDefault is obj.get(key, def).
func orDefault(obj any, key string, def any) any {
	if pyjson.Has(obj, key) {
		return pyjson.Get(obj, key)
	}
	return def
}

// act starts (1 replica), stops (0) or restarts the workload of name.
func (a *API) act(ctx context.Context, action, name string) error {
	kind, workload, err := a.workload(ctx, name)
	if err != nil {
		return err
	}
	if action != actRestart {
		replicas := 0
		if action == actStart {
			replicas = 1
		}
		_, err = a.kube(ctx, http.MethodPatch, a.workloadPath(kind, name, "/scale"),
			pyjson.Obj("spec", pyjson.Obj("replicas", replicas)), nil)
		return err
	}
	strategy := get(workload, "spec", "updateStrategy", "type")
	if kind == "statefulsets" && eqStr(strategy, "OnDelete") {
		// a template change does not restart OnDelete pods: delete them, and the StatefulSet recreates them
		var pods any
		pods, err = a.kube(ctx, http.MethodGet, a.podsPath(name, ""), nil,
			url.Values{"labelSelector": {podSelector(workload, name)}})
		if err != nil {
			return err
		}
		items := pyjson.As[[]any](pyjson.Get(pods, "items"))
		for _, pod := range items {
			podName := pyjson.Str(get(pod, "metadata", "name"))
			if _, derr := a.kube(ctx, http.MethodDelete, a.podsPath(name, podName), nil, nil); derr != nil {
				return derr
			}
		}
		return nil
	}
	stamp := a.Now().UTC().Format("2006-01-02T15:04:05Z")
	_, err = a.kube(ctx, http.MethodPatch, a.workloadPath(kind, name, ""), pyjson.Obj("spec", pyjson.Obj("template",
		pyjson.Obj("metadata", pyjson.Obj("annotations", pyjson.Obj("kubectl.kubernetes.io/restartedAt", stamp))))), nil)
	return err
}
