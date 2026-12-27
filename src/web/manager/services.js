// The service centre and the page of one service.
import './service-add.js';
import {act, address, api, badge, button, card, checkbox, confirmDialog, h, linkButton, localBadge, notice, page, pageHead, refresh, remoteBadge, service, services, setPlatform, shareBadge, store, t, timeAgo, write} from './core.js';
import {application, bound, categoryName, categoryNames, failedStep, goWith, has, helpText, isFiles, serviceBody, serviceURL, softwareMark, softwareName, softwareOf} from './catalog.js';
import {checkSteps} from './service-form.js';
import {missing} from './service-tools.js';

const redraw = () => setPlatform(store.platform);
const names = list => list.map(s => s.name).join(', ');

/* ---- What the service means for the assistant and for other services ---- */
// How many tools a service offers is only known after asking it, once per visit.
const offered = new Map();
function askTools(s) {
  const key = address(s);
  if (offered.get(s.id)?.key === key) return;
  offered.set(s.id, {key});
  api('platform/tools', {id: s.id}).then(list => { offered.set(s.id, {key, total: list.tools?.length || 0, enforced: list.enforced}); redraw(); }, () => {});
}
// Encrypted calls pass through the Connector unread, so it cannot limit them.
const toolsOpen = s => !softwareOf(s).adapter && application(s).scheme === 'https';
function toolBadge(s) {
  if (s.type !== 'mcp') return h('span.opx-small', t(s.type === 'other_tcp' ? 'services.ability.none' : 'services.ability.account'));
  if (!s.disabled && s.check?.state === 'passed') askTools(s);
  const known = offered.get(s.id) || {};
  if (toolsOpen(s)) return badge(t('services.ability.open'), 'warning');
  if (!s.tools) return badge(t(s.shared ? 'services.ability.all' : 'services.ability.choose'), s.shared ? 'warning' : 'secondary');
  const allowed = s.tools.allowed.length;
  if (!allowed) return badge(t('services.ability.nothing'));
  return badge(known.total >= allowed ? t('services.ability.some', {allowed, total: known.total}) : t('services.ability.count', {allowed}), 'success');
}
// {text, tone} of the most useful relation of a service.
function relation(s) {
  if (has(s, 'download') && s.type === 'mcp') {
    const target = service(s.watchTargetId);
    if (!target) return {text: t('services.relation.needWatch'), tone: 'warning'};
    if (s.mapping?.state === 'passed') return {text: t('services.relation.watch', {name: target.name})};
    return {text: t(s.mapping?.state === 'failed' ? 'services.relation.watchFailed' : 'services.relation.watchPending', {name: target.name}), tone: s.mapping?.state === 'failed' ? 'error' : 'warning'};
  }
  if (has(s, 'search')) {
    const target = service(s.downloadTargetId);
    if (target) return {text: t('services.relation.download', {name: target.name})};
    if (s.type === 'mcp') return {text: t('services.relation.noDownload')};
  }
  const sources = services().filter(other => other.watchTargetId === s.id);
  if (sources.length) return {text: t('services.relation.stores', {name: names(sources)})};
  return {text: t('services.relation.alone'), plain: true};
}
function relationCell(s) {
  const {text, tone, plain} = relation(s);
  return plain ? h('span.opx-small', text) : h('a.svc-relation', {href: '#/relations', data: {tone: tone || ''}}, text);
}

/* ---- The next useful step, from the real state ---- */
function nextStep(list) {
  const active = list.filter(s => !s.disabled), step = (key, s, href, tone) => ({title: t('services.next.' + key, {name: s?.name}), hint: t('services.next.' + key + 'Hint', {name: s?.name}), action: t('services.next.' + key + 'Action'), href, tone});
  const failed = active.find(s => failedStep(s.check));
  if (failed) {
    const auth = failedStep(failed.check).id === 'auth';
    return step(auth ? 'fixAccount' : 'fix', failed, auth ? '#/services/' + failed.id + '/edit' : '#/diagnosis/' + failed.id, 'warning');
  }
  if (!bound()) return step('bind', null, '#/setup');
  const local = active.find(s => !s.shared && s.check?.state === 'passed');
  const download = active.find(s => has(s, 'download') && s.type === 'mcp');
  if (download && !service(download.watchTargetId)) return active.some(s => isFiles(s.type)) ? step('watch', download, '#/relations') : step('addWatch', download, '#/services/add');
  if (download && download.mapping?.state !== 'passed') return step('mapping', download, '#/relations');
  if (local) return step('share', local, '#/services/' + local.id + '/share');
  const search = active.find(s => has(s, 'search') && s.type === 'mcp' && !service(s.downloadTargetId));
  if (search && download && search !== download) return step('search', search, '#/relations');
  const waiting = active.find(s => s.shared && s.synced && !s.remote);
  if (waiting) return step('verify', waiting, '#/diagnosis/' + waiting.id);
  return null;
}

page('#/services', {nav: 'services', title: 'nav.services', render({live}) {
  return h('div.opx-stack.mgr-page', live(() => {
    const list = services();
    const head = pageHead(t('nav.services'), t('services.hint'), linkButton(t('services.discover.open'), '#/services/discover'), list.length > 0 && linkButton(t('services.relations'), '#/relations'), linkButton(t('services.add'), '#/services/add', {variant: ''}));
    if (!list.length) return [head, h('section.card', h('section.svc-empty', h('h2', t('services.empty.title')), h('p', t('services.empty.hint')),
      h('div.opx-actions', linkButton(t('services.discover.open'), '#/services/discover', {variant: ''}), linkButton(t('services.empty.manual'), '#/services/add'))))];
    const next = nextStep(list);
    const cell = (label, ...content) => h('td', {data: {label}}, content);
    return [head,
      h('section.card.svc-counts', h('dl', ['search', 'download', 'watch', 'other'].map(id => h('div', h('dt', categoryName(id)), h('dd', String(list.filter(s => has(s, id)).length)))))),
      h('section.card', h('section', h('table.mgr-table.svc-table', h('thead', h('tr', ['software', 'purpose', 'local', 'ability', 'relation', 'share'].map(key => h('th', {scope: 'col'}, t('services.column.' + key))))),
        h('tbody', list.map(s => h('tr', h('td', h('a.svc-name', {href: '#/services/' + s.id}, softwareMark(softwareOf(s)), h('span', h('strong', s.name), h('small', address(s))))),
          cell(t('services.column.purpose'), h('span', categoryNames(s))), cell(t('services.column.local'), localBadge(s)), cell(t('services.column.ability'), toolBadge(s)), cell(t('services.column.relation'), relationCell(s)), cell(t('services.column.share'), shareBadge(s)))))))),
      next && h('section.mgr-callout', {data: {tone: next.tone || ''}}, h('div.opx-grow', h('h2', next.title), h('p', next.hint)), linkButton(next.action, next.href, {variant: ''}))];
  }));
}});

/* ---- One service ---- */
const checking = new Set();
async function check(id) {
  checking.add(id);
  redraw();
  try { await api('platform/check', {id}); offered.delete(id); } finally {
    checking.delete(id);
    await refresh().catch(() => {});
    redraw();
  }
}

function statusCards(s) {
  const failed = failedStep(s.check), busy = checking.has(s.id);
  const auth = s.check?.steps?.find(step => step.id === 'auth');
  const local = busy ? t('services.check.running') : !s.check ? t('services.detail.notChecked') : [failed ? t(failed.id === 'auth' ? 'services.detail.accountFailed' : 'services.detail.addressFailed') : t(auth?.state === 'passed' ? 'services.detail.accountOk' : 'services.detail.noAccount'), timeAgo(s.check.at)].join(' · ');
  const share = !s.shared ? t('services.detail.onlyHere') : !bound() ? t('services.detail.waitingBind') : s.synced ? t('services.detail.inSpace') : t('services.detail.syncing');
  const remote = !s.shared || s.disabled ? t('services.detail.remoteNotShared') : s.remote ? t('services.detail.remoteAt', {time: timeAgo(s.remote.at)}) : t('services.detail.remoteNever');
  const stat = (label, state, text) => h('div.mgr-stat.svc-stat', h('span', label), h('div', state), h('p', text));
  return h('div.mgr-stats', stat(t('services.detail.local'), busy ? badge(t('shell.step.running'), 'info') : localBadge(s), local), stat(t('services.detail.space'), shareBadge(s), share), stat(t('services.detail.remote'), remoteBadge(s), remote));
}
function details(s) {
  const item = softwareOf(s), row = (label, value) => h('div', h('dt', label), h('dd', value)), failed = failedStep(s.check), busy = checking.has(s.id);
  const account = item.auth === 'none' ? t('services.detail.accountNone') : item.auth === 'account' ? s.username || t('services.detail.guest') : t(s.hasPassword ? 'services.detail.tokenSaved' : 'services.detail.tokenNone');
  return card(t('services.detail.connection'), null,
    h('dl.opx-dl.svc-dl', row(t('services.form.software'), softwareName(item)), row(t('services.detail.address'), serviceURL(s)), row(t('services.detail.account'), account), row(t('services.detail.purpose'), categoryNames(s)),
      s.domain && row(t('services.form.domain'), s.domain), s.type === 'sftp' && s.hostKey && row(t('services.detail.fingerprint'), h('span.opx-mono', s.hostKey)),
      s.sourceDescriptor?.localAccess && row(t('services.detail.lan'), s.sourceDescriptor.localAccess.endpoint)),
    failed && !busy && h('div.svc-banner', {data: {tone: 'error'}}, checkSteps(s.check), helpText(failed.code) && h('p', helpText(failed.code))),
    h('div.opx-actions', button(t(busy ? 'services.check.running' : 'services.check.again'), () => check(s.id), {variant: 'outline', disabled: busy || s.disabled}),
      s.shared && !s.disabled && bound() ? [linkButton(t('services.detail.prepareRemote'), '#/diagnosis/' + s.id, {variant: ''}), h('span.opx-small', t('services.detail.remoteHint'))] : linkButton(t('services.detail.diagnose'), '#/diagnosis/' + s.id)));
}
function assistant(s) {
  const tools = s.type === 'mcp', https = tools && toolsOpen(s), {text, plain} = relation(s);
  return card(t('services.detail.assistant'), null,
    h('div.opx-row', h('div', h('strong', t('services.column.ability')), h('p', t(tools ? https ? 'services.detail.toolsHttpsHint' : s.tools ? 'services.detail.toolsHint' : 'services.detail.toolsOpenHint' : 'services.tools.accountHint'))), h('div.opx-actions', toolBadge(s), tools && linkButton(t(https ? 'services.detail.toolsView' : 'services.detail.toolsEdit'), '#/services/' + s.id + '/tools', {size: 'sm'}))),
    h('div.opx-row.opx-divider', h('div', h('strong', t('services.relations')), h('p', text)), !plain && linkButton(t('services.detail.relationsOpen'), '#/relations', {size: 'sm'})));
}
function manage(s) {
  const update = (changes, text) => async () => { await write('services/update', serviceBody(service(s.id), changes)); notice(text, 'success'); };
  const toggle = s.disabled ? button(t('services.detail.enable'), update({disabled: false}, t('services.detail.enabled')), {variant: 'outline'}) : button(t('services.detail.disable'), async () => {
    if (await confirmDialog({title: t('services.detail.disableTitle', {name: s.name}), body: t('services.detail.disableBody'), confirm: t('services.detail.disable')})) await update({disabled: true}, t('services.detail.disabledDone'))();
  }, {variant: 'outline'});
  const share = s.shared ? button(t('services.detail.withdraw'), async () => {
    if (!await confirmDialog({title: t('services.detail.withdrawTitle', {name: s.name}), body: t('services.detail.withdrawBody'), confirm: t('services.detail.withdraw')})) return;
    await write('services/share', {id: s.id, shared: false});
    notice(t('services.detail.withdrawn'), 'success');
  }, {variant: 'outline'}) : linkButton(t('services.detail.share'), '#/services/' + s.id + '/share', {variant: s.disabled ? 'outline' : ''});
  const remove = button(t('services.detail.remove'), async () => {
    const related = services().filter(other => other.watchTargetId === s.id || other.downloadTargetId === s.id);
    if (!await confirmDialog({title: t('services.detail.removeTitle', {name: s.name}), body: t('services.detail.removeBody', {name: s.name}), warning: related.length ? t('services.detail.removeRelated', {name: names(related)}) : s.shared ? t('services.detail.removeShared') : '', confirm: t('services.detail.remove'), danger: true})) return;
    await write('services/remove', {id: s.id});
    goWith('#/services', t('services.detail.removed', {name: s.name}));
  }, {variant: 'destructive'});
  return h('section.card', h('section.opx-stack', h('div.opx-row', h('div', h('strong', t(s.disabled ? 'services.detail.isDisabled' : 'services.detail.isEnabled')), h('p', t(s.disabled ? 'services.detail.isDisabledHint' : 'services.detail.isEnabledHint'))), h('div.opx-actions', toggle, share)),
    h('div.opx-row.opx-divider', h('div', h('p', t('services.detail.removeHint', {name: s.name}))), remove)));
}
function purpose(s) {
  const boxes = ['search', 'download', 'watch', 'other'].map(id => ({id, ...checkbox(categoryName(id), (s.customCategories || []).includes(id))}));
  return h('section.card', h('header', h('h2', t('services.detail.purpose')), h('p', t('services.detail.purposeHint'))), h('section', h('form.opx-actions.svc-purpose', {onsubmit: act(async () => {
    await write('services/update', serviceBody(service(s.id), {categories: boxes.filter(box => box.input.checked).map(box => box.id)}));
    notice(t('services.detail.purposeSaved'), 'success');
  })}, boxes.map(box => box.node), button(t('services.detail.purposeSave'), null, {type: 'submit', variant: 'outline', size: 'sm'}))));
}

page('#/services/:id', {nav: 'services', title: 'nav.services', render({params, live}) {
  const id = params.id, first = service(id);
  if (!first) return missing();
  const part = fn => live(() => { const s = service(id); return s && fn(s); });
  return h('div.opx-stack.mgr-page.svc-page', part(s => pageHead(s.name, softwareName(softwareOf(s)) + ' · ' + serviceURL(s), linkButton(t('services.backToList'), '#/services'), linkButton(t('services.edit'), '#/services/' + id + '/edit', {variant: ''}))),
    part(statusCards), part(details), part(assistant), purpose(first), part(manage));
}});
