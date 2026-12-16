// The login window. Everything privileged happens in Rust (src-tauri): `login` checks the account, opens the launcher's
// window and closes this one.
const { invoke } = window.__TAURI__.core;
const { listen } = window.__TAURI__.event;
const $ = (id) => document.getElementById(id);

let state = null;
let known = '';   // the account that logged in last: only its password is asked for
// the LTR's login (lib.rs show_test_login): the test server's own account, over the launcher's window
const test = new URLSearchParams(location.search).has('test');

function render() {
  $('title').textContent = t(test ? 'testLoginTitle' : known ? 'welcomeBack' : 'loginTitle');
  $('who').hidden = !known;
  $('who-email').textContent = known;
  $('email').hidden = !!known;   // still holds the address: password managers and the form use it
  $('email').value = known || $('email').value;
  (known ? $('password') : $('email')).focus();
}

$('switch').addEventListener('click', (ev) => {
  ev.preventDefault();
  known = '';
  $('email').value = '';
  $('password').value = '';
  $('error').hidden = true;
  render();
});

function showPassword(shown) {
  $('password').type = shown ? 'text' : 'password';
  $('eye').setAttribute('aria-pressed', shown);
  $('eye').title = t(shown ? 'hidePassword' : 'showPassword');
  $('eye').setAttribute('aria-label', $('eye').title);
}
$('eye').addEventListener('click', () => {
  showPassword($('password').type === 'password');
  $('password').focus();
});

$('form').addEventListener('submit', async (ev) => {
  ev.preventDefault();
  const btn = $('submit');
  if (btn.disabled) return;
  $('error').hidden = true;
  btn.disabled = true;
  btn.textContent = t('loggingIn');
  showPassword(false);
  try {
    await invoke('login', { email: $('email').value, password: $('password').value, keep: $('keep').checked, test });
    $('password').value = '';
  } catch (e) {
    $('error').textContent = String(e);
    $('error').hidden = false;
    $('password').select();
  } finally {
    btn.disabled = false;
    btn.textContent = t('loginButton');
  }
});

$('signup-link').addEventListener('click', () => window.__TAURI__.opener.openUrl(state.settings.server.website));

$('update-now').addEventListener('click', async (ev) => {
  ev.preventDefault();
  $('update-now').hidden = true;
  $('update-text').textContent = t('updateDownloading', { percent: 0 });
  try {
    await invoke('update_install');   // restarts the launcher once installed
    $('update-text').textContent = t('updateRestarting');
  } catch (e) {
    $('update-text').textContent = String(e);
  }
});

listen('update', ({ payload }) => {
  const { downloaded, total } = payload;
  if (total) $('update-text').textContent = downloaded >= total ? t('updateInstalling') : t('updateDownloading', { percent: Math.floor((downloaded * 100) / total) });
});

(async () => {
  state = await invoke('get_state');
  applyLanguage(resolveLanguage(state.settings.language));
  invoke('set_language', { language: lang });
  known = test ? '' : state.settings.lastEmail || '';
  $('signup').hidden = test || !state.settings.server.website;
  showPassword(false);
  render();
  if (test || !state.canUpdate) return;
  const found = await invoke('update_check').catch(() => null);
  if (found) {
    $('update-text').textContent = t('updateAvailable', { version: found.version });
    $('update').hidden = false;
  }
})();
