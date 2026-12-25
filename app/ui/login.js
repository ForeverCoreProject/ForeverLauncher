// The login window. Everything privileged happens in Rust (src-tauri): `login` checks the account, opens the launcher's
// window and closes this one.
const { invoke } = window.__TAURI__.core;
const $ = (id) => document.getElementById(id);

let state = null;
let known = '';   // the account that logged in last: only its password is asked for
let codeStep = false;   // the password was right and the account has an authenticator: its code is asked for
// the LTR's login (lib.rs show_test_login): the test server's own account, over the launcher's window
const test = new URLSearchParams(location.search).has('test');

function render() {
  $('title').textContent = t(codeStep ? 'codeTitle' : test ? 'testLoginTitle' : known ? 'welcomeBack' : 'loginTitle');
  const who = codeStep ? $('email').value.trim() : known;
  $('who').hidden = !who;
  $('who-email').textContent = who;
  $('switch').hidden = codeStep;
  $('back').hidden = !codeStep;
  $('email').hidden = !!known || codeStep;   // still holds the address: password managers and the form use it
  $('email').value = known || $('email').value;
  $('password').parentElement.hidden = codeStep;
  $('password').required = !codeStep;
  $('code-hint').hidden = !codeStep;
  $('code').hidden = !codeStep;
  $('code').required = codeStep;
  $('submit').textContent = t(codeStep ? 'codeButton' : 'loginButton');
  (codeStep ? $('code') : known ? $('password') : $('email')).focus();
}

$('switch').addEventListener('click', (ev) => {
  ev.preventDefault();
  known = '';
  $('email').value = '';
  $('password').value = '';
  $('error').hidden = true;
  render();
});

// the authenticator step back to the password: the login starts again
$('back').addEventListener('click', (ev) => {
  ev.preventDefault();
  codeStep = false;
  $('code').value = '';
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
  btn.textContent = t(codeStep ? 'checkingCode' : 'loggingIn');
  showPassword(false);
  try {
    // "done": Rust opens the launcher's window and closes this one
    if (codeStep) {
      await invoke('login_code', { code: $('code').value, keep: $('keep').checked });
    } else {
      const step = await invoke('login', { email: $('email').value, password: $('password').value, keep: $('keep').checked, test });
      $('password').value = '';
      if (step === 'code') {
        codeStep = true;
        $('code').value = '';
        render();
      }
    }
  } catch (e) {
    // login_code's errors say whether the login is gone (back to the password); login's are plain messages
    if (codeStep && e?.restart) {
      codeStep = false;
      render();
    }
    $('error').textContent = e?.message ?? String(e);
    $('error').hidden = false;
    (codeStep ? $('code') : $('password')).select();
  } finally {
    btn.disabled = false;
    btn.textContent = t(codeStep ? 'codeButton' : 'loginButton');
  }
});

$('signup-link').addEventListener('click', () => window.__TAURI__.opener.openUrl(state.settings.server.website));

$('update-now').addEventListener('click', async (ev) => {
  ev.preventDefault();
  $('update-now').hidden = true;
  $('update-text').textContent = t('updateRestarting');
  try {
    await invoke('update_install');   // restarts the launcher once installed
  } catch (e) {
    $('update-text').textContent = String(e);
  }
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
  let found = await invoke('update_check').catch(() => null);
  if (found && !found.ready) found = await invoke('update_download').catch(() => null);
  if (found?.ready) {
    $('update-text').textContent = t('updateReady', { version: found.version });
    $('update').hidden = false;
  }
})();
