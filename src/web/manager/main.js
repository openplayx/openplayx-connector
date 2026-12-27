// Entry of the platform manager: loads the pages, draws the shell around them.
import {api, begin, h, login, open, page, setGuard, signedOut, store, t, act, refresh, field, button, notice} from './core.js';
import './overview.js';
import './services.js';
import './service-add.js';
import './service-tools.js';
import './relations.js';
import './diagnosis.js';
import './settings.js';
import {wizardNeeded} from './wizard.js';

const $ = id => document.getElementById(id);

page('#/login', {title: 'shell.loginTitle', bare: true, render() {
  const password = field(t('shell.loginField'), {type: 'password', required: true, autocomplete: 'current-password'});
  return h('section.card.mgr-narrow', h('header', h('h2', t('shell.loginTitle')), h('p', t('shell.loginHint'))),
    h('section', h('form.opx-stack', {onsubmit: act(async () => { await login(password.input.value); })}, password.node, button(t('shell.signIn'), null, {type: 'submit'}))));
}});

setGuard(hash => {
  if (!store.signedIn) return '#/login';
  if (wizardNeeded() && !hash.startsWith('#/setup')) return '#/setup';
  // Addresses of the previous manager, still linked from the desktop page and docs.
  const old = {'#overview': '#/overview', '#services': '#/services', '#discovery': '#/services/discover', '#connection': '#/diagnosis', '#settings': '#/settings'};
  if (hash === '#/login' || !hash) return '#/overview';
  return old[hash] || null;
});

function shell() {
  const state = store.platform;
  if (!state) return;
  $('space-name').textContent = t(state.bound ? 'shell.spaceBound' : 'shell.spaceUnbound');
  const problem = !!(state.error || state.reportError) || Object.values(state.components || {}).includes('failed');
  const online = state.bound && state.components?.['sing-box'] === 'active' && state.components?.frpc === 'active';
  $('space-state').textContent = t(!state.bound ? 'shell.localOnly' : problem ? 'shell.problem' : online ? 'shell.online' : 'shell.connecting');
  $('space-card').dataset.state = !state.bound ? 'idle' : problem ? 'error' : online ? 'ready' : 'waiting';
  $('version').textContent = 'v' + state.version;
  $('environment-badge').hidden = state.environment !== 'test';
  $('environment-badge').textContent = t('shell.testEnvironment');
}
document.addEventListener('opx:page', event => {
  const {nav, bare, title} = event.detail;
  document.body.dataset.bare = String(!!bare);
  $('crumb').textContent = t(title);
  for (const link of document.querySelectorAll('[data-nav]')) if (link.dataset.nav === nav) link.setAttribute('aria-current', 'page'); else link.removeAttribute('aria-current');
  shell();
});
document.addEventListener('opx:session', shell);
document.addEventListener('opx:state', shell);

setInterval(() => { if (store.signedIn && document.visibilityState === 'visible') refresh().catch(() => {}); }, 5000);
(async () => {
  try { await begin(await api('session')); } catch (error) {
    signedOut();
    if (error.status !== 401) notice(error.message, 'destructive');
  }
})();
