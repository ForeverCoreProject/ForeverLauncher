// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: GPL-2.0-or-later

package site

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"sync"

	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/accounts"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/adminapi"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/closer"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/logsafe"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/py"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/pyjson"
)

// Reading the cluster: the realm groups' world servers, Argo CD's applications and Kargo's stages and freight.

// kubeGet is a GET of the Kubernetes API, {} when it fails (the page then shows what it could read). An answer that
// is not JSON is an error, which Python did not catch either.
func (a *AdminSite) kubeGet(ctx context.Context, path string, params url.Values) (any, error) {
	v, err := a.Kube.Kube(ctx, http.MethodGet, path, nil, params)
	if adminapi.IsKubeError(err) {
		slog.Warn("kubernetes", "path", path, "error", logsafe.Clean(err.Error()))
		return pyjson.NewObject(), nil
	}
	return v, err
}

// both runs two calls at once, as asyncio.gather did.
func both(f, g func() (any, error)) (any, any, error) {
	var wg sync.WaitGroup
	var a, b any
	var errA, errB error
	wg.Add(1)
	go func() { defer wg.Done(); a, errA = f() }()
	b, errB = g()
	wg.Wait()
	if errA != nil {
		return nil, nil, errA
	}
	return a, b, errB
}

// tagOf is an image reference's tag, or "".
func tagOf(image string) string {
	last := image[strings.LastIndex(image, "/")+1:]
	if !strings.Contains(last, ":") {
		return ""
	}
	return image[strings.LastIndex(image, ":")+1:]
}

// realmInfo is a world server of a realm group, with its realm's settings and who is online.
type realmInfo struct {
	Group, Name, Realm, ID, Version, State, CharactersDB string
	Key, URL, Ruleset, Scene                             string
	Players                                              []string
	Replicas, Restarts, Bots                             int64
	PlayersKnown                                         bool
}

var charactersDB = regexp.MustCompile(`^[A-Za-z0-9_]{1,64}\z`)

// playersOn is (the real players online, the bots online) on one realm, from its characters database.
func (a *AdminSite) playersOn(ctx context.Context, db string) ([]string, int64, error) {
	if !charactersDB.MatchString(db) {
		return []string{}, 0, nil
	}
	var total int64
	if err := a.DB.QueryRowContext(ctx, "SELECT COUNT(*) FROM `"+db+"`.characters WHERE online = 1").
		Scan(&total); err != nil {
		return nil, 0, err
	}
	query := "SELECT c.name FROM `" + db + "`.characters c LEFT JOIN auth.account a ON a.id = c.account " +
		"WHERE c.online = 1 AND c.account <> ? AND COALESCE(a.email, '') NOT LIKE ? %s ORDER BY c.name"
	args := []any{accounts.AHBotAccount, "%" + accounts.BotEmailSuffix}
	rows, err := a.DB.QueryContext(ctx, fmt.Sprintf(query,
		"AND c.account NOT IN (SELECT account_id FROM `"+db+"`.playerbot_v2_account)"), args...)
	if adminapi.ProgrammingError(err) {
		rows, err = a.DB.QueryContext(ctx, fmt.Sprintf(query, ""), args...)
	}
	if err != nil {
		return nil, 0, err
	}
	defer func() { closer.Check(rows.Close()) }()
	names := []string{}
	for rows.Next() {
		var name any
		if err := rows.Scan(&name); err != nil {
			return nil, 0, err
		}
		names = append(names, columnText(name))
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	return names, max(total-int64(len(names)), 0), nil
}

// columnText is str() of a column: text as is, NULL as None.
func columnText(v any) string {
	switch t := v.(type) {
	case nil:
		return "None"
	case []byte:
		return string(t)
	}
	return pyStr(v)
}

// intOf is int(v or 0) of a decoded value.
func intOf(v any) int64 { return adminapi.IntOf(v) }

func str(v any) string { return pyjson.Text(v) }

func items(v any) []any { return pyjson.As[[]any](pyjson.Get(v, "items")) }

func get(v any, keys ...string) any {
	for _, k := range keys {
		v = pyjson.Get(v, k)
	}
	return v
}

// realms is every world server of the realm groups, with its realm's settings and who is online, by group and
// realm id.
func (a *AdminSite) realms(ctx context.Context) ([]*realmInfo, error) {
	found := []*realmInfo{}
	world := url.Values{"labelSelector": {"app.kubernetes.io/component=world"}}
	for _, group := range a.opts.groups {
		deployments, pods, err := both(
			func() (any, error) { return a.kubeGet(ctx, "/apis/apps/v1/namespaces/"+group+"/deployments", world) },
			func() (any, error) { return a.kubeGet(ctx, "/api/v1/namespaces/"+group+"/pods", world) },
		)
		if err != nil {
			return nil, err
		}
		for _, dep := range items(deployments) {
			name := str(get(dep, "metadata", "name"))
			ruleset := strings.TrimPrefix(name, "world-")
			cm, err := a.kubeGet(ctx, "/api/v1/namespaces/"+group+"/configmaps/forever-env-"+ruleset, nil)
			if err != nil {
				return nil, err
			}
			env := pyjson.As[*pyjson.Object](pyjson.Get(cm, "data"))
			envGet := func(key, def string) string {
				if v, ok := env.Get(key); ok {
					return str(v)
				}
				return def
			}
			spec := pyjson.Get(dep, "spec")
			replicas := int64(1)
			if pyjson.Has(spec, "replicas") {
				replicas = intOf(pyjson.Get(spec, "replicas"))
			}
			containers := pyjson.As[[]any](get(spec, "template", "spec", "containers"))
			var image, container any
			if len(containers) > 0 {
				image, container = pyjson.Get(containers[0], "image"), pyjson.Get(containers[0], "name")
			}
			selector := pyjson.As[*pyjson.Object](get(spec, "selector", "matchLabels"))
			var restarts int64
			for _, pod := range items(pods) {
				labels := get(pod, "metadata", "labels")
				matches := true
				for _, k := range selector.Keys() {
					want, _ := selector.Get(k)
					if got, ok := pyjson.As[*pyjson.Object](labels).Get(k); !ok || got != want {
						matches = false
						break
					}
				}
				if !matches {
					continue
				}
				for _, cs := range pyjson.As[[]any](get(pod, "status", "containerStatuses")) {
					if container != nil && pyjson.Get(cs, "name") == container {
						restarts += intOf(pyjson.Get(cs, "restartCount"))
					}
				}
			}
			state := "starting"
			switch {
			case replicas == 0:
				state = "stopped"
			case adminapi.WorkloadReady("deployments", dep):
				state = stateRunning
			}
			rl := &realmInfo{
				Group: group, Name: name, Realm: envGet("REALM_NAME", name), ID: envGet("REALM_ID", ""),
				Version: tagOf(str(image)), Replicas: replicas, Restarts: restarts, State: state,
				CharactersDB: envGet("CHARACTERS_DB", ""), Players: []string{},
				Key: group + "/" + name, URL: realmURL(group, name),
			}
			if rl.CharactersDB != "" {
				players, bots, err := a.playersOn(ctx, rl.CharactersDB)
				if err != nil {
					slog.Warn("players", "on", name, "error", logsafe.Clean(err.Error()))
				} else {
					rl.Players, rl.Bots, rl.PlayersKnown = players, bots, true
				}
			}
			found = append(found, rl)
		}
	}
	ids := make(map[*realmInfo]int64, len(found))
	for _, rl := range found {
		id := int64(0)
		if rl.ID != "" {
			n, ok := py.Int(rl.ID)
			if !ok || !n.IsInt64() {
				return nil, fmt.Errorf("invalid literal for int() with base 10: %q", rl.ID)
			}
			id = n.Int64()
		}
		ids[rl] = id
	}
	sort.SliceStable(found, func(i, j int) bool {
		if found[i].Group != found[j].Group {
			return found[i].Group < found[j].Group
		}
		return ids[found[i]] < ids[found[j]]
	})
	return found, nil
}

// realmURL is a realm's own page.
func realmURL(group, name string) string { return "/?" + py.URLEncode(fieldRealm, group+"/"+name) }

type appInfo struct{ Name, Sync, Health string }

// orUnknown is .get(key, 'Unknown') down a path of keys.
func orUnknown(v any, keys ...string) string {
	for i, k := range keys {
		if !pyjson.Has(v, k) {
			return "Unknown"
		}
		v = pyjson.Get(v, k)
		if i == len(keys)-1 {
			return str(v)
		}
	}
	return "Unknown"
}

// applications is Argo CD's applications. The site repo of the Settings tab is taken from them when SETTINGS_REPO
// does not name one.
func (a *AdminSite) applications(ctx context.Context) ([]appInfo, error) {
	list, err := a.kubeGet(ctx, "/apis/argoproj.io/v1alpha1/namespaces/"+a.opts.argoNamespace+"/applications", nil)
	if err != nil {
		return nil, err
	}
	all := items(list)
	a.useRepoOf(all)
	out := make([]appInfo, 0, len(all))
	for _, app := range all {
		out = append(out, appInfo{
			Name: str(get(app, "metadata", "name")), Sync: orUnknown(app, "status", "sync", "status"),
			Health: orUnknown(app, "status", "health", "status"),
		})
	}
	return out, nil
}

// freightInfo is a Kargo freight: a build that may be promoted.
type freightInfo struct {
	Name, Alias, Created    string
	Versions                []string
	VerifiedIn, ApprovedFor []string
}

type stageInfo struct {
	Current               *freightInfo
	Name, Promoting, Last string
	Available, Choices    []*freightInfo
}

func sortedKeys(v any) []string {
	keys := pyjson.As[*pyjson.Object](v).Keys()
	out := append([]string{}, keys...)
	sort.Strings(out)
	return out
}

func contains(list []string, s string) bool {
	for _, e := range list {
		if e == s {
			return true
		}
	}
	return false
}

// releases is Kargo's stages, PTR then live then the others, each with what it runs and what it may take.
func (a *AdminSite) releases(ctx context.Context) ([]*stageInfo, error) {
	base := "/apis/kargo.akuity.io/v1alpha1/namespaces/" + a.opts.kargoProject
	freight, stages, err := both(
		func() (any, error) { return a.kubeGet(ctx, base+"/freights", nil) },
		func() (any, error) { return a.kubeGet(ctx, base+"/stages", nil) },
	)
	if err != nil {
		return nil, err
	}
	var order []*freightInfo
	byName := map[string]*freightInfo{}
	for _, f := range items(freight) {
		st := pyjson.Get(f, "status")
		name := str(get(f, "metadata", "name"))
		alias := pyjson.Get(f, "alias")
		if !pyjson.Truthy(alias) {
			alias = get(f, "metadata", "labels", "kargo.akuity.io/alias")
			if !pyjson.Has(get(f, "metadata", "labels"), "kargo.akuity.io/alias") {
				alias = ""
			}
		}
		tags := map[string]bool{}
		for _, i := range pyjson.As[[]any](pyjson.Get(f, "images")) {
			tag := ""
			if pyjson.Has(i, "tag") {
				tag = str(pyjson.Get(i, "tag"))
			}
			tags[tag] = true
		}
		versions := make([]string, 0, len(tags))
		for t := range tags {
			versions = append(versions, t)
		}
		sort.Strings(versions)
		created := ""
		if pyjson.Has(pyjson.Get(f, "metadata"), "creationTimestamp") {
			created = str(get(f, "metadata", "creationTimestamp"))
		}
		info := &freightInfo{
			Name: name, Alias: str(alias), Versions: versions, Created: created,
			VerifiedIn: sortedKeys(pyjson.Get(st, "verifiedIn")), ApprovedFor: sortedKeys(pyjson.Get(st, "approvedFor")),
		}
		if _, seen := byName[name]; !seen {
			order = append(order, info)
		} else {
			for i, f := range order {
				if f.Name == name {
					order[i] = info
				}
			}
		}
		byName[name] = info
	}
	var out []*stageInfo
	for _, s := range items(stages) {
		name := str(get(s, "metadata", "name"))
		st := pyjson.Get(s, "status")
		current := ""
		if history := pyjson.As[[]any](pyjson.Get(st, "freightHistory")); len(history) > 0 {
			if itemsOf := pyjson.As[*pyjson.Object](pyjson.Get(history[0], "items")); itemsOf.Len() > 0 {
				first, _ := itemsOf.Get(itemsOf.Keys()[0])
				if pyjson.Has(first, "name") {
					current = str(pyjson.Get(first, "name"))
				}
			}
		}
		var upstream []string
		for _, req := range pyjson.As[[]any](get(s, "spec", "requestedFreight")) {
			for _, u := range pyjson.As[[]any](get(req, "sources", "stages")) {
				upstream = append(upstream, str(u))
			}
		}
		// what this stage may take: freight verified in every upstream stage, approved for it, or any when it has none
		var available []*freightInfo
		for _, f := range order {
			ok := len(upstream) == 0 || contains(f.ApprovedFor, name)
			if !ok {
				ok = true
				for _, u := range upstream {
					if !contains(f.VerifiedIn, u) {
						ok = false
						break
					}
				}
			}
			if ok {
				available = append(available, f)
			}
		}
		sort.SliceStable(available, func(i, j int) bool { return available[i].Created > available[j].Created })
		info := &stageInfo{
			Name: name, Current: byName[current], Available: available,
			Promoting: str(pyjson.Get(pyjson.Or(pyjson.Get(st, "currentPromotion"), nil), "name")),
			Last:      str(get(pyjson.Get(st, "lastPromotion"), "status", "phase")),
		}
		currentName := ""
		if info.Current != nil {
			currentName = info.Current.Name
		}
		for _, f := range available {
			if f.Name != currentName {
				info.Choices = append(info.Choices, f)
			}
		}
		out = append(out, info)
	}
	rank := map[string]int{"ptr": 0}
	rank[a.opts.liveStage] = 1
	orderOf := func(name string) int {
		if r, ok := rank[name]; ok {
			return r
		}
		return 2
	}
	sort.SliceStable(out, func(i, j int) bool {
		if orderOf(out[i].Name) != orderOf(out[j].Name) {
			return orderOf(out[i].Name) < orderOf(out[j].Name)
		}
		return out[i].Name < out[j].Name
	})
	return out, nil
}
