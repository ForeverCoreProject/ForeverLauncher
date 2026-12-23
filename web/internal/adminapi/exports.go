// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: GPL-2.0-or-later

package adminapi

import (
	"context"
	"errors"
	"net/url"

	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/pyjson"
)

// What the admin page (package site's admin site, web/app/admin_site.py) uses of admin.py and settings.py: the
// Python page imported these from the same modules.

// Kube is admin.k8s: one call of the Kubernetes API with the pod's ServiceAccount. A call the API refused or that
// did not reach it is a KubeError; any other error is an answer that was not JSON, which Python did not catch.
func (a *API) Kube(ctx context.Context, method, path string, body any, params url.Values) (any, error) {
	return a.kube(ctx, method, path, body, params)
}

// IsKubeError reports whether err is admin.K8sError: the call failed, and err's text is what Python showed.
func IsKubeError(err error) bool {
	var k *kubeError
	return errors.As(err, &k)
}

// GameAccounts is admin.game_accounts: the Battle.net account's game accounts ({id, name, security}) and the highest
// level among them on every realm.
func (a *API) GameAccounts(ctx context.Context, bnetID int64) ([]*pyjson.Object, int64, error) {
	return a.gameAccounts(ctx, bnetID)
}

// BattleTag is the Battle.net account's BattleTag ("Name#1234"), or "" when it has none.
func (a *API) BattleTag(ctx context.Context, bnetID int64) (string, error) {
	return a.battleTag(ctx, bnetID)
}

// WorkloadReady is admin.workload_ready.
func WorkloadReady(kind string, workload any) bool { return workloadReady(kind, workload) }

// ProgrammingError reports whether pymysql raised err as ProgrammingError (a table that is not there).
func ProgrammingError(err error) bool { return programmingError(err) }

// ErrorName is the class name of the exception Python saw for a call that failed: ConnectError, ReadTimeout, ...
func ErrorName(err error) string { return errorName(err) }

// OverridesKey is the overrides ConfigMap's key: settings.OVERRIDES_KEY.
const OverridesKey = overridesKey

// Groups is settings.GROUPS, in order.
func Groups() []string { return append([]string(nil), groups...) }

// Parse is settings.parse: the typed value of what is stored (bool, *big.Int, float64 or string), nil when nothing
// readable is.
func Parse(s *Setting, text *string) any { return parse(s, text) }

// InvalidError is settings.Invalid: the key of a value refused, and why (not_int, out_of_range, ...).
type InvalidError struct{ Key, Reason string }

func (e *InvalidError) Error() string { return e.Key + ": " + e.Reason }

// Validate is settings.validate: the text to store for a value (bool, json.Number, float64 or string), or why not.
func Validate(s *Setting, value any) (string, *InvalidError) {
	text, bad := validate(s, value)
	if bad != nil {
		return "", &InvalidError{bad.key, bad.reason}
	}
	return text, nil
}

// OverrideValues is settings.override_values.
func OverrideValues(text string) map[string]string { return overrideValues(text) }

// Change is one key's new text for EditOverrides.
type Change struct{ Key, Value string }

// EditOverrides is settings.edit_overrides with the changes in order.
func EditOverrides(text string, changes []Change) string {
	list := make([]change, len(changes))
	for i, c := range changes {
		list[i] = change{key: c.Key, value: c.Value}
	}
	return editOverrides(text, list)
}

// IntOf is int(v or 0) of a decoded value.
func IntOf(v any) int64 { return intOf(v) }
