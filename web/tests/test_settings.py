"""GET/PUT /api/admin/settings against a fake Kubernetes API holding the two ConfigMaps."""
import copy
import json

import httpx
import pytest

from app import admin, settings
from tests.test_admin import PLAYER_TOKEN, auth, client, fakes  # noqa: F401  (fixtures)

NS = '/api/v1/namespaces/forever/configmaps/'
# as on the live cluster (kubectl get configmap forever-env overrides), trimmed
ENV = {'BOT_BRIDGE': '1', 'BOT_BRIDGE_MODEL': 'forevercore-bots', 'BOT_BRIDGE_URL': 'http://host.lima.internal:11434/v1',
       'BOT_SWEARING': '0', 'CLIENT_BUILD': '71346', 'DB_HOST': 'mysql', 'MMAP_PATHFINDING': '1',
       'REALM_NAME': 'Forever', 'TZ': 'UTC'}
OVERRIDES = ('# Fill a capital fast: 10 bots per second while a player is in one (default 2)\n'
             'Playerbot.World.CitySpawnPerTick = 10\n')
EXAMPLE = '# Copy to worldserver.conf (same folder)\n# Rate.XP.Kill = 2\n'


class FakeConfigMaps:
    """An httpx transport standing in for the Kubernetes API, with the Role of k8s/rbac.yaml: get and patch of
    forever-env and overrides only, everything else 403."""

    def __init__(self):
        self.maps = {
            'forever-env': {'metadata': {'name': 'forever-env', 'resourceVersion': '10'}, 'data': dict(ENV)},
            'overrides': {'metadata': {'name': 'overrides', 'resourceVersion': '20'},
                          'data': {'worldserver.conf': OVERRIDES, 'worldserver.conf.example': EXAMPLE}},
        }
        self.calls = []
        self.conflicts = 0          # answer this many PATCHes with 409 (someone else wrote in between)

    def __call__(self, request: httpx.Request):
        body = json.loads(request.content) if request.content else None
        self.calls.append((request.method, request.url.path, request.headers.get('content-type'), body))
        path = request.url.path
        name = path[len(NS):] if path.startswith(NS) else None
        if name not in self.maps or request.method not in ('GET', 'PATCH'):
            return httpx.Response(403, json={'reason': 'Forbidden'})
        cm = self.maps[name]
        if request.method == 'PATCH':
            if self.conflicts:
                self.conflicts -= 1
                cm['metadata']['resourceVersion'] = str(int(cm['metadata']['resourceVersion']) + 1)
                return httpx.Response(409, json={'reason': 'Conflict'})
            want = body.get('metadata', {}).get('resourceVersion')
            if want and want != cm['metadata']['resourceVersion']:
                return httpx.Response(409, json={'reason': 'Conflict'})
            for k, v in body.get('data', {}).items():
                if v is None:
                    cm['data'].pop(k, None)
                else:
                    cm['data'][k] = v
            cm['metadata']['resourceVersion'] = str(int(cm['metadata']['resourceVersion']) + 1)
        return httpx.Response(200, json=copy.deepcopy(cm))

    def patches(self):
        return [(c[1][len(NS):], c[3]) for c in self.calls if c[0] == 'PATCH']


@pytest.fixture
def cms(monkeypatch):
    fake = FakeConfigMaps()
    monkeypatch.setenv('KUBERNETES_SERVICE_HOST', '10.96.0.1')
    monkeypatch.setattr(admin, 'k8s_transport', httpx.MockTransport(fake))
    monkeypatch.setattr(admin, 'k8s_namespace', lambda: 'forever')
    return fake


def by_key(body):
    return {s['key']: s for g in body['groups'] for s in g['settings']}


def put(client, values, **kw):
    return client.put('/api/admin/settings', headers=auth(), json={'values': values}, **kw)


# ---------------- GET ----------------

def test_get_shape(client, cms):
    r = client.get('/api/admin/settings', headers=auth())
    assert r.status_code == 200
    body = r.json()
    assert body['orchestrator'] == 'kubernetes'
    assert [g['id'] for g in body['groups']] == ['bots', 'rates', 'realm']
    keys = {g['id']: [s['key'] for s in g['settings']] for g in body['groups']}
    assert keys == {
        'bots': ['Playerbot.World.Enable', 'Playerbot.World.MaxBots', 'Playerbot.World.BotsPerPlayer',
                 'Playerbot.World.CityBots', 'Playerbot.World.ZoneBots', 'Playerbot.World.CitySpawnPerTick',
                 'AuctionHouseBot.Seller.Enabled', 'BOT_BRIDGE', 'BOT_SWEARING', 'BOT_BRIDGE_MODEL'],
        'rates': ['Rate.XP.Kill', 'Rate.XP.Quest', 'Rate.XP.Explore', 'Rate.Drop.Money', 'Rate.Reputation.Gain'],
        'realm': ['REALM_NAME', 'CLIENT_BUILD', 'MMAP_PATHFINDING'],
    }
    for s in by_key(body).values():
        assert set(s) == {'key', 'label_key', 'type', 'value', 'default', 'min', 'max', 'restart', 'source'}
        assert s['label_key'].startswith('settings.')
        assert s['type'] in ('bool', 'int', 'float', 'string', 'builds')
        assert s['restart'] in ('worldserver', 'bnetserver', 'all')
        assert s['source'] in ('env', 'override')
    s = by_key(body)
    assert s['Playerbot.World.MaxBots'] == {
        'key': 'Playerbot.World.MaxBots', 'label_key': 'settings.bots.maxBots', 'type': 'int', 'value': None,
        'default': 220, 'min': 0, 'max': 3000, 'restart': 'worldserver', 'source': 'override'}
    assert s['REALM_NAME']['restart'] == 'all' and s['REALM_NAME']['source'] == 'env'


def test_get_typed_values_null_when_unset(client, cms):
    s = by_key(client.get('/api/admin/settings', headers=auth()).json())
    assert s['Playerbot.World.CitySpawnPerTick']['value'] == 10      # set in overrides
    assert s['Rate.XP.Kill']['value'] is None                        # only in a comment of another key: not set
    assert s['BOT_BRIDGE']['value'] is True and s['BOT_SWEARING']['value'] is False
    assert s['MMAP_PATHFINDING']['value'] is True
    assert s['BOT_BRIDGE_MODEL']['value'] == 'forevercore-bots'
    assert s['CLIENT_BUILD']['value'] == '71346'
    assert s['REALM_NAME']['value'] == 'Forever'
    cms.maps['overrides']['data']['worldserver.conf'] = 'Rate.XP.Kill = 2.5\nPlayerbot.World.Enable = 0\n'
    del cms.maps['forever-env']['data']['BOT_BRIDGE']
    s = by_key(client.get('/api/admin/settings', headers=auth()).json())
    assert s['Rate.XP.Kill']['value'] == 2.5
    assert s['Playerbot.World.Enable']['value'] is False
    assert s['BOT_BRIDGE']['value'] is None and s['BOT_BRIDGE']['default'] is False
    assert s['Playerbot.World.CitySpawnPerTick']['value'] is None


def test_get_reads_only_the_two_configmaps(client, cms):
    client.get('/api/admin/settings', headers=auth())
    assert [(c[0], c[1]) for c in cms.calls] == [('GET', NS + 'forever-env'), ('GET', NS + 'overrides')]


def test_get_compose_has_no_values(client):
    body = client.get('/api/admin/settings', headers=auth()).json()
    assert body['orchestrator'] == 'none'
    assert all(s['value'] is None for s in by_key(body).values())


def test_settings_admin_only(client, cms):
    assert client.get('/api/admin/settings', headers=auth(PLAYER_TOKEN)).status_code == 403
    r = client.put('/api/admin/settings', headers=auth(PLAYER_TOKEN), json={'values': {'Rate.XP.Kill': 2}})
    assert r.status_code == 403
    assert client.get('/api/admin/settings').status_code == 401
    assert cms.calls == []


def test_get_k8s_failure_is_502(client, cms, monkeypatch):
    monkeypatch.setattr(admin, 'k8s_transport', httpx.MockTransport(lambda r: httpx.Response(403, json={})))
    r = client.get('/api/admin/settings', headers=auth())
    assert r.status_code == 502 and r.json() == {'error': 'orchestrator_error'}


# ---------------- PUT validation ----------------

@pytest.mark.parametrize('key,value,reason', [
    ('Nope.Key', 1, 'unknown_key'),
    ('DB_PASSWORD', 'x', 'unknown_key'),
    ('Playerbot.World.Enable', 1, 'not_bool'),
    ('Playerbot.World.Enable', 'true', 'not_bool'),
    ('BOT_BRIDGE', 0, 'not_bool'),
    ('Playerbot.World.MaxBots', 3001, 'out_of_range'),
    ('Playerbot.World.MaxBots', -1, 'out_of_range'),
    ('Playerbot.World.MaxBots', 10.5, 'not_int'),
    ('Playerbot.World.MaxBots', 10.0, 'not_int'),
    ('Playerbot.World.MaxBots', True, 'not_int'),
    ('Playerbot.World.MaxBots', '10', 'not_int'),
    ('Playerbot.World.CitySpawnPerTick', 51, 'out_of_range'),
    ('Rate.XP.Kill', 0.05, 'out_of_range'),
    ('Rate.XP.Kill', 20.5, 'out_of_range'),
    ('Rate.XP.Kill', '2', 'not_float'),
    ('Rate.XP.Kill', False, 'not_float'),
    ('REALM_NAME', '', 'bad_length'),
    ('REALM_NAME', 'x' * 33, 'bad_length'),
    ('REALM_NAME', ' Forever', 'bad_format'),
    ('REALM_NAME', 'For\\ever', 'bad_format'),
    ('REALM_NAME', 'For\never', 'bad_format'),
    ('REALM_NAME', 7, 'not_string'),
    ('CLIENT_BUILD', '71346,abc', 'bad_format'),
    ('CLIENT_BUILD', '71346,', 'bad_format'),
    ('CLIENT_BUILD', '0', 'bad_format'),
    ('CLIENT_BUILD', 71346, 'not_string'),
    ('BOT_BRIDGE_MODEL', 'a model', 'bad_format'),
    ('BOT_BRIDGE_MODEL', '', 'bad_length'),
])
def test_put_invalid_writes_nothing(client, cms, key, value, reason):
    # a valid change first in the same request: it must not be written either
    r = put(client, {'Rate.XP.Quest': 2, key: value})
    assert r.status_code == 400
    assert r.json() == {'error': 'invalid_setting', 'key': key, 'reason': reason}
    assert cms.patches() == []


@pytest.mark.parametrize('body', [{}, {'values': []}, {'values': 'x'}, []])
def test_put_bad_body(client, cms, body):
    r = client.put('/api/admin/settings', headers=auth(), json=body)
    assert r.status_code == 400
    assert cms.patches() == []


def test_put_compose_is_501(client):
    r = put(client, {'Rate.XP.Kill': 2})
    assert r.status_code == 501 and r.json() == {'error': 'not_supported'}


# ---------------- PUT writes ----------------

def test_put_env_one_merge_patch_typed_to_strings(client, cms):
    r = put(client, {'BOT_SWEARING': True, 'MMAP_PATHFINDING': False, 'BOT_BRIDGE_MODEL': 'llama3.2:3b',
                     'CLIENT_BUILD': '71346, 71309'})
    assert r.status_code == 200
    assert r.json() == {'ok': True, 'restart': ['worldserver', 'bnetserver']}
    [(name, body)] = cms.patches()
    assert name == 'forever-env'
    assert body == {'metadata': {'resourceVersion': '10'}, 'data': {
        'BOT_SWEARING': '1', 'MMAP_PATHFINDING': '0', 'BOT_BRIDGE_MODEL': 'llama3.2:3b', 'CLIENT_BUILD': '71346,71309'}}
    assert all(c[2] == 'application/merge-patch+json' for c in cms.calls if c[0] == 'PATCH')
    assert cms.maps['forever-env']['data']['DB_HOST'] == 'mysql'          # untouched keys stay


def test_put_env_null_removes_key(client, cms):
    r = put(client, {'BOT_BRIDGE': None, 'REALM_NAME': None})
    assert r.json() == {'ok': True, 'restart': ['worldserver', 'bnetserver']}
    assert cms.patches() == [('forever-env', {'metadata': {'resourceVersion': '10'},
                                              'data': {'BOT_BRIDGE': None, 'REALM_NAME': None}})]
    assert 'BOT_BRIDGE' not in cms.maps['forever-env']['data']


def test_put_null_model_writes_default_not_removal(client, cms):
    cms.maps['forever-env']['data']['BOT_BRIDGE_MODEL'] = 'other'
    put(client, {'BOT_BRIDGE_MODEL': None})
    assert cms.maps['forever-env']['data']['BOT_BRIDGE_MODEL'] == 'forevercore-bots'


def test_put_overrides_keeps_comments_and_unknown_lines(client, cms):
    text = ('# my notes\n'
            'Rate.XP.Kill = 2\n'
            '\n'
            '# Rate.XP.Quest = 9\n'
            'GM.StartLevel = 1\n'
            'Playerbot.World.CitySpawnPerTick = 10\n'
            'Rate.Drop.Money = 3\n'
            'Rate.XP.Kill = 4\n')                       # duplicate: the last one is what the server uses
    cms.maps['overrides']['data']['worldserver.conf'] = text
    assert by_key(client.get('/api/admin/settings', headers=auth()).json())['Rate.XP.Kill']['value'] == 4
    r = put(client, {'Rate.XP.Kill': 1.5, 'Rate.Drop.Money': None, 'Rate.XP.Quest': 2,
                     'Playerbot.World.MaxBots': 100, 'Playerbot.World.CitySpawnPerTick': 10})
    assert r.json() == {'ok': True, 'restart': ['worldserver']}
    [(name, body)] = cms.patches()
    assert name == 'overrides'
    assert body['metadata'] == {'resourceVersion': '20'}
    assert list(body['data']) == ['worldserver.conf']              # the .example key is not sent
    assert body['data']['worldserver.conf'] == (
        '# my notes\n'
        'Rate.XP.Kill = 1.5\n'
        '\n'
        '# Rate.XP.Quest = 9\n'
        'GM.StartLevel = 1\n'
        'Playerbot.World.CitySpawnPerTick = 10\n'
        'Rate.XP.Quest = 2\n'
        'Playerbot.World.MaxBots = 100\n')
    assert cms.maps['overrides']['data']['worldserver.conf.example'] == EXAMPLE


def test_edit_overrides_crlf_and_no_trailing_newline():
    text = '# c\r\nRate.XP.Kill = 2\r\nGM.StartLevel = 1'
    assert settings.edit_overrides(text, {'Rate.XP.Kill': '3', 'Rate.XP.Quest': '2'}) == \
        '# c\r\nRate.XP.Kill = 3\r\nGM.StartLevel = 1\nRate.XP.Quest = 2\n'
    assert settings.edit_overrides('', {'Rate.XP.Kill': '3'}) == 'Rate.XP.Kill = 3\n'
    assert settings.edit_overrides(text, {}) == text


def test_put_overrides_live_example(client, cms):
    r = put(client, {'Playerbot.World.CitySpawnPerTick': None, 'AuctionHouseBot.Seller.Enabled': False})
    assert r.json() == {'ok': True, 'restart': ['worldserver']}
    assert cms.maps['overrides']['data']['worldserver.conf'] == (
        '# Fill a capital fast: 10 bots per second while a player is in one (default 2)\n'
        'AuctionHouseBot.Seller.Enabled = 0\n')


def test_put_unchanged_values_write_nothing_and_restart_nothing(client, cms):
    r = put(client, {'Playerbot.World.CitySpawnPerTick': 10, 'BOT_BRIDGE': True, 'REALM_NAME': 'Forever',
                     'Rate.XP.Kill': None, 'BOT_SWEARING': False})
    assert r.json() == {'ok': True, 'restart': []}
    assert cms.patches() == []


def test_put_float_written_compactly(client, cms):
    put(client, {'Rate.Reputation.Gain': 2, 'Rate.XP.Explore': 0.1})
    text = cms.maps['overrides']['data']['worldserver.conf']
    assert 'Rate.Reputation.Gain = 2\n' in text and 'Rate.XP.Explore = 0.1\n' in text


@pytest.mark.parametrize('values,restart', [
    ({'Rate.XP.Kill': 2}, ['worldserver']),
    ({'BOT_BRIDGE': False}, ['worldserver']),
    ({'REALM_NAME': 'Azeroth'}, ['worldserver', 'bnetserver']),
    ({'CLIENT_BUILD': ''}, ['worldserver', 'bnetserver']),
    ({'MMAP_PATHFINDING': False, 'Rate.XP.Kill': 2}, ['worldserver']),
    ({}, []),
])
def test_restart_list(client, cms, values, restart):
    assert put(client, values).json() == {'ok': True, 'restart': restart}


def test_put_retries_on_conflict(client, cms):
    cms.conflicts = 1
    r = put(client, {'Rate.XP.Kill': 2})
    assert r.status_code == 200
    sent = cms.patches()
    assert len(sent) == 2 and sent[1][1]['metadata'] == {'resourceVersion': '21'}
    assert 'Rate.XP.Kill = 2\n' in cms.maps['overrides']['data']['worldserver.conf']


def test_put_gives_up_after_repeated_conflicts(client, cms):
    cms.conflicts = 99
    r = put(client, {'Rate.XP.Kill': 2})
    assert r.status_code == 502 and r.json() == {'error': 'orchestrator_error'}


def test_put_only_touches_the_two_configmaps(client, cms):
    put(client, {'Rate.XP.Kill': 2, 'REALM_NAME': 'Azeroth', 'BOT_BRIDGE': None})
    allowed = {NS + 'forever-env', NS + 'overrides'}
    assert {c[1] for c in cms.calls} == allowed
    assert {c[0] for c in cms.calls} == {'GET', 'PATCH'}

