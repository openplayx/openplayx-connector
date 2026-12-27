// The start page: three counts, the one thing to do next, and every service.
import {address, badge, codeText, h, linkButton, localBadge, page, pageHead, remoteBadge, services, shareBadge, store, t, timeAgo} from './core.js';

const enabled = () => services().filter(s => !s.disabled);
const SIGN_IN = ['auth_failed', 'password_missing', 'access_denied'];
const REJECTED = ['unauthorized', 'forbidden', 'connector_rebind_required'];
const failure = s => s.check?.state === 'failed' ? s.check.steps?.find(step => step.state === 'failed')?.code || 'protocol_error' : '';
const synced = value => value && new Date(value).getFullYear() > 2000; // Go's zero time means never

/* ---- The most important thing to do now ---- */
function fault() {
  const state = store.platform;
  if (!state.bound) return '';
  if (REJECTED.includes(state.error)) return 'connector_rejected';
  if (Object.values(state.components || {}).includes('failed')) return 'relay_not_running';
  const code = state.error || state.reportError;
  return !code ? '' : opxI18n.has('codes.' + code) ? code : 'sync_failed';
}
// {tone, tag, title, body, action, href}
function nextStep() {
  const state = store.platform, list = services(), active = enabled(), code = fault();
  const step = (key, tone, href, vars = {}) => ({tone, tag: t('summary.tag.' + (tone || 'next')), title: t('summary.next.' + key + '.title', vars), body: t('summary.next.' + key + '.body', vars), action: t('summary.next.' + key + '.action'), href});
  if (code === 'connector_rejected') return step('rejected', 'error', '#/settings');
  if (code) return step('fault', 'error', '#/diagnosis' + (active[0] ? '/' + active[0].id : ''), {reason: codeText(code)});
  const down = active.find(s => failure(s) && !SIGN_IN.includes(failure(s)));
  if (down) return step('down', 'warning', '#/diagnosis/' + down.id + '?start=1', {name: down.name, reason: codeText(failure(down))});
  const account = active.find(s => failure(s));
  if (account) return step('account', 'warning', '#/diagnosis/' + account.id + '?start=1', {name: account.name, reason: codeText(failure(account))});
  if (!list.length) return state.bound ? step('add', '', '#/services/install') : step('start', '', '#/setup');
  if (!active.length) return step('disabled', '', '#/services');
  // Without a Space nothing can be shared, so binding comes first.
  if (!state.bound) return step('bind', '', '#/settings');
  const shared = active.filter(s => s.shared);
  // Keeping one service local is a choice; only nudge while nothing is shared.
  if (!shared.length) return step('share', '', '#/services/' + active[0].id + '/share', {name: active[0].name});
  const syncing = shared.find(s => !s.synced), waiting = shared.find(s => s.synced && !s.remote);
  if (waiting) return step('verify', '', '#/diagnosis/' + waiting.id + '?start=1', {name: waiting.name});
  if (syncing) return step('syncing', '', '#/diagnosis/' + syncing.id, {name: syncing.name});
  return {tone: 'success', tag: t('summary.tag.success'), title: t('summary.next.done.title'), body: t('summary.next.done.body')};
}
const tagKinds = {error: 'destructive', warning: 'warning', success: 'success'};
function callout() {
  const next = nextStep();
  return h('section.mgr-callout.sum-callout', {data: {tone: next.tone}}, h('div.opx-grow', badge(next.tag, tagKinds[next.tone] || 'info'), h('h2', next.title), h('p', next.body)),
    next.action && linkButton(next.action, next.href, {variant: ''}));
}

/* ---- Counts ---- */
function stats() {
  const {bound} = store.platform, list = services(), active = enabled(), shared = active.filter(s => bound && s.shared);
  const failed = active.filter(failure).length, unchecked = active.filter(s => !s.check).length;
  const available = active.filter(s => s.check?.state === 'passed').length, verified = shared.filter(s => s.remote).length;
  const stat = (label, value, text) => h('div.mgr-stat', h('span', label), h('strong', value), h('p', text));
  const off = list.length - active.length;
  return h('div.mgr-stats',
    stat(t('summary.stat.configured'), String(list.length), [t('summary.stat.shared', {n: shared.length}), off && t('summary.stat.off', {n: off})].filter(Boolean).join(' · ')),
    stat(t('summary.stat.local'), available + ' / ' + active.length, !active.length ? t('summary.stat.none') : [failed && t('summary.stat.failed', {n: failed}), unchecked && t('summary.stat.unchecked', {n: unchecked})].filter(Boolean).join(' · ') || t('summary.stat.allLocal')),
    stat(t('summary.stat.remote'), verified + ' / ' + shared.length, !bound ? t('shell.spaceUnbound') : !shared.length ? t('summary.stat.noneShared') : verified === shared.length ? t('summary.stat.allRemote') : t('summary.stat.waiting', {n: shared.length - verified})));
}

/* ---- Services ---- */
function table() {
  const list = services();
  const cell = (key, ...content) => h('td', {data: {label: t('summary.column.' + key)}}, content);
  const body = !list.length ? h('div.sum-empty', h('p', t('summary.empty')), h('div.opx-actions', linkButton(t('summary.discover'), '#/services/discover'), linkButton(t('summary.next.add.action'), '#/services/install'))) :
    h('table.mgr-table', h('thead', h('tr', ['service', 'local', 'share', 'remote'].map(key => h('th', {scope: 'col'}, t('summary.column.' + key))), h('th', h('span.sr-only', t('summary.column.action'))))),
      h('tbody', list.map(s => h('tr', h('td', h('a.sum-name', {href: '#/services/' + s.id}, s.name), h('p', address(s))), cell('local', localBadge(s)), cell('share', shareBadge(s)), cell('remote', remoteBadge(s)),
        h('td.sum-go', h('a.opx-link', {href: '#/diagnosis/' + s.id, 'aria-label': t('summary.diagnoseName', {name: s.name})}, t('summary.diagnose')))))));
  return h('section.card', h('header', h('h2', t('summary.table')), h('p', t('summary.tableHint')), list.length > 0 && h('div.card-action', linkButton(t('summary.manage'), '#/services', {size: 'sm'}))), h('section.sum-table', body));
}
function lastSync() {
  const state = store.platform;
  if (!state.bound) return null;
  return h('p.opx-small', synced(state.lastSync) ? t('summary.synced', {time: timeAgo(state.lastSync)}) : t('summary.neverSynced'));
}

page('#/overview', {nav: 'overview', title: 'nav.overview', render: ({live}) => h('div.opx-stack.mgr-page',
  pageHead(t('summary.title'), t('summary.hint')), h('div.sum-stats', live(stats)), live(callout), live(table), live(lastSync))});
