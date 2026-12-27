// Installing services: what is available, one confirmation, and the progress.
import {act, badge, button, card, codeText, field, go, h, linkButton, page, pageHead, store, t} from './core.js';
import {goWith, softwareById, softwareMark} from './catalog.js';
import {advice, change, connectButton, entryOf, follow, inside, job, kindName, managed, managedById, openButton, phaseBadge, problemText, tabs, working} from './managed.js';

const mark = id => softwareMark(softwareById(id));
const megabytes = bytes => Math.max(1, Math.round(bytes / 1e6)) + ' MB';
const active = id => job()?.active && job().items.some(item => item.id === id && ['waiting', 'installing'].includes(item.state));
const points = keys => h('ul.ins-points', keys.filter(Boolean).map(key => h('li', Array.isArray(key) ? t(...key) : t(key))));
const bundle = () => managed().bundle.map(managedById).filter(Boolean);

/* ---- Discover ---- */
function serviceCard(item) {
  const about = h('p', t('install.software.' + item.id));
  const head = chip => h('div.ins-head', h('div.svc-name', mark(item.id), h('h3', item.name)), chip);
  const box = (chip, ...rest) => h('section.ins-card', head(chip), about, rest);
  if (item.installed) return box(phaseBadge(item), h('div.opx-actions', entryOf(item.id) && linkButton(t('install.manageIt'), '#/services/' + entryOf(item.id).id)));
  if (active(item.id)) return box(badge(t('install.state.installing'), 'warning'), h('div.opx-actions', linkButton(t('install.progress'), '#/services/installing')));
  if (item.problem) return box(badge(t('install.unavailable')), h('p', problemText(item.problem, item.missing)), advice(item.problem, item.missing) && h('p', advice(item.problem, item.missing)), h('div.opx-actions', connectButton({size: 'sm'})));
  return box(badge(t(item.kept ? 'install.kept' : 'install.available'), item.kept ? 'info' : 'success'), h('div.opx-actions', linkButton(t('install.install'), '#/services/install/' + item.id, {variant: ''})));
}
function bundleCard() {
  const items = bundle(), left = items.filter(item => !item.installed && !item.problem);
  const running = job()?.active;
  if (!left.length && !running) return null;
  return h('section.card', h('header', h('h2', t('install.bundle.name')), h('p', t('install.bundle.about'))), h('section.opx-stack',
    h('div.ins-chips', items.map(item => badge(item.name, item.installed ? 'success' : 'secondary'))),
    h('div.opx-actions.ins-main', running ? linkButton(t('install.progress'), '#/services/installing', {variant: ''}) : linkButton(t('install.bundle.start'), '#/services/install/bundle', {variant: ''}))));
}

page('#/services/install', {nav: 'services', title: 'nav.services', render({live, cleanup}) {
  follow(cleanup, () => job()?.active || managed().services.some(working));
  return h('div.opx-stack.mgr-page', pageHead(t('nav.services'), t('install.hint')), tabs('discover'), live(bundleCard),
    h('h2.ins-title', t('install.single')),
    live(() => h('div.ins-grid', managed().services.map(serviceCard),
      h('section.ins-card', h('div.ins-head', h('div.svc-name', mark('plex'), h('h3', 'Plex / Emby')), badge(t('install.externalOnly'))), h('p', t('install.plexAbout')), h('div.opx-actions', linkButton(t('install.options'), '#/services/discover'))))),
    h('section.mgr-callout', h('div.opx-grow', h('h2', t('install.existing')), h('p', t('install.existingHint'))), connectButton()));
}});

/* ---- One confirmation ---- */
function folderField(label, value, hint) {
  const item = field(label, {value, hint, required: true, spellcheck: false, autocomplete: 'off', maxLength: 1024});
  item.node.classList.add('ins-folder');
  return item;
}
const locale = () => opxI18n.locale().startsWith('zh') ? 'zh-CN' : 'en';
async function install(items, isBundle, folder) {
  await change('install', {items, bundle: isBundle, folder, locale: locale()});
  go('#/services/installing');
}

page('#/services/install/bundle', {nav: 'services', title: 'install.bundle.title', render() {
  const items = bundle(), wanted = items.filter(item => !item.installed && !item.problem), blocked = items.filter(item => !item.installed && item.problem);
  if (job()?.active) { queueMicrotask(() => go('#/services/installing', true)); return h('p'); }
  if (!wanted.length && !blocked.length) { queueMicrotask(() => go('#/services?tab=installed', true)); return h('p'); }
  const library = items.find(item => item.id === 'jellyfin');
  const folder = folderField(t('install.bundle.folder'), library?.installed ? library.folder : managed().mediaFolder, t('install.bundle.folderHint'));
  const row = (item, chip, text) => h('div.opx-row.ins-row', h('div.svc-name', mark(item.id), h('div', h('strong', item.name), h('p', text))), chip);
  return h('div.opx-stack.mgr-page', pageHead(t('install.bundle.title'), t('install.bundle.hint')),
    h('form.opx-stack', {onsubmit: act(() => install(wanted.map(item => item.id), true, folder.input.value))},
      card(t('install.plan'), t('install.planHint'),
        h('div.opx-list', items.map(item => item.installed ? row(item, badge(t('install.state.ready'), 'success'), kindName(item)) : item.problem ? row(item, badge(t('install.skipped')), problemText(item.problem, item.missing))
          : row(item, badge(t('install.install'), 'info'), t('install.planRow', {kind: kindName(item), size: megabytes(item.size)})))),
        folder.node,
        points(['install.point.auto', 'install.point.local', 'install.point.noDocker']),
        blocked.length > 0 && h('p.svc-note', t('install.bundle.blocked', {names: blocked.map(item => item.name).join(', ')})),
        h('div.opx-actions.ins-main', button(t('install.bundle.confirm', {n: wanted.length}), null, {type: 'submit', disabled: !wanted.length}), linkButton(t('install.back'), '#/services/install')))));
}});

page('#/services/install/:id', {nav: 'services', title: 'install.title', render({params}) {
  const item = managedById(params.id);
  if (!item || item.installed || active(item.id)) { queueMicrotask(() => go(active(params.id) ? '#/services/installing' : '#/services/install', true)); return h('p'); }
  if (item.problem) return h('div.opx-stack.mgr-page', pageHead(t('install.one.title', {name: item.name})), noPackage(item));
  const folder = item.folder && folderField(t('install.folder.' + item.kind), item.folder, t('install.folderHint'));
  return h('div.opx-stack.mgr-page', pageHead(t('install.one.title', {name: item.name}), t('install.one.hint')),
    h('form', {onsubmit: act(() => install([item.id], false, folder ? folder.input.value : ''))},
      card(t('install.one.ready'), t('install.one.version', {version: item.latest, size: megabytes(item.size)}),
        h('div', badge(t('install.one.compatible'), 'success')), folder && folder.node,
        points([item.kept && 'install.point.kept', 'install.point.noDocker', 'install.point.auto', item.kind === 'download' && 'install.point.library', item.id === 'prowlarr' && 'install.point.indexers']),
        h('div.opx-actions.ins-main', button(t('install.install'), null, {type: 'submit'}), linkButton(t('shell.cancel'), '#/services/install')))));
}});

function noPackage(item) {
  return h('section.card', h('header', h('h2', t('install.noPackage')), h('p', problemText(item.problem, item.missing))), h('section.opx-stack',
    h('p.opx-small', advice(item.problem, item.missing) || t('install.noPackageHint')), h('div.opx-actions', connectButton(), linkButton(t('install.back'), '#/services/install'))));
}

/* ---- Progress and result ---- */
const steps = ['check', 'download', 'configure', 'start', 'register'];
const itemBadge = item => badge(t('install.state.' + item.state), {ready: 'success', failed: 'destructive', installing: 'warning'}[item.state] || 'secondary');
const share = item => item.state === 'installing' ? (item.step === 'download' && item.total ? .1 + .6 * item.loaded / item.total : {check: .02, download: .1, configure: .75, start: .8, register: .95}[item.step] || 0) : item.state === 'waiting' ? 0 : 1;
function stepText(item) {
  const name = t('install.step.' + (item.step || 'check'));
  return item.step === 'download' && item.total ? name + ' · ' + megabytes(item.loaded) + ' / ' + megabytes(item.total) : name;
}
function progressBar(items) {
  const bar = h('progress.svc-progress', {'aria-label': t('install.running')});
  bar.max = 100;
  bar.value = Math.round(100 * items.reduce((sum, item) => sum + share(item), 0) / items.length);
  // The node is compared as text, and value is not part of it.
  bar.setAttribute('value', bar.value);
  return bar;
}
function progressCard(current) {
  const ready = current.items.filter(item => item.state === 'ready').length;
  if (current.items.length === 1) {
    const [item] = current.items, at = steps.indexOf(item.step);
    return h('section.card', h('header', h('h2', t('install.running'))), h('section.opx-stack', progressBar(current.items), h('ol.ins-steps', steps.map((step, i) => {
      const state = i < at ? 'done' : i === at ? 'running' : 'open';
      return h('li', {data: {state}}, h('span.ins-dot'), h('span', state === 'running' ? stepText(item) : t('install.step.' + step)), state !== 'open' && badge(t('install.stepState.' + state), state === 'done' ? 'success' : 'warning'));
    }))));
  }
  return h('section.card', h('header', h('h2', {role: 'status'}, t('install.count', {ready, total: current.items.length}))), h('section.opx-stack', progressBar(current.items),
    h('div.opx-list', current.items.map(item => h('div.opx-row.ins-row', h('div.svc-name', mark(item.id), h('div', h('strong', managedById(item.id).name), h('p', item.state === 'installing' ? stepText(item) : t('install.stepsAll')))), itemBadge(item))))));
}
function readyCard(list) {
  const name = id => managedById(id).name, has = id => managedById(id)?.installed;
  const relations = [has('prowlarr') && has('qbittorrent') && ['install.relation.search', {from: name('prowlarr'), to: name('qbittorrent')}],
    ...managed().services.filter(item => item.installed && item.kind === 'download' && has('jellyfin') && inside(item.folder, managedById('jellyfin').folder)).map(item => ['install.relation.library', {from: item.name, to: name('jellyfin')}])].filter(Boolean);
  return h('section.card', h('header', h('h2', t(job().items.some(item => item.state === 'failed') ? 'install.done.others' : 'install.done.healthy')), h('p', t('install.done.nothing'))), h('section.opx-stack',
    h('div.opx-list', list.map(({id}) => {
      const item = managedById(id), entry = entryOf(id);
      return h('div.opx-row.ins-row', h('div.svc-name', mark(id), h('div', h('strong', item.name), h('p', item.folder || kindName(item)))), h('div.opx-actions', phaseBadge(item), openButton(item), entry && linkButton(t('install.manageIt'), '#/services/' + entry.id)));
    })),
    relations.length > 0 && [h('h3', t('install.relation.title')), points(relations)],
    list.some(item => item.id === 'prowlarr') && h('p.svc-note', {data: {tone: 'warning'}}, t('install.point.indexers')),
    h('p.opx-small', t('install.done.private')),
    h('div.opx-actions.ins-main', linkButton(t('install.done.view'), '#/services?tab=installed', {variant: ''}), store.platform.bound ? linkButton(t('install.done.access'), '#/services/access') : linkButton(t('install.done.bind'), '#/setup/space'))));
}
function failedCard(item) {
  const name = managedById(item.id).name, help = advice(item.code, item.detail);
  return h('section.card', h('header', h('h2', t('install.failed.title', {name}))), h('section.opx-stack',
    h('div', badge(codeText(item.code), 'destructive')), item.detail && h('p.opx-small', item.detail), help && h('p', help),
    points(['install.failed.others', 'install.failed.kept', 'install.failed.retry']),
    h('div.opx-actions.ins-main', button(t('install.failed.again'), () => change('retry', {id: item.id})), linkButton(t('install.failed.logs'), '#/services/logs/' + item.id), button(t('install.failed.skip', {name}), async () => {
      await change('skip', {id: item.id});
      if (!job()?.items.some(other => other.state === 'ready')) go('#/services/install');
    }, {variant: 'outline'}), connectButton({variant: 'ghost'}))));
}

page('#/services/installing', {nav: 'services', title: 'install.title', render({live, cleanup}) {
  const leave = () => { queueMicrotask(() => go('#/services/install', true)); return h('p'); };
  if (!job()) return leave();
  follow(cleanup, () => job()?.active || managed().services.some(working));
  const of = state => (job()?.items || []).filter(item => item.state === state);
  return h('div.opx-stack.mgr-page', live(() => {
    if (!job()) return leave();
    const only = job().items.length === 1 && managedById(job().items[0].id).name, failed = of('failed').length, ready = of('ready').length;
    if (job().active) return pageHead(only ? t('install.running_one', {name: only}) : t('install.running'), t('install.leave'));
    if (failed) return pageHead(t('install.failed.page'), t('install.failed.pageHint'));
    if (!ready) return pageHead(t('install.cancelled'), t('install.cancelledHint'));
    return pageHead(only ? t('install.done.one', {name: only}) : t('install.done.title'), t('install.done.hint'));
  }), live(() => job()?.active ? progressCard(job()) : null),
  live(() => job()?.active ? h('div.opx-actions.ins-main', linkButton(t('install.done.view'), '#/services?tab=installed'), button(t(of('ready').length ? 'install.cancelRest' : 'install.cancel'), async () => {
    await change('cancel');
    if (!of('ready').length) goWith('#/services/install', t('install.cancelled'));
  }, {variant: 'outline'})) : null),
  live(() => of('failed').map(failedCard)),
  live(() => job() && !job().active && of('ready').length ? readyCard(of('ready')) : null),
  live(() => job() && !job().active && !of('ready').length && !of('failed').length ? h('div.opx-actions', linkButton(t('install.back'), '#/services/install')) : null));
}});
