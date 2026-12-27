// Installed services: status, settings, logs, removal, and what the assistant
// may use.
import {act, api, badge, button, card, checkbox, codeText, confirmDialog, h, linkButton, notice, page, pageHead, refresh, service, services, store, t, timeAgo, write} from './core.js';
import {failedStep, goWith, softwareMark, softwareOf, warningNote} from './catalog.js';
import {missing} from './service-tools.js';
import {advice, askLAN, change, managedById, managedOf, openButton, pageURL, phaseBadge, working} from './managed.js';

const stopping = async item => {
  // Ending a download service interrupts what it is doing right now.
  const {unfinished} = item.kind === 'download' ? await api('platform/managed/activity', {id: item.id}) : {};
  return unfinished ? t('install.unfinished', {n: unfinished}) : '';
};

function copyButton(text) {
  // The clipboard needs HTTPS or this computer; elsewhere the text can be selected.
  return navigator.clipboard ? button(t('install.credentials.copy'), async () => { await navigator.clipboard.writeText(text); notice(t('install.credentials.copied'), 'success'); }, {variant: 'ghost', size: 'sm'}) : h('span');
}

export function managedParts(id) {
  const of = () => managedOf(service(id));
  const secret = h('div'), log = h('div');
  async function reveal(event) {
    if (secret.childNodes.length) { secret.replaceChildren(); event.currentTarget.textContent = t('install.credentials.show'); return; }
    const values = await api('platform/managed/credentials', {id: of().id});
    secret.replaceChildren(h('dl.ins-secret', ['username', 'password', 'token'].map(key => [key, values[key]]).filter(([, value]) => value).flatMap(([key, value]) => [h('dt', t('install.credentials.' + key)), h('dd', h('code', value)), copyButton(value)])));
    revealButton.textContent = t('install.credentials.hide');
  }
  const revealButton = button(t('install.credentials.show'), reveal, {variant: 'outline', size: 'sm'});

  const status = s => {
    const item = managedOf(s);
    if (!item) return null;
    const busy = working(item), failed = ['failed', 'degraded'].includes(item.phase), help = advice(item.code, '');
    const good = item.notice === 'updated';
    return card(t('install.manage.status'), null,
      h('div.opx-actions', phaseBadge(item), h('span.opx-small', [item.phase === 'running' && item.since && t('install.manage.since', {time: timeAgo(item.since)}), t('install.manage.version', {version: item.version})].filter(Boolean).join(' · '))),
      failed && item.code && h('div.svc-banner', {data: {tone: 'error'}, role: 'status'}, h('strong', codeText(item.code)), help && h('p', help), h('p', t(item.phase === 'failed' ? 'install.manage.gaveUp' : 'install.manage.retrying'))),
      item.notice && h('div.svc-banner', {data: {tone: good ? 'success' : 'error'}, role: 'status'}, h('strong', good ? t('install.manage.updated', {version: item.version}) : t('install.manage.notUpdated')), !good && h('p', codeText(item.notice))),
      item.update && h('p.svc-note', t('install.manage.newVersion', {version: item.latest})),
      h('div.opx-actions.ins-main', openButton(item, ''),
        item.stopped ? button(t('install.manage.start'), () => change('start', {id: item.id}), {disabled: busy}) : [
          button(t('install.manage.restart'), () => change('restart', {id: item.id}), {variant: 'outline', disabled: busy}),
          button(t('install.manage.stop'), async () => {
            const warning = await stopping(item);
            if (await confirmDialog({title: t('install.manage.stopTitle', {name: s.name}), body: t('install.manage.stopBody'), warning, confirm: t('install.manage.stop')})) await change('stop', {id: item.id});
          }, {variant: 'outline', disabled: busy && item.phase !== 'starting'})],
        item.update ? button(t('install.manage.update', {version: item.latest}), async () => {
          const warning = await stopping(item);
          if (await confirmDialog({title: t('install.manage.updateTitle', {name: s.name, version: item.latest}), body: t('install.manage.updateBody'), warning, confirm: t('install.manage.updateNow')})) await change('update', {id: item.id});
        }, {variant: 'outline', disabled: busy}) : button(t('install.manage.check'), () => notice(t('install.manage.current', {version: item.version}), 'success'), {variant: 'outline'})));
  };

  const configuration = s => {
    const item = managedOf(s), row = (label, value) => h('div', h('dt', label), h('dd', value));
    if (!item) return null;
    return card(t('install.manage.configuration'), t('install.manage.configurationHint'),
      h('dl.opx-dl.svc-dl', item.folder && row(t('install.folder.' + item.kind), item.folder), row(t('install.manage.local'), '127.0.0.1 · ' + item.port), row(t('install.manage.lan'), t(item.lan ? 'install.manage.lanOn' : 'install.manage.lanOff'))),
      item.id === 'prowlarr' && h('p.svc-note', t('install.point.indexers')));
  };

  const advanced = live => h('section.card', h('section', h('details.svc-more', h('summary', t('install.manage.advanced')), h('div.opx-stack',
    h('div.opx-row', h('div', h('strong', t('install.credentials.title')), h('p', t('install.credentials.hint'))), revealButton), secret,
    live(() => {
      const item = of();
      if (!item?.page) return null;
      return h('div.opx-row.opx-divider', h('div', h('strong', t('install.manage.lan')), h('p', item.lan ? t('install.lan.on', {url: pageURL(item)}) : t('install.lan.off'))),
        button(t(item.lan ? 'install.lan.disable' : 'install.lan.enable'), () => askLAN(item, !item.lan), {variant: 'outline', size: 'sm', disabled: working(item) || item.stopped}));
    }),
    h('div.opx-row.opx-divider', h('div', h('strong', t('install.manage.runtime')), h('p', t('install.manage.runtimeHint')))),
    h('div.opx-row.opx-divider', h('div', h('strong', t('install.logs.title')), h('p', t('install.logs.hint'))), button(t('install.logs.show'), async () => {
      log.replaceChildren(h('pre.ins-log', {tabIndex: 0}, (await api('platform/managed/logs', {id: of().id})).text || t('install.logs.empty')));
      log.firstChild.scrollTop = log.firstChild.scrollHeight;
    }, {variant: 'outline', size: 'sm'})), log))));

  const remove = s => h('section.card', h('section', h('div.opx-row', h('div', h('p', t('install.remove.offer', {name: s.name}))), linkButton(t('install.remove.open'), '#/services/' + s.id + '/uninstall'))));
  return {status, configuration, advanced, remove};
}

/* ---- Logs of a service that did not start ---- */
page('#/services/logs/:id', {nav: 'services', title: 'install.logs.title', render({params}) {
  const item = managedById(params.id), out = h('pre.ins-log', {tabIndex: 0}, t('services.loading'));
  if (!item) return missing();
  const load = async () => {
    out.textContent = (await api('platform/managed/logs', {id: item.id})).text || t('install.logs.empty');
    out.scrollTop = out.scrollHeight;
  };
  load().catch(error => { out.textContent = error.message; });
  return h('div.opx-stack.mgr-page', pageHead(t('install.logs.title') + ' · ' + item.name, t('install.logs.hint'), linkButton(t('install.back'), '#/services/installing')),
    h('section.card', h('section.opx-stack', out, h('div', button(t('install.logs.reload'), load, {variant: 'outline', size: 'sm'})))));
}});

/* ---- Removal ---- */
page('#/services/:id/uninstall', {nav: 'services', title: 'install.remove.short', render({params}) {
  const s = service(params.id), item = managedOf(s);
  if (!item) return missing();
  const back = '#/services/' + s.id, warning = h('div', {role: 'status'});
  stopping(item).then(text => { if (text) warning.replaceChildren(warningNote(text)); }, () => {});
  const uninstall = async deleteData => {
    await change('uninstall', {id: item.id, confirm: true, deleteData});
    goWith('#/services?tab=installed', t('install.remove.started', {name: item.name}));
  };
  return h('div.opx-stack.mgr-page', pageHead(t('install.remove.title', {name: s.name}), t('install.remove.hint')), warning,
    card(t('install.remove.keep'), t('install.remove.keepHint'), h('div', badge(t('install.remove.kept'), 'success')),
      item.folder && h('dl.opx-dl', h('div', h('dt', t('install.folder.' + item.kind)), h('dd', item.folder))), h('p.opx-small', t('install.remove.files')),
      h('div.opx-actions.ins-main', button(t('install.remove.confirm'), () => uninstall(false)), linkButton(t('shell.cancel'), back))),
    card(t('install.remove.all'), t('install.remove.allHint'), h('div', button(t('install.remove.allConfirm'), async () => {
      if (await confirmDialog({title: t('install.remove.allTitle', {name: s.name}), body: [t('install.remove.allBody'), t('install.remove.files')], confirm: t('install.remove.allConfirm'), danger: true})) await uninstall(true);
    }, {variant: 'destructive'}))));
}});

/* ---- What the assistant and the Apps of the Space may use ---- */
page('#/services/access', {nav: 'services', title: 'install.access.title', render() {
  const back = '#/services?tab=installed', head = pageHead(t('install.access.title'), t('install.access.hint'));
  if (!store.platform.bound) return h('div.opx-stack.mgr-page', head, h('section.card', h('section.svc-empty', h('h2', t('services.share.needSpace')), h('p', t('install.access.needSpace')), h('div.opx-actions', linkButton(t('services.share.bind'), '#/setup/space', {variant: ''}), linkButton(t('install.access.later'), back)))));
  const list = services().filter(s => !s.shared && !s.disabled), rows = [];
  if (!list.length) return h('div.opx-stack.mgr-page', head, h('section.card', h('section.svc-empty', h('h2', t('install.access.none')), linkButton(t('services.backToList'), back))));
  const submit = button(t('install.access.save'), null, {type: 'submit', disabled: true});
  const paint = () => { submit.disabled = !rows.some(row => row.box.input.checked); };
  const node = s => {
    const row = {s, box: checkbox(t('install.access.allow'), false, {disabled: true, onchange: paint})}, chip = h('span', badge(t('services.tools.loading'))), text = h('p', s.managed ? t('install.access.software.' + s.managed) : t('install.access.about'));
    rows.push(row);
    const ready = s.check?.state === 'passed';
    (async () => {
      if (!ready) { chip.replaceChildren(badge(t(failedStep(s.check) ? 'state.checkFailed' : 'state.unchecked'), failedStep(s.check) ? 'destructive' : 'secondary')); return; }
      if (s.type !== 'mcp') { chip.replaceChildren(badge(t(s.managed ? 'install.access.play' : 'install.access.account'), s.managed ? 'success' : 'secondary')); row.box.input.disabled = false; return; }
      try {
        const {tools = [], enforced} = await api('platform/tools', {id: s.id});
        // Without limits every tool would be open, so that needs its own page.
        if (!enforced) { chip.replaceChildren(badge(t('services.ability.open'), 'warning')); return; }
        row.allowed = tools.filter(tool => tool.suggested ?? (tool.readOnly && !tool.destructive)).map(tool => tool.name);
        const writes = tools.length > row.allowed.length;
        chip.replaceChildren(badge(t(writes ? 'install.access.write' : 'services.tools.readOnly'), writes ? 'warning' : 'success'));
        if (writes) text.textContent = t('install.access.onlyRead');
        row.box.input.disabled = !row.allowed.length;
      } catch { chip.replaceChildren(badge(t('state.checkFailed'), 'destructive')); }
    })();
    return h('div.opx-row.ins-row', h('div.svc-name', softwareMark(softwareOf(s)), h('div', h('strong', s.name), text)), h('div.opx-actions', chip, row.box.node, linkButton(t('install.access.review'), '#/services/' + s.id + '/share', {size: 'sm'})));
  };
  return h('form.opx-stack.mgr-page', {onsubmit: act(async () => {
    try {
      for (const {s, box, allowed} of rows) {
        if (!box.input.checked || service(s.id)?.shared) continue;
        if (allowed) await write('tools/save', {id: s.id, allowed});
        await write('services/share', {id: s.id, shared: true});
      }
    } catch (error) { await refresh().catch(() => {}); throw error; }
    goWith(back, t('services.share.done'));
  })}, head, card(t('install.access.tools'), t('install.access.toolsHint'), h('div.opx-list', list.map(node)), h('p.opx-small', t('install.access.safe')),
    h('div.opx-actions.ins-main', submit, linkButton(t('install.access.later'), back))));
}});
