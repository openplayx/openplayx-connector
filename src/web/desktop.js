'use strict';
// Erase the one-use launch credential before performing any requests.
const launch = new URLSearchParams(location.hash.slice(1)).get('launch');
history.replaceState(null, '', location.pathname);
const $ = id => document.getElementById(id);
const t = (key, vars) => opxI18n.t(key, vars);
let csrf = '', authenticated = false, busy = false, stopped = false, lastState = null, offline = false;
let activity = true;
for (const event of ['pointerdown', 'keydown', 'input']) document.addEventListener(event, () => { activity = true; }, {passive: true});
function notice(message, kind = 'destructive') { $('notice').textContent = message; $('notice').dataset.variant = kind; $('notice').hidden = !message; }
function signedIn(value) { authenticated = value; $('workspace').hidden = !value; $('login').hidden = value; }
async function api(path, body) {
  const headers = {'Accept-Language': opxI18n.locale()};
  // Only real interaction renews the session; background polling stays idle.
  if (activity || body !== undefined) { headers['X-OPX-Session-Activity'] = '1'; activity = false; }
  if (body !== undefined) { headers['Content-Type'] = 'application/json'; headers['X-CSRF-Token'] = csrf; }
  let response, data;
  try {
    response = await fetch('/api/' + path, {method: body === undefined ? 'GET' : 'POST', headers, credentials: 'same-origin', redirect: 'error', body: body === undefined ? undefined : JSON.stringify(body)});
    data = await response.json();
  } catch { throw Object.assign(Error(t('tray.unreachable')), {status: 0}); }
  if (!response.ok) {
    if (response.status === 401) signedIn(false);
    throw Object.assign(Error(data.message || t('tray.error')), {status: response.status});
  }
  return data;
}
async function action(fn) {
  if (busy) return;
  busy = true;
  try { await fn(); } catch (error) { notice(error.message); } finally { busy = false; }
}

/* ---- Status ---- */
// The same counts as GET platform/desktop, for a Connector without it.
function count(services = []) {
  const active = services.filter(s => !s.deleted && !s.disabled), shared = active.filter(s => s.shared);
  return {localAvailable: active.filter(s => s.check?.state === 'passed').length, localTotal: active.length, remoteVerified: shared.filter(s => s.remote).length, sharedTotal: shared.length};
}
function chip(id, n, total, none) {
  $(id).textContent = total ? t('tray.' + id, {n, total}) : t(none);
  $(id).dataset.variant = !total ? 'secondary' : n === total ? 'success' : 'warning';
}
function render(state) {
  lastState = state;
  const {platform, summary} = state, components = state.components || {};
  const ready = components['sing-box'] === 'active' && components.frpc === 'active';
  // Running components say nothing about remote access; the counts below do.
  const local = platform && !state.bound; // without a Space there is no remote connection to wait for
  const problem = (!local || !!state.enrollmentName) && (!!(state.error || state.reportError) || Object.values(components).includes('failed'));
  const key = problem ? 'problem' : state.enrollmentName ? 'enrolling' : ready || local ? 'running' : 'connecting';
  $('connection').textContent = t('tray.' + key);
  $('status-dot').dataset.state = {problem: 'error', running: 'ready'}[key] || 'waiting';
  const hints = {enrolling: 'tray.enrollingHint', problem: 'tray.problemHint', connecting: 'tray.connectingHint'};
  $('detail').textContent = hints[key] ? t(hints[key]) : !platform ? t('tray.manual') : local ? t('tray.unbound') : [t('tray.bound'), state.connectorName].filter(Boolean).join(' · ');
  $('counts').hidden = !platform;
  if (platform) {
    chip('local', summary.localAvailable, summary.localTotal, 'tray.noServices');
    $('remote').hidden = !summary.localTotal;
    chip('remote', summary.remoteVerified, summary.sharedTotal, 'tray.noneShared');
  }
  const empty = local && !summary.localTotal && !state.enrollmentName;
  $('manage').textContent = t(empty ? 'tray.setup' : problem && platform && !local ? 'tray.diagnose' : 'tray.open');
  $('manage').href = !platform ? '/' : empty ? '/#/setup' : problem && !local ? '/#/diagnosis' : '/#/overview';
  $('setup').href = platform ? '/#/settings' : '/#settings';
  $('enrollment').hidden = !local || !!state.enrollmentName;
}
async function refresh() {
  const info = await api('desktop');
  $('version').textContent = 'v' + info.version;
  const state = await api(info.platform ? 'platform' : 'status');
  state.platform = info.platform;
  if (info.platform) {
    try { state.summary = await api('platform/desktop'); } catch (error) {
      if (error.status !== 404) throw error;
      state.summary = count(state.services);
    }
  }
  render(state);
  offline = false;
}
// The last known status must not look current when the Connector is gone.
function showOffline() {
  $('connection').textContent = t('tray.offline');
  $('detail').textContent = t('tray.offlineHint');
  $('status-dot').dataset.state = 'error';
  $('counts').hidden = true;
}
async function poll() {
  try { await refresh(); } catch {
    if (!authenticated || stopped) return;
    offline = true;
    showOffline();
  }
}
async function session() {
  const data = await api('session');
  csrf = data.csrfToken;
  signedIn(true);
  $('setup').hidden = !data.needsPassword;
  await refresh();
}

/* ---- Actions ---- */
$('login').onsubmit = event => { event.preventDefault(); action(async () => {
  const password = $('password').value;
  $('password').value = '';
  await api('login', {password});
  notice('');
  await session();
}); };
$('enrollment-form').onsubmit = event => { event.preventDefault(); action(async () => {
  const file = $('enrollment-file').files[0];
  if (!file || file.size > 4096) throw Error(t('tray.invalidFile'));
  let enrollment;
  try { enrollment = JSON.parse(await file.text()); } catch { throw Error(t('tray.invalidFile')); }
  await api('desktop/enroll', {enrollment});
  $('enrollment-file').value = '';
  await refresh();
  notice(t('tray.imported'), 'success');
}); };
$('quit').onclick = () => $('quit-dialog').showModal();
$('quit-cancel').onclick = () => $('quit-dialog').close();
$('quit-confirm').onclick = () => {
  $('quit-dialog').close();
  action(async () => { await api('desktop/stop', {}); stopped = true; notice(''); showStopped(); });
};
function showStopped() {
  $('connection').textContent = t('tray.stopped');
  $('detail').textContent = t('tray.stoppedHint');
  $('status-dot').dataset.state = '';
  for (const id of ['counts', 'background', 'actions', 'enrollment', 'setup']) $(id).hidden = true;
}
document.addEventListener('opx:langchange', () => { if (stopped) showStopped(); else if (offline) showOffline(); else if (lastState) render(lastState); });
async function start() {
  if (launch) { try { await api('desktop/login', {token: launch}); } catch { /* An expired link falls back to normal local sign-in. */ } }
  try { await session(); } catch (error) {
    if (error.status === 0) signedIn(false);
    if (error.status !== 401) notice(error.message);
  }
}
start();
// A click during a running poll must not be lost, so polling does not take the busy flag.
let polling = false;
setInterval(async () => {
  if (!authenticated || busy || stopped || polling || document.hidden) return;
  polling = true;
  try { await poll(); } finally { polling = false; }
}, 5000);
