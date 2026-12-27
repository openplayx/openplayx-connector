// Which tools of an MCP service the assistant may call.
//
// toolPicker(service, {onReady}) -> {node, save(), ready(), enforced()}
//   ready()  the list is there, so save() is possible. True also when the
//            Connector cannot restrict the tools (HTTPS); save() then does nothing.
//   onReady  runs when ready() changes
// Names and descriptions come from other programs and are shown as plain text.
import {act, api, badge, button, checkbox, codeText, h, linkButton, page, pageHead, service, t, write} from './core.js';
import {goWith, has, infoNote, softwareOf, warningNote} from './catalog.js';

export function toolPicker(s, {onReady = () => {}} = {}) {
  let list = null, rows = [];
  const node = h('div.opx-stack');
  const ready = () => !!list;
  async function load() {
    list = null; rows = [];
    onReady();
    node.replaceChildren(h('p.opx-muted', {role: 'status'}, t('services.tools.loading')));
    try { list = await api('platform/tools', {id: s.id}); } catch (error) {
      node.replaceChildren(h('p.svc-note', {data: {tone: 'error'}, role: 'alert'}, t('services.tools.failed') + ' ' + error.message), h('div', button(t('services.retry'), load, {variant: 'outline', size: 'sm'})));
      return;
    }
    draw();
    onReady();
  }
  function draw() {
    const tools = list.tools || [];
    if (!list.enforced) {
      node.replaceChildren(warningNote(t('services.tools.notEnforced')), h('div.opx-list', tools.map(tool => h('div.svc-tool', text(tool)))));
      return;
    }
    if (!tools.length) { node.replaceChildren(infoNote(t('services.tools.none'))); return; }
    const policy = !!s.tools, count = h('strong', {role: 'status'});
    const update = () => { count.textContent = t('services.tools.count', {allowed: rows.filter(row => row.input.checked).length, total: rows.length}); };
    rows = tools.map(tool => {
      const suggested = tool.suggested ?? (!!tool.readOnly && !tool.destructive);
      const input = h('input', {type: 'checkbox', checked: policy ? !!tool.allowed : suggested, onchange: update});
      return {tool, input, suggested, node: h('label.svc-tool', input, text(tool, policy && tool.known === false))};
    });
    const set = pick => { for (const row of rows) row.input.checked = pick(row); update(); };
    node.replaceChildren(...[!policy && s.shared && warningNote(t('services.tools.noPolicy')),
      h('div.opx-row.svc-tool-head', count, h('div.opx-actions', button(t('services.tools.onlyRead'), () => set(row => row.suggested), {variant: 'outline', size: 'sm'}), button(t('services.tools.clear'), () => set(() => false), {variant: 'ghost', size: 'sm'}))),
      h('div.opx-list', rows.map(row => row.node)),
      list.notOffered?.length && infoNote(t('services.tools.notOffered', {names: list.notOffered.join(', ')})),
      infoNote(t(has(s, 'download') ? 'services.tools.downloadHint' : 'services.tools.newHint'))].filter(Boolean));
    update();
  }
  function text(tool, isNew = false) {
    const known = opxI18n.has('services.tools.adapter.' + tool.name) && softwareOf(s).adapter;
    return h('div', h('div.opx-actions', h('strong', known ? t('services.tools.adapter.' + tool.name) : tool.name), isNew && badge(t('services.tools.isNew'), 'info'),
      tool.destructive ? badge(t('services.tools.destructive'), 'destructive') : tool.readOnly ? badge(t('services.tools.readOnly'), 'success') : badge(t('services.tools.changes'), 'warning')), tool.description && h('p', known ? tool.name : tool.description));
  }
  async function save() {
    if (!list) throw new Error(t('services.tools.failed'));
    if (!list.enforced) return;
    await write('tools/save', {id: s.id, allowed: [...rows.filter(row => row.input.checked).map(row => row.tool.name), ...(list.notOffered || [])]});
  }
  load();
  return {node, save, ready, enforced: () => !!list?.enforced};
}

page('#/services/:id/tools', {nav: 'services', title: 'services.tools.title', render({params}) {
  const s = service(params.id);
  if (!s) return missing();
  const back = '#/services/' + s.id;
  if (s.type !== 'mcp') return h('div.opx-stack.mgr-page', pageHead(t('services.tools.title'), s.name, linkButton(t('services.back'), back)), h('section.card', h('section.opx-stack', h('h2', t('services.tools.account')), h('p.opx-muted', t('services.tools.accountHint')))));
  const submit = button(t('services.tools.save'), null, {type: 'submit', disabled: true});
  const picker = toolPicker(s, {onReady: () => queueMicrotask(() => { submit.hidden = picker.ready() && !picker.enforced(); submit.disabled = !picker.ready(); })});
  return h('form.opx-stack.mgr-page', {onsubmit: act(async () => { await picker.save(); goWith(back, t('services.tools.saved')); })},
    pageHead(t('services.tools.title'), t('services.tools.hint'), linkButton(t('services.back'), back)),
    h('section.card', h('header', h('h2', s.name)), h('section', picker.node)),
    h('div.opx-actions.end', submit));
}});

export function missing() {
  return h('section.card', h('section.svc-empty', h('h1', {tabIndex: -1}, t('services.missing')), h('p', codeText('service_not_found')), linkButton(t('services.backToList'), '#/services')));
}
