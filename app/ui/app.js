// Forever Launcher UI. Everything privileged happens in Rust (src-tauri); this file only calls its commands.
const { invoke } = window.__TAURI__.core;
const { listen } = window.__TAURI__.event;
const $ = (id) => document.getElementById(id);

let state = null;      // snapshot from get_state
let draft = null;      // settings being edited in the drawer
let toastTimer = 0;
let tab = 'play';      // play (login or play view), patchnotes, addons, bots or server (the last two for server admins only)

function toast(text) {
  const t = $('toast');
  t.textContent = text;
  t.hidden = false;
  clearTimeout(toastTimer);
  toastTimer = setTimeout(() => (t.hidden = true), 4500);
}

function log(line) {
  const pre = $('log');
  const time = new Date().toLocaleTimeString(lang);
  pre.textContent += `[${time}] ${line}\n`;
  pre.scrollTop = pre.scrollHeight;
}

function setStep(text, kind = '') {
  const s = $('step');
  s.textContent = text;
  s.title = text;   // the line is cut with "…" when the message is longer than it
  s.className = 'step' + (kind ? ' ' + kind : '');
}

// ------------------------------------------------------------------------------------------------ state
// '' follows the system language; Rust gets the same language for its messages
function setLanguage(setting) {
  const code = resolveLanguage(setting);
  if (code === lang && document.documentElement.lang === code) return;
  applyLanguage(code);
  invoke('set_language', { language: code });
}

async function refresh() {
  state = await invoke('get_state');
  setLanguage(state.settings.language);
  // Battle.net shows the game's version under Play; the launcher's own version follows it
  $('version').textContent = state.gameVersion
    ? `${t('gameVersionLine', { version: state.gameVersion })} · ${t('launcherVersionLine', { version: state.version })}`
    : t('launcherVersionLine', { version: state.version });
  renderUpdate();
  $('signup').hidden = !state.settings.server.website;
  const logged = !!state.email;
  showViews();
  $('account').hidden = !logged;
  renderPickers();
  if (logged) {
    $('account-email').textContent = state.email;
    $('avatar').textContent = state.email[0].toUpperCase();
  }
  updatePlayButton();
  renderBots();   // texts built in JS follow a language change
  renderServer();
}

// the Bots and Server tabs (and the bots card) are for server administrators: a game account at security 3, as the
// bnetserver said at login. The website checks it again on every admin call.
const isAdmin = () => !!(state?.email && state?.admin);

function showViews() {
  const logged = !!state?.email;
  const admin = isAdmin();
  document.querySelectorAll('.admin-only').forEach((el) => (el.hidden = !admin));
  if (!admin && (tab === 'bots' || tab === 'server')) tab = 'play';   // the admin-only tabs
  if (!logged && tab === 'addons') tab = 'play';
  $('view-login').hidden = tab !== 'play' || logged;
  $('view-play').hidden = tab !== 'play' || !logged;
  $('view-bots').hidden = tab !== 'bots';
  $('view-server').hidden = tab !== 'server';
  $('view-addons').hidden = tab !== 'addons' || !logged;
  $('view-patchnotes').hidden = tab !== 'patchnotes';
  $('tab-addons').hidden = !logged;
  if (tab !== 'server') stopServerPolling();
  if (tab !== 'bots') stopBotsPolling();
  document.querySelectorAll('.tab').forEach((b) => b.classList.toggle('on', b.dataset.tab === tab));
}

function showTab(name) {
  tab = name;
  showViews();
  if (tab === 'bots') openBots();
  if (tab === 'server') openServer();
  if (tab === 'addons' && window.loadAddons) window.loadAddons();
  if (tab === 'patchnotes' && window.loadPatchNotes) window.loadPatchNotes();
}

document.querySelectorAll('.tab').forEach((b) => b.addEventListener('click', () => showTab(b.dataset.tab)));

function updatePlayButton() {
  const play = $('play');
  play.disabled = state.playing || !state.gameFound;
  play.classList.toggle('running', state.playing);
  play.textContent = state.playing ? t('inGame') : t('play');
  if (!state.gameFound && !state.playing) setStep(t('chooseGameDir'), 'err');
}

async function refreshStatus() {
  const pill = $('status');
  try {
    const s = await invoke('server_status');
    pill.dataset.state = s.online && s.login ? 'online' : s.online || s.login ? 'partial' : 'offline';
    $('status-text').textContent = t(s.online && s.login ? 'online' : s.online || s.login ? 'starting' : 'offline');
  } catch {
    pill.dataset.state = 'offline';
    $('status-text').textContent = t('unreachable');
  }
}

async function refreshChecks() {
  try {
    const c = await invoke('checks');
    showCheck('check-hosts', c.hosts, c.hostsDetail);
    showCheck('check-cert', c.certificate, c.certificateDetail);
    // on Linux the prefix certificate is installed automatically at launch: only the hosts entry needs the user
    const needsCert = state.platform !== 'linux' && !c.certificate;
    const blocking = !c.hosts || needsCert;
    $('setup-notice').hidden = !blocking;
    $('setup-detail').textContent = [!c.hosts && c.hostsDetail, needsCert && c.certificateDetail]
      .filter(Boolean).join(' · ');
    return c;
  } catch (e) {
    log(t('checks', { e }));
  }
}

function showCheck(id, ok, detail) {
  const el = $(id);
  el.dataset.ok = String(ok);
  el.querySelector('p').textContent = detail;
}

async function repair(btn) {
  btn.disabled = true;
  const label = btn.textContent;
  btn.textContent = t('working');
  try {
    const c = await invoke('repair');
    showCheck('check-hosts', c.hosts, c.hostsDetail);
    showCheck('check-cert', c.certificate, c.certificateDetail);
    toast(c.hosts ? t('pcReady') : t('partialRepair'));
  } catch (e) {
    toast(t('failed', { e }));
  } finally {
    btn.disabled = false;
    btn.textContent = label;
    refreshChecks();
  }
}

// ------------------------------------------------------------------------------------------------ login
$('login-form').addEventListener('submit', async (ev) => {
  ev.preventDefault();
  const btn = $('login-btn');
  const err = $('login-error');
  err.hidden = true;
  btn.disabled = true;
  btn.textContent = t('loggingIn');
  try {
    await invoke('login', { email: $('email').value, password: $('password').value });
    $('password').value = '';
    await refresh();
    refreshChecks();
  } catch (e) {
    err.textContent = String(e);
    err.hidden = false;
  } finally {
    btn.disabled = false;
    btn.textContent = t('loginButton');
  }
});

$('logout').addEventListener('click', async () => {
  await invoke('logout');
  await refresh();
});

$('signup-link').addEventListener('click', (ev) => {
  ev.preventDefault();
  window.__TAURI__.opener.openUrl(state.settings.server.website);
});

// ------------------------------------------------------------------------------------------------ play
$('play').addEventListener('click', async () => {
  $('log').textContent = '';
  state.playing = true;
  updatePlayButton();
  setStep(t('preparing'));
  try {
    await invoke('play');
    refresh();   // the login of the launch also tells whether this account is still an admin
  } catch (e) {
    state.playing = false;
    updatePlayButton();
    setStep(String(e), 'err');
    log(t('error', { e }));
    refresh();   // an expired session sends back to the login view
  }
});

$('setup-fix').addEventListener('click', (ev) => repair(ev.currentTarget));
$('toggle-log').addEventListener('click', (ev) => {
  ev.preventDefault();
  $('log-box').hidden = !$('log-box').hidden;
});
$('close-log').addEventListener('click', () => ($('log-box').hidden = true));
$('repair').addEventListener('click', (ev) => repair(ev.currentTarget));

listen('game', ({ payload }) => {
  const { kind, message } = payload;
  if (kind === 'log') return log(message);
  log(message);
  if (kind === 'step' || kind === 'running') setStep(message);
  if (kind === 'ready') setStep(message, 'ok');
  if (kind === 'error') setStep(message, 'err');
  if (kind === 'closed' || kind === 'error') {
    state.playing = false;
    updatePlayButton();
    if (kind === 'closed') setStep('');
  }
});

// ------------------------------------------------------------------------------------------------ settings
function option(select, value, label) {
  const o = document.createElement('option');
  o.value = value;
  o.textContent = label;
  select.append(o);
}

function fillSettings() {
  draft = structuredClone(state.settings);
  $('s-game-dir').value = draft.gameDir;
  const loc = $('s-locale');
  loc.replaceChildren();
  state.locales.forEach((l) => option(loc, l, l));
  loc.value = draft.locale;
  $('linux-settings').hidden = state.platform !== 'linux';
  if (state.platform === 'linux') {
    const r = $('s-runner');
    r.replaceChildren();
    state.runners.forEach(([name, path]) => option(r, path, name));
    if (![...r.options].some((o) => o.value === draft.linux.runner) && draft.linux.runner) option(r, draft.linux.runner, draft.linux.runner);
    r.value = draft.linux.runner;
    $('s-prefix').value = draft.linux.prefix;
    $('s-gamescope').checked = draft.linux.gamescope;
    $('s-gamescope-args').value = draft.linux.gamescopeArgs;
    $('s-keyboard').value = draft.linux.keyboard;
  }
  const language = $('s-language');
  language.replaceChildren();
  option(language, '', t('systemLanguage'));
  Object.entries(LANGUAGES).forEach(([code, name]) => option(language, code, name));
  language.value = draft.language || '';
  fillRealm();
  $('s-hide').checked = !!draft.hideWhilePlaying;
  gameDirState();
}

// the realm fields of the drawer: the realm being edited is draft.server (the selected one, or one just added)
function fillRealm() {
  // which realm the fields below belong to: picking another one keeps what was typed for this one
  const pick = $('s-realm');
  pick.replaceChildren();
  draft.realms.forEach((r) => option(pick, r.id, r.id === BUILTIN_REALM ? `${r.name} · ${t('realmLive')}` : r.name));
  pick.value = draft.server.id;
  $('s-realm-name').value = draft.server.name;
  $('s-address').value = draft.server.address;
  $('s-website').value = draft.server.website;
  $('s-portal').value = draft.server.portal;
  $('s-rest-port').value = draft.server.restPort;
  $('s-ca').value = draft.server.caCert || '';
  $('s-realm-remove').disabled = draft.server.id === BUILTIN_REALM;
}

function readRealm() {
  draft.server.name = $('s-realm-name').value.trim() || draft.server.name;
  draft.server.address = $('s-address').value.trim();
  draft.server.website = $('s-website').value.trim();
  draft.server.portal = $('s-portal').value.trim();
  const rest = Number($('s-rest-port').value);
  draft.server.restPort = Number.isInteger(rest) && rest > 0 && rest < 65536 ? rest : 8081;
  draft.server.caCert = $('s-ca').value.trim() ? $('s-ca').value.trim() + '\n' : '';
}

const BUILTIN_REALM = 'forever';

// draft.server back into draft.realms (a realm added in the drawer has no id until Rust gives it one on save)
function keepRealm() {
  readRealm();
  const i = draft.realms.findIndex((r) => r.id === draft.server.id);
  if (i >= 0) draft.realms[i] = { ...draft.server };
  else draft.realms.push({ ...draft.server });
}

$('s-realm').addEventListener('change', () => {
  keepRealm();
  draft.server = { ...draft.realms.find((r) => r.id === $('s-realm').value) };
  fillRealm();
});

// a new realm starts as a local one: this computer, the website on localhost, its own CA to paste or load; Rust
// gives it an id from its name when it is saved
$('s-realm-add').addEventListener('click', () => {
  keepRealm();
  if (draft.realms.some((r) => r.id === '')) {
    // one new realm at a time: it has no id until it is saved
    draft.server = { ...draft.realms.find((r) => r.id === '') };
  } else {
    draft.server = { ...draft.server, id: '', name: t('realmNewName'), address: '127.0.0.1', restPort: 8081,
      website: 'http://localhost:8088', caCert: '' };
    draft.realms.push({ ...draft.server });
  }
  fillRealm();
  $('s-realm-name').focus();
  $('s-realm-name').select();
});

$('s-realm-remove').addEventListener('click', () => {
  if (draft.server.id === BUILTIN_REALM) return;
  draft.realms = draft.realms.filter((r) => r.id !== draft.server.id);
  // the realm in use if it is still there, else the built-in one (removing the realm in use switches back to it)
  draft.server = { ...(draft.realms.find((r) => r.id === state.settings.server.id)
    || draft.realms.find((r) => r.id === BUILTIN_REALM) || draft.realms[0]) };
  fillRealm();
});

$('s-ca-file').addEventListener('click', async () => {
  const path = await window.__TAURI__.dialog.open({ title: t('realmCaFile'), filters: [{ name: 'PEM', extensions: ['crt', 'pem', 'cer'] }] });
  if (!path) return;
  try {
    $('s-ca').value = await invoke('read_ca_file', { path });
  } catch (e) {
    toast(String(e));
  }
});

function gameDirState() {
  const el = $('game-dir-state');
  const dir = $('s-game-dir').value.trim();
  const same = dir === state.settings.gameDir;
  const game = state.platform === 'macos' ? t('gameApp') : 'Wow.exe';
  el.textContent = !dir ? t('noFolder') : same && state.gameFound ? t('gameFound', { game }) : same ? t('gameMissing', { game }) : '';
  el.className = 'small ' + (same && state.gameFound ? 'ok' : dir && same ? 'ko' : '');
}

function openSettings() {
  fillSettings();
  $('settings').hidden = false;
  $('scrim').hidden = false;
  refreshChecks();
}

// ------------------------------------------------------------------------------------------------ pickers
// A Battle.net-style dropdown: a field with a chevron that opens a list. items: [{value, label, on, action}];
// an item with `action` runs it instead of being selected.
function dropdown(box, items, onPick) {
  const current = items.find((i) => i.on) || items[0];
  const button = document.createElement('button');
  button.type = 'button';
  button.className = 'dropdown-button';
  button.setAttribute('aria-haspopup', 'listbox');
  button.append(Object.assign(document.createElement('span'), { textContent: current ? current.label : '' }));
  const menu = document.createElement('div');
  menu.className = 'dropdown-menu';
  menu.setAttribute('role', 'listbox');
  menu.hidden = true;
  for (const item of items) {
    if (item.divider) { menu.append(Object.assign(document.createElement('hr'), {})); continue; }
    const row = document.createElement('button');
    row.type = 'button';
    row.className = 'dropdown-item' + (item.on ? ' on' : '') + (item.action ? ' action' : '');
    row.setAttribute('role', 'option');
    row.textContent = item.label;
    row.addEventListener('click', () => {
      close();
      if (item.action) item.action();
      else if (!item.on) onPick(item.value);
    });
    menu.append(row);
  }
  const close = () => { menu.hidden = true; box.classList.remove('open'); };
  button.addEventListener('click', (ev) => {
    ev.stopPropagation();
    const opening = menu.hidden;
    document.querySelectorAll('.dropdown.open').forEach((d) => { d.classList.remove('open'); d.querySelector('.dropdown-menu').hidden = true; });
    if (opening) { menu.hidden = false; box.classList.add('open'); }
  });
  box.replaceChildren(button, menu);
}
document.addEventListener('click', () => document.querySelectorAll('.dropdown.open').forEach((d) => {
  d.classList.remove('open');
  d.querySelector('.dropdown-menu').hidden = true;
}));
document.addEventListener('keydown', (e) => {
  if (e.key === 'Escape') document.querySelectorAll('.dropdown.open .dropdown-button').forEach((b) => b.click());
});

// The login's name, as Battle.net shows the account (the realm is in the game version picker above). With several
// game accounts (TrinityCore names them <login id>#<n>, the game WoW<n>), which one is added.
const accountLabel = (name, several) => {
  const login = (state.email || '').split('@')[0].toUpperCase() || 'WOW';
  const n = String(name).match(/#(\d+)$/);
  const which = n ? `WoW${n[1]}` : name;
  return several ? `${login} · ${which}` : login;
};

// the chosen game among those offered; a game no longer offered plays as the default one (games.rs)
const currentGame = (games) =>
  (games.find((g) => g.id === state.settings.game) || games.find((g) => g.id === 'forever') || games[0] || {}).id;

function changeGameFolder() {
  openSettings();
  $('pick-game').click();
}

// The games the server offers (<website>/api/games, enabled ones only). With one game, as on every server today, the
// picker shows that game alone, as it always has; with several, each game is a choice above "Change game folder".
async function refreshGames() {
  try {
    const games = await invoke('games');
    if (JSON.stringify(games) !== JSON.stringify(state.games)) await refresh();
  } catch (e) {
    console.debug('games:', e);
  }
}

// Everything that comes from the realm (login, status, PC checks, website news, games, patch notes, the Server and
// Bots tabs) is read again after the realm changed or its settings were saved.
async function realmChanged() {
  await refresh();
  refreshStatus();
  refreshChecks();
  refreshNews();
  refreshGames();
  if (window.loadPatchNotes) window.loadPatchNotes(true);
  if (tab === 'bots' || tab === 'server' || tab === 'addons') showTab(tab);
}

// the one game's name as the picker has always shown it for WoW Forever
const soleGameName = (games) => (games.length === 1 && games[0].id !== 'forever' ? games[0].name : 'WoW: Forever');

function renderPickers() {
  const games = state.games || [];
  const choices = games.length > 1
    ? games.map((g) => ({ value: g.id, label: g.name, on: g.id === currentGame(games) }))
    : [{ value: 'game', label: state.gameFound ? soleGameName(games) : t('noGameFolder'), on: true }];
  if (games.length > 1 && !state.gameFound) {
    // the chosen game, not found on this computer
    const on = choices.find((c) => c.on);
    if (on) on.label = `${on.label} · ${t('noGameFolder')}`;
  }
  // the realms, as Battle.net lists a game's versions (live, PTR...): the built-in realm under the game's name, the
  // others under their own; the realm and the game are picked from one list, so a value says which it is
  const realms = state.settings.realms || [];
  const realmChoices = realms.length > 1
    ? realms.map((r) => ({
      value: `realm:${r.id}`,
      label: r.id === BUILTIN_REALM ? choices.find((c) => c.on)?.label || soleGameName(games) : r.name,
      on: r.id === state.settings.server.id,
    }))
    : [];
  const gameChoices = choices.map((c) => ({ ...c, value: `game:${c.value}` }));
  dropdown($('game-pick'), [
    ...(realmChoices.length ? realmChoices : gameChoices),
    ...(realmChoices.length && games.length > 1 ? [{ divider: true }, ...gameChoices] : []),
    { divider: true },
    { label: t('changeGameDir'), action: changeGameFolder },
  ], async (value) => {
    try {
      if (value.startsWith('realm:')) {
        await invoke('set_realm', { id: value.slice(6) });
        await realmChanged();
      } else if (games.length > 1) {
        await invoke('set_game', { id: value.slice(5) });
        await refresh();
        refreshChecks();
      }
    } catch (e) {
      toast(String(e));
    }
  });
  const accounts = state.gameAccounts || [];
  const chosen = accounts.includes(state.settings.gameAccount) ? state.settings.gameAccount : accounts[0];
  const items = accounts.length
    ? accounts.map((a) => ({ value: a, label: accountLabel(a, accounts.length > 1), on: a === chosen }))
    : [{ value: '', label: t('noGameAccount'), on: true }];
  dropdown($('account-pick'), items, async (account) => {
    try {
      await invoke('set_game_account', { account });
      state.settings.gameAccount = account;
      renderPickers();
    } catch (e) {
      toast(String(e));
    }
  });
}

function closeSettings() {
  $('settings').hidden = true;
  $('scrim').hidden = true;
}

async function pick(input, title) {
  const dir = await window.__TAURI__.dialog.open({ directory: true, title, defaultPath: input.value || undefined });
  if (dir) {
    input.value = dir;
    if (input.id === 's-game-dir') {
      const loc = await invoke('detect_locale', { gameDir: dir });
      if (loc) $('s-locale').value = loc;
    }
  }
}

$('open-settings').addEventListener('click', openSettings);
$('play-settings').addEventListener('click', openSettings);
$('close-settings').addEventListener('click', closeSettings);
$('cancel-settings').addEventListener('click', closeSettings);
$('scrim').addEventListener('click', closeSettings);
$('pick-game').addEventListener('click', () => pick($('s-game-dir'), t('pickGameDir')));
$('pick-prefix').addEventListener('click', () => pick($('s-prefix'), t('pickPrefix')));
$('s-game-dir').addEventListener('input', gameDirState);
document.addEventListener('keydown', (e) => { if (e.key === 'Escape' && !$('settings').hidden) closeSettings(); });

$('save-settings').addEventListener('click', async () => {
  draft.gameDir = $('s-game-dir').value.trim();
  draft.locale = $('s-locale').value;
  draft.language = $('s-language').value;
  if (state.platform === 'linux') {
    draft.linux.runner = $('s-runner').value;
    draft.linux.prefix = $('s-prefix').value.trim();
    draft.linux.gamescope = $('s-gamescope').checked;
    draft.linux.gamescopeArgs = $('s-gamescope-args').value.trim();
    draft.linux.keyboard = $('s-keyboard').value.trim();
  }
  keepRealm();
  // Save never switches realms (the game version picker does): the realm Play uses stays the active one, whichever
  // realm the drawer showed; a realm added here joins the list (Rust gives it an id) without becoming active
  const active = draft.realms.find((r) => r.id === state.settings.server.id);
  if (active) draft.server = { ...active };
  draft.hideWhilePlaying = $('s-hide').checked;
  try {
    await invoke('save_settings', { settings: draft });
    closeSettings();
    await realmChanged();
    toast(t('saved'));
  } catch (e) {
    toast(t('saveFailed', { e }));
  }
});

// ------------------------------------------------------------------------------------------------ news
// shown until the website has a blog (<website>/api/news)
const defaultNews = () => [1, 2, 3].map((i) => ({ tag: t(`news${i}Tag`), title: t(`news${i}`), image: '', url: '' }));

function openLink(url) {
  if (url) window.__TAURI__.opener.openUrl(url);
}

async function refreshNews() {
  let items = [];
  try {
    items = await invoke('news', { lang });   // the website picks the posts written in the launcher's language
  } catch (e) {
    console.debug('news:', e);
  }
  const fromSite = items.length > 0;
  if (!fromSite) items = defaultNews();
  const website = state.settings.server.website;
  $('news-more').hidden = !fromSite || !website;
  $('news-more').onclick = (ev) => { ev.preventDefault(); openLink(website); };
  $('news').replaceChildren(...items.slice(0, 3).map((n) => {
    const card = document.createElement('button');
    card.className = 'news-card';
    card.type = 'button';
    // a drawn placeholder when the post has no image (or it does not load)
    const thumb = () => Object.assign(document.createElement('div'), { className: 'thumb' });
    let img = thumb();
    if (n.image) {
      img = document.createElement('img');
      img.src = n.image;
      img.alt = '';
      img.onerror = () => img.replaceWith(thumb());
    }
    const body = document.createElement('div');
    body.className = 'body';
    const tag = document.createElement('span');
    tag.className = 'tag';
    tag.textContent = n.tag || t('newsTag');
    const title = document.createElement('strong');
    title.textContent = n.title;
    body.append(tag, title);
    if (n.date) {
      const date = document.createElement('span');
      date.className = 'date';
      date.textContent = n.date;
      body.append(date);
    }
    card.append(img, body);
    card.addEventListener('click', () => openLink(n.url || website));
    return card;
  }));
}

// ------------------------------------------------------------------------------------------------ bots
// Bot chat: Rust (bots.rs) finds or downloads Ollama, runs it on 127.0.0.1:11434 and points the forevercore-bots
// model alias, which the server's bot bridge calls, at the chosen model.
const TIERS = { cpu: ['tierCpu', 'tierCpuHint'], low: ['tierLow', 'tierLowHint'], med: ['tierMed', 'tierMedHint'], high: ['tierHigh', 'tierHighHint'] };
// mode: '' until known, then 'server' (the cluster's Ollama, through the website) or 'local' (bots.rs)
const bots = { catalog: [], hw: null, status: null, tier: '', model: '', busy: false, mode: '' };

const gbText = (bytes) => t('gb', { n: Math.round(bytes / 2 ** 30) });
const decimal = (n) => n.toLocaleString(lang, { minimumFractionDigits: 1, maximumFractionDigits: 1 });
const tierName = (tier) => (TIERS[tier] ? t(TIERS[tier][0]) : '');
// Ollama names without a tag mean :latest
const fullName = (n) => { const l = (n || '').trim().toLowerCase(); return l.includes(':') ? l : `${l}:latest`; };
const sameModel = (a, b) => fullName(a) === fullName(b);
const tierModel = (tier) => bots.catalog.find((m) => m.tier === tier)?.name || '';

function isInstalled(name) {
  return (bots.status?.installed || []).some((m) => sameModel(name, m.name));
}

// first load: the tier and model come from what was chosen before, else from the suggestion
function botsDefaults() {
  const s = bots.status?.settings || {};
  if (!bots.tier) bots.tier = s.tier || bots.status?.tier || bots.hw?.suggested || 'cpu';
  if (!bots.model) bots.model = s.model || bots.status?.model || tierModel(bots.tier);
}

function renderHardware() {
  const h = bots.hw;
  if (!h) return;
  const vars = { gpu: gbText(h.graphicsBytes), ram: gbText(h.memoryBytes), tier: tierName(h.suggested) };
  $('bots-hw').textContent = t(h.graphicsBytes > 0 ? (h.unified ? 'botsThisPcUnified' : 'botsThisPc') : 'botsThisPcNoCard', vars);
}

function renderTiers() {
  $('bots-tiers').replaceChildren(...Object.entries(TIERS).map(([tier, [name, hint]]) => {
    const b = document.createElement('button');
    b.type = 'button';
    b.className = 'tier' + (tier === bots.tier ? ' on' : '');
    b.disabled = bots.busy;
    const title = document.createElement('strong');
    title.textContent = t(name);
    const sub = document.createElement('span');
    sub.textContent = t(hint);
    b.append(title, sub);
    if (bots.hw?.suggested === tier) {
      const badge = document.createElement('em');
      badge.textContent = t('suggested');
      b.append(badge);
    }
    b.addEventListener('click', () => {
      bots.tier = tier;
      bots.model = tierModel(tier) || bots.model;
      renderBots();
    });
    return b;
  }));
}

function modelLabel(m) {
  const parts = [t('gb', { n: decimal(m.sizeGb) }), m.cardGb ? t('modelCard', { gb: m.cardGb }) : t('modelAnyPc')];
  if (m.note) parts.push(t(m.note));
  if (isInstalled(m.name)) parts.push(t('modelInstalled'));
  else if (bots.hw && m.cardGb * 2 ** 30 > bots.hw.graphicsBytes * 1.05 && m.cardGb > 0) parts.push(t('modelTooBig'));
  return `${m.name} · ${parts.join(', ')}`;
}

function renderModels() {
  const select = $('bots-model');
  select.replaceChildren();
  bots.catalog.forEach((m) => option(select, m.name, modelLabel(m)));
  // models already on this PC that are not in the list
  (bots.status?.installed || [])
    .filter((i) => !bots.catalog.some((m) => sameModel(m.name, i.name)))
    .forEach((i) => option(select, i.name, `${i.name} · ${t('gb', { n: decimal(i.size / 2 ** 30) })}, ${t('modelInstalled')}`));
  if (bots.model && ![...select.options].some((o) => o.value === bots.model)) option(select, bots.model, bots.model);
  select.value = bots.model;
  select.disabled = bots.busy;
}

function renderBotsStatus() {
  const s = bots.status;
  const pill = $('bots-state');
  if (!s) return;
  const state = s.on ? 'on' : 'off';
  const model = s.model || '';
  // Server mode: the pill shows the server's state (renderServerBots)
  if (botsMode() === 'local') {
    pill.dataset.state = state;
    $('bots-state-text').textContent = s.on
      ? (s.tier ? t('botsOn', { tier: tierName(s.tier), model }) : t('botsOnModel', { model }))
      : t(s.settings.on && !s.running ? 'botsOffOllama' : 'botsOff');
  }
  $('bots-ollama').textContent = s.running
    ? t(s.managed ? 'ollamaManaged' : 'ollamaExternal', { version: s.version || '' })
    : t(s.binary ? 'ollamaStopped' : 'ollamaMissing');
  $('bots-enable').disabled = bots.busy;
  $('bots-disable').disabled = bots.busy || !(s.on || s.managed || s.settings.on);
  $('bots-remove').disabled = bots.busy || !(s.settings.pulled.length || s.model);
}

function renderBots() {
  renderBotsMode();
  if (bots.status) {
    botsDefaults();
    renderHardware();
    renderTiers();
    renderModels();
    renderBotsStatus();
  }
  renderServerBots();
}

function botsProgress(text, percent, kind = '') {
  $('bots-progress').hidden = false;
  const step = $('bots-step');
  step.textContent = text;
  step.className = 'small' + (kind ? ' ' + kind : '');
  const bar = $('bots-bar');
  bar.parentElement.classList.toggle('busy', percent == null && !kind);
  bar.style.width = percent == null ? (kind ? '0%' : '') : `${Math.max(0, Math.min(100, percent))}%`;
}

async function refreshBots() {
  if (bots.busy) return;
  try {
    bots.status = await invoke('bots_status');
    renderBots();
  } catch (e) {
    console.debug('bots:', e);
  }
}

async function botsAction(command, args, done = '') {
  bots.busy = true;
  renderBots();
  botsProgress(t('working'), null);
  try {
    bots.status = await invoke(command, args);
    bots.busy = false;
    renderBots();
    // turned on: the new status line ("Bot chat is on: High (…)")
    botsProgress(done || $('bots-state-text').textContent, 100, 'ok');
  } catch (e) {
    botsProgress(String(e), null, 'err');
  } finally {
    bots.busy = false;
    renderBots();
  }
}

$('bots-model').addEventListener('change', (ev) => (bots.model = ev.target.value));
$('bots-enable').addEventListener('click', () => botsAction('bots_enable', { tier: bots.tier, model: bots.model }));
$('bots-disable').addEventListener('click', () => botsAction('bots_disable', {}, t('botsTurnedOff')));
$('bots-remove').addEventListener('click', async () => {
  const pulled = bots.status?.settings.pulled || [];
  const text = pulled.length ? t('botsRemoveConfirm', { models: pulled.join(', ') }) : t('botsRemoveAliasOnly');
  const yes = await window.__TAURI__.dialog.ask(text, { title: t('botsRemove'), kind: 'warning', okLabel: t('botsRemove'), cancelLabel: t('cancel') });
  if (yes) botsAction('bots_remove', {}, t('botsRemoved'));
});

listen('bots', ({ payload }) => {
  const { kind, message, percent } = payload;
  if (kind === 'done') botsProgress(message, 100, 'ok');
  else botsProgress(message, percent);
});

async function initBots() {
  try {
    const [catalog, hw] = await Promise.all([invoke('bots_catalog'), invoke('bots_hardware')]);
    bots.catalog = catalog;
    bots.hw = hw;
    // bot chat left on: Ollama is started again if needed
    bots.status = await invoke('bots_resume');
    renderBots();
  } catch (e) {
    console.debug('bots:', e);
  }
  // an admin: the website says whether the bots' model runs in the server's cluster (Server mode by default)
  if (isAdmin()) refreshServerBots();
}

// ------------------------------------------------------------------------------------------------ bots: server mode
// The bots' model in the server's cluster, through the website's admin API (admin.rs, /api/admin/bots/...): the
// cluster's Ollama on or off, its models (download, select, delete) and the model the bridge uses. Polled every 10 s
// while the tab is open, every 2 s while a download runs. Selecting a model needs a worldserver restart, done through
// serverAction (so with its players-online confirmation).
// again: a refresh was asked for while one was loading (after an action), so it runs once more when it ends
const bsv = { data: null, timer: 0, loading: false, again: false, busy: false, pick: '', component: null };

// the mode chosen in the tab, else the website's answer, else the saved one, else This Mac / This PC
const botsMode = () => bots.mode || bots.status?.settings?.mode || 'local';
const decimalGb = (bytes) => t('gb', { n: decimal(bytes / 1e9) });
const pulling = () => !!(bsv.data?.pull && !bsv.data.pull.done);
const serverModelOn = (d) => !!(d && d.bridgeOn && d.ollama.replicas > 0 && d.ollama.ready && d.activeModel);

function stopBotsPolling() {
  clearTimeout(bsv.timer);
  bsv.timer = 0;
}

function scheduleServerBots() {
  stopBotsPolling();
  if (tab === 'bots' && botsMode() === 'server') bsv.timer = setTimeout(refreshServerBots, pulling() ? 2000 : 10000);
}

function openBots() {
  refreshBots();
  if (botsMode() === 'server') refreshServerBots();
}

function bsvLine(text, kind = '') {
  const line = $('bsv-line');
  line.textContent = text;
  line.className = 'small srv-line' + (kind ? ' ' + kind : '');
}

async function refreshServerBots() {
  if (!state.settings.server.website) {
    bsv.data = null;
    renderBots();
    return;
  }
  if (bsv.loading) {
    bsv.again = true;
    return;
  }
  bsv.loading = true;
  bsv.again = false;
  try {
    bsv.data = await invoke('admin_bots_model_get');
    if (!bots.mode) bots.mode = bsv.data.mode;
  } catch (e) {
    bsv.data = null;
    if (botsMode() === 'server') bsvLine(String(e), 'err');
    refresh();   // an expired session or a refused admin
  } finally {
    bsv.loading = false;
    renderBots();
    if (bsv.again) refreshServerBots();
    else scheduleServerBots();
  }
}

function renderBotsMode() {
  const mode = botsMode();
  $('bots-mode-local').textContent = t(state?.platform === 'macos' ? 'botsModeMac' : 'botsModePc');
  document.querySelectorAll('#bots-mode .mode').forEach((b) => {
    b.classList.toggle('on', b.dataset.mode === mode);
    b.setAttribute('aria-selected', String(b.dataset.mode === mode));
  });
  $('bots-server').hidden = mode !== 'server';
  $('bots-local').hidden = mode !== 'local';
}

function ollamaState(o) {
  if (!o || o.replicas <= 0) return 'stopped';
  return o.ready ? 'running' : 'starting';
}

function renderServerPill(d) {
  const pill = $('bots-state');
  const on = serverModelOn(d);
  pill.dataset.state = d ? (on ? 'on' : 'off') : 'unknown';
  let text = t(bsv.loading ? 'srvChecking' : 'bsvStateUnknown');
  if (d) {
    const o = ollamaState(d.ollama);
    text = on ? t('bsvStateOn', { model: d.activeModel })
      : !d.bridgeOn ? t('bsvStateBridgeOff')
      : o === 'stopped' ? t('bsvStateOllamaOff')
      : o === 'starting' ? t('bsvStateStarting')
      : t('bsvStateNoModel');
  }
  $('bots-state-text').textContent = text;
}

function renderServerOllama(d) {
  const o = d?.ollama;
  const st = d ? ollamaState(o) : 'unknown';
  $('bsv-ollama').dataset.state = st === 'starting' ? 'notready' : st;
  const words = [t('bsvOllama'), t({ running: 'bsvOllamaOn', starting: 'bsvOllamaStarting', stopped: 'bsvOllamaOff' }[st] || 'srvChecking')];
  if (o?.version) words.push(o.version);
  $('bsv-ollama-text').textContent = words.join(' · ');
  $('bsv-ollama-image').textContent = o?.image || '—';
  $('bsv-ollama-image').title = o?.image || '';
  $('bsv-ollama-more').textContent = o
    ? [t('srvReplicas', { n: o.replicas }), o.replicas > 0 ? t(o.reachable ? 'bsvReachable' : 'bsvUnreachable') : ''].filter(Boolean).join(' · ')
    : '';
  const power = $('bsv-power');
  const on = !!o && o.replicas > 0;
  power.textContent = t(on ? 'bsvTurnOff' : 'bsvTurnOn');
  power.classList.toggle('primary', !on);
  power.dataset.on = on ? '1' : '0';
  power.disabled = bsv.busy || !d?.inCluster;
}

function serverModelRow(m, d) {
  const active = sameModel(m.name, d.activeModel);
  const usable = d.inCluster && d.ollama.reachable && !bsv.busy;
  const row = document.createElement('div');
  row.className = 'bsv-model' + (active ? ' active' : '');
  const name = document.createElement('span');
  name.className = 'name';
  name.textContent = m.name;
  name.title = m.name;
  if (active) {
    const badge = document.createElement('em');
    badge.textContent = t('bsvInUse');
    name.append(badge);
  }
  const meta = document.createElement('span');
  meta.className = 'meta' + (m.slow ? ' slow' : '');
  meta.textContent = m.slow ? `${decimalGb(m.size)} · ${t('bsvTooSlow')}` : decimalGb(m.size);
  const select = document.createElement('button');
  select.type = 'button';
  select.className = 'btn small';
  select.textContent = t('bsvSelect');
  select.disabled = active || !usable;
  select.addEventListener('click', () => selectServerModel(m.name));
  const del = document.createElement('button');
  del.type = 'button';
  del.className = 'btn small ghost del';
  del.textContent = t('bsvDelete');
  del.disabled = active || !usable || pulling();
  if (active) del.title = t('bsvDeleteActive');
  del.addEventListener('click', () => deleteServerModel(m.name));
  row.append(name, meta, select, del);
  return row;
}

function renderServerPicker(d) {
  const select = $('bsv-pick');
  const installed = (name) => (d?.models || []).some((m) => sameModel(m.name, name));
  const suggested = d?.suggested || 'llama3.2:3b';
  if (!bsv.pick) bsv.pick = suggested;
  select.replaceChildren();
  bots.catalog.forEach((m) => {
    const parts = [t('gb', { n: decimal(m.sizeGb) })];
    if (sameModel(m.name, suggested)) parts.push(t('suggested'));
    if (m.serverSlow) parts.push(t('bsvTooSlow'));
    if (installed(m.name)) parts.push(t('bsvOnServer'));
    option(select, m.name, `${m.name} · ${parts.join(', ')}`);
  });
  if (![...select.options].some((o) => o.value === bsv.pick)) option(select, bsv.pick, bsv.pick);
  select.value = bsv.pick;
  const usable = !!d?.inCluster && !!d?.ollama.reachable;
  select.disabled = bsv.busy || !usable;
  $('bsv-pull').disabled = bsv.busy || !usable || pulling() || installed(bsv.pick);
  const picked = bots.catalog.find((m) => sameModel(m.name, bsv.pick));
  const slow = $('bsv-slow');
  slow.hidden = !picked?.serverSlow;
  if (picked?.serverSlow) slow.textContent = t('bsvSlowWarn', { model: picked.name, suggested });
}

function renderServerPull(d) {
  const p = d?.pull;
  const box = $('bsv-progress');
  box.hidden = !p;
  if (!p) return;
  const step = $('bsv-step');
  const bar = $('bsv-bar');
  let text;
  let kind = '';
  let percent = null;
  if (!p.done) {
    percent = p.total > 0 ? (p.completed / p.total) * 100 : null;
    text = p.total > 0
      ? t('bsvPulling', { model: p.model, done: decimalGb(p.completed), total: decimalGb(p.total) })
      : t('bsvPullingStatus', { model: p.model, status: p.status || '…' });
  } else if (p.error) {
    kind = 'err';
    text = t('bsvPullFailed', { model: p.model, e: p.error });
  } else {
    kind = 'ok';
    percent = 100;
    text = t('bsvPulled', { model: p.model });
  }
  step.textContent = text;
  step.className = 'small' + (kind ? ' ' + kind : '');
  bar.parentElement.classList.toggle('busy', percent == null && !kind);
  bar.style.width = percent == null ? (kind ? '0%' : '') : `${Math.max(0, Math.min(100, percent))}%`;
}

function renderServerBots() {
  if (botsMode() !== 'server') return;
  const d = bsv.data;
  const website = !!state?.settings.server.website;
  $('bsv-no-website').hidden = website;
  $('bsv-not-cluster').hidden = !d || d.inCluster;
  $('bsv-bridge-off').hidden = !d || d.bridgeOn;
  renderServerPill(website ? d : null);
  renderServerOllama(d);
  $('bsv-active').textContent = d?.activeModel || t('bsvNoActive');
  const models = d?.models || [];
  if (d && !models.length) {
    $('bsv-models').replaceChildren(Object.assign(document.createElement('p'), { className: 'bsv-empty', textContent: t('bsvNoModels') }));
  } else {
    $('bsv-models').replaceChildren(...models.map((m) => serverModelRow(m, d)));
  }
  renderServerPicker(d);
  renderServerPull(d);
}

/// Runs one admin call of the tab; returns {value} or null when it failed (the line says why).
async function bsvAction(command, args, done) {
  bsv.busy = true;
  renderBots();
  bsvLine(t('working'));
  try {
    const value = await invoke(command, args);
    bsvLine(typeof done === 'function' ? done(value) : done, 'ok');
    return { value };
  } catch (e) {
    bsvLine(String(e), 'err');
    refresh();
    return null;
  } finally {
    bsv.busy = false;
    renderBots();
    refreshServerBots();
  }
}

function showServerRestart(restart, component) {
  bsv.component = component;
  $('bsv-restart').hidden = !component;
  if (component) $('bsv-restart-text').textContent = t('bsvRestartNeeded', { what: restart.join(', ') });
}

async function selectServerModel(model) {
  const r = await bsvAction('admin_bots_model_select', { model }, t('bsvSelected', { model }));
  if (r) showServerRestart(r.value.restart, r.value.component);
}

async function deleteServerModel(model) {
  const yes = await window.__TAURI__.dialog.ask(t('bsvDeleteConfirm', { model }), {
    title: t('botsTitle'), kind: 'warning', okLabel: t('bsvDelete'), cancelLabel: t('cancel'),
  });
  if (yes) bsvAction('admin_bots_model_delete', { name: model }, t('bsvDeleted', { model }));
}

document.querySelectorAll('#bots-mode .mode').forEach((b) => b.addEventListener('click', () => {
  const mode = b.dataset.mode;
  if (mode === botsMode() && bots.mode) return;
  bots.mode = mode;
  invoke('bots_set_mode', { mode }).catch((e) => console.debug('bots mode:', e));
  bsvLine('');
  renderBots();
  if (mode === 'server') refreshServerBots();
  else stopBotsPolling();
}));

$('bsv-pick').addEventListener('change', (ev) => {
  bsv.pick = ev.target.value;
  renderBots();
});

$('bsv-pull').addEventListener('click', async () => {
  const model = bsv.pick;
  bsvAction('admin_bots_model_pull', { model }, t('bsvPullStarted', { model }));
});

$('bsv-power').addEventListener('click', async (ev) => {
  const on = ev.currentTarget.dataset.on !== '1';
  if (!on) {
    const yes = await window.__TAURI__.dialog.ask(t('bsvTurnOffConfirm'), {
      title: t('botsTitle'), kind: 'warning', okLabel: t('bsvTurnOff'), cancelLabel: t('cancel'),
    });
    if (!yes) return;
  }
  bsvAction('admin_bots_model_power', { on }, t(on ? 'bsvTurningOn' : 'bsvTurnedOff'));
});

// bot chat off on the server: its switch is in Server > Settings (bots)
$('bsv-open-settings').addEventListener('click', () => {
  showTab('server');
  if ($('srv-settings').hidden && toggleSub('srv-settings') && !settingsChanged().size) loadSettings();
});

$('bsv-restart-btn').addEventListener('click', () => {
  const component = bsv.component;
  if (!component) return;
  showServerRestart([], null);
  serverAction('restart', component, false, bsvLine);
});

// ------------------------------------------------------------------------------------------------ server (admins)
// The website's admin API, called from Rust (admin.rs) with the launcher token. Any failure goes through refresh():
// an expired session sends back to the login view, a refused admin loses the admin tabs.
const SERVER_STATES = { running: 'srvRunning', stopped: 'srvStopped', starting: 'srvStarting', unknown: 'srvUnknown' };
const SERVER_ACTIONS = { start: 'srvStart', stop: 'srvStop', restart: 'srvRestart' };
const server = { status: null, timer: 0, loading: false, busy: false, history: [], historyAt: 0 };

const ask = (text, okLabel) =>
  window.__TAURI__.dialog.ask(text, { title: t('serverTitle'), kind: 'warning', okLabel, cancelLabel: t('cancel') });

function srvLine(text, kind = '') {
  const line = $('srv-line');
  line.textContent = text;
  line.className = 'small srv-line' + (kind ? ' ' + kind : '');
}

function stopServerPolling() {
  clearInterval(server.timer);
  server.timer = 0;
}

function openServer() {
  const website = !!state.settings.server.website;
  $('srv-no-website').hidden = website;
  $('srv-body').hidden = !website;
  stopServerPolling();
  if (!website) return;
  refreshServer();
  server.timer = setInterval(refreshServer, 10000);
}

async function serverFailed(e) {
  srvLine(String(e), 'err');
  await refresh();
}

async function refreshServer() {
  if (tab !== 'server' || server.loading) return;
  server.loading = true;
  try {
    server.status = await invoke('admin_status');
  } catch (e) {
    server.status = null;
    serverFailed(e);
  } finally {
    server.loading = false;
    renderServer();
  }
}

function since(iso) {
  const d = iso ? new Date(iso) : null;
  return d && !isNaN(d) ? t('srvSince', { time: d.toLocaleString(lang, { dateStyle: 'short', timeStyle: 'short' }) }) : '';
}

function renderComponent(c) {
  const el = document.createElement('div');
  el.className = 'srv-comp';
  el.dataset.state = c.state === 'running' && !c.ready ? 'notready' : c.state;
  const title = document.createElement('strong');
  const dot = document.createElement('span');
  dot.className = 'dot';
  const words = [c.name, t(SERVER_STATES[c.state] || 'srvUnknown')];
  if (c.state === 'running') words.push(t(c.ready ? 'srvReady' : 'srvNotReady'));
  title.append(dot, words.join(' · '));
  const image = document.createElement('span');
  image.className = 'img';
  image.textContent = c.image || '—';
  image.title = c.image || '';
  const more = document.createElement('span');
  more.textContent = [t('srvReplicas', { n: c.replicas }), t('srvRestarts', { n: c.restarts }), since(c.since)].filter(Boolean).join(' · ');
  el.append(title, image, more);
  return el;
}

function renderServer() {
  const s = server.status;
  const realm = $('srv-realm');
  if (!s) {
    realm.dataset.state = 'unknown';
    $('srv-realm-text').textContent = t('srvChecking');
    $('srv-components').replaceChildren();
    $('srv-players').textContent = '';
  } else {
    realm.dataset.state = s.realm.online ? 'on' : 'off';
    const name = s.realm.name || state.settings.server.name || 'Forever';
    $('srv-realm-text').textContent = t(s.realm.online ? 'srvRealmOnline' : 'srvRealmOffline', { name });
    $('srv-components').replaceChildren(...s.components.map(renderComponent));
    const players = s.players.length
      ? t('srvPlayersNames', { n: s.playersOnline, names: s.players.join(', ') })
      : t('srvPlayers', { n: s.playersOnline });
    $('srv-players').textContent = `${players} · ${t('srvBots', { n: s.botsOnline })}`;
  }
  const none = s?.orchestrator === 'none';
  $('srv-reason').hidden = !none;
  for (const id of ['srv-start', 'srv-stop', 'srv-restart']) {
    $(id).disabled = server.busy || !s || none;
    $(id).title = none ? t('srvNoOrchestrator') : '';
  }
  $('srv-component').disabled = server.busy || none;
}

// `line` says how it went: the Server tab's line, or the Bots tab's after selecting a model
async function serverAction(action, component, force = false, line = srvLine) {
  const what = component === 'all' ? t('srvAll') : component;
  const label = t(SERVER_ACTIONS[action]);
  server.busy = true;
  renderServer();
  line(t('srvSending', { action: label, what }));
  let retry = false;
  try {
    const r = await invoke('admin_server', { action, component, force });
    if (r.ok) {
      line(t('srvSent', { action: label, what }), 'ok');
      setTimeout(refreshServer, 2000);
    } else {
      // real players online: say who, and send it again with force if the admin agrees
      server.busy = false;
      renderServer();
      retry = await ask(t('srvPlayersConfirm', { action: label, what, players: r.players.join(', ') }), label);
      if (!retry) line(t('srvCancelled'), 'warn');
    }
  } catch (e) {
    line(String(e), 'err');
    refresh();
  } finally {
    server.busy = false;
    renderServer();
  }
  if (retry) serverAction(action, component, true, line);
}

for (const id of ['srv-start', 'srv-stop', 'srv-restart']) {
  $(id).addEventListener('click', async (ev) => {
    const action = ev.currentTarget.dataset.action;
    const component = $('srv-component').value;
    if (action === 'stop') {
      const what = component === 'all' ? t('srvAll') : component;
      if (!(await ask(t('srvStopConfirm', { what }), t('srvStop')))) return;
    }
    serverAction(action, component);
  });
}

// Create account, Console and Settings open one at a time below the controls
const SUBS = { 'srv-account': 'srv-open-account', 'srv-console': 'srv-open-console', 'srv-settings': 'srv-open-settings' };
function toggleSub(id, focus) {
  const el = $(id);
  const open = el.hidden;
  for (const [sub, button] of Object.entries(SUBS)) {
    $(sub).hidden = sub !== id || !open;
    $(button).classList.toggle('on', !$(sub).hidden);
  }
  if (open && focus) $(focus).focus();
  return open;
}
$('srv-open-account').addEventListener('click', () => toggleSub('srv-account', 'srv-email'));
$('srv-open-console').addEventListener('click', () => toggleSub('srv-console', 'srv-command'));
$('srv-open-settings').addEventListener('click', () => {
  // opening again reloads, unless there are unsaved changes
  if (toggleSub('srv-settings') && !settingsChanged().size) loadSettings();
});

$('srv-account').addEventListener('submit', async (ev) => {
  ev.preventDefault();
  const btn = $('srv-account-btn');
  btn.disabled = true;
  const email = $('srv-email').value.trim();
  try {
    const account = await invoke('admin_create_account', {
      email, password: $('srv-password').value, security: Number($('srv-security').value),
    });
    srvLine(t('srvAccountCreated', { account: account || email }), 'ok');
    $('srv-email').value = '';
    $('srv-password').value = '';
    $('srv-security').value = '0';
  } catch (e) {
    serverFailed(e);
  } finally {
    btn.disabled = false;
  }
});

function consoleLine(text, kind = '') {
  const out = $('srv-output');
  const line = document.createElement('span');
  if (kind) line.className = kind;
  line.textContent = text.endsWith('\n') ? text : text + '\n';
  out.append(line);
  out.scrollTop = out.scrollHeight;
}

$('srv-console').addEventListener('submit', async (ev) => {
  ev.preventDefault();
  const input = $('srv-command');
  const command = input.value.trim();
  if (!command) return;
  if (server.history.at(-1) !== command) server.history.push(command);
  server.history = server.history.slice(-50);
  server.historyAt = server.history.length;
  input.value = '';
  consoleLine(`> ${command}`, 'cmd');
  $('srv-send').disabled = true;
  try {
    const r = await invoke('admin_console', { command });
    consoleLine(r.output || t(r.ok ? 'srvConsoleOk' : 'srvConsoleFailed'), r.ok ? '' : 'bad');
  } catch (e) {
    consoleLine(String(e), 'bad');
    serverFailed(e);
  } finally {
    $('srv-send').disabled = false;
    input.focus();
  }
});

// up / down: the commands sent before
$('srv-command').addEventListener('keydown', (ev) => {
  const h = server.history;
  if (ev.key === 'ArrowUp' && server.historyAt > 0) {
    server.historyAt -= 1;
  } else if (ev.key === 'ArrowDown' && server.historyAt < h.length) {
    server.historyAt += 1;
  } else {
    return;
  }
  ev.preventDefault();
  ev.currentTarget.value = h[server.historyAt] ?? '';
});

// ------------------------------------------------------------------------------------------------ server settings
// GET /api/admin/settings lists the settings by group; `value` null means the server default (shown greyed, as the
// placeholder). The inputs hold the edits, Save sends only the fields that differ from what the website sent, and
// the answer says which server parts need a restart, which "Restart now" does through serverAction (so with its
// players-online confirmation). Labels use data-i18n so a language change needs no rebuild.
const settings = { data: null, loading: false, saving: false, component: null };
const BUILDS = /^\d+(,\d+)*$/;

const known = (key) => (TEXTS[lang]?.[key] ?? TEXTS.en[key]) !== undefined;
const fields = () => settings.data?.groups.flatMap((g) => g.settings) ?? [];
const fieldRow = (key) => [...document.querySelectorAll('.srv-set-field')].find((r) => r.dataset.key === key);

function show(value) {
  if (value === null || value === undefined) return '';
  return Array.isArray(value) ? value.join(',') : String(value);
}

// "70450, 70451" → "70450,70451"
const normBuilds = (v) => show(v).replace(/\s+/g, '');

/// What the field's input holds now: {value} (null: the server default) or {error}.
function readField(s, row) {
  const input = row.querySelector('input');
  if (s.type === 'bool') return { value: row.dataset.default === '1' ? null : input.checked };
  const text = input.value.trim();
  if (input.validity?.badInput) return { error: t('srvSetBadNumber') };
  if (text === '') return { value: null };
  if (s.type === 'int' || s.type === 'float') {
    const n = Number(text);
    if (!Number.isFinite(n) || (s.type === 'int' && !Number.isInteger(n))) {
      return { error: t(s.type === 'int' ? 'srvSetBadInt' : 'srvSetBadNumber') };
    }
    if (s.min !== null && s.min !== undefined && n < s.min) return { error: t('srvSetMin', { n: s.min }) };
    if (s.max !== null && s.max !== undefined && n > s.max) return { error: t('srvSetMax', { n: s.max }) };
    return { value: n };
  }
  if (s.type === 'builds') {
    const builds = normBuilds(text);
    return BUILDS.test(builds) ? { value: builds } : { error: t('srvSetBadBuilds') };
  }
  return { value: text };
}

function sameValue(s, a, b) {
  if (a === null || a === undefined || b === null || b === undefined) return (a ?? null) === (b ?? null);
  if (s.type === 'builds') return normBuilds(a) === normBuilds(b);
  if (s.type === 'int' || s.type === 'float') return Number(a) === Number(b);
  return a === b;
}

/// key → new value for every changed field (invalid fields are left out; settingsErrors() has them).
function settingsChanged() {
  const changed = new Map();
  for (const s of fields()) {
    const row = fieldRow(s.key);
    if (!row) continue;
    const r = readField(s, row);
    if (!r.error && !sameValue(s, r.value, s.value)) changed.set(s.key, r.value);
  }
  return changed;
}

function fieldError(row, text) {
  const err = row.querySelector('.srv-set-err');
  err.textContent = text || '';
  err.hidden = !text;
  row.classList.toggle('bad', !!text);
}

// after an edit: changed marker, the default button, the error of a bad value
function updateField(s, row) {
  const r = readField(s, row);
  fieldError(row, r.error);
  row.classList.toggle('changed', !r.error && !sameValue(s, r.value, s.value));
  const isDefault = !r.error && r.value === null;
  row.classList.toggle('is-default', isDefault);
  row.querySelector('.srv-set-reset').disabled = isDefault || settingsReadOnly();
  updateSettingsButtons();
}

// read-only without an orchestrator: the website could not apply anything
const settingsReadOnly = () => !settings.data || settings.data.orchestrator === 'none';
const settingsLocked = () => settingsReadOnly() || settings.saving;

function updateSettingsButtons() {
  const n = settingsChanged().size;
  $('srv-set-save').disabled = settingsLocked() || n === 0;
  $('srv-set-undo').disabled = settings.saving || n === 0;
}

function buildField(s) {
  const row = document.createElement('div');
  row.className = 'srv-set-field';
  row.dataset.key = s.key;
  row.dataset.type = s.type;
  const name = document.createElement('span');
  name.className = 'srv-set-name';
  // an unknown label (a setting newer than this launcher) shows the raw key
  if (known(s.labelKey)) {
    name.dataset.i18n = s.labelKey;
    name.textContent = t(s.labelKey);
  } else {
    name.textContent = s.key;
  }
  name.title = s.key;
  const restart = document.createElement('span');
  restart.className = 'srv-set-tag';
  restart.textContent = s.restart === 'all' ? t('srvAll') : s.restart;
  if (s.restart === 'all') restart.dataset.i18n = 'srvAll';
  const head = document.createElement('span');
  head.className = 'srv-set-head';
  head.append(name, restart);

  let input;
  let control;
  const def = show(s.default);
  if (s.type === 'bool') {
    input = document.createElement('input');
    input.type = 'checkbox';
    input.checked = s.value === null ? s.default === true : !!s.value;
    row.dataset.default = s.value === null ? '1' : '0';
    const mark = document.createElement('span');
    mark.className = 'srv-set-default';
    mark.dataset.i18n = 'srvSetDefault';
    mark.textContent = t('srvSetDefault');
    control = document.createElement('label');
    control.className = 'switch';
    control.append(input, mark);
    input.addEventListener('change', () => {
      row.dataset.default = '0';
      updateField(s, row);
    });
  } else {
    input = document.createElement('input');
    if (s.type === 'int' || s.type === 'float') {
      input.type = 'number';
      input.step = s.type === 'int' ? '1' : 'any';
      if (s.min !== null && s.min !== undefined) input.min = s.min;
      if (s.max !== null && s.max !== undefined) input.max = s.max;
    } else {
      input.type = 'text';
      input.spellcheck = false;
      if (s.type === 'builds') input.inputMode = 'numeric';
    }
    input.value = show(s.value);
    input.placeholder = def;
    input.autocomplete = 'off';
    input.addEventListener('input', () => updateField(s, row));
    control = input;
  }
  input.id = `srv-set-${s.key.replace(/[^\w-]/g, '_')}`;
  input.disabled = settingsReadOnly();

  const reset = document.createElement('button');
  reset.type = 'button';
  reset.className = 'btn small ghost srv-set-reset';
  reset.dataset.i18n = 'srvSetReset';
  reset.textContent = t('srvSetReset');
  reset.addEventListener('click', () => {
    if (s.type === 'bool') {
      row.dataset.default = '1';
      input.checked = s.default === true;
    } else {
      input.value = '';
    }
    updateField(s, row);
  });

  const err = document.createElement('span');
  err.className = 'srv-set-err small';
  err.hidden = true;
  row.append(head, control, reset, err);
  updateField(s, row);
  return row;
}

function renderSettings() {
  const d = settings.data;
  const none = d?.orchestrator === 'none';
  const reason = $('srv-set-reason');
  reason.hidden = !none;
  if (none) {
    reason.dataset.i18n = 'srvSetNoOrchestrator';
    reason.textContent = t('srvSetNoOrchestrator');
  }
  const groups = (d?.groups ?? []).map((g) => {
    const box = document.createElement('fieldset');
    box.className = 'srv-set-group';
    const legend = document.createElement('legend');
    const key = `settings.${g.id}`;
    if (known(key)) legend.dataset.i18n = key;
    legend.textContent = known(key) ? t(key) : g.id;
    box.append(legend, ...g.settings.map(buildField));
    return box;
  });
  $('srv-set-groups').replaceChildren(...groups);
  updateSettingsButtons();
}

function setLine(text, kind = '') {
  const line = $('srv-set-line');
  line.textContent = text;
  line.className = 'small srv-line' + (kind ? ' ' + kind : '');
}

async function loadSettings() {
  if (settings.loading) return;
  settings.loading = true;
  setLine(t('srvChecking'));
  try {
    settings.data = await invoke('admin_settings_get');
    setLine('');
  } catch (e) {
    settings.data = null;
    setLine(String(e), 'err');
    serverFailed(e);
  } finally {
    settings.loading = false;
    renderSettings();
  }
}

function showRestart(restart, component) {
  settings.component = component;
  $('srv-set-restart').hidden = !component;
  if (component) $('srv-set-restart-text').textContent = t('srvSetRestartNeeded', { what: restart.join(', ') });
}

$('srv-settings').addEventListener('submit', async (ev) => {
  ev.preventDefault();
  if (settingsLocked()) return;
  const bad = fields().filter((s) => readField(s, fieldRow(s.key)).error);
  if (bad.length) {
    setLine(t('srvSetFix'), 'err');
    fieldRow(bad[0].key).querySelector('input').focus();
    return;
  }
  const values = Object.fromEntries(settingsChanged());
  if (!Object.keys(values).length) return;
  settings.saving = true;
  updateSettingsButtons();
  setLine(t('srvSetSaving'));
  try {
    const r = await invoke('admin_settings_put', { values });
    if (r.ok) {
      showRestart(r.restart, r.component);
      await loadSettings();   // the saved values become the new reference
      setLine(t(r.restart.length ? 'srvSetSaved' : 'srvSetSavedNoRestart'), 'ok');
    } else if (r.error) {
      // one setting refused: say why next to it
      const row = fieldRow(r.error.key);
      if (row) {
        fieldError(row, r.error.reason || t('srvSetRefused'));
        row.querySelector('input').focus();
      }
      setLine(t('srvSetRefusedLine', { name: row?.querySelector('.srv-set-name').textContent || r.error.key }), 'err');
    }
  } catch (e) {
    setLine(String(e), 'err');
    serverFailed(e);
  } finally {
    settings.saving = false;
    updateSettingsButtons();
  }
});

$('srv-set-undo').addEventListener('click', () => {
  renderSettings();
  setLine('');
});

$('srv-set-restart-btn').addEventListener('click', () => {
  const component = settings.component;
  if (!component) return;
  showRestart([], null);
  serverAction('restart', component);
});

// ------------------------------------------------------------------------------------------------ background
function rotateBackground() {
  const slides = [...document.querySelectorAll('.backdrop .bg')];
  let current = 0;   // the winter scene first, like a game's own key art
  slides[current].classList.add('on');
  setInterval(() => {
    slides[current].classList.remove('on');
    current = (current + 1) % slides.length;
    slides[current].classList.add('on');
  }, 20000);
}

// motes of light drifting up over the art; positions are random, the motion is CSS (off with reduced motion)
function scatterMotes() {
  const box = $('motes');
  box.replaceChildren(...Array.from({ length: 28 }, () => {
    const m = document.createElement('span');
    const size = 2 + Math.random() * 3;
    m.style.cssText = `left:${Math.random() * 100}%;width:${size}px;height:${size}px;` +
      `animation-duration:${14 + Math.random() * 16}s;animation-delay:${-Math.random() * 30}s;--sway:${(Math.random() - 0.5) * 80}px`;
    return m;
  }));
}

// ------------------------------------------------------------------------------------------------ self-update
// A newer launcher on the server's website: checked at start and every 6 hours; installed only when the player asks.
// Builds without the server's update signing key (state.canUpdate false) never check.
const updater = { version: '', busy: false };

function renderUpdate() {
  if (updater.busy) return;
  $('update').hidden = !updater.version;
  if (!updater.version) return;
  $('update-text').textContent = t('updateAvailable', { version: updater.version });
  $('update-now').hidden = false;
}

async function checkUpdate() {
  if (!state?.canUpdate || updater.busy) return;
  try {
    const found = await invoke('update_check');
    if (found && found.version !== updater.version) log(t('updateAvailable', { version: found.version }));
    updater.version = found ? found.version : '';
  } catch (e) {
    console.debug('update check:', e);
  }
  renderUpdate();
}

$('update-now').addEventListener('click', async () => {
  if (updater.busy) return;
  updater.busy = true;
  $('update-now').hidden = true;
  $('update-text').textContent = t('updateDownloading', { percent: 0 });
  try {
    await invoke('update_install');   // restarts the launcher once installed
    $('update-text').textContent = t('updateRestarting');
  } catch (e) {
    updater.busy = false;
    toast(String(e));
    log(String(e));
    checkUpdate();   // the failed attempt used up the update found earlier
  }
});

listen('update', ({ payload }) => {
  const { downloaded, total } = payload;
  $('update-text').textContent = !total
    ? t('updateDownloadingBytes', { mb: (downloaded / 1048576).toFixed(1) })
    : downloaded >= total
      ? t('updateInstalling')
      : t('updateDownloading', { percent: Math.floor((downloaded * 100) / total) });
});

// ------------------------------------------------------------------------------------------------ start
rotateBackground();
scatterMotes();
(async () => {
  await refresh();
  refreshStatus();
  refreshNews();
  refreshGames();
  // the home page's featured patch; patchnotes.js loads after this file, so wait until every script has run
  const featured = () => window.loadPatchNotes && window.loadPatchNotes();
  if (document.readyState === 'loading') document.addEventListener('DOMContentLoaded', featured, { once: true });
  else featured();
  if (state.email) {
    refreshChecks();
    // a remembered session: is this account (still) a server admin? Unreachable server: the last answer stays.
    invoke('admin_refresh').catch((e) => console.debug('admin:', e)).finally(refresh);
  }
  initBots();   // at every start, admin or not: bot chat left on gets its local Ollama back
  setInterval(refreshStatus, 20000);
  setInterval(refreshBots, 20000);
  checkUpdate();
  setInterval(checkUpdate, 6 * 3600 * 1000);
})();
