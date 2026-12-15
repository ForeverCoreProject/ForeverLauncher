"""/api/admin/bots/... against a fake Ollama and a fake Kubernetes API with the Role of k8s/rbac.yaml."""
import asyncio
import copy
import json
import threading

import httpx
import pytest
from fastapi.testclient import TestClient

from app import admin, bots_model
from app import main as core
from tests.test_admin import PLAYER_TOKEN, FakeStatefulSets, auth, client, fakes  # noqa: F401  (fixtures)

NS = '/api/v1/namespaces/forever/configmaps/'
DEPLOY = '/apis/apps/v1/namespaces/forever/deployments/'
# as on the live cluster (kubectl get configmap forever-env), trimmed
ENV = {'BOT_BRIDGE': '1', 'BOT_BRIDGE_URL': 'http://bot-chat:11434/v1', 'BOT_BRIDGE_MODEL': 'llama3.2:3b',
       'DB_HOST': 'mysql', 'REALM_NAME': 'Forever'}
# GET /api/tags of the live ollama/ollama:0.40.18, trimmed
LLAMA = {'name': 'llama3.2:3b', 'model': 'llama3.2:3b', 'modified_at': '2026-12-12T19:16:44.919878915Z',
         'size': 2019393189, 'digest': 'a80c4f17acd5', 'details': {'format': 'gguf', 'family': 'llama'}}
QWEN = {'name': 'qwen2.5:0.5b', 'model': 'qwen2.5:0.5b', 'modified_at': '2026-12-01T08:00:00Z', 'size': 397821319}
PULL_LINES = [
    {'status': 'pulling manifest'},
    {'status': 'pulling 6a0746a1ec1a', 'digest': 'sha256:6a07', 'total': 1000, 'completed': 0},
    {'status': 'pulling 6a0746a1ec1a', 'digest': 'sha256:6a07', 'total': 1000, 'completed': 400},
    {'status': 'pulling 6a0746a1ec1a', 'digest': 'sha256:6a07', 'total': 1000, 'completed': 1000},
    {'status': 'verifying sha256 digest'},
    {'status': 'writing manifest'},
    {'status': 'success'},
]


class FakeK8s:
    """The Kubernetes API with the Role of k8s/rbac.yaml: forever-env and overrides get/patch; the ollama Deployment
    and its scale get/patch. Everything else 403."""

    def __init__(self):
        self.env = {'metadata': {'name': 'forever-env', 'resourceVersion': '10'}, 'data': dict(ENV)}
        self.replicas, self.ready = 1, 1
        self.calls = []

    def __call__(self, request: httpx.Request):
        body = json.loads(request.content) if request.content else None
        path, method = request.url.path, request.method
        self.calls.append((method, path, request.headers.get('content-type'), body))
        if method not in ('GET', 'PATCH'):
            return httpx.Response(403, json={'reason': 'Forbidden'})
        if path == NS + 'forever-env':
            if method == 'PATCH':
                for k, v in body['data'].items():
                    self.env['data'][k] = v
                self.env['metadata']['resourceVersion'] = str(int(self.env['metadata']['resourceVersion']) + 1)
            return httpx.Response(200, json=copy.deepcopy(self.env))
        if path == NS + 'overrides':
            return httpx.Response(200, json={'metadata': {'resourceVersion': '20'}, 'data': {'worldserver.conf': ''}})
        if path in (DEPLOY + 'llama-gpu', DEPLOY + 'llama-gpu/scale'):
            # the Role grants get and patch here, as on bot-chat (k8s/rbac.yaml)
            return httpx.Response(200, json={'spec': {'replicas': 1}} if method == 'GET' else {})
        if path == DEPLOY + 'bot-chat/scale':
            if method == 'PATCH':
                self.replicas = body['spec']['replicas']
            return httpx.Response(200, json={'spec': {'replicas': self.replicas}})
        if path == DEPLOY + 'bot-chat' and method == 'GET':
            return httpx.Response(200, json={
                'spec': {'replicas': self.replicas, 'template': {'spec': {'containers': [
                    {'name': 'ollama', 'image': 'ollama/ollama:0.40.18'}]}}},
                'status': {'readyReplicas': self.ready}})
        return httpx.Response(403, json={'reason': 'Forbidden'})

    def patches(self):
        return [(c[1], c[3]) for c in self.calls if c[0] == 'PATCH']


class FakeOllama:
    def __init__(self):
        self.models = {m['name']: copy.deepcopy(m) for m in (LLAMA, QWEN)}
        self.up = True
        self.calls = []
        self.pull_lines = list(PULL_LINES)
        self.pull_status = 200
        self.seen = []          # pull_state as the runner left it each time it asked for the next line
        self.gate = None        # threading.Event: hold the stream after its first line until set
        self.first_line_done = threading.Event()

    async def _stream(self):
        for i, line in enumerate(self.pull_lines):
            if i:
                self.seen.append(copy.deepcopy(bots_model.pull_state))
            if i == 1:
                self.first_line_done.set()
                if self.gate is not None:
                    await asyncio.to_thread(self.gate.wait)
            yield (json.dumps(line) + '\n').encode()

    def __call__(self, request: httpx.Request):
        body = json.loads(request.content) if request.content else None
        self.calls.append((request.method, request.url.path, body))
        if not self.up:
            raise httpx.ConnectError('connection refused')
        path = request.url.path
        if path == '/api/tags' and request.method == 'GET':
            return httpx.Response(200, json={'models': list(self.models.values())})
        if path == '/api/version':
            return httpx.Response(200, json={'version': '0.40.18'})
        if path == '/api/delete' and request.method == 'DELETE':
            if body['model'] not in self.models:
                return httpx.Response(404, json={'error': f"model '{body['model']}' not found"})
            del self.models[body['model']]
            return httpx.Response(200)
        if path == '/api/pull' and request.method == 'POST':
            if self.pull_status != 200:
                return httpx.Response(self.pull_status, json={'error': 'pull model manifest: file does not exist'})
            return httpx.Response(200, content=self._stream(), headers={'content-type': 'application/x-ndjson'})
        return httpx.Response(404)


@pytest.fixture(autouse=True)
def reset_pull():
    bots_model.pull_state, bots_model._pull_task = None, None
    yield
    bots_model.pull_state, bots_model._pull_task = None, None


@pytest.fixture
def k8s(monkeypatch):
    fake = FakeK8s()
    monkeypatch.setenv('KUBERNETES_SERVICE_HOST', '10.96.0.1')
    monkeypatch.setattr(admin, 'k8s_transport', httpx.MockTransport(fake))
    monkeypatch.setattr(admin, 'k8s_namespace', lambda: 'forever')
    return fake


@pytest.fixture
def ollama(monkeypatch):
    fake = FakeOllama()
    monkeypatch.delenv('OLLAMA_URL', raising=False)
    monkeypatch.setattr(bots_model, 'ollama_transport', httpx.MockTransport(fake))
    return fake


async def _no_bootstrap():
    return None


@pytest.fixture
def live_client(monkeypatch):
    """A client whose event loop outlives each request, so a background pull keeps running between them."""
    monkeypatch.setattr(core, 'bootstrap', _no_bootstrap)
    with TestClient(core.app) as c:
        yield c


async def _await(task):
    await task


def wait_pull(c):
    c.portal.call(_await, bots_model._pull_task)


# ---------------- GET ----------------

def test_get_model(client, k8s, ollama):
    r = client.get('/api/admin/bots/model', headers=auth())
    assert r.status_code == 200
    assert r.json() == {
        'in_cluster': True, 'bridge_on': True, 'bridge_url': 'http://bot-chat:11434/v1', 'active_model': 'llama3.2:3b',
        'ollama': {'replicas': 1, 'ready': True, 'image': 'ollama/ollama:0.40.18', 'reachable': True,
                   'version': '0.40.18'},
        'models': [{'name': 'llama3.2:3b', 'size': 2019393189, 'modified': '2026-12-12T19:16:44.919878915Z'},
                   {'name': 'qwen2.5:0.5b', 'size': 397821319, 'modified': '2026-12-01T08:00:00Z'}],
        'pull': None}


def test_get_model_ollama_stopped(client, k8s, ollama):
    k8s.replicas, k8s.ready, ollama.up = 0, 0, False
    body = client.get('/api/admin/bots/model', headers=auth()).json()
    assert body['ollama'] == {'replicas': 0, 'ready': False, 'image': 'ollama/ollama:0.40.18', 'reachable': False,
                              'version': None}
    assert body['models'] == [] and body['active_model'] == 'llama3.2:3b'


@pytest.mark.parametrize('url,inside', [
    ('http://bot-chat:11434/v1', True), ('http://bot-chat.forever.svc.cluster.local:11434/v1', True),
    ('http://bot-chat.forever:11434/v1', True), ('http://host.lima.internal:11434/v1', False),
    ('http://ollama.other:11434/v1', False), ('', False), ('http://[bad', False),
    ('http://llama-gpu:8080/v1', True), ('http://llama-gpu.forever.svc:8080/v1', True)])
def test_in_cluster(client, k8s, ollama, url, inside):
    k8s.env['data']['BOT_BRIDGE_URL'] = url
    assert client.get('/api/admin/bots/model', headers=auth()).json()['in_cluster'] is inside


def test_get_model_bridge_off_and_default_model(client, k8s, ollama):
    k8s.env['data']['BOT_BRIDGE'] = '0'
    del k8s.env['data']['BOT_BRIDGE_MODEL']
    body = client.get('/api/admin/bots/model', headers=auth()).json()
    assert body['bridge_on'] is False and body['active_model'] == 'forevercore-bots'


def test_get_model_compose_uses_environment(client, ollama, monkeypatch):
    monkeypatch.setenv('BOT_BRIDGE_URL', 'http://bot-chat:11434/v1')
    monkeypatch.setenv('BOT_BRIDGE_MODEL', 'qwen2.5:0.5b')
    monkeypatch.setenv('BOT_BRIDGE', '1')
    body = client.get('/api/admin/bots/model', headers=auth()).json()
    assert body['active_model'] == 'qwen2.5:0.5b' and body['bridge_on'] is True
    assert body['ollama'] == {'replicas': 0, 'ready': False, 'image': '', 'reachable': True, 'version': '0.40.18'}


def test_get_model_configmap_failure_is_502(client, k8s, ollama, monkeypatch):
    monkeypatch.setattr(admin, 'k8s_transport', httpx.MockTransport(lambda r: httpx.Response(500)))
    r = client.get('/api/admin/bots/model', headers=auth())
    assert r.status_code == 502 and r.json() == {'error': 'orchestrator_error'}


@pytest.mark.parametrize('method,path,body', [
    ('GET', '/api/admin/bots/model', None), ('POST', '/api/admin/bots/model/pull', {'model': 'x'}),
    ('DELETE', '/api/admin/bots/model/qwen2.5:0.5b', None), ('POST', '/api/admin/bots/ollama', {'on': False}),
    ('POST', '/api/admin/bots/model/select', {'model': 'qwen2.5:0.5b'})])
def test_admin_only(client, k8s, ollama, method, path, body):
    assert client.request(method, path, headers=auth(PLAYER_TOKEN), json=body).status_code == 403
    assert client.request(method, path, json=body).status_code == 401
    assert k8s.calls == [] and ollama.calls == []


# ---------------- ollama URL ----------------

@pytest.mark.parametrize('env,url', [
    ({'OLLAMA_URL': 'http://x:1/', 'BOT_BRIDGE_URL': 'http://y:2/v1'}, 'http://x:1'),
    ({'BOT_BRIDGE_URL': 'http://host.lima.internal:11434/v1'}, 'http://host.lima.internal:11434'),
    ({'BOT_BRIDGE_URL': 'http://bot-chat:11434/v1/'}, 'http://bot-chat:11434'),
    ({}, 'http://bot-chat:11434'),
    ({'BOT_BRIDGE_URL': 'http://llama-gpu:8080/v1'}, 'http://bot-chat:11434')])
def test_ollama_url(monkeypatch, env, url):
    for key in ('OLLAMA_URL', 'BOT_BRIDGE_URL'):
        monkeypatch.delenv(key, raising=False)
    for key, value in env.items():
        monkeypatch.setenv(key, value)
    assert bots_model.ollama_url() == url


# ---------------- pull ----------------

def test_pull_runner_progress_then_success(ollama):
    bots_model.pull_state = {'model': 'qwen2.5:1.5b', 'status': 'starting', 'completed': 0, 'total': 0,
                             'done': False, 'error': None, 'started': '2026-12-12T00:00:00Z'}
    asyncio.run(bots_model.run_pull('qwen2.5:1.5b'))
    progress = [(s['status'], s['completed'], s['total'], s['done']) for s in ollama.seen]
    assert progress == [
        ('pulling manifest', 0, 0, False),
        ('pulling 6a0746a1ec1a', 0, 1000, False),
        ('pulling 6a0746a1ec1a', 400, 1000, False),
        ('pulling 6a0746a1ec1a', 1000, 1000, False),
        ('verifying sha256 digest', 1000, 1000, False),
        ('writing manifest', 1000, 1000, False),
    ]
    final = bots_model.pull_state
    assert (final['status'], final['completed'], final['total'], final['done'], final['error']) == \
        ('success', 1000, 1000, True, None)
    assert ollama.calls == [('POST', '/api/pull', {'model': 'qwen2.5:1.5b', 'stream': True})]


@pytest.mark.parametrize('lines,status,up,error', [
    ([{'status': 'pulling manifest'}, {'error': 'pull model manifest: file does not exist'}], 200, True,
     'pull model manifest: file does not exist'),
    ([], 500, True, 'pull model manifest: file does not exist'),
    ([{'status': 'pulling manifest'}], 200, True, 'incomplete'),
    ([], 200, False, 'ConnectError'),
])
def test_pull_runner_errors(ollama, lines, status, up, error):
    ollama.pull_lines, ollama.pull_status, ollama.up = lines, status, up
    bots_model.pull_state = {'model': 'nope', 'status': 'starting', 'completed': 0, 'total': 0, 'done': False,
                             'error': None, 'started': '2026-12-12T00:00:00Z'}
    asyncio.run(bots_model.run_pull('nope'))
    assert bots_model.pull_state['done'] is True
    assert bots_model.pull_state['error'] == error


def test_pull_endpoint_running_conflict_then_done(live_client, k8s, ollama):
    c = live_client
    ollama.gate = threading.Event()
    try:
        r = c.post('/api/admin/bots/model/pull', headers=auth(), json={'model': 'qwen2.5:1.5b'})
        assert r.status_code == 202 and r.json() == {'ok': True}
        assert ollama.first_line_done.wait(10)
        pull = c.get('/api/admin/bots/model', headers=auth()).json()['pull']
        assert pull['model'] == 'qwen2.5:1.5b' and pull['done'] is False and pull['error'] is None
        assert pull['status'] == 'pulling manifest'
        assert set(pull) == {'model', 'status', 'completed', 'total', 'done', 'error', 'started'}
        assert pull['started'].endswith('Z')
        # a second pull, even of another model, waits for the first
        r = c.post('/api/admin/bots/model/pull', headers=auth(), json={'model': 'llama3.2:1b'})
        assert r.status_code == 409 and r.json() == {'error': 'pull_running'}
    finally:
        ollama.gate.set()
    wait_pull(c)
    pull = c.get('/api/admin/bots/model', headers=auth()).json()['pull']
    assert (pull['status'], pull['completed'], pull['total'], pull['done'], pull['error']) == \
        ('success', 1000, 1000, True, None)
    # the finished pull is kept, and a new one may start; it replaces it
    ollama.gate = None
    ollama.pull_lines = [{'error': 'pull model manifest: file does not exist'}]
    assert c.post('/api/admin/bots/model/pull', headers=auth(), json={'model': 'nope:1'}).status_code == 202
    wait_pull(c)
    pull = c.get('/api/admin/bots/model', headers=auth()).json()['pull']
    assert pull['model'] == 'nope:1' and pull['done'] is True
    assert pull['error'] == 'pull model manifest: file does not exist'
    assert [x for x in ollama.calls if x[1] == '/api/pull'] == [
        ('POST', '/api/pull', {'model': 'qwen2.5:1.5b', 'stream': True}),
        ('POST', '/api/pull', {'model': 'nope:1', 'stream': True})]


@pytest.mark.parametrize('body', [{}, {'model': ''}, {'model': 'a model'}, {'model': 7}, {'model': 'x' * 129},
                                  {'model': '-x'}])
def test_pull_bad_model(client, ollama, body):
    r = client.post('/api/admin/bots/model/pull', headers=auth(), json=body)
    assert r.status_code == 400 and r.json() == {'error': 'invalid_model'}
    assert bots_model.pull_state is None and ollama.calls == []


# ---------------- delete ----------------

def test_delete_model(client, k8s, ollama):
    r = client.delete('/api/admin/bots/model/qwen2.5:0.5b', headers=auth())
    assert r.status_code == 200 and r.json() == {'ok': True}
    assert ('DELETE', '/api/delete', {'model': 'qwen2.5:0.5b'}) in ollama.calls
    assert 'qwen2.5:0.5b' not in ollama.models


@pytest.mark.parametrize('name', ['llama3.2:3b', 'llama3.2'])
def test_delete_active_model_is_409(client, k8s, ollama, name):
    k8s.env['data']['BOT_BRIDGE_MODEL'] = 'llama3.2' if name == 'llama3.2' else 'llama3.2:3b'
    ollama.models['llama3.2:latest'] = dict(LLAMA, name='llama3.2:latest')
    r = client.delete(f'/api/admin/bots/model/{name}', headers=auth())
    assert r.status_code == 409 and r.json() == {'error': 'model_active'}
    assert not [x for x in ollama.calls if x[0] == 'DELETE']


def test_delete_active_model_by_latest_tag_is_409(client, k8s, ollama):
    k8s.env['data']['BOT_BRIDGE_MODEL'] = 'mistral'
    r = client.delete('/api/admin/bots/model/mistral:latest', headers=auth())
    assert r.status_code == 409 and r.json() == {'error': 'model_active'}


def test_delete_not_installed_is_404(client, k8s, ollama):
    r = client.delete('/api/admin/bots/model/mistral:7b', headers=auth())
    assert r.status_code == 404 and r.json() == {'error': 'model_not_installed'}
    assert not [x for x in ollama.calls if x[0] == 'DELETE']


def test_delete_namespaced_model_name(client, k8s, ollama):
    ollama.models['library/foo:1'] = {'name': 'library/foo:1', 'size': 1, 'modified_at': 'x'}
    assert client.delete('/api/admin/bots/model/library/foo:1', headers=auth()).json() == {'ok': True}
    assert 'library/foo:1' not in ollama.models


def test_delete_ollama_down_is_502(client, k8s, ollama):
    ollama.up = False
    r = client.delete('/api/admin/bots/model/qwen2.5:0.5b', headers=auth())
    assert r.status_code == 502 and r.json() == {'error': 'ollama_unavailable'}


# ---------------- ollama on/off ----------------

@pytest.mark.parametrize('on,replicas', [(True, 1), (False, 0)])
def test_scale_ollama(client, k8s, on, replicas):
    r = client.post('/api/admin/bots/ollama', headers=auth(), json={'on': on})
    assert r.status_code == 202 and r.json() == {'ok': True}
    assert k8s.patches() == [(DEPLOY + 'bot-chat/scale', {'spec': {'replicas': replicas}})]
    assert all(c[2] == 'application/merge-patch+json' for c in k8s.calls if c[0] == 'PATCH')


@pytest.mark.parametrize('on,replicas', [(True, 1), (False, 0)])
def test_scale_ollama_statefulset(client, monkeypatch, on, replicas):
    # kind-compose runs bot-chat as a StatefulSet: there is no Deployment, so the scale goes to the StatefulSet
    fake = FakeStatefulSets()
    monkeypatch.setenv('KUBERNETES_SERVICE_HOST', '10.96.0.1')
    monkeypatch.setattr(admin, 'k8s_transport', httpx.MockTransport(fake))
    monkeypatch.setattr(admin, 'k8s_namespace', lambda: 'forever')
    r = client.post('/api/admin/bots/ollama', headers=auth(), json={'on': on})
    assert r.status_code == 202 and r.json() == {'ok': True}
    assert [(c[1], c[2]) for c in fake.calls if c[0] == 'PATCH'] == [
        ('/apis/apps/v1/namespaces/forever/statefulsets/bot-chat/scale', {'spec': {'replicas': replicas}})]


@pytest.mark.parametrize('body', [{}, {'on': 1}, {'on': 'true'}, {'on': None}])
def test_scale_ollama_bad_request(client, k8s, body):
    r = client.post('/api/admin/bots/ollama', headers=auth(), json=body)
    assert r.status_code == 400 and r.json() == {'error': 'bad_request'}
    assert k8s.calls == []


def test_scale_ollama_compose_is_501(client):
    r = client.post('/api/admin/bots/ollama', headers=auth(), json={'on': True})
    assert r.status_code == 501 and r.json() == {'error': 'not_supported'}


def test_scale_ollama_k8s_failure_is_502(client, k8s, monkeypatch):
    monkeypatch.setattr(admin, 'k8s_transport', httpx.MockTransport(lambda r: httpx.Response(403, json={})))
    r = client.post('/api/admin/bots/ollama', headers=auth(), json={'on': True})
    assert r.status_code == 502 and r.json() == {'error': 'orchestrator_error'}


# ---------------- select ----------------

def select(client, model):
    return client.post('/api/admin/bots/model/select', headers=auth(), json={'model': model})


def test_select_installed_model(client, k8s, ollama):
    r = select(client, 'qwen2.5:0.5b')
    assert r.status_code == 200 and r.json() == {'ok': True, 'restart': ['worldserver']}
    assert k8s.patches() == [(NS + 'forever-env', {'metadata': {'resourceVersion': '10'},
                                                   'data': {'BOT_BRIDGE_MODEL': 'qwen2.5:0.5b'}})]
    assert k8s.env['data']['DB_HOST'] == 'mysql'


def test_select_unchanged_restarts_nothing(client, k8s, ollama):
    assert select(client, 'llama3.2:3b').json() == {'ok': True, 'restart': []}
    assert k8s.patches() == []


def test_select_missing_model_is_400(client, k8s, ollama):
    r = select(client, 'mistral:7b')
    assert r.status_code == 400 and r.json() == {'error': 'model_not_installed'}
    assert k8s.patches() == []


def test_select_untagged_means_latest(client, k8s, ollama):
    assert select(client, 'qwen2.5').status_code == 400
    ollama.models['qwen2.5:latest'] = dict(QWEN, name='qwen2.5:latest')
    assert select(client, 'qwen2.5').json() == {'ok': True, 'restart': ['worldserver']}


def test_select_not_checked_outside_cluster_or_when_ollama_down(client, k8s, ollama):
    ollama.up = False
    assert select(client, 'mistral:7b').json() == {'ok': True, 'restart': ['worldserver']}
    ollama.up = True
    k8s.env['data']['BOT_BRIDGE_URL'] = 'http://host.lima.internal:11434/v1'
    assert select(client, 'forevercore-bots').json() == {'ok': True, 'restart': ['worldserver']}
    assert k8s.env['data']['BOT_BRIDGE_MODEL'] == 'forevercore-bots'


def test_select_bad_model_and_compose(client, ollama):
    r = select(client, 'a b')
    assert r.status_code == 400 and r.json() == {'error': 'invalid_model'}
    r = select(client, 'qwen2.5:0.5b')
    assert r.status_code == 501 and r.json() == {'error': 'not_supported'}


# ---------------- settings PUT of BOT_BRIDGE_MODEL ----------------

def put_model(client, model):
    return client.put('/api/admin/settings', headers=auth(), json={'values': {'BOT_BRIDGE_MODEL': model}})


def test_settings_put_missing_model_is_400(client, k8s, ollama):
    r = put_model(client, 'mistral:7b')
    assert r.status_code == 400
    assert r.json() == {'error': 'invalid_setting', 'key': 'BOT_BRIDGE_MODEL', 'reason': 'model_not_installed'}
    assert k8s.patches() == []


def test_settings_put_installed_model(client, k8s, ollama):
    assert put_model(client, 'qwen2.5:0.5b').json() == {'ok': True, 'restart': ['worldserver']}
    assert k8s.env['data']['BOT_BRIDGE_MODEL'] == 'qwen2.5:0.5b'


def test_settings_put_model_ollama_unreachable_is_allowed(client, k8s, ollama):
    ollama.up = False
    assert put_model(client, 'mistral:7b').json() == {'ok': True, 'restart': ['worldserver']}
    assert k8s.env['data']['BOT_BRIDGE_MODEL'] == 'mistral:7b'


def test_settings_put_model_not_checked_outside_cluster(client, k8s, ollama):
    k8s.env['data']['BOT_BRIDGE_URL'] = 'http://host.lima.internal:11434/v1'
    assert put_model(client, 'forevercore-bots').json() == {'ok': True, 'restart': ['worldserver']}
    assert ollama.calls == []


def test_settings_put_unchanged_model_not_checked(client, k8s, ollama):
    del ollama.models['llama3.2:3b']
    assert put_model(client, 'llama3.2:3b').json() == {'ok': True, 'restart': []}
    assert ollama.calls == []


# ---------------- RBAC ----------------

def test_only_ollama_and_forever_env_are_touched(client, k8s, ollama):
    client.get('/api/admin/bots/model', headers=auth())
    client.post('/api/admin/bots/ollama', headers=auth(), json={'on': False})
    client.post('/api/admin/bots/ollama', headers=auth(), json={'on': True})
    select(client, 'qwen2.5:0.5b')
    client.delete('/api/admin/bots/model/llama3.2:3b', headers=auth())
    put_model(client, 'llama3.2:3b')
    paths = {c[1] for c in k8s.calls}
    assert paths <= {NS + 'forever-env', NS + 'overrides', DEPLOY + 'bot-chat', DEPLOY + 'bot-chat/scale'}
    assert {DEPLOY + 'bot-chat', DEPLOY + 'bot-chat/scale', NS + 'forever-env'} <= paths
    assert {c[0] for c in k8s.calls} == {'GET', 'PATCH'}
    deployment_calls = {(c[0], c[1]) for c in k8s.calls if c[1].startswith(DEPLOY)}
    assert deployment_calls == {('GET', DEPLOY + 'bot-chat'), ('PATCH', DEPLOY + 'bot-chat/scale')}


# ---------------- llama-gpu (llama.cpp on the GPU, models from Ollama's store) ----------------

def test_scale_also_scales_gpu_server(client, k8s):
    k8s.env['data']['BOT_BRIDGE_URL'] = 'http://llama-gpu:8080/v1'
    r = client.post('/api/admin/bots/ollama', headers=auth(), json={'on': False})
    assert r.status_code == 202
    assert k8s.patches() == [(DEPLOY + 'bot-chat/scale', {'spec': {'replicas': 0}}),
                             (DEPLOY + 'llama-gpu/scale', {'spec': {'replicas': 0}})]


def test_select_restarts_gpu_server(client, k8s, ollama):
    k8s.env['data']['BOT_BRIDGE_URL'] = 'http://llama-gpu:8080/v1'
    r = select(client, 'qwen2.5:0.5b')
    assert r.status_code == 200 and r.json() == {'ok': True, 'restart': ['worldserver']}
    paths = [p for p, _ in k8s.patches()]
    assert paths == [NS + 'forever-env', DEPLOY + 'llama-gpu']
    restart = k8s.patches()[1][1]
    assert 'kubectl.kubernetes.io/restartedAt' in restart['spec']['template']['metadata']['annotations']


def test_select_unchanged_does_not_restart_gpu_server(client, k8s, ollama):
    k8s.env['data']['BOT_BRIDGE_URL'] = 'http://llama-gpu:8080/v1'
    r = select(client, k8s.env['data']['BOT_BRIDGE_MODEL'])
    assert r.json() == {'ok': True, 'restart': []} and k8s.patches() == []
