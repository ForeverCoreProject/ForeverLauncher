# Admin API

The website (`web/app/admin.py`) exposes a small JSON API that the launcher uses for server administration:
status, start/stop/restart, account creation, the worldserver console and server settings. Everything is under
`/api/admin/`.
Answers carry machine codes (`"error": "forbidden"`), never prose; the launcher translates them.

## Authentication

```
Authorization: Bearer <launcher token>
```

The launcher token is the 64-hex token bnetserver hands out at `/bnetserver/launcher/remember/`. The website
checks, in order:

1. the header is `Bearer` followed by exactly 64 hex characters;
2. `SHA-256(token)` (of the token text as given, uppercase hex, the way bnetserver stores it) matches a row of
   `auth.battlenet_launcher_tokens` with `expires > UNIX_TIMESTAMP()`;
3. the Battle.net account of that row (`account_id`) owns a game account (`auth.account.battlenet_account`)
   whose highest `auth.account_access.SecurityLevel`, on any realm, is at least 3 (administrator).

| Result | Status | Body |
|---|---|---|
| missing, malformed, unknown or expired token | 401 | `{"error":"unauthorized"}` |
| valid token, not an administrator | 403 | `{"error":"forbidden"}` |
| too many 401/403 from this IP in the last hour | 429 | `{"error":"rate_limited"}` |
| auth database unreachable | 503 | `{"error":"database_unavailable"}` |

The token is looked up by its hash and never logged. Failed authentications are counted per client IP (the last
`X-Forwarded-For` entry, like the sign-up limiter); `ADMIN_AUTH_FAILURES_PER_IP_PER_HOUR` (default 10) of them
block that IP for the rest of the hour, even with a good token. The API is read-only on the database: it does not
touch `last_used` / `expires` of the token.

Every admin action is logged at INFO with the administrator's e-mail and Battle.net id. Passwords never are:
`bnetaccount create`, `bnetaccount set password`, `bnetaccount password`, `account create`,
`account set password` and `account password` are logged with their password arguments replaced by `***`.

## Endpoints

### `GET /api/admin/me`

```json
{"admin": true, "accounts": [{"id": 2, "name": "WoW1", "security": 3}]}
```

All game accounts of the Battle.net account; `name` is `WoW` + the part after `#` of the username, as bnetserver
shows it; `security` is the highest SecurityLevel on any realm (0 when none).

### `GET /api/admin/status`

```json
{
  "orchestrator": "kubernetes",
  "components": [
    {"name": "worldserver", "state": "running", "ready": true, "replicas": 1,
     "image": "forever-trinitycore:bots-f036e320df", "restarts": 0, "since": "2026-12-12T10:00:00Z"},
    {"name": "bnetserver", "state": "running", "ready": true, "replicas": 1, "image": "...", "restarts": 1,
     "since": "2026-12-12T09:40:00Z"}
  ],
  "players_online": 1, "players": ["Arthas"], "bots_online": 8,
  "realm": {"name": "Forever", "online": true}
}
```

- `orchestrator`: `kubernetes` when the website runs in a pod (`KUBERNETES_SERVICE_HOST` set), else `none`.
- Kubernetes components come from the Deployment and its pods (`app=<name>`): `replicas` is `spec.replicas`;
  `ready` is ready and updated replicas >= `replicas` > 0; `state` is `stopped` (0 replicas), `running` (ready),
  `starting` (otherwise) or `unknown` (the API could not be read); `image`, `restarts` and `since` (start time of
  the newest running container) are those of the container named like the component (not the `bot-bridge`
  sidecar).
- With `none` (Docker Compose) components are only probed over TCP (worldserver `WORLD_HOST:WORLD_PORT`,
  bnetserver `BNET_HOST:BNET_PORT`, default `bnetserver:1119`): `running` if the port answers, else `unknown`;
  `image` is empty, `restarts` 0, `since` null.
- A real player is an online character (`characters.characters.online = 1`) whose account is not a bot: not in
  `characters.playerbot_v2_account`, not the auction-house bot (account 2000000001), and without an
  `@PLAYERBOT-V2.LOCAL` e-mail. `bots_online` is every other online character.
- `realm.name` is the first row of `auth.realmlist`; `realm.online` is whether the world port answers.

### `POST /api/admin/server`

```json
{"action": "start" | "stop" | "restart", "component": "worldserver" | "bnetserver" | "all", "force": false}
```

| Result | Status | Body |
|---|---|---|
| done (the orchestrator accepted it; the change happens after) | 202 | `{"ok":true}` |
| unknown action/component, `force` not a boolean | 400 | `{"error":"bad_request"}` |
| affects worldserver, real players online, `force` false | 409 | `{"error":"players_online","players":["Arthas"]}` |
| not running in Kubernetes | 501 | `{"error":"not_supported"}` |
| the Kubernetes API refused or failed | 502 | `{"error":"orchestrator_error"}` |

In Kubernetes: `start` scales the Deployment to 1, `stop` to 0 (merge patch of `deployments/<name>/scale`),
`restart` sets `spec.template.metadata.annotations["kubectl.kubernetes.io/restartedAt"]` like
`kubectl rollout restart`. `all` acts on worldserver then bnetserver.

### `POST /api/admin/accounts`

```json
{"email": "player@example.com", "password": "Secret-pass1", "security": 0}
```

Runs `bnetaccount create <email> <password>` over SOAP; the game account it made comes from the answer
(`... with game account 42#1`). When `security` > 0, then runs `account set gmlevel <game account> <security> -1`.
Answers `{"ok": true, "account": "42#1"}`. Validation uses the sign-up's rules; errors are 400 with
`invalid_email`, `invalid_password`, `invalid_security`, or the worldserver's own message (for example
`Account with this name already exist!`). When the account was created but the GM level failed, the 400 also
carries `"account"`.

### `POST /api/admin/console`

```json
{"command": "server info"}
```

Runs the command over SOAP as the website's SOAP admin. `{"ok": true, "output": "..."}`, or
`{"ok": false, "output": "<error>"}` when the worldserver refused it or is unreachable. Empty or over 1000
characters: 400 `{"error":"bad_request"}`.

### `GET /api/admin/settings`

A fixed whitelist of server settings (`web/app/settings.py`), grouped for the launcher:

```json
{
  "orchestrator": "kubernetes",
  "groups": [
    {"id": "bots", "settings": [
      {"key": "Playerbot.World.MaxBots", "label_key": "settings.bots.maxBots", "type": "int", "value": null,
       "default": 220, "min": 0, "max": 3000, "restart": "worldserver", "source": "override"}
    ]},
    {"id": "rates", "settings": ["..."]},
    {"id": "realm", "settings": ["..."]}
  ]
}
```

- `type`: `bool`, `int`, `float`, `string` or `builds` (a comma-separated list of client builds, `""` for none).
- `value`: the value we set, typed; `null` when we set nothing (the server's default applies).
- `default`: what the server uses when `value` is `null`. `min`/`max`: the range of a number, the length of a string.
- `label_key`: a stable id the launcher translates.
- `restart`: which component must restart for a change to apply (`all`: worldserver and bnetserver). Nothing is
  restarted here; use `POST /api/admin/server`.
- `source`: where it is stored in the ForeverCore server (branch `docker`, `docker/k8s/forever.yaml`):
  - `env`: a key of the ConfigMap `forever-env`, the environment of worldserver, bnetserver and the bot-bridge sidecar,
    read by `docker/entrypoint.sh` on every start. Booleans are stored as `"1"`/`"0"`.
  - `override`: a `Key = Value` line of `worldserver.conf` in the ConfigMap `overrides`. The entrypoint copies it to
    `worldserver.conf.d/zzzz-overrides.conf`, read last, so it wins over every other config file. When a key has
    several lines the last one counts, as for the server.

With `orchestrator` `none` (Docker Compose) there are no ConfigMaps: every `value` is `null`.

| Group | Key | Type | Default | Range | Restart | Source |
|---|---|---|---|---|---|---|
| bots | `Playerbot.World.Enable` | bool | true | | worldserver | override |
| bots | `Playerbot.World.MaxBots` | int | 220 | 0-3000 | worldserver | override |
| bots | `Playerbot.World.BotsPerPlayer` | int | 160 | 0-3000 | worldserver | override |
| bots | `Playerbot.World.CityBots` | int | 160 | 0-3000 | worldserver | override |
| bots | `Playerbot.World.ZoneBots` | int | 60 | 0-3000 | worldserver | override |
| bots | `Playerbot.World.CitySpawnPerTick` | int | 0 (= `SpawnPerTick`, 2) | 0-50 | worldserver | override |
| bots | `AuctionHouseBot.Seller.Enabled` | bool | true | | worldserver | override |
| bots | `BOT_BRIDGE` | bool | false | | worldserver | env |
| bots | `BOT_SWEARING` | bool | false | | worldserver | env |
| bots | `BOT_BRIDGE_MODEL` | string | `forevercore-bots` | 1-128 | worldserver | env |
| rates | `Rate.XP.Kill`, `Rate.XP.Quest`, `Rate.XP.Explore`, `Rate.Drop.Money`, `Rate.Reputation.Gain` | float | 1 | 0.1-20 | worldserver | override |
| realm | `REALM_NAME` | string | `Forever` | 1-32 | all | env |
| realm | `CLIENT_BUILD` | builds | `""` | | all | env |
| realm | `MMAP_PATHFINDING` | bool | false | | worldserver | env |

Defaults are the server's own: the bot keys from `zz-forever-bots.conf`, which the bots image puts in
`worldserver.conf.d` and which wins over `playerbot.conf.dist` (`CitySpawnPerTick` is only in the latter); the
rates and the auction house bot from `worldserver.conf.dist`, overridden by `zz-forever-bots.conf` for the seller;
the env keys from `entrypoint.sh` (`${VAR:-...}`), except `BOT_BRIDGE_MODEL`, which only `forever.yaml` sets.
The bot-bridge sidecar runs in the worldserver pod, so its settings restart worldserver.

Two things on the server can still win over the `Playerbot.World.*` numbers: any `Bots.*` line in a config file
replaces `MaxBots`, `BotsPerPlayer`, `CityBots` and `ZoneBots` (none ships), and a GM's `.bot population` choice in
game is kept in the characters database until `.bot population file`.

| Result | Status | Body |
|---|---|---|
| done | 200 | as above |
| the Kubernetes API refused or failed | 502 | `{"error":"orchestrator_error"}` |

### `PUT /api/admin/settings`

```json
{"values": {"Rate.XP.Kill": 2, "BOT_BRIDGE": false, "Playerbot.World.CitySpawnPerTick": null}}
```

Sets the given keys only; `null` goes back to the server default (removes the env key or the override line).
`BOT_BRIDGE_MODEL` is the exception: the sidecar's arguments need it, so `null` writes its default.

| Result | Status | Body |
|---|---|---|
| done | 200 | `{"ok":true,"restart":["worldserver","bnetserver"]}` |
| unknown key, wrong type, out of range | 400 | `{"error":"invalid_setting","key":"Rate.XP.Kill","reason":"out_of_range"}` |
| `values` missing or not an object | 400 | `{"error":"bad_request"}` |
| not running in Kubernetes | 501 | `{"error":"not_supported"}` |
| the Kubernetes API refused or failed | 502 | `{"error":"orchestrator_error"}` |

- Every value is checked before anything is written; one bad value writes nothing. `reason` is one of
  `unknown_key`, `not_bool`, `not_int`, `not_float`, `not_string`, `out_of_range`, `bad_length`, `bad_format`.
  Booleans are JSON `true`/`false` (not 0/1), `int` keys refuse `10.0`, numbers are never strings.
  `REALM_NAME` has no leading or trailing space, no control character and no backslash (the entrypoint writes it
  into a MySQL string). `BOT_BRIDGE_MODEL` is letters, digits and `. _ : / @ + -`. `CLIENT_BUILD` is build
  numbers separated by commas (spaces are dropped), or `""`.
- `restart` lists the components (worldserver first) whose settings actually changed; setting a key to the value it
  already has changes nothing and restarts nothing.
- One merge patch per ConfigMap that changes, carrying the `resourceVersion` it was read at; when someone else
  changed it in between (409) it is read again and the patch rebuilt, up to 3 times. `forever-env` is written
  before `overrides`; if the second fails after the first, the answer is 502 and the first change stays.
- In `worldserver.conf` only the lines of the keys being changed are touched: replaced in place (later duplicate
  lines of that key are dropped), removed for `null`, or appended at the end. Comments, blank lines, other keys and
  the line endings stay as they are; the ConfigMap's other keys (`worldserver.conf.example`, ...) are not sent.

Other errors: a body that is not a JSON object is 400 `{"error":"invalid_json"}`.

## Kubernetes permissions

`k8s/web.yaml` runs the website as the ServiceAccount `forever-web`, bound by a Role in namespace `forever` to:

| API group | Resource | Names | Verbs |
|---|---|---|---|
| apps | deployments | worldserver, bnetserver | get, list, patch |
| apps | deployments/scale | worldserver, bnetserver | get, patch |
| (core) | pods | all in the namespace | get, list |
| (core) | configmaps | forever-env, overrides | get, patch |

The website calls `https://kubernetes.default.svc` with the projected token and CA under
`/var/run/secrets/kubernetes.io/serviceaccount` (read on every call, as the token rotates); no kubectl and no
Kubernetes client library. It cannot touch mysql, Secrets, any other ConfigMap or itself.

## Tests

```sh
docker run --rm -v "$PWD/web":/src:ro python:3.12-slim sh -c \
  'cp -r /src /w && cd /w && pip install -q -r requirements-test.txt && python -m pytest -q tests'
```

No database, SOAP or Kubernetes is needed: the tests replace each with a fake.
