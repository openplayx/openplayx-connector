// Service relations: search -> download (known only to this Connector) and
// download -> watch folder (published to the App), with its verification.
import {act, api, badge, button, card, codeText, field, go, h, icon, linkButton, notice, page, pageHead, service, services, setPlatform, stepRow, store, t, timeAgo, write} from './core.js';
import {goWith, has as serves, isFiles, serviceBody} from './catalog.js';
import {playsIn} from './managed.js';

const has = (s, category) => s.type === 'mcp' && serves(s, category);
const searches = () => services().filter(s => has(s, 'search'));
// A mapped service stays visible even when it is not identified at the moment.
const downloads = () => services().filter(s => has(s, 'download') || s.type === 'mcp' && s.watchTargetId);
const shares = () => services().filter(s => isFiles(s.type));

const known = code => opxI18n.has('relations.codes.' + code) ? t('relations.codes.' + code) : codeText(code);
// Shows the relation codes, which are not among the shared texts.
async function told(promise) {
  try { return await promise; } catch (error) {
    if (opxI18n.has('relations.codes.' + error.code)) error.message = known(error.code);
    throw error;
  }
}
function bytes(value) {
  const units = ['byte', 'kilobyte', 'megabyte', 'gigabyte', 'terabyte'];
  let unit = 0, size = value;
  while (size >= 1024 && unit < units.length - 1) { size /= 1024; unit++; }
  return new Intl.NumberFormat(opxI18n.locale(), {style: 'unit', unit: units[unit], unitDisplay: 'short', maximumFractionDigits: size < 10 && unit ? 2 : 1}).format(size);
}
// Files saved inside the folder of an installed media library need no mapping.
const library = d => service(d.watchTargetId) ? null : playsIn(d);
const watchOf = d => service(d.watchTargetId) || playsIn(d);
const place = d => (service(d.watchTargetId)?.name || '') + ' / ' + d.watchPath;

/* ---- Flow ---- */
function shareText(s) {
  if (s.disabled) return t('state.disabled');
  if (!s.shared) return t('state.localOnly');
  return t(!store.platform.bound ? 'state.waitingBind' : s.synced ? 'state.shared' : 'state.syncing');
}
const box = (role, list, empty) => h('div.rel-box', {data: list.length ? {} : {empty: ''}},
  list.length ? list.map(s => h('div.rel-service', h('a', {href: '#/services/' + encodeURIComponent(s.id)}, s.name), h('p', role + ' · ' + shareText(s)))) : h('div.rel-service', h('strong', empty), h('p', role)));
function flow(d) {
  const watch = watchOf(d);
  const arrow = () => h('span.rel-arrow', icon('arrow'));
  return h('div.rel-flow',
    box(t('relations.role.search'), searches().filter(s => s.downloadTargetId === d.id), t('relations.none.search')), arrow(),
    box(t('relations.role.download'), [d]), arrow(),
    box(t('relations.role.watch'), watch ? [watch] : [], t('relations.none.watch')));
}

/* ---- State of one download service ---- */
function searchStep(d) {
  const names = searches().filter(s => s.downloadTargetId === d.id).map(s => s.name);
  return names.length ? stepRow({title: t('relations.step.search'), detail: t('relations.step.searchSaved', {name: names.join(', ')}), state: 'passed', label: t('relations.label.linked')})
    : stepRow({title: t('relations.step.search'), detail: t('relations.step.searchMissing'), state: 'pending', label: t('relations.label.missing')});
}
function mappingStep(d) {
  const m = d.mapping, title = t('relations.step.mapping');
  if (library(d)) return stepRow({title, detail: t('relations.step.mappingLibrary', {name: library(d).name}), state: 'passed', label: t('relations.label.linked')});
  if (!service(d.watchTargetId)) return stepRow({title, detail: t('relations.step.mappingMissing'), state: 'pending', label: t('relations.label.missing')});
  if (!m) return stepRow({title, detail: t('relations.step.mappingUnchecked', {place: place(d)}), state: 'pending', label: t('relations.label.unchecked')});
  if (m.state === 'passed') return stepRow({title, detail: t('relations.step.mappingPassed', {place: place(d), file: m.sample, when: timeAgo(m.at)}), state: 'passed'});
  return stepRow({title, detail: place(d) + ' · ' + reason(d, m), state: m.state, label: m.state === 'pending' ? t('relations.label.unchecked') : undefined});
}
function shareStep(d) {
  const watch = watchOf(d), all = [d, watch].filter(Boolean);
  const local = all.filter(s => !s.shared || s.disabled);
  const ready = store.platform.bound && all.every(s => s.shared && !s.disabled && s.synced);
  const detail = local.length ? t('relations.step.shareMissing', {name: local.map(s => s.name).join(', ')}) : ready ? t('relations.step.sharePassed') : t('relations.step.shareWaiting');
  return stepRow({title: t('relations.step.share'), detail, state: ready ? 'passed' : 'pending', label: ready ? t('state.shared') : local.length ? t('state.notShared') : t(store.platform.bound ? 'state.syncing' : 'state.waitingBind')});
}
function remoteStep(d) {
  const watch = watchOf(d), seen = watch?.remote;
  return stepRow({title: t('relations.step.remote'), detail: seen ? t('relations.step.remotePassed', {name: watch.name, when: timeAgo(seen.at)}) : t('relations.step.remoteWaiting'), state: seen ? 'passed' : 'pending'});
}
// Whose connection failed, and what is wrong.
function reason(d, m) {
  const s = m.side === 'download' ? d : m.side === 'watch' ? service(d.watchTargetId) : null;
  const own = ['file_not_found', 'size_differs', 'not_found', 'verify_unsupported'].includes(m.code);
  return s && !own ? t('relations.at', {name: s.name, text: known(m.code)}) : known(m.code);
}

/* ---- Overview ---- */
page('#/relations', {nav: 'services', title: 'relations.title', render(ctx) {
  const chain = d => h('section.card', {'aria-label': d.name}, h('section.opx-stack', flow(d), h('div', searchStep(d), mappingStep(d), shareStep(d), remoteStep(d)), h('div.opx-actions.end',
    searches().length ? linkButton(t('relations.editSearch'), '#/relations/search/' + encodeURIComponent((searches().find(s => s.downloadTargetId === d.id) || searches().find(s => !s.downloadTargetId && s.id !== d.id) || searches()[0]).id) + '?download=' + encodeURIComponent(d.id)) : null,
    service(d.watchTargetId) ? linkButton(t('relations.editMapping'), '#/relations/mapping/' + encodeURIComponent(d.id)) : null,
    service(d.watchTargetId) ? linkButton(t('relations.verify'), '#/relations/result/' + encodeURIComponent(d.id) + '?verify=1', {variant: ''}) : linkButton(t('relations.addMapping'), '#/relations/mapping/' + encodeURIComponent(d.id), {variant: library(d) ? 'outline' : ''}))));
  const add = (title, hint) => h('div.mgr-callout', h('div', h('h2', title), h('p', hint)), linkButton(t('relations.addService'), '#/services/add', {variant: ''}));
  return h('div.opx-stack.mgr-page', pageHead(t('relations.title'), t('relations.hint'), linkButton(t('relations.backServices'), '#/services')), ctx.live(() => {
    const open = searches().filter(s => !s.downloadTargetId && !has(s, 'download'));
    return [
      downloads().map(chain),
      !downloads().length && add(t('relations.empty.download'), t('relations.empty.downloadHint')),
      !shares().length && downloads().some(d => !watchOf(d)) && add(t('relations.empty.watch'), t('relations.empty.watchHint')),
      open.length > 0 && downloads().length > 0 && card(t('relations.open.title'), t('relations.open.hint'), h('div.opx-list', open.map(s => h('div.opx-row', h('div', h('strong', s.name), h('p', t('relations.role.search') + ' · ' + shareText(s))),
        linkButton(t('relations.open.link'), '#/relations/search/' + encodeURIComponent(s.id), {size: 'sm'})))))]
      .filter(Boolean);
  }));
}});

const gone = () => h('div.opx-stack.mgr-page', pageHead(t('relations.gone.title'), t('relations.gone.hint')), h('div.opx-actions', linkButton(t('relations.back'), '#/relations')));

/* ---- Search -> download ---- */
page('#/relations/search/:id', {nav: 'services', title: 'relations.search.title', render(ctx) {
  const current = service(ctx.params.id);
  if (!current || !has(current, 'search')) return gone();
  const from = field(t('relations.search.from'), {options: searches().map(s => [s.id, s.name]), value: current.id});
  const targets = downloads().filter(s => has(s, 'download') && s.id !== current.id), wanted = ctx.query.get('download');
  const to = field(t('relations.search.to'), {options: [['', t('relations.search.noDownload')], ...targets.map(s => [s.id, s.name])], value: targets.some(s => s.id === wanted) ? wanted : current.downloadTargetId || (targets.length === 1 ? targets[0].id : '')});
  from.input.addEventListener('change', () => go('#/relations/search/' + encodeURIComponent(from.input.value) + (to.input.value ? '?download=' + encodeURIComponent(to.input.value) : ''), true));
  const submit = button('', null, {type: 'submit'});
  const label = () => { submit.textContent = t(to.input.value ? 'relations.search.saveNext' : 'relations.save'); };
  to.input.addEventListener('change', label);
  label();
  const save = async () => {
    const id = to.input.value;
    await told(write('relations/search', {id: current.id, downloadId: id}));
    goWith(id ? '#/relations/mapping/' + encodeURIComponent(id) : '#/relations', t(id ? 'relations.search.saved' : 'relations.search.removed', {name: current.name}));
  };
  return h('form.opx-stack.mgr-page', {onsubmit: act(save)}, pageHead(t('relations.search.title'), t('relations.search.hint')),
    card(t('relations.search.pair'), '', h('div.opx-grid', from.node, to.node),
      !targets.length && h('p.opx-small', t('relations.empty.downloadHint'), ' ', h('a.opx-link', {href: '#/services/add'}, t('relations.addService'))),
      h('div.rel-note', h('strong', t('relations.search.localTitle')), h('p', t('relations.search.local')))),
    card(t('relations.search.next'), t('relations.search.nextHint')),
    h('div.rel-footer', linkButton(t('relations.back'), '#/relations'), submit));
}});

/* ---- Download -> watch ---- */
page('#/relations/mapping/:id', {nav: 'services', title: 'relations.mapping.title', render(ctx) {
  const d = service(ctx.params.id);
  if (!d || !downloads().includes(d)) return gone();
  const options = shares();
  if (!options.length) return h('div.opx-stack.mgr-page', pageHead(t('relations.mapping.title'), t('relations.mapping.hint')),
    h('div.mgr-callout', h('div', h('h2', t('relations.empty.watch')), h('p', t('relations.empty.watchHint'))), linkButton(t('relations.addService'), '#/services/add', {variant: ''})),
    h('div.opx-actions', linkButton(t('relations.back'), '#/relations')));
  const watch = field(t('relations.mapping.watch'), {options: [...(options.length > 1 && !service(d.watchTargetId) ? [['', t('relations.mapping.choose')]] : []), ...options.map(s => [s.id, s.name + ' · ' + s.type.toUpperCase()])], value: service(d.watchTargetId) ? d.watchTargetId : options.length === 1 ? options[0].id : ''});
  const folder = field(t('relations.mapping.folder'), {value: d.watchPath || '', autocomplete: 'off', spellcheck: false, maxLength: 1024, hint: ' '});
  const hint = folder.node.querySelector('p');
  hint.id = folder.input.id + 'h';
  folder.input.setAttribute('aria-describedby', hint.id);
  const holder = h('div');
  const open = button(t('relations.mapping.browse'), async () => {
    if (holder.firstChild) return close();
    if (!required()) return;
    const start = folder.input.value;
    holder.append(browser(service(watch.input.value), start, value => { folder.input.value = value; close(); }, close));
    open.setAttribute('aria-expanded', 'true');
  }, {variant: 'outline', iconName: 'folder'});
  open.setAttribute('aria-expanded', 'false');
  function close() {
    holder.replaceChildren();
    open.setAttribute('aria-expanded', 'false');
    // act() still has the button disabled when it closes the list itself.
    setTimeout(() => open.focus());
  }
  function required() {
    if (watch.input.value) return true;
    notice(t('relations.mapping.chooseFirst'), 'warning');
    watch.input.focus();
    return false;
  }
  const explain = () => { hint.textContent = t(service(watch.input.value)?.type === 'smb' ? 'relations.mapping.folderSMB' : 'relations.mapping.folderHint'); };
  watch.input.addEventListener('change', () => { notice(''); folder.input.value = watch.input.value === d.watchTargetId ? d.watchPath : ''; holder.replaceChildren(); open.setAttribute('aria-expanded', 'false'); explain(); });
  explain();
  const save = async () => {
    if (!required()) return;
    const value = folder.input.value.trim().replace(/^[/\\]+|[/\\]+$/g, '');
    if (!value && service(watch.input.value)?.type === 'smb') { notice(t('relations.mapping.shareFirst'), 'warning'); return folder.input.focus(); }
    const now = service(d.id);
    // Saving the same folder again would only discard nothing and sync once more.
    if (!now || now.watchTargetId !== watch.input.value || now.watchPath !== value) await told(write('relations/mapping', {id: d.id, watchTargetId: watch.input.value, watchPath: value}));
    go('#/relations/result/' + encodeURIComponent(d.id) + '?verify=1');
  };
  const remove = async () => {
    await told(write('relations/mapping', {id: d.id, watchTargetId: '', watchPath: ''}));
    goWith('#/relations', t('relations.mapping.removed', {name: d.name}));
  };
  return h('form.opx-stack.mgr-page', {onsubmit: act(save)}, pageHead(t('relations.mapping.title'), t('relations.mapping.hint')),
    h('section.card', h('section.opx-stack', h('div.opx-grid.rel-sides',
      h('div.opx-stack', h('h2', t('relations.mapping.downloadSide')), h('div', h('span.rel-label', t('relations.role.download')), h('p.rel-value', d.name)), h('div', h('span.rel-label', t('relations.mapping.downloadFolder')), h('p.opx-small', t('relations.mapping.downloadFolderHint', {name: d.name})))),
      h('div.opx-stack', h('h2', t('relations.mapping.watchSide')), watch.node, folder.node, h('div', open))), holder)),
    card(t('relations.mapping.how'), t('relations.mapping.howHint')),
    h('div.rel-footer', h('div.opx-actions', linkButton(t('relations.back'), '#/relations'), service(d.watchTargetId) ? button(t('relations.mapping.remove'), remove, {variant: 'ghost', tone: 'danger'}) : null), button(t('relations.mapping.save'), null, {type: 'submit'})));
}});

// Folder list of a file service. Reads names only, never file contents.
function browser(s, start, choose, close) {
  const smb = s.type === 'smb';
  const root = h('section.rel-browser', {'aria-label': t('relations.browse.title', {name: s.name})});
  let path = '/', turn = 0;
  const clean = value => '/' + value.split(/[/\\]+/).filter(Boolean).join('/');
  const join = (base, name) => (base === '/' ? '' : base) + '/' + name;
  const parent = value => value.replace(/\/[^/]*$/, '') || '/';
  const crumbs = () => {
    const parts = path.split('/').filter(Boolean), last = parts.length - 1;
    const crumb = (text, target, current) => h('li', h('button.btn', {type: 'button', data: {variant: 'ghost', size: 'sm'}, 'aria-current': current ? 'location' : null, onclick: () => load(target)}, text));
    return h('nav.rel-crumbs', {'aria-label': t('relations.browse.path')}, h('ol', crumb(s.name, '/', last < 0), parts.map((part, i) => crumb(part, '/' + parts.slice(0, i + 1).join('/'), i === last))));
  };
  const show = (body, ready, focus) => {
    root.setAttribute('aria-busy', String(!body));
    root.replaceChildren(crumbs(), h('div.rel-files', body || h('p.opx-small', {role: 'status'}, t('relations.browse.loading'))),
      h('div.rel-footer', button(t('shell.cancel'), close, {variant: 'outline', size: 'sm'}), button(t('relations.browse.choose'), () => choose(path.slice(1)), {size: 'sm', disabled: !ready || smb && path === '/'})));
    // The list is new: keep keyboard users inside it.
    if (focus) (root.querySelector('.rel-files button') || root.querySelector('[aria-current]'))?.focus({preventScroll: true});
  };
  const problem = text => [h('p.opx-error', {role: 'alert'}, text), h('div.opx-actions', button(t('relations.browse.retry'), () => load(path), {variant: 'outline', size: 'sm'}), path !== '/' && button(t('relations.browse.up'), () => load(parent(path)), {variant: 'outline', size: 'sm'}))];
  const confirmKey = reply => {
    const changed = reply.code === 'host_key_changed';
    return [h('strong', t(changed ? 'relations.browse.keyChanged' : 'relations.browse.keyNew')), h('p.opx-small', t(changed ? 'relations.browse.keyChangedHint' : 'relations.browse.keyNewHint')), h('p.opx-pre', reply.hostKey),
      h('div.opx-actions', button(t('relations.browse.keyTrust'), async () => {
        const fresh = service(s.id);
        if (!fresh) return close();
        await told(write('services/update', serviceBody(fresh, {hostKey: reply.hostKey})));
        load(path);
      }, {size: 'sm', ...(changed ? {variant: 'destructive'} : {})}))];
  };
  async function load(target, focus = true) {
    const mine = ++turn;
    path = target;
    show(null, false, focus);
    let reply;
    try { reply = await told(api('platform/files', {id: s.id, path})); } catch (error) {
      if (mine === turn && root.isConnected) show(problem(error.code === 'access_denied' ? t('relations.browse.denied') : error.code === 'not_found' ? t('relations.browse.missing') : error.message), false, focus);
      return;
    }
    if (mine !== turn || !root.isConnected) return;
    if (reply.code) return show(confirmKey(reply), false, focus);
    path = reply.path;
    const folders = reply.entries.filter(entry => entry.dir), files = reply.entries.filter(entry => !entry.dir);
    show([
      path !== '/' && h('button.rel-entry.rel-up', {type: 'button', onclick: () => load(parent(path))}, icon('chev'), h('span', t('relations.browse.up'))),
      folders.map(entry => h('button.rel-entry', {type: 'button', onclick: () => load(join(path, entry.name))}, icon('folder'), h('span', entry.name))),
      files.map(entry => h('div.rel-entry', h('span', entry.name), h('small', bytes(entry.bytes)))),
      !reply.entries.length && h('p.opx-small', t('relations.browse.empty')),
      reply.truncated && h('p.opx-small', t('relations.browse.truncated', {count: reply.entries.length})),
    ], true, focus);
  }
  setTimeout(() => load(clean(start)));
  show(null, false, false);
  return root;
}

/* ---- Result ---- */
page('#/relations/result/:id', {nav: 'services', title: 'relations.result.title', render(ctx) {
  const id = ctx.params.id;
  const usable = () => { const d = service(id); return d && service(d.watchTargetId) ? d : null; };
  if (!usable()) return gone();
  let running = false, fault = '', active = true;
  ctx.cleanup(() => { active = false; });
  const redraw = () => { if (active && store.platform) setPlatform(store.platform); };
  const verify = async () => {
    if (running) return;
    running = true; fault = '';
    redraw();
    try {
      const {mapping} = await told(api('platform/relations/verify', {id}));
      const d = service(id);
      if (d) d.mapping = mapping;
    } catch (error) { fault = error.message; }
    running = false;
    redraw();
  };
  if (ctx.query.get('verify')) {
    // Reloading or coming back must not start the check again.
    history.replaceState(null, '', '#/relations/result/' + encodeURIComponent(id));
    setTimeout(verify);
  }
  return h('div.opx-stack.mgr-page', pageHead(t('relations.result.title'), t('relations.result.hint')), ctx.live(() => {
    const d = usable();
    if (!d) return h('p.opx-small', t('relations.gone.hint'));
    const m = d.mapping, state = running ? 'running' : fault ? 'failed' : m ? m.state : 'waiting';
    return [
      h('section.card', h('section', flow(d))),
      h('section.card', h('section.opx-stack', h('div.rel-outcome', {role: 'status', data: {state}}, outcome(d, state, m, fault)),
        h('div', searchStep(d), shareStep(d), remoteStep(d)))),
      h('div.rel-footer', h('div.opx-actions', linkButton(t('relations.back'), '#/relations'), linkButton(t('relations.editMapping'), '#/relations/mapping/' + encodeURIComponent(id))),
        h('button.btn', {type: 'button', disabled: running, onclick: verify, ...(state === 'passed' && {data: {variant: 'outline'}})}, t(running ? 'relations.result.running' : m || fault ? 'relations.result.again' : 'relations.verify')))];
  }));
}});
function outcome(d, state, m, fault) {
  const kinds = {passed: 'success', failed: 'destructive', pending: 'warning', running: 'info', waiting: 'secondary'};
  const label = state === 'pending' || state === 'waiting' ? t('relations.label.unchecked') : t('shell.step.' + state);
  const result = !fault && ['passed', 'failed', 'pending'].includes(state) ? m : null;
  const account = result && !['no_sample', 'verify_unsupported', 'file_not_found', 'size_differs', 'not_found'].includes(result.code) && result.code;
  const title = {passed: 'relations.result.passed', failed: fault || account ? 'relations.result.incomplete' : 'relations.result.failed', pending: 'relations.result.pending', running: 'relations.result.checking', waiting: 'relations.result.waiting'}[state];
  const key = result && 'relations.repair.' + (result.code === 'access_denied' && result.side === 'download' ? 'auth_failed' : result.code);
  return [h('div.rel-outcome-head', badge(label, kinds[state]), h('h2', t(title))),
    h('p', place(d)),
    state === 'running' && h('p.opx-small', t('relations.result.checkingHint')),
    fault && h('p.opx-error', fault),
    result?.code && h('p.' + (state === 'failed' ? 'opx-error' : 'opx-small'), reason(d, result)),
    result?.sample && h('dl.opx-dl.compact', h('dt', t('relations.result.sample')), h('dd', result.sample), h('dt', t('relations.result.downloadBytes')), h('dd', bytes(result.downloadBytes)),
      ['passed', 'failed'].includes(state) && result.watchBytes > 0 && [h('dt', t('relations.result.watchBytes')), h('dd', bytes(result.watchBytes) + (state === 'failed' && bytes(result.watchBytes) === bytes(result.downloadBytes) ? ' (' + (result.watchBytes - result.downloadBytes) + ' B)' : ''))]),
    result && state !== 'passed' && h('p.opx-small', opxI18n.has(key) ? t(key, {name: d.name}) : t('relations.repair.other')),
    account && h('div', linkButton(t('relations.result.openService'), '#/services/' + encodeURIComponent(result.side === 'download' ? d.id : d.watchTargetId) + '/edit', {size: 'sm'})),
    result?.at && h('p.opx-small', t('relations.result.at', {when: timeAgo(result.at)}))];
}
