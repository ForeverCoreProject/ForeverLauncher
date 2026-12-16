"""The admin page's Settings tab: a realm's whitelisted settings (settings.SETTINGS), read from its ConfigMaps in the
cluster and changed through a pull request on the site repo (ForeverDeploy tools/gitops.py: settings/<app>/
forever-env.yaml and overrides.yaml, ConfigMap patches the realm's overlay names). Merged and synced by Argo CD, a
change takes effect when the realm restarts. Nothing here writes to the cluster.

The site repo is the one Argo CD deploys from (an application's spec.source.repoURL on GitHub), or SETTINGS_REPO
(owner/name). Needs GITHUB_TOKEN, a token that may write contents and open pull requests there; without it the tab
shows the settings and changes nothing.
"""
import base64
import os
import re
import time

import httpx
import yaml

from . import settings as known

REPO = os.environ.get('SETTINGS_REPO', '')    # empty: found from Argo CD (use_repo_of)
BRANCH = os.environ.get('SETTINGS_BRANCH', 'main')
TOKEN = os.environ.get('GITHUB_TOKEN', '')
API = 'https://api.github.com'
# tests swap this for an httpx.MockTransport
transport: httpx.AsyncBaseTransport | None = None


class Failed(Exception):
    pass


def enabled() -> bool:
    return bool(REPO and TOKEN)


GITHUB_URL_RE = re.compile(r'^https://github\.com/([\w.-]+/[\w.-]+?)(?:\.git)?/?\Z')


def use_repo_of(applications: list[dict]) -> None:
    """Takes the site repo from Argo CD's applications when SETTINGS_REPO does not name one."""
    global REPO
    if REPO:
        return
    for a in applications:
        found = GITHUB_URL_RE.match(a.get('spec', {}).get('source', {}).get('repoURL', ''))
        if found:
            REPO = found.group(1)
            return


def app_of(group: str, world: str) -> str:
    """The realm's Argo CD application, and its folder under settings/: <group>-<ruleset>."""
    return f"{group}-{world.removeprefix('world-')}"


def current(env_cm: dict, overrides_cm: dict) -> list[dict]:
    """The settings by group, each with its value now in the cluster."""
    env = env_cm.get('data') or {}
    over = known.override_values((overrides_cm.get('data') or {}).get(known.OVERRIDES_KEY, ''))
    out = []
    for group in known.GROUPS:
        items = []
        for s in known.SETTINGS:
            if s.group != group or s.key in ('REALM_NAME', 'CLIENT_BUILD'):    # the realm's identity: not changed here
                continue
            value = known.parse(s, (env if s.source == 'env' else over).get(s.key))
            items.append({'key': s.key, 'label': LABELS.get(s.key, s.key), 'type': s.type, 'value': s.default if value is None else value,
                          'default': s.default, 'min': s.min, 'max': s.max, 'set': value is not None})
        if items:
            out.append({'id': group, 'title': group.capitalize(), 'settings': items})
    return out


LABELS = {
    'Playerbot.World.Enable': 'Bots in the world', 'Playerbot.World.MaxBots': 'Most bots on the realm',
    'Playerbot.World.BotsPerPlayer': 'Bots per player', 'Playerbot.World.CityBots': 'Bots in each capital',
    'Playerbot.World.ZoneBots': 'Bots in each zone', 'Playerbot.World.CitySpawnPerTick': 'Capital bots spawned per second',
    'AuctionHouseBot.Seller.Enabled': 'Auction house seller bot', 'BOT_BRIDGE': 'Bots talk through the chat model',
    'BOT_SWEARING': 'Bots may swear', 'BOT_BRIDGE_MODEL': 'Chat model', 'Rate.XP.Kill': 'Experience from kills',
    'Rate.XP.Quest': 'Experience from quests', 'Rate.XP.Explore': 'Experience from exploring',
    'Rate.Drop.Money': 'Money dropped', 'Rate.Reputation.Gain': 'Reputation gained', 'MMAP_PATHFINDING': 'Pathfinding (mmaps)',
}


def wanted(form: dict, now: list[dict]) -> dict[str, str]:
    """The form's values that differ from now, as the text to store; known.Invalid for a bad one."""
    changes = {}
    for group in now:
        for item in group['settings']:
            s = known.BY_KEY[item['key']]
            raw = form.get(item['key'])
            if s.type == 'bool':
                value = raw == 'on'
            elif raw is None or raw.strip() == '':
                continue
            elif s.type == 'int':
                try:
                    value = int(raw)
                except ValueError as ex:
                    raise known.Invalid(s.key, 'not_int') from ex
            elif s.type == 'float':
                try:
                    value = float(raw)
                except ValueError as ex:
                    raise known.Invalid(s.key, 'not_number') from ex
            else:
                value = raw.strip()
            if value != item['value']:
                changes[s.key] = known.validate(s, value)
    return changes


def new_files(app: str, files: dict[str, dict | None], live_overrides: str, changes: dict[str, str]) -> dict[str, str]:
    """settings/<app>/*.yaml with the changes made, from what the repo has (None: the file is missing)."""
    out = {}
    env = {k: v for k, v in changes.items() if known.BY_KEY[k].source == 'env'}
    over = {k: v for k, v in changes.items() if known.BY_KEY[k].source == 'override'}
    for name, data in (('forever-env', env), ('overrides', over)):
        if not data:
            continue
        doc = files.get(name)
        if not doc:
            raise Failed(f'settings/{app}/{name}.yaml is not in the site repo: run make gitops there first.')
        stored = dict(doc.get('data') or {})
        if name == 'forever-env':
            stored.update(data)
        else:
            # the site's file replaces the realm's whole overrides: the first change starts from what runs now
            stored[known.OVERRIDES_KEY] = known.edit_overrides(stored.get(known.OVERRIDES_KEY, live_overrides), data)
        out[f'settings/{app}/{name}.yaml'] = dump({**doc, 'data': stored})
    return out


class Block(str):
    pass


yaml.SafeDumper.add_representer(Block, lambda d, v: d.represent_scalar('tag:yaml.org,2002:str', v, style='|'))


def dump(doc: dict) -> str:
    data = {k: Block(v) if '\n' in v else str(v) for k, v in (doc.get('data') or {}).items()}
    return ('# Changed by the admin page\'s Settings tab (or by hand): this realm\'s settings on this site.\n'
            + yaml.safe_dump({**doc, 'data': data}, sort_keys=False, allow_unicode=True))


def client() -> httpx.AsyncClient:
    return httpx.AsyncClient(base_url=API, transport=transport, timeout=20, headers={
        'Authorization': f'Bearer {TOKEN}', 'Accept': 'application/vnd.github+json', 'X-GitHub-Api-Version': '2022-11-28'})


async def call(gh: httpx.AsyncClient, method: str, path: str, **kw) -> dict:
    try:
        r = await gh.request(method, path, **kw)
    except httpx.HTTPError as ex:
        raise Failed(f'GitHub cannot be reached ({ex.__class__.__name__}).') from ex
    if r.status_code >= 300:
        message = r.json().get('message', '') if r.headers.get('content-type', '').startswith('application/json') else ''
        raise Failed(f'GitHub refused it: HTTP {r.status_code} {message}'.strip())
    return r.json() if r.content else {}


async def read(app: str) -> dict[str, tuple[dict | None, str | None]]:
    """settings/<app>/*.yaml on the branch: name -> (its document, its blob sha), (None, None) when missing."""
    out = {}
    async with client() as gh:
        for name in ('forever-env', 'overrides'):
            try:
                found = await call(gh, 'GET', f'/repos/{REPO}/contents/settings/{app}/{name}.yaml', params={'ref': BRANCH})
            except Failed as ex:
                if 'HTTP 404' in str(ex):
                    out[name] = (None, None)
                    continue
                raise
            out[name] = (yaml.safe_load(base64.b64decode(found['content'])), found['sha'])
    return out


async def propose(app: str, realm_name: str, who: str, changes: dict[str, str], live_overrides: str) -> str:
    """Opens the pull request; its URL."""
    existing = await read(app)
    files = new_files(app, {k: v[0] for k, v in existing.items()}, live_overrides, changes)
    branch = f"admin/settings-{app}-{time.strftime('%Y%m%d-%H%M%S', time.gmtime())}"
    summary = ', '.join(f'{LABELS.get(k, k)} {v}' for k, v in changes.items())
    async with client() as gh:
        head = await call(gh, 'GET', f'/repos/{REPO}/git/ref/heads/{BRANCH}')
        await call(gh, 'POST', f'/repos/{REPO}/git/refs', json={'ref': f'refs/heads/{branch}', 'sha': head['object']['sha']})
        for path, text in files.items():
            name = path.rsplit('/', 1)[1].removesuffix('.yaml')
            await call(gh, 'PUT', f'/repos/{REPO}/contents/{path}', json={
                'message': f'settings: {realm_name}: {summary}', 'branch': branch, 'sha': existing[name][1],
                'content': base64.b64encode(text.encode()).decode()})
        body = (f'Asked for on the admin page by {who}.\n\n' + '\n'.join(f'- {LABELS.get(k, k)} (`{k}`): {v}' for k, v in changes.items())
                + f'\n\nAfter merging, sync the Argo CD application `{app}` (Releases tab), then restart {realm_name} (Realms tab).')
        pr = await call(gh, 'POST', f'/repos/{REPO}/pulls', json={'title': f'settings: {realm_name}: {summary}'[:250],
                                                                   'head': branch, 'base': BRANCH, 'body': body})
    return pr['html_url']
