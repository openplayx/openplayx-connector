// Finding, adding and sharing services.
import {act, api, badge, button, card, field, go, h, icon, linkButton, notice, page, pageHead, refresh, service, store, t, write} from './core.js';
import {bound, catalog, categoryName, failedStep, goWith, helpText, infoNote, isFiles, serviceURL, softwareById, softwareMark, softwareName, softwareOf, warningNote} from './catalog.js';
import {discoveryList, pickHref} from './discovery-list.js';
import {checkSteps, serviceForm, shareConsent} from './service-form.js';
import {missing, toolPicker} from './service-tools.js';
import {tabs} from './managed.js';

page('#/services/discover', {nav: 'services', title: 'install.external.title', render({cleanup}) {
  return h('div.opx-stack.mgr-page', pageHead(t('install.external.title'), t('install.external.hint'), linkButton(t('services.discover.manual'), '#/services/add')), tabs('external'),
    discoveryList({cleanup, onPick: pick => go(pickHref(pick))}));
}});

page('#/services/add', {nav: 'services', title: 'services.add', render() {
  const search = field(t('services.catalog.find'), {type: 'search', placeholder: t('services.catalog.placeholder'), autocomplete: 'off'});
  const sections = ['search', 'download', 'watch', 'other'].map(category => {
    const tiles = catalog.filter(item => item.category === category).map(item => ({text: (softwareName(item) + ' ' + item.id).toLowerCase(),
      node: h('a.svc-tile', {href: '#/services/add/' + item.id}, softwareMark(item), h('span', h('strong', softwareName(item)), h('small', t('services.catalog.about.' + item.id))), icon('arrow'))}));
    return {tiles, node: h('section.opx-stack', h('h2.svc-heading', categoryName(category)), h('div.svc-tiles', tiles.map(tile => tile.node)))};
  });
  const empty = h('p.opx-muted', {role: 'status'});
  search.input.addEventListener('input', () => {
    const wanted = search.input.value.trim().toLowerCase();
    let any = false;
    for (const section of sections) {
      for (const tile of section.tiles) tile.node.hidden = !tile.text.includes(wanted);
      section.node.hidden = section.tiles.every(tile => tile.node.hidden);
      any ||= !section.node.hidden;
    }
    empty.textContent = any ? '' : t('services.catalog.nothing');
  });
  return h('div.opx-stack.mgr-page', pageHead(t('services.add'), t('services.catalog.hint'), linkButton(t('services.backToList'), '#/services')),
    h('div.opx-actions.bottom.svc-find', h('div.opx-grow', search.node), linkButton(t('services.discover.open'), '#/services/discover', {variant: ''})), sections.map(section => section.node), empty);
}});

page('#/services/add/:software', {nav: 'services', title: 'services.add', render({params, query}) {
  const item = softwareById(params.software);
  if (!item) { queueMicrotask(() => go('#/services/add', true)); return h('p'); }
  const prefill = Object.fromEntries(query);
  const form = serviceForm({software: item.id, prefill, onSaved: ({service: saved, check}) => {
    if (check?.state === 'passed') go('#/services/' + saved.id + '/connected');
    else goWith('#/services/' + saved.id, t('services.form.savedLocal'));
  }});
  return h('div.opx-stack.mgr-page', pageHead(t('services.form.title', {name: softwareName(item)}), categoryName(item.category) + ' · ' + t('services.form.hint'), linkButton(t('services.form.catalog'), '#/services/add')), form.node);
}});

page('#/services/:id/connected', {nav: 'services', title: 'install.connected.title', render({params}) {
  const s = service(params.id);
  if (!s) return missing();
  return h('div.opx-stack.mgr-page', pageHead(t('install.connected.title'), t('install.connected.hint')),
    card(s.name, t('install.external.label') + ' · ' + serviceURL(s), h('div', badge(t('install.connected.verified'), 'success')),
      h('ul.ins-points', h('li', t('install.connected.passed')), isFiles(s.type) && h('li', t('install.connected.files')), h('li', t('install.connected.local'))),
      h('div.opx-actions.ins-main', linkButton(t('install.connected.done'), '#/services/' + s.id, {variant: ''}), linkButton(t('install.done.access'), '#/services/' + s.id + '/share'))));
}});

page('#/services/:id/edit', {nav: 'services', title: 'services.edit', render({params}) {
  const s = service(params.id);
  if (!s) return missing();
  const back = '#/services/' + s.id;
  // The address and account of an installed service are not the user's to fill in.
  if (s.managed) { queueMicrotask(() => go(back, true)); return h('p'); }
  const form = serviceForm({service: s, onSaved: ({service: now}) => s.shared && !now.shared ? goWith(back + '/share', t('services.form.savedUnshared')) : goWith(back, t('services.form.saved'))});
  return h('div.opx-stack.mgr-page', pageHead(t('services.edit') + ' · ' + s.name, t(s.shared ? 'services.form.editSharedHint' : 'services.form.editHint'), linkButton(t('services.back'), back)), form.node);
}});

page('#/services/:id/share', {nav: 'services', title: 'services.share.title', render({params, live}) {
  const s = service(params.id);
  if (!s) return missing();
  const back = '#/services/' + s.id;
  if (s.shared) return h('div.opx-stack.mgr-page', pageHead(t('services.share.title'), s.name), h('section.card', h('section.svc-empty', h('h2', t('services.share.already')), h('p', t('services.share.withdrawHint')), linkButton(t('services.back'), back))));
  let checking = false;
  async function check() {
    checking = true;
    paint();
    try { await api('platform/check', {id: s.id}); await refresh(); } catch (error) { notice(error.message, 'destructive'); } finally { checking = false; paint(); }
  }
  const state = h('div'), confirm = button(t('services.share.confirm'), null, {type: 'submit'});
  // An adapter only searches, so there is nothing dangerous to choose from.
  const picker = s.type === 'mcp' && bound() ? toolPicker(s, {onReady: () => queueMicrotask(paint)}) : null;
  function paint() {
    const current = service(s.id);
    if (!current) return;
    const failed = failedStep(current.check);
    confirm.disabled = checking || !current.check || !!failed || current.disabled || picker && !picker.ready();
    state.replaceChildren(checking || !current.check ? h('div.svc-banner', {role: 'status'}, h('strong', t('services.share.checking')))
      : failed ? h('div.svc-banner', {data: {tone: 'error'}, role: 'status'}, h('strong', t('services.share.checkFailed')), checkSteps(current.check), helpText(failed.code) && h('p', helpText(failed.code)), h('div.opx-actions', button(t('services.check.retry'), check, {variant: 'outline', size: 'sm'}), !s.managed && linkButton(t('services.edit'), back + '/edit', {size: 'sm'})))
        : h('div.svc-banner', {data: {tone: 'success'}, role: 'status'}, h('strong', t('services.share.checkPassed')), h('p', t('services.share.checkPassedHint'))));
  }
  if (bound() && !s.check) check(); else paint();
  const head = pageHead(t('services.share.title'), t('services.share.hint'), !s.managed && linkButton(t('services.edit'), back + '/edit'));
  if (!bound()) return h('div.opx-stack.mgr-page', head, h('section.card', h('section.opx-stack', h('h2', t('services.share.needSpace')), h('p.opx-muted', t('services.share.needSpaceHint', {name: s.name})),
    h('div.opx-actions', linkButton(t('services.share.bind'), '#/setup', {variant: ''}), linkButton(t('services.share.localOnly'), back)))));
  return h('form.opx-stack.mgr-page', {onsubmit: act(async () => {
    if (picker) await picker.save();
    await write('services/share', {id: s.id, shared: true});
    goWith(back, t('services.share.done'));
  })}, head, live(() => { paint(); return null; }), state,
    card(t('services.share.scope'), null,
      h('div.svc-target', softwareMark(softwareOf(s)), h('div', h('strong', s.name), h('p', serviceURL(s)))),
      h('div.svc-target', h('div', h('strong', t('services.share.space')), h('p', t('services.share.spaceHint', {name: store.platform.connectorName || 'Connector'})))),
      h('h3', t('services.share.content')), shareConsent(s),
      s.hasPassword && !softwareOf(s).adapter && !store.platform.spaceKey && warningNote(t('services.share.noSpaceKey')),
      s.disabled && warningNote(t('services.share.isDisabled')),
      infoNote(t('services.share.withdrawHint'))),
    picker && card(t('services.tools.title'), t('services.tools.hint'), picker.node),
    h('div.opx-actions.svc-foot.svc-between', linkButton(t('services.share.localOnly'), back), confirm));
}});
