// Follows one service from this device to the App in five stages.
import {act, address, api, badge, button, codeText, go, h, linkButton, notice, page, pageHead, service, services, stepRow, store, t, timeAgo} from './core.js';
import {send, serviceBody} from './catalog.js';

const STAGES = ['local', 'auth', 'relay', 'space', 'app'];
// Repair steps that this manager can open or do; all others are only text.
const PAGES = {
  edit_service: id => '#/services/' + id + '/edit', enter_password: id => '#/services/' + id + '/edit', confirm_host_key: id => '#/services/' + id + '/edit',
  share_service: id => '#/services/' + id + '/share', bind_space: () => '#/settings', rebind_space: () => '#/settings', request_space_key: () => '#/settings',
};
// A button that stays enabled while it works, so that it keeps the keyboard focus.
const steady = (label, fn, props = {}) => h('button.btn', {type: 'button', onclick: async () => { try { await fn(); } catch (error) { notice(error.message, 'destructive'); } }, ...props}, label);
const clock = value => new Intl.DateTimeFormat(opxI18n.locale(), {dateStyle: 'medium', timeStyle: 'short'}).format(new Date(value));

/* ---- What a result says ---- */
// view: idle | running | failed | waiting (only the App is missing) | unfinished | verified
function viewOf(result) {
  if (result.state !== 'done') return result.state === 'running' ? 'running' : 'idle';
  const states = result.steps.map(step => step.state), app = result.steps.find(step => step.id === 'app')?.state;
  if (states.includes('failed')) return 'failed';
  if (result.steps.some(step => step.state === 'pending' && step.id !== 'app')) return 'unfinished';
  return app === 'passed' ? 'verified' : app === 'pending' ? 'waiting' : 'unfinished';
}
function stepDetail(step) {
  if (step.id === 'app' && step.state === 'passed') return t('diag.lastRead', {time: clock(step.at), ago: timeAgo(step.at)});
  if (step.state === 'waiting' || step.state === 'running') return t('diag.stage.' + step.id + '.hint');
  // The Relay stage reports its latency as the detail; do not show two times.
  const latency = /^\d+ ms$/.test(step.detail), passed = step.state === 'passed';
  return [step.code ? codeText(step.code) : passed && (latency || !step.detail) && t('diag.stage.' + step.id + '.passed'), step.detail && codeText(step.detail),
    passed && !latency && step.durationMs > 0 && step.durationMs + ' ms'].filter(Boolean).join(' · ');
}
function stepLabel(step) {
  if (step.code === 'no_account') return t('diag.notNeeded');
  if (step.state === 'pending' && step.id !== 'app') return t('diag.unfinished');
}

/* ---- Report ---- */
async function copyText(text, holder, pre) {
  try { await navigator.clipboard.writeText(text); return true; } catch { /* plain http on the LAN has no clipboard API */ }
  const area = h('textarea.sr-only', {value: text, readOnly: true, tabIndex: -1, 'aria-hidden': 'true'}), focused = document.activeElement;
  holder.append(area); // inside the dialog: everything else is inert
  area.select();
  let copied = false;
  try { copied = document.execCommand('copy'); } catch { /* select it for the user instead */ }
  area.remove();
  if (copied) focused?.focus(); else { pre.focus(); getSelection().selectAllChildren(pre); }
  return copied;
}
async function showReport(cleanup) {
  if (document.querySelector('.diag-dialog')) return;
  const {text} = await api('platform/diagnose/report');
  const pre = h('pre.opx-pre.diag-report', {tabIndex: 0, 'aria-label': t('diag.report.title')}, text), status = h('p.diag-copied', {role: 'status'});
  const close = () => { dialog.close(); dialog.remove(); };
  const dialog = h('dialog.mgr-dialog.diag-dialog', {'aria-labelledby': 'diag-report-title', oncancel: event => { event.preventDefault(); close(); }},
    h('h2', {id: 'diag-report-title'}, t('diag.report.title')), h('p', t('diag.report.contains')), pre, status,
    h('div.opx-actions.end', button(t('diag.report.close'), close, {variant: 'outline'}), steady(t('diag.report.copy'), async () => { status.textContent = t(await copyText(text, dialog, pre) ? 'diag.report.copied' : 'diag.report.copyFailed'); })));
  document.body.append(dialog);
  dialog.showModal();
  cleanup(() => { if (dialog.isConnected) close(); });
}

/* ---- Page ---- */
function render({params, query, live, cleanup}) {
  if (!services().length) return h('div.opx-stack.mgr-page', pageHead(t('diag.title'), t('diag.hint')),
    h('section.mgr-callout', h('div.opx-grow', h('h2', t('diag.empty')), h('p', t('diag.emptyHint'))), linkButton(t('diag.add'), '#/services/add', {variant: ''})));
  const problem = () => services().find(s => !s.disabled && s.check?.state === 'failed') || services().find(s => !s.disabled && s.shared && !s.remote) || services()[0];
  const idle = {state: 'idle', steps: [], fix: []};
  let selected = service(params.id)?.id || '', result = idle, changed = false, starting = false, timer = 0, round = 0, gone = false, offline = false;

  const select = h('select', {id: 'diag-service', onchange: () => choose(select.value)});
  const start = steady(t('diag.start'), () => run());
  const title = h('h1', {tabIndex: -1}), hint = h('p', {role: 'status'});
  const region = tag => { const node = h(tag); let last = null; return {node, set(...children) { const next = h('div', children); if (next.innerHTML === last) return; last = next.innerHTML; node.replaceChildren(...next.childNodes); }}; };
  const path = region('section.card.diag-path'), side = region('section.card.diag-side'), space = region('p.opx-small.diag-space');
  const current = () => result.serviceId === selected ? result : idle;

  const locate = () => history.replaceState(null, '', '#/diagnosis/' + encodeURIComponent(selected));
  function options() {
    const list = services(), known = list.some(s => s.id === selected);
    if (!known) { changed = false; selected = (list.find(s => s.id === result.serviceId) || problem())?.id || ''; if (selected) locate(); }
    const wanted = list.map(s => h('option', {value: s.id}, s.name + ' · ' + address(s)));
    if (wanted.map(o => o.outerHTML).join() !== [...select.options].map(o => o.outerHTML).join()) select.replaceChildren(...wanted);
    select.value = selected;
  }
  function choose(id) {
    selected = id;
    changed = false;
    // Without a new page, so that the arrow keys keep working in the list.
    locate();
    paint();
  }

  function paint() {
    const s = service(selected);
    if (!s) return go('#/diagnosis', true);
    const shown = current(), view = starting ? 'running' : viewOf(shown), busy = view === 'running';
    const steps = starting || !shown.steps.length ? STAGES.map(id => ({id, state: 'waiting', code: '', detail: '', durationMs: 0})) : shown.steps;
    const broken = steps.find(step => step.state === 'failed') || steps.find(step => step.state === 'pending');
    const count = state => steps.filter(step => step.state === state).length;
    title.textContent = t(view === 'idle' ? 'diag.title' : 'diag.view.' + view);
    const summary = view === 'idle' ? t(changed ? 'diag.changed' : 'diag.hint') : view === 'failed' || view === 'unfinished' ? broken ? t('diag.reason', {stage: t('diag.stage.' + broken.id + '.title'), reason: codeText(broken.code)}) : t('diag.view.unfinished') : t('diag.view.' + view + 'Hint');
    if (hint.textContent !== summary) hint.textContent = summary;
    const label = t(busy ? 'diag.running' : view === 'idle' ? 'diag.start' : 'diag.again');
    if (start.textContent !== label) start.textContent = label;
    start.setAttribute('aria-disabled', String(busy));
    space.set(t(store.platform.bound ? s.shared ? 'diag.inSpace' : 'diag.notInSpace' : 'shell.spaceUnbound'));
    const counts = ['passed', 'failed', 'pending', 'skipped'].map(state => count(state) && t('diag.count.' + state, {n: count(state)})).filter(Boolean).join(' · ');
    path.set(h('header', h('h2', t('diag.path')), h('p', busy || !counts || view === 'idle' ? t('diag.stages', {n: STAGES.length}) : counts)),
      h('section', h('ol.diag-steps', steps.map((step, i) => h('li', stepRow({number: String(i + 1), title: t('diag.stage.' + step.id + '.title'), detail: stepDetail(step), state: step.state, label: stepLabel(step)}))))));
    side.set(panel(view, s, shown));
  }

  const again = key => button(t(key), () => run(true), {variant: 'outline'});
  function panel(view, s, shown) {
    const box = (key, ...children) => [h('header', h('h2', t('diag.panel.' + key))), h('section.opx-stack', children)];
    const app = shown.steps.find(step => step.id === 'app');
    if (view === 'idle' || view === 'running') return box('scope', h('dl.diag-scope', h('div', h('dt', t('diag.scope.service')), h('dd', s.name)), h('div', h('dt', t('diag.scope.space')), h('dd', t(store.platform.bound ? 'diag.scope.bound' : 'shell.spaceUnbound')))),
      h('p.opx-small', t('diag.scope.safe')));
    if (view === 'waiting') return box('app', badge(t('shell.step.pending'), 'warning'), h('p', t('diag.app.intro')), h('ol.diag-fixes', h('li', t('diag.app.open')), h('li', t('diag.app.network')), h('li', t('diag.app.use', {name: s.name}))), h('p.opx-small', t('diag.app.auto')));
    if (view === 'verified') return box('verified', badge(t('state.verified'), 'success'), h('p', t('diag.verified', {name: s.name})), h('p.opx-small', t('diag.lastRead', {time: clock(app.at), ago: timeAgo(app.at)})));
    const fixes = shown.fix.filter(id => opxI18n.has('diag.fix.' + id));
    return box(view === 'failed' ? 'fix' : 'open', badge(t(view === 'failed' ? 'diag.needsFix' : 'diag.unfinished'), view === 'failed' ? 'destructive' : 'warning'),
      h('ol.diag-fixes', fixes.map(id => h('li', h('span', t('diag.fix.' + id)), fixAction(id, s))), view === 'failed' && h('li', t('diag.thenAgain'))),
      app?.state === 'passed' && h('p.opx-small', t('diag.oldRead', {time: clock(app.at)})),
      h('p.opx-small', t('diag.kept')), again(view === 'failed' ? 'diag.fixed' : 'diag.again'));
  }
  function fixAction(id, s) {
    if (id === 'enable_service') return button(t('diag.do.enable_service'), async () => {
      await send('services/update', serviceBody(service(s.id), {disabled: false}));
      await run(true);
    }, {variant: 'outline', size: 'sm'});
    return PAGES[id] && linkButton(t('diag.do.' + id), PAGES[id](s.id), {size: 'sm'});
  }

  function take(next) {
    // Forgotten by the Connector: the service, its sharing or the Space changed.
    if (next.state === 'idle' && result.serviceId === selected && result.state !== 'idle') changed = true;
    if (next.serviceId === selected) changed = false;
    result = next;
  }
  function schedule() {
    clearTimeout(timer);
    // Slow polling goes on after the end: a read by the App completes the last stage.
    if (!gone) timer = setTimeout(poll, result.state === 'running' ? 700 : 5000);
  }
  async function poll() {
    if (document.visibilityState === 'visible' && !starting) {
      const asked = round;
      try {
        const next = await api('platform/diagnose');
        if (gone || asked !== round) return; // a check started since
        if (offline) { offline = false; notice(''); }
        take(next);
        paint();
      } catch (error) {
        if (gone || asked !== round) return;
        if (!offline) { offline = true; notice(error.message, 'destructive'); }
      }
    }
    schedule();
  }
  async function run(fromPanel = false) {
    if (starting || viewOf(current()) === 'running') return;
    const id = selected;
    starting = true;
    round++;
    changed = false;
    notice('');
    paint();
    if (fromPanel) title.focus({preventScroll: true}); // the button that was used is gone
    try { take(await api('platform/diagnose', {id})); } finally {
      starting = false;
      if (!gone) { paint(); schedule(); }
    }
  }

  cleanup(() => { gone = true; clearTimeout(timer); });
  // Follows changes of the services without rebuilding the list itself.
  const follow = live(() => { options(); if (select.value) paint(); return null; });
  options();
  const automatic = query.get('start') === '1';
  if (automatic) locate();
  api('platform/diagnose').then(next => {
    if (gone || round) return;
    result = next;
    if (!params.id && service(next.serviceId)) choose(next.serviceId); else paint();
    options();
    if (automatic) act(() => run())(); else schedule();
  }, error => { if (!gone) { notice(error.message, 'destructive'); schedule(); } });
  paint();
  return h('div.opx-stack.mgr-page', h('div.opx-page-head', h('div', title, hint)),
    h('section.card.diag-target', h('section', h('div.field', h('label', {htmlFor: 'diag-service'}, t('diag.target')), select), space.node, start)),
    h('div.diag-columns', path.node, side.node),
    h('section.card.diag-log', h('section', h('div.opx-grow', h('h2', t('diag.report.card')), h('p', t('diag.report.hint'))), steady(t('diag.report.open'), () => showReport(cleanup), {data: {variant: 'outline'}}))),
    follow);
}
page('#/diagnosis', {nav: 'diagnosis', title: 'nav.diagnosis', render});
page('#/diagnosis/:id', {nav: 'diagnosis', title: 'nav.diagnosis', render});
