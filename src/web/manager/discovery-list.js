// Looking for services on the home network, with results grouped by device.
//
// discoveryList({onPick, cleanup, autoStart})
//   onPick(pick)  the user chose a result: {software, name, host, port, scheme, path},
//                 ready for serviceForm({software: pick.software, prefill: pick})
//   cleanup       ctx.cleanup of the page, stops the polling
//   autoStart     start a quick scan when none has run yet (default true)
//   pickLabel     label of the button of a result
// returns a node. A scan goes on when the user leaves the page.
import {act, api, badge, button, field, h, linkButton, notice, t, timeAgo} from './core.js';
import {addedService, softwareById, softwareMark, softwareName} from './catalog.js';

const pickOf = entry => {
  const item = softwareById(entry.software) || softwareById(entry.service === 'mcp' ? 'custom-mcp' : 'other-tcp');
  return {software: item.id, name: entry.software && item.name ? item.name : (entry.name || '').slice(0, 60), host: entry.host, port: entry.port, scheme: /^HTTPS\b/.test(entry.detail || '') ? 'https' : 'http', ...(entry.path !== undefined || item.adapter ? {path: entry.path || ''} : {})};
};
// Address of the form page for a result.
export const pickHref = pick => '#/services/add/' + pick.software + '?' + new URLSearchParams(Object.entries(pick).filter(([key]) => key !== 'software'));

export function discoveryList({onPick, cleanup, autoStart = true, pickLabel = t('services.discover.setUp')}) {
  let state = null, timer = 0, closed = false, last = '';
  const head = h('div.opx-stack'), groups = h('div.opx-stack.mgr-page'), others = h('div');
  const first = field(t('services.discover.portStart'), {value: '1', inputMode: 'numeric', maxLength: 5}), end = field(t('services.discover.portEnd'), {value: '65535', inputMode: 'numeric', maxLength: 5});
  const advancedStart = button(t('services.discover.fullStart'), null, {type: 'submit', variant: 'outline'});
  const advanced = h('details.svc-more', h('summary', t('services.discover.advanced')), h('form.opx-stack', {noValidate: true, onsubmit: act(async () => {
    const portStart = Number(first.input.value), portEnd = Number(end.input.value);
    if (!Number.isInteger(portStart) || !Number.isInteger(portEnd) || portStart < 1 || portEnd > 65535 || portStart > portEnd) { first.input.focus(); throw new Error(t('services.discover.badRange')); }
    await start({mode: 'full', portStart, portEnd});
  })}, h('p.opx-small', t('services.discover.advancedHint')), h('div.opx-actions.bottom', first.node, end.node, advancedStart)));
  const node = h('div.opx-stack.mgr-page', h('section.card', h('section.opx-stack', head, advanced)), groups, others);

  async function start(body) { notice(''); show(await api('platform/scan', body)); }
  async function poll() {
    clearTimeout(timer);
    if (closed) return;
    try { show(await api('platform/scan')); } catch (error) {
      if (closed) return;
      head.replaceChildren(h('p.svc-note', {data: {tone: 'error'}}, error.message), h('div', button(t('services.retry'), poll, {variant: 'outline'})));
    }
  }
  function show(value) {
    if (closed) return;
    state = value;
    draw();
    clearTimeout(timer);
    if (state.running) timer = setTimeout(poll, 1000);
  }

  function row(entry) {
    const added = addedService(entry), item = softwareById(entry.software), pick = entry.service ? pickOf(entry) : null;
    const title = (item?.label ? entry.name : item && softwareName(item)) || (item ? softwareName(item) : entry.name) || t('services.discover.unknown');
    const known = title === entry.name || entry.name === 'SSH' ? item?.label && softwareName(item) : entry.name;
    const detail = [item && known, (/^HTTPS\b/.test(entry.detail || '') ? 'HTTPS' : (entry.type === 'other' ? entry.proto : entry.type).toUpperCase()), t('services.discover.port', {port: entry.port})].filter(Boolean).join(' · ');
    let side;
    if (added) side = [badge(t('services.discover.added')), linkButton(t('services.discover.view'), '#/services/' + added.id, {size: 'sm'})];
    else if (pick) side = [item && badge(t('services.discover.available'), 'info'), button(item ? pickLabel : t('services.discover.addOther'), () => onPick(pick), {size: 'sm', ...(item ? {} : {variant: 'outline'})})];
    else side = [h('span.opx-small', t(entry.proto === 'udp' ? 'services.discover.noUdp' : ['ftp', 'ftps'].includes(entry.type) ? 'services.discover.noFtp' : entry.type === 'dlna' ? 'services.discover.noDlna' : 'services.discover.noMap'))];
    return h('div.opx-row.svc-found', h('div.svc-name', softwareMark(item), h('div', h('strong', title), h('p', detail))), h('div.opx-actions', side));
  }

  function draw() {
    const running = state.running, results = state.results || [];
    const known = results.filter(entry => softwareById(entry.software)), rest = results.filter(entry => !softwareById(entry.software));
    const devices = new Map();
    for (const entry of known) {
      const key = entry.device || entry.host;
      if (!devices.has(key)) devices.set(key, []);
      devices.get(key).push(entry);
    }
    const scope = (state.scope || []).map(range => range.cidr).join(', ') || t('services.discover.thisDevice');
    const ending = {canceled: ['services.discover.canceled', 'secondary'], failed: ['services.discover.failed', 'destructive']}[state.phase] || ['services.discover.done', 'success'];
    const focused = head.contains(document.activeElement);
    const summary = known.length ? t('services.discover.found', {services: known.length, devices: devices.size}) : t(running ? 'services.discover.looking' : state.phase ? 'services.discover.none' : 'services.discover.never');
    const progress = running && h('progress.svc-progress', {'aria-label': t('services.discover.running')});
    if (progress && state.total) { progress.max = state.total; progress.value = state.done || 0; }
    head.replaceChildren(h('div.svc-scan', h('div', h('div.opx-actions', state.phase && badge(t(running ? 'services.discover.running' : ending[0]), running ? 'info' : ending[1]), h('h2', {role: 'status'}, summary)),
      h('p.opx-small', [t('services.discover.network', {network: scope}), t(state.mode === 'full' ? 'services.discover.full' : 'services.discover.quick', {start: state.portStart || 1, end: state.portEnd || 65535}), !running && state.finishedAt && timeAgo(state.finishedAt), t('services.discover.private')].filter(Boolean).join(' · '))),
    running ? button(t('services.discover.cancel'), async () => show(await api('platform/scan/cancel', {})), {variant: 'outline'}) : button(t(state.phase ? 'services.discover.again' : 'services.discover.start'), () => start({mode: 'quick'}), {variant: state.phase ? 'outline' : ''})), ...(progress ? [progress] : []));
    if (focused) head.querySelector('button')?.focus({preventScroll: true});
    advancedStart.disabled = running;
    // Rebuild the results only when they changed, so focus and hover survive.
    const content = JSON.stringify([results, running, results.map(entry => addedService(entry)?.id)]);
    if (content === last) return;
    last = content;
    groups.replaceChildren(...[...devices].map(([device, entries]) => {
      const here = device === '127.0.0.1', name = entries.find(entry => entry.hostName)?.hostName;
      return h('section.card', h('section', h('div.svc-device', h('h2', name || t(here ? 'services.discover.thisDevice' : 'services.discover.device')), h('span.opx-small', here ? t('services.discover.thisDevice') : device)), h('div.opx-list', entries.map(row))));
    }));
    if (!running && state.phase && !known.length) groups.append(h('section.card', h('section.svc-empty', h('h2', t('services.discover.none')), h('p', t('services.discover.noneHint')), linkButton(t('services.discover.manual'), '#/services/add'))));
    const open = others.querySelector('details')?.open;
    others.replaceChildren(...(rest.length ? [h('details.svc-more', {open: !!open}, h('summary', t('services.discover.others', {count: rest.length})), h('p.opx-small', t('services.discover.othersHint')), h('div.opx-list', rest.map(entry => row(entry))))] : []));
  }

  cleanup?.(() => { closed = true; clearTimeout(timer); });
  head.append(h('p.opx-muted', t('services.loading')));
  (async () => {
    await poll();
    if (state && !state.running && !state.phase && autoStart && !closed) await start({mode: 'quick'}).catch(error => notice(error.message, 'destructive'));
  })();
  return node;
}
