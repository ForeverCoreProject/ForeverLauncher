"""Server settings for the launcher's admin API: GET/PUT /api/admin/settings.

A fixed whitelist of settings, each kept in one of the two ConfigMaps of the ForeverCore server (branch docker,
docker/k8s/forever.yaml):

- `forever-env` ("env"): environment of worldserver, bnetserver and the bot-bridge sidecar; docker/entrypoint.sh turns
  it into the generated configs on every start. Values are strings ("1"/"0" for booleans).
- `overrides`, key `worldserver.conf` ("override"): "Key = Value" lines the entrypoint applies last
  (worldserver.conf.d/zzzz-overrides.conf), so they win over every other file. Only the lines of whitelisted keys are
  ever rewritten; comments and every other line stay as they are.

Nothing restarts here: a change takes effect when the component restarts (POST /api/admin/server), and the answer
says which components that is. The Role in k8s/rbac.yaml allows get/patch of exactly these two ConfigMaps.
See docs/ADMIN_API.md.
"""
import logging
import math
import os
import re
from dataclasses import dataclass

from fastapi import APIRouter, Request

from . import admin, bots_model

log = logging.getLogger('forever-web.settings')

router = APIRouter(prefix='/api/admin')

# the realm's settings ConfigMaps; a realm of several in one namespace has them suffixed (forever-env-normal)
ENV_CONFIGMAP = os.environ.get('REALM_ENV_CONFIGMAP', '') or 'forever-env'
OVERRIDES_CONFIGMAP = os.environ.get('REALM_OVERRIDES_CONFIGMAP', '') or 'overrides'
OVERRIDES_KEY = 'worldserver.conf'
# a 409 from the API means someone else changed the ConfigMap between our read and our patch: read again
PATCH_ATTEMPTS = 3


@dataclass(frozen=True)
class Setting:
    key: str
    group: str
    label: str
    type: str                  # bool | int | float | string | builds
    source: str                # env | override
    restart: str               # worldserver | bnetserver | all
    default: object = None
    min: float | None = None
    max: float | None = None
    # env only: a key whose absence breaks a component; null writes `default` instead of removing the key
    required: bool = False

    def describe(self, value) -> dict:
        return {'key': self.key, 'label_key': self.label, 'type': self.type, 'value': value,
                'default': self.default, 'min': self.min, 'max': self.max, 'restart': self.restart,
                'source': self.source}


def _bot(key, label, type_, default, lo=None, hi=None):
    return Setting(key, 'bots', f'settings.bots.{label}', type_, 'override', 'worldserver', default, lo, hi)


def _rate(key, label):
    # core default 1 (World.cpp / worldserver.conf.dist)
    return Setting(key, 'rates', f'settings.rates.{label}', 'float', 'override', 'worldserver', 1.0, 0.1, 20.0)


# Defaults are what the server uses when we set nothing: the forever-bots image ships zz-forever-bots.conf in
# worldserver.conf.d, which wins over playerbot.conf.dist and worldserver.conf.dist; the env defaults are the
# entrypoint's (`${VAR:-...}`).
SETTINGS = (
    _bot('Playerbot.World.Enable', 'enable', 'bool', True),
    _bot('Playerbot.World.MaxBots', 'maxBots', 'int', 220, 0, 3000),
    _bot('Playerbot.World.BotsPerPlayer', 'botsPerPlayer', 'int', 160, 0, 3000),
    _bot('Playerbot.World.CityBots', 'cityBots', 'int', 160, 0, 3000),
    _bot('Playerbot.World.ZoneBots', 'zoneBots', 'int', 60, 0, 3000),
    _bot('Playerbot.World.CitySpawnPerTick', 'citySpawnPerTick', 'int', 0, 0, 50),
    _bot('AuctionHouseBot.Seller.Enabled', 'auctionSeller', 'bool', True),
    Setting('BOT_BRIDGE', 'bots', 'settings.bots.botChat', 'bool', 'env', 'worldserver', False),
    Setting('BOT_SWEARING', 'bots', 'settings.bots.swearing', 'bool', 'env', 'worldserver', False),
    # the sidecar's args are "--model $(BOT_BRIDGE_MODEL)": without the variable it would get that text literally
    Setting('BOT_BRIDGE_MODEL', 'bots', 'settings.bots.chatModel', 'string', 'env', 'worldserver',
            'forevercore-bots', 1, 128, required=True),
    _rate('Rate.XP.Kill', 'xpKill'),
    _rate('Rate.XP.Quest', 'xpQuest'),
    _rate('Rate.XP.Explore', 'xpExplore'),
    _rate('Rate.Drop.Money', 'dropMoney'),
    _rate('Rate.Reputation.Gain', 'reputation'),
    Setting('REALM_NAME', 'realm', 'settings.realm.realmName', 'string', 'env', 'all', 'Forever', 1, 32),
    Setting('CLIENT_BUILD', 'realm', 'settings.realm.clientBuilds', 'builds', 'env', 'all', ''),
    Setting('MMAP_PATHFINDING', 'realm', 'settings.realm.pathfinding', 'bool', 'env', 'worldserver', False),
)
BY_KEY = {s.key: s for s in SETTINGS}
GROUPS = ('bots', 'rates', 'realm')
COMPONENT_ORDER = ('worldserver', 'bnetserver')

# realm name: entrypoint.sh puts it in a MySQL string with only ' doubled, so a backslash would escape; no control chars
REALM_NAME_RE = re.compile(r'^[^\\\x00-\x1f\x7f]+\Z')
MODEL_RE = re.compile(r'^[A-Za-z0-9][A-Za-z0-9._:/@+-]*\Z')
BUILDS_RE = re.compile(r'^(\d{1,9}(,\d{1,9})*)?\Z')
# "Key = Value" (comments and blank lines are not); the entrypoint trims both sides the same way
LINE_RE = re.compile(r'^\s*([^#\s=][^=]*?)\s*=(.*)$')
TRUE_WORDS, FALSE_WORDS = ('1', 'true', 'yes'), ('0', 'false', 'no')


class Invalid(Exception):
    def __init__(self, key: str, reason: str):
        super().__init__(reason)
        self.key, self.reason = key, reason


# ---------------- values: stored text <-> JSON ----------------

def parse(setting: Setting, text: str | None):
    """The typed value of what is stored, or None when nothing (or nothing readable) is stored."""
    if text is None:
        return None
    text = text.strip()
    try:
        if setting.type == 'bool':
            if text.lower() in TRUE_WORDS:
                return True
            if text.lower() in FALSE_WORDS:
                return False
            return None
        if setting.type == 'int':
            return int(text)
        if setting.type == 'float':
            value = float(text)
            return value if math.isfinite(value) else None
    except ValueError:
        return None
    return text


def validate(setting: Setting, value) -> str:
    """The text to store for a JSON value, or Invalid."""
    key = setting.key
    if setting.type == 'bool':
        if not isinstance(value, bool):
            raise Invalid(key, 'not_bool')
        return '1' if value else '0'
    if setting.type in ('int', 'float'):
        if isinstance(value, bool) or not isinstance(value, (int, float)):
            raise Invalid(key, f'not_{setting.type}')
        if setting.type == 'int' and not isinstance(value, int):
            raise Invalid(key, 'not_int')
        if isinstance(value, float) and not math.isfinite(value):
            raise Invalid(key, 'not_float')
        if setting.min is not None and value < setting.min or setting.max is not None and value > setting.max:
            raise Invalid(key, 'out_of_range')
        return str(value) if setting.type == 'int' else format(float(value), 'g')
    if not isinstance(value, str):
        raise Invalid(key, 'not_string')
    if setting.type == 'builds':
        compact = re.sub(r'\s+', '', value)
        if not BUILDS_RE.match(compact) or any(int(b) == 0 for b in compact.split(',') if b):
            raise Invalid(key, 'bad_format')
        return compact
    if not setting.min <= len(value) <= setting.max:
        raise Invalid(key, 'bad_length')
    if value != value.strip():
        raise Invalid(key, 'bad_format')
    if key == 'REALM_NAME' and not REALM_NAME_RE.match(value):
        raise Invalid(key, 'bad_format')
    if key == 'BOT_BRIDGE_MODEL' and not MODEL_RE.match(value):
        raise Invalid(key, 'bad_format')
    return value


# ---------------- the overrides file ----------------

def override_values(text: str) -> dict[str, str]:
    """Key -> raw value of the "Key = Value" lines; the last line of a key wins, as when the entrypoint applies them."""
    found = {}
    for line in text.splitlines():
        m = LINE_RE.match(line.rstrip('\r'))
        if m:
            found[m.group(1)] = m.group(2).strip()
    return found


def edit_overrides(text: str, changes: dict[str, str | None]) -> str:
    """`text` with each changed key's line replaced (first one; later duplicates dropped), removed (None) or appended.
    Every other line, comments included, is kept byte for byte."""
    out, done = [], set()
    for line in text.splitlines(keepends=True):
        body = line.rstrip('\r\n')
        m = LINE_RE.match(body)
        key = m.group(1) if m else None
        if key not in changes:
            out.append(line)
            continue
        if changes[key] is not None and key not in done:
            out.append(f'{key} = {changes[key]}{line[len(body):] or chr(10)}')
        done.add(key)
    added = [f'{k} = {v}\n' for k, v in changes.items() if v is not None and k not in done]
    if added and out and not out[-1].endswith('\n'):
        out[-1] += '\n'
    return ''.join(out + added)


# ---------------- Kubernetes ----------------

def configmap_path(name: str) -> str:
    # the settings are the realm's: its forever-env and overrides
    return f'/api/v1/namespaces/{admin.realm_namespace()}/configmaps/{name}'


async def read_configmaps() -> tuple[dict, dict]:
    return (await admin.k8s('GET', configmap_path(ENV_CONFIGMAP)),
            await admin.k8s('GET', configmap_path(OVERRIDES_CONFIGMAP)))


def stored_values(env_cm: dict, overrides_cm: dict) -> dict[str, str | None]:
    env = env_cm.get('data') or {}
    over = override_values((overrides_cm.get('data') or {}).get(OVERRIDES_KEY, ''))
    return {s.key: (env if s.source == 'env' else over).get(s.key) for s in SETTINGS}


def describe_all(stored: dict[str, str | None] | None) -> list[dict]:
    return [{'id': g, 'settings': [s.describe(parse(s, stored[s.key]) if stored else None)
                                   for s in SETTINGS if s.group == g]} for g in GROUPS]


async def patch_configmap(name: str, current: dict, build) -> set[str]:
    """Merge-patches ConfigMap `name` with build(current) -> (data, changed keys), guarded by its resourceVersion;
    re-reads and rebuilds when someone else changed it in between (409). The keys actually written."""
    for attempt in range(PATCH_ATTEMPTS):
        if attempt:
            current = await admin.k8s('GET', configmap_path(name))
        data, keys = build(current)
        if not data:
            return set()
        version = current.get('metadata', {}).get('resourceVersion')
        body = {'metadata': {'resourceVersion': version}, 'data': data} if version else {'data': data}
        try:
            await admin.k8s('PATCH', configmap_path(name), json=body)
            return keys
        except admin.K8sError as ex:
            if ex.status != 409 or attempt == PATCH_ATTEMPTS - 1:
                raise
    return set()


# ---------------- endpoints ----------------

@router.get('/settings')
async def get_settings(request: Request):
    await admin.authenticate(request)
    if not admin.in_cluster():
        return {'orchestrator': 'none', 'groups': describe_all(None)}
    try:
        stored = stored_values(*await read_configmaps())
    except admin.K8sError as ex:
        log.warning('settings: reading the ConfigMaps failed: %s', ex)
        raise admin.error(502, 'orchestrator_error') from ex
    return {'orchestrator': 'kubernetes', 'groups': describe_all(stored)}


@router.put('/settings')
async def put_settings(request: Request):
    who = await admin.authenticate(request)
    body = await admin.json_body(request)
    values = body.get('values')
    if not isinstance(values, dict):
        raise admin.error(400, 'bad_request')
    # every value is checked before anything is written
    wanted: dict[str, str | None] = {}
    for key, value in values.items():
        setting = BY_KEY.get(key)
        try:
            if setting is None:
                raise Invalid(key, 'unknown_key')
            if value is None:
                wanted[key] = setting.default if setting.required else None
            else:
                wanted[key] = validate(setting, value)
        except Invalid as ex:
            raise admin.error(400, 'invalid_setting', key=ex.key, reason=ex.reason) from ex
    if not admin.in_cluster():
        raise admin.error(501, 'not_supported')

    try:
        env_cm, overrides_cm = await read_configmaps()
    except admin.K8sError as ex:
        log.warning('admin %s: settings: reading the ConfigMaps failed: %s', who, ex)
        raise admin.error(502, 'orchestrator_error') from ex

    # a new chat model must be one the in-cluster Ollama has (not checked when it does not answer)
    model = wanted.get('BOT_BRIDGE_MODEL')
    env = env_cm.get('data') or {}
    if model is not None and env.get('BOT_BRIDGE_MODEL') != model and await bots_model.model_missing(env, model):
        raise admin.error(400, 'invalid_setting', key='BOT_BRIDGE_MODEL', reason='model_not_installed')

    def env_patch(cm):
        env = cm.get('data') or {}
        data = {k: v for k, v in wanted.items() if BY_KEY[k].source == 'env' and env.get(k) != v}
        return data, set(data)

    def overrides_patch(cm):
        text = (cm.get('data') or {}).get(OVERRIDES_KEY, '')
        stored = override_values(text)
        # only values that differ are touched, so an unchanged file is not rewritten
        todo = {k: v for k, v in wanted.items() if BY_KEY[k].source == 'override'
                and (parse(BY_KEY[k], stored.get(k)) != parse(BY_KEY[k], v) if v is not None else k in stored)}
        new = edit_overrides(text, todo)
        return ({OVERRIDES_KEY: new} if todo and new != text else None), set(todo)

    try:
        changed = await patch_configmap(ENV_CONFIGMAP, env_cm, env_patch)
        changed |= await patch_configmap(OVERRIDES_CONFIGMAP, overrides_cm, overrides_patch)
    except admin.K8sError as ex:
        log.warning('admin %s: settings: writing failed: %s', who, ex)
        raise admin.error(502, 'orchestrator_error') from ex

    restart = set()
    for key in changed:
        restart.update(COMPONENT_ORDER if BY_KEY[key].restart == 'all' else (BY_KEY[key].restart,))
    if changed:
        log.info('admin %s: settings %s', who, ', '.join(f'{k}={wanted[k]}' for k in sorted(changed)))
    return {'ok': True, 'restart': [c for c in COMPONENT_ORDER if c in restart]}
