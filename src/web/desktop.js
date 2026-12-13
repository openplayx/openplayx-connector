'use strict';
// Erase the one-use launch credential before performing any requests.
const launch = new URLSearchParams(location.hash.slice(1)).get('launch');
history.replaceState(null, '', location.pathname);
const $ = id => document.getElementById(id);
const t = (key, vars) => opxI18n.t(key, vars);
let csrf = '', authenticated = false, busy = false, stopped = false, lastState = null;
let activity = true;
for (const event of ['pointerdown', 'keydown', 'input']) document.addEventListener(event, () => { activity = true; }, {passive: true});
function notice(message) { $('notice').textContent = message; $('notice').hidden = !message; }
function signedIn(value) { authenticated = value; $('workspace').hidden = !value; $('login').hidden = value; }
async function api(path, body) {
  const headers = {'Accept-Language': opxI18n.locale()};
  if (activity || body !== undefined) { headers['X-OPX-Session-Activity'] = '1'; activity = false; }
  if (body !== undefined) { headers['Content-Type'] = 'application/json'; headers['X-CSRF-Token'] = csrf; }
  const response = await fetch('/api/' + path, {method: body === undefined ? 'GET' : 'POST', headers, credentials: 'same-origin', redirect: 'error', body: body === undefined ? undefined : JSON.stringify(body)});
  const data = await response.json();
  if (!response.ok) { if (response.status === 401) signedIn(false); throw Error(data.message || t('desktop.error')); }
  return data;
}
async function action(fn) {
  if (busy) return;
  busy = true;
  $('refresh').disabled = $('stop').disabled = true;
  try { await fn(); } catch (error) { notice(error.message); }
  finally { busy = false; if (!stopped) $('refresh').disabled = $('stop').disabled = false; }
}
function render(state) {
  lastState = state;
  const components = state.components || {};
  const ready = components['sing-box'] === 'active' && components.frpc === 'active';
  // Active components describe local readiness, not verified upstream reachability.
  const problem = state.error || state.reportError || Object.values(components).includes('failed');
  const key = problem ? 'errorState' : state.enrollmentName ? 'enrolling' : !state.bound && state.platform ? 'unbound' : ready ? 'running' : 'connecting';
  const titles = {enrolling:'desktop.enrolling',errorState:'desktop.errorState', unbound:'desktop.unbound', running:'desktop.running', connecting:'desktop.connecting'};
  const hints = {enrolling:'desktop.enrollingHint',errorState:'desktop.errorHint', unbound:'desktop.unboundHint', running:'desktop.runningHint', connecting:'desktop.connectingHint'};
  $('connection').textContent = t(titles[key]);
  $('status-dot').dataset.state = problem ? 'error' : ready ? 'connected' : 'waiting';
  $('connection-detail').textContent = t(hints[key]);
  $('enrollment').hidden = $('enrollment-details').hidden = !state.platform || state.bound || !!state.enrollmentName;
  $('binding').textContent = t(state.platform ? (state.bound ? 'desktop.bound' : 'desktop.unbound') : 'desktop.manual');
  const node = (state.nodes || []).find(item => item.nodeId === state.nodeId);
  $('node').textContent = node ? node.name : '';
  $('services').replaceChildren();
  const services = (state.services || []).filter(item => !item.deleted);
  $('empty').hidden = services.length > 0;
  const next = !state.bound && state.platform ? 'bind' : !services.some(item => !item.disabled) ? 'service' : 'app';
  const copy = {bind:['platform.stepBind','platform.stepBindHint','platform.bindAction','settings'],service:['platform.stepService','platform.stepServiceHint','platform.discoverAction','discovery'],app:['platform.stepApp','platform.stepAppHint','platform.appAction','services']}[next];
  $('next-title').textContent=t(copy[0]);$('next-hint').textContent=t(copy[1]);$('next-action').textContent=t(copy[2]);$('next-action').href='/#'+copy[3];

  for (const service of services) {
    const item = document.createElement('li'), info = document.createElement('div'), name = document.createElement('strong'), type = document.createElement('small'), status = document.createElement('span');
    name.textContent = service.name; type.textContent = service.type;
    status.className = 'desktop-service-state';
    status.textContent = t(service.disabled ? 'desktop.disabled' : service.synced ? 'desktop.enabled' : 'desktop.pending');
    info.append(name, type); item.append(info, status); $('services').append(item);
  }
}
async function refresh() {
  const info = await api('desktop');
  $('version').textContent = info.version;
  const state = await api(info.platform ? 'platform' : 'status');
  state.platform = info.platform;
  render(state); notice('');
}
async function session() {
  const data = await api('session'); csrf = data.csrfToken;
  signedIn(true); $('setup').hidden = !data.needsPassword;
  await refresh();
}
$('login-form').onsubmit = event => { event.preventDefault(); action(async () => {
  const password = $('password').value; $('password').value = '';
  await api('login', {password}); await session();
}); };
$('enrollment-form').onsubmit = event => { event.preventDefault(); action(async () => {
  const file = $('enrollment-file').files[0];
  if (!file || file.size > 4096) throw Error(t('desktop.invalidFile'));
  let enrollment;
  try { enrollment = JSON.parse(await file.text()); } catch (_) { throw Error(t('desktop.invalidFile')); }
  await api('desktop/enroll', {enrollment}); $('enrollment-file').value = ''; await refresh();
}); };
$('refresh').onclick = () => action(refresh);
$('stop').onclick = () => action(async () => {
  if (!confirm(t('desktop.confirmQuit'))) return;
  await api('desktop/stop', {}); stopped = true;
  $('connection').textContent = t('desktop.stopped'); $('connection-detail').textContent = t('desktop.stoppedHint');
  $('background-hint').hidden = true;
  $('status-dot').dataset.state = ''; $('stop').disabled = $('refresh').disabled = true;
  $('manage').removeAttribute('href');
});
document.addEventListener('opx:langchange', () => { if (lastState && !stopped) render(lastState); });
async function start() {
  if (launch) { try { await api('desktop/login', {token: launch}); } catch (_) { /* An expired link falls back to normal local sign-in. */ } }
  try { await session(); } catch (error) { if (authenticated) notice(error.message); }
}
start();
setInterval(() => { if (authenticated && !busy && !stopped && !document.hidden) action(refresh); }, 5000);
