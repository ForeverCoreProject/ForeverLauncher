"""The bots' chat model for the launcher's admin API: /api/admin/bots/...

The bot-bridge sidecar (in the worldserver pod) asks an OpenAI-compatible server at BOT_BRIDGE_URL for model
BOT_BRIDGE_MODEL, both from the ConfigMap forever-env. In the cluster that server is the `bot-chat` Deployment
and Service (Ollama) of the ForeverCore server (branch eks, docker/k8s/overlays/eks/bot-chat.yaml). From here the launcher
lists, pulls and deletes Ollama's models, starts and stops Ollama, and picks the model the bots use.

Ollama is reached at OLLAMA_URL, by default BOT_BRIDGE_URL without its /v1 (the pod's environment), else
http://bot-chat:11434. Kubernetes calls go through admin.k8s with the Role of k8s/rbac.yaml: get/patch of the bot-chat
Deployment and its scale, and forever-env through settings.py. See docs/ADMIN_API.md.
"""
import asyncio
import json
import logging
import os
from datetime import datetime, timezone
from urllib.parse import urlsplit

import httpx
from fastapi import APIRouter, Request
from fastapi.responses import JSONResponse

from . import admin, settings

log = logging.getLogger('forever-web.bots')

router = APIRouter(prefix='/api/admin/bots')

OLLAMA_DEPLOYMENT = 'bot-chat'
OLLAMA_CONTAINER = 'ollama'   # the Deployment's Ollama container
# llama.cpp serving the active model from Ollama's store on the GPU (colima krunkit); Ollama stays for downloads.
GPU_DEPLOYMENT = 'llama-gpu'
DEFAULT_OLLAMA_URL = 'http://bot-chat:11434'
MODEL_KEY = 'BOT_BRIDGE_MODEL'
# tests swap this for an httpx.MockTransport
ollama_transport: httpx.AsyncBaseTransport | None = None

# the current (or last) pull: kept until the next one starts; one at a time
pull_state: dict | None = None
_pull_task: asyncio.Task | None = None


def now() -> str:
    return datetime.now(timezone.utc).strftime('%Y-%m-%dT%H:%M:%SZ')


# ---------------- configuration ----------------

def bridge_host(bridge_url: str) -> str:
    try:
        return (urlsplit(bridge_url).hostname or '').lower()
    except ValueError:
        return ''


def _service_hosts(name: str) -> set[str]:
    service = f'{name}.{admin.k8s_namespace()}'
    return {name, service, service + '.svc', service + '.svc.cluster.local'}


def bridge_on_gpu(bridge_url: str) -> bool:
    """Whether the bridge talks to the in-cluster llama-gpu Service (llama.cpp on the GPU)."""
    return bridge_host(bridge_url) in _service_hosts(GPU_DEPLOYMENT)


def bridge_in_cluster(bridge_url: str) -> bool:
    """Whether the bridge talks to a model server in the cluster: the ollama Service, or llama-gpu (which serves
    models from Ollama's store)."""
    host = bridge_host(bridge_url)
    return host in _service_hosts(OLLAMA_DEPLOYMENT) or host in _service_hosts(GPU_DEPLOYMENT)


def ollama_url() -> str:
    explicit = os.environ.get('OLLAMA_URL', '').strip()
    if explicit:
        return explicit.rstrip('/')
    bridge = os.environ.get('BOT_BRIDGE_URL', '').strip().rstrip('/')
    # llama-gpu is not Ollama: models are still managed by the ollama Service
    if bridge and not bridge_on_gpu(bridge):
        return bridge[:-3] if bridge.endswith('/v1') else bridge
    return DEFAULT_OLLAMA_URL


def full_name(model: str) -> str:
    """Ollama's name for a model: without a tag it means :latest."""
    return model if ':' in model.rsplit('/', 1)[-1] else model + ':latest'


def valid_model(value) -> str:
    try:
        return settings.validate(settings.BY_KEY[MODEL_KEY], value)
    except settings.Invalid as ex:
        raise admin.error(400, 'invalid_model') from ex


async def bridge_env() -> dict:
    """forever-env's data in Kubernetes, else this process's environment (Docker Compose)."""
    if not admin.in_cluster():
        return dict(os.environ)
    try:
        return (await admin.k8s('GET', settings.configmap_path(settings.ENV_CONFIGMAP))).get('data') or {}
    except admin.K8sError as ex:
        log.warning('bots: reading %s failed: %s', settings.ENV_CONFIGMAP, ex)
        raise admin.error(502, 'orchestrator_error') from ex


def active_model(env: dict) -> str:
    return env.get(MODEL_KEY) or settings.BY_KEY[MODEL_KEY].default


# ---------------- Ollama ----------------

class OllamaError(Exception):
    def __init__(self, message: str, status: int | None = None):
        super().__init__(message)
        self.status = status    # HTTP status of Ollama's answer; None when it could not be reached


def ollama_client(timeout) -> httpx.AsyncClient:
    if ollama_transport is not None:
        return httpx.AsyncClient(base_url=ollama_url(), transport=ollama_transport, timeout=timeout)
    return httpx.AsyncClient(base_url=ollama_url(), timeout=timeout)


def _error_text(r: httpx.Response) -> str:
    try:
        return str(r.json().get('error') or f'HTTP {r.status_code}')
    except (ValueError, AttributeError):
        return f'HTTP {r.status_code}'


async def ollama(method: str, path: str, json_body: dict | None = None, timeout: float = 5) -> dict:
    try:
        async with ollama_client(timeout) as client:
            r = await client.request(method, path, json=json_body)
    except (httpx.HTTPError, OSError) as ex:
        raise OllamaError(ex.__class__.__name__) from ex
    if r.status_code >= 300:
        raise OllamaError(_error_text(r), r.status_code)
    try:
        return r.json()
    except ValueError:
        return {}


async def installed_models() -> list[dict]:
    tags = await ollama('GET', '/api/tags')
    return [{'name': str(m.get('name') or m.get('model')), 'size': int(m.get('size') or 0),
             'modified': m.get('modified_at')} for m in tags.get('models') or [] if m.get('name') or m.get('model')]


async def ollama_version() -> str | None:
    try:
        return (await ollama('GET', '/api/version')).get('version')
    except OllamaError:
        return None


async def model_missing(env: dict, model: str) -> bool:
    """True only when the bridge uses the in-cluster Ollama, Ollama answers, and `model` is not installed. A stopped
    or unreachable Ollama never blocks: it cannot say, and the model can be pulled once it runs."""
    if not bridge_in_cluster(env.get('BOT_BRIDGE_URL', '')):
        return False
    try:
        names = {full_name(m['name']) for m in await installed_models()}
    except OllamaError as ex:
        log.info('bots: Ollama unreachable (%s), model %s not checked', ex, model)
        return False
    return full_name(model) not in names


async def run_pull(model: str) -> None:
    """Pulls `model` with Ollama's streamed /api/pull, keeping pull_state up to date line by line."""
    state = pull_state
    try:
        async with ollama_client(httpx.Timeout(10, read=300)) as client:
            async with client.stream('POST', '/api/pull', json={'model': model, 'stream': True}) as r:
                if r.status_code >= 300:
                    await r.aread()
                    state['error'] = _error_text(r)
                    return
                async for line in r.aiter_lines():
                    if not line.strip():
                        continue
                    try:
                        event = json.loads(line)
                    except ValueError:
                        continue
                    if event.get('error'):
                        state['error'] = str(event['error'])
                        return
                    state['status'] = str(event.get('status', state['status']))
                    if 'total' in event:
                        state['total'] = int(event.get('total') or 0)
                        state['completed'] = int(event.get('completed') or 0)
                    if state['status'] == 'success':
                        state['completed'] = state['total']
                        return
        state['error'] = 'incomplete'
    except (httpx.HTTPError, OSError) as ex:
        state['error'] = ex.__class__.__name__
    except Exception as ex:  # noqa: BLE001  (a background task: whatever happens must end up in the status)
        log.exception('bots: pull of %s failed', model)
        state['error'] = ex.__class__.__name__
    finally:
        state['done'] = True
        log.info('bots: pull of %s finished: %s', model, state['error'] or state['status'])


def pull_running() -> bool:
    return _pull_task is not None and not _pull_task.done()


# ---------------- Kubernetes ----------------

async def ollama_deployment() -> dict:
    result = {'replicas': 0, 'ready': False, 'image': ''}
    if not admin.in_cluster():
        return result
    try:
        dep = await admin.k8s('GET', admin.deployment_path(OLLAMA_DEPLOYMENT))
    except admin.K8sError as ex:
        log.warning('bots: reading the bot-chat Deployment failed: %s', ex)
        return result
    spec, status = dep.get('spec', {}), dep.get('status', {})
    replicas = int(spec.get('replicas', 1) or 0)
    containers = spec.get('template', {}).get('spec', {}).get('containers', [])
    main = next((c for c in containers if c.get('name') == OLLAMA_CONTAINER), containers[0] if containers else {})
    ready = replicas > 0 and int(status.get('readyReplicas', 0) or 0) >= replicas
    result.update(replicas=replicas, ready=ready, image=main.get('image', ''))
    return result


# ---------------- endpoints ----------------

@router.get('/model')
async def get_model(request: Request):
    await admin.authenticate(request)
    env = await bridge_env()
    bridge_url = env.get('BOT_BRIDGE_URL', '')

    async def models():
        try:
            return await installed_models(), True
        except OllamaError:
            return [], False

    deployment, (found, reachable), version = await asyncio.gather(ollama_deployment(), models(), ollama_version())
    return {
        'in_cluster': bridge_in_cluster(bridge_url),
        'bridge_on': settings.parse(settings.BY_KEY['BOT_BRIDGE'], env.get('BOT_BRIDGE')) is True,
        'bridge_url': bridge_url,
        'active_model': active_model(env),
        'ollama': {**deployment, 'reachable': reachable, 'version': version if reachable else None},
        'models': found,
        'pull': dict(pull_state) if pull_state else None,
    }


@router.post('/model/pull', status_code=202)
async def pull(request: Request):
    global pull_state, _pull_task
    who = await admin.authenticate(request)
    body = await admin.json_body(request)
    model = valid_model(body.get('model'))
    # no await between the check and the start: two requests cannot both start one
    if pull_running():
        raise admin.error(409, 'pull_running')
    pull_state = {'model': model, 'status': 'starting', 'completed': 0, 'total': 0, 'done': False, 'error': None,
                  'started': now()}
    _pull_task = asyncio.create_task(run_pull(model))
    log.info('admin %s: bots: pull %s', who, model)
    return JSONResponse({'ok': True}, status_code=202)


@router.delete('/model/{name:path}')
async def delete_model(name: str, request: Request):
    who = await admin.authenticate(request)
    model = valid_model(name)
    env = await bridge_env()
    if full_name(model) == full_name(active_model(env)):
        raise admin.error(409, 'model_active')
    try:
        names = {full_name(m['name']): m['name'] for m in await installed_models()}
        if full_name(model) not in names:
            raise admin.error(404, 'model_not_installed')
        await ollama('DELETE', '/api/delete', {'model': names[full_name(model)]}, timeout=30)
    except OllamaError as ex:
        if ex.status == 404:
            raise admin.error(404, 'model_not_installed') from ex
        log.warning('admin %s: bots: delete %s failed: %s', who, model, ex)
        raise admin.error(502, 'ollama_unavailable') from ex
    log.info('admin %s: bots: deleted %s', who, model)
    return {'ok': True}


@router.post('/ollama', status_code=202)
async def scale_ollama(request: Request):
    who = await admin.authenticate(request)
    body = await admin.json_body(request)
    on = body.get('on')
    if not isinstance(on, bool):
        raise admin.error(400, 'bad_request')
    if not admin.in_cluster():
        raise admin.error(501, 'not_supported')
    log.info('admin %s: bots: ollama %s', who, 'on' if on else 'off')
    try:
        await admin.k8s('PATCH', admin.deployment_path(OLLAMA_DEPLOYMENT, '/scale'),
                        json={'spec': {'replicas': 1 if on else 0}})
        # when the bots are served on the GPU, on/off means that server too
        if bridge_on_gpu(await current_bridge_url()):
            await admin.k8s('PATCH', admin.deployment_path(GPU_DEPLOYMENT, '/scale'),
                            json={'spec': {'replicas': 1 if on else 0}})
    except admin.K8sError as ex:
        log.warning('admin %s: bots: scaling ollama failed: %s', who, ex)
        raise admin.error(502, 'orchestrator_error') from ex
    return JSONResponse({'ok': True}, status_code=202)


async def current_bridge_url() -> str:
    env_cm = await admin.k8s('GET', settings.configmap_path(settings.ENV_CONFIGMAP))
    return (env_cm.get('data') or {}).get('BOT_BRIDGE_URL', '')


@router.post('/model/select')
async def select_model(request: Request):
    who = await admin.authenticate(request)
    body = await admin.json_body(request)
    model = valid_model(body.get('model'))
    if not admin.in_cluster():
        raise admin.error(501, 'not_supported')
    try:
        env_cm = await admin.k8s('GET', settings.configmap_path(settings.ENV_CONFIGMAP))
    except admin.K8sError as ex:
        log.warning('admin %s: bots: reading %s failed: %s', who, settings.ENV_CONFIGMAP, ex)
        raise admin.error(502, 'orchestrator_error') from ex
    env = env_cm.get('data') or {}
    if env.get(MODEL_KEY) == model:
        return {'ok': True, 'restart': []}
    if await model_missing(env, model):
        raise admin.error(400, 'model_not_installed')

    def build(cm):
        data = {MODEL_KEY: model} if (cm.get('data') or {}).get(MODEL_KEY) != model else None
        return data, set(data or ())

    try:
        changed = await settings.patch_configmap(settings.ENV_CONFIGMAP, env_cm, build)
    except admin.K8sError as ex:
        log.warning('admin %s: bots: writing %s failed: %s', who, MODEL_KEY, ex)
        raise admin.error(502, 'orchestrator_error') from ex
    if changed:
        log.info('admin %s: bots: model %s', who, model)
        # llama-gpu loads the model named in forever-env when it starts: restart it so it serves the new one
        if bridge_on_gpu(env.get('BOT_BRIDGE_URL', '')):
            try:
                await admin.k8s_act('restart', GPU_DEPLOYMENT)
            except admin.K8sError as ex:
                log.warning('admin %s: bots: restarting %s failed: %s', who, GPU_DEPLOYMENT, ex)
                raise admin.error(502, 'orchestrator_error') from ex
    return {'ok': True, 'restart': ['worldserver'] if changed else []}
