// Installing the game for a realm, as Battle.net does it: the window, the bar under Play and the update after a game patch
// (src-tauri/src/installs.rs does the work). Without the game on this computer, the window says where it comes from.
(() => {
  const realm = () => {
    const realms = state.realms || [];
    return realms.find((r) => r.id === state.settings.realmId) || realms[0];
  };
  const size = (bytes) => {
    const [n, unit] = bytes >= 1e9 ? [bytes / 1e9, 'GB'] : [bytes / 1e6, 'MB'];
    return `${n.toLocaleString(lang, { maximumFractionDigits: unit === 'GB' ? 2 : 0 })} ${unit}`;
  };
  let info = null;
  let failed = 0;    // the realm whose update failed: it is not tried again by itself

  function need() {
    if (!info) return;
    const separate = $('i-separate').checked;
    const players = separate && $('i-players').checked;
    $('i-players').disabled = !separate;
    $('i-dir').textContent = separate ? info.dir : state.settings.gameDir;
    $('i-size').textContent = size(separate ? info.gameBytes + (players ? info.playersBytes : 0) : 0);
  }

  async function open() {
    const game = state.gameFound;
    const r = realm();
    $('i-title').textContent = t('installTitle', { name: game && r ? realmLabel(r) : 'WoW: Forever' });
    $('i-realm').hidden = !game;
    $('i-none').hidden = game;
    $('i-start').hidden = !game;
    $('i-need').hidden = true;
    $('i-error').textContent = '';
    $('install').hidden = false;
    if (!game) return;
    const locale = $('i-locale');
    locale.replaceChildren();
    const names = new Intl.DisplayNames([lang], { type: 'language' });
    state.locales.forEach((l) => option(locale, l, names.of(`${l.slice(0, 2)}-${l.slice(2)}`)));
    locale.value = state.settings.locale;
    $('i-separate').checked = true;
    $('i-players').checked = true;
    info = null;
    $('i-dir').textContent = '…';
    $('i-start').disabled = true;
    try {
      info = await invoke('install_info', { realm: r.id });
      need();
      $('i-need').hidden = false;
      $('i-start').disabled = false;
    } catch (e) {
      $('i-error').textContent = String(e);
    }
  }
  const close = () => { $('install').hidden = true; };

  async function run(separate, players) {
    const r = realm();
    state.installing = true;
    show(0, 0);
    updatePlayButton();
    setStep('');
    let error = '';
    try {
      await invoke('install_realm', { realm: r.id, separate, players });
      failed = 0;
    } catch (e) {
      error = String(e);
      failed = r.id;
      log(error);
    }
    $('install-progress').hidden = true;
    await refresh();
    if (error) setStep(error, 'err');
    else if (separate) setStep(t('installDone'), 'ok');
  }

  function show(done, total) {
    const part = total ? done / total : 0;
    $('install-progress').hidden = false;
    $('install-bar').style.width = `${part * 100}%`;
    $('install-percent').textContent = `${Math.floor(part * 100)}%`;
    $('install-bytes').textContent = `${t(state.install === 'update' ? 'installUpdating' : 'installing')}${total ? ` · ${size(done)} / ${size(total)}` : ''}`;
  }
  listen('install', ({ payload }) => { if (state.installing) show(payload.done, payload.total); });

  $('i-start').addEventListener('click', async () => {
    const [separate, players] = [$('i-separate').checked, $('i-players').checked];
    close();
    if ($('i-locale').value !== state.settings.locale) {
      state.settings.locale = $('i-locale').value;
      await invoke('save_settings', { settings: state.settings });
    }
    run(separate, players);
  });
  $('install-stop').addEventListener('click', () => invoke('install_stop'));
  $('i-separate').addEventListener('change', need);
  $('i-players').addEventListener('change', need);
  $('i-close').addEventListener('click', close);
  $('install').addEventListener('click', (e) => { if (e.target === $('install')) close(); });
  document.addEventListener('keydown', (e) => { if (e.key === 'Escape') close(); });
  $('i-battle-net').addEventListener('click', async () => {
    try { await invoke('open_battle_net'); } catch (e) { $('i-error').textContent = String(e); }
  });
  $('i-locate').addEventListener('click', async () => {
    const dir = await window.__TAURI__.dialog.open({ directory: true, title: t('pickGameDir') });
    if (!dir) return;
    await invoke('save_settings', { settings: { ...state.settings, gameDir: dir } });
    await refresh();
    if (state.gameFound) close();
    else $('i-error').textContent = t('gameMissing', { game: state.platform === 'macos' ? t('gameApp') : 'Wow.exe' });
  });
  // back from Battle.net: the game may be there now, or updated
  window.addEventListener('focus', async () => {
    if (!state?.email || state.playing || state.installing) return;
    if (!state.gameFound && !(await invoke('find_game'))) return;
    const missing = !state.gameFound;
    await refresh();
    if (missing) close();
  });

  window.installs = {
    open,
    // Play's place in the panel: what the button does for the chosen realm
    action: () => (state.gameFound && state.install === 'ready' ? 'play' : state.gameFound && state.install === 'update' ? 'update' : 'install'),
    update: () => run(true, false),
    // after Battle.net updated the game, the realm's copy follows by itself
    follow: () => {
      if (state.email && state.gameFound && state.install === 'update' && !state.playing && !state.installing && failed !== realm()?.id) run(true, false);
    },
  };
  if (state) refresh();
})();
