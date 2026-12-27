// First-run wizard: '#/setup' finds the step to go on with, '#/setup/<step>'
// opens one. Where the user stands is read from the Connector every time
// (password, Space, services and their checks); the address holds the rest, so
// a reload or another browser continues at the same place.
import {act, badge, button, card, checkbox, go, h, icon, linkButton, notice, page, refresh, service, services, stepRow, store, t} from './core.js';
import {addedService, call, catalog, categoryName, errorText, failedStep, goWith, helpText, infoNote, send, serviceURL, softwareById, softwareMark, softwareName, softwareOf, warningNote} from './catalog.js';
import {discoveryList} from './discovery-list.js';
import {checkSteps, serviceForm, shareConsent} from './service-form.js';
import {toolPicker} from './service-tools.js';
import {painted, pairingPanel, passwordForm, postponeSetup, setupPostponed} from './settings.js';

const steps = ['security', 'space', 'discover', 'check', 'share', 'remote'];
const bound = () => !!store.platform?.bound;

// Only a Connector nobody has set up yet opens the wizard by itself. One that
// is linked or has services is in use, even when it has no password.
const unused = () => !bound() && !services().length && !store.platform.managed?.job;
export function wizardNeeded() {
  if (!store.platform) return false;
  return unused() && (store.needsPassword || !setupPostponed());
}

const stepHref = (step, id) => '#/setup/' + step + (id ? '?id=' + encodeURIComponent(id) : '');
// The step after which this service, or the whole setup, is not finished yet.
function nextStep(s) {
  if (store.needsPassword) return stepHref('security');
  if (!s && services().some(item => item.remote) && bound()) return stepHref('done');
  if (!s && !bound()) return stepHref('space');
  s ||= services().filter(item => !item.disabled).at(-1);
  if (!s) return stepHref('discover');
  if (s.check?.state === 'failed') return stepHref('check', s.id);
  if (!s.shared) return stepHref('share', s.id);
  return stepHref(s.remote ? 'done' : 'remote', s.id);
}
const redirect = hash => { queueMicrotask(() => go(hash, true)); return h('p'); };

function isDone(step, s) {
  if (step === 'security') return !store.needsPassword;
  if (step === 'space') return bound();
  if (step === 'discover') return !!s;
  if (step === 'check') return s?.check?.state === 'passed';
  return !!(step === 'share' ? s?.shared : s?.remote);
}

// The frame of every step. foot: buttons right of the "back" button.
function frame(ctx, step, {id, title, hint, body, foot = []}) {
  const number = steps.indexOf(step), subject = () => id ? service(id) : null;
  const bar = painted(ctx, () => [steps.map(item => isDone(item, subject())), store.needsPassword], () => h('ol.setup-steps', steps.map((item, i) => {
    const current = item === step, done = isDone(item, subject()), name = i + 1 + '. ' + t('setup.step.' + item);
    // Steps 4 to 6 are about one service, so they need one to open.
    const open = !current && !store.needsPassword && (i < 3 || !!subject());
    return h('li', {data: {state: current ? 'current' : done ? 'done' : 'open'}, 'aria-current': current ? 'step' : null}, h('span.setup-state', t(current ? 'setup.current' : done ? 'setup.done' : 'setup.open') + ' · '), open ? h('a', {href: stepHref(item, i < 3 ? '' : id)}, name) : h('span', name));
  })));
  const back = number > 0 && linkButton(t('setup.back'), stepHref(steps[number - 1], number > 3 ? id : ''));
  const leave = !(store.needsPassword && unused()) && button(t('setup.later'), () => { postponeSetup(); go('#/overview'); }, {variant: 'ghost', size: 'sm'});
  return h('div.setup', h('nav', {'aria-label': t('setup.progress')}, bar), h('p.setup-where', t('setup.where', {n: number + 1, total: steps.length, name: t('setup.step.' + step)})),
    h('div.setup-card', h('div.setup-title', h('h1', {tabIndex: -1}, title), h('p', hint)), h('div.setup-body', body), (back || [foot].flat().length > 0) && h('div.setup-foot', back, h('span.opx-grow'), foot)),
    leave && h('div.setup-leave', leave));
}

/* ---- 1. Password ---- */
function security(ctx) {
  const set = !store.needsPassword;
  return frame(ctx, 'security', {title: t('setup.security.title'), hint: t('setup.security.hint'),
    body: set ? h('div.setup-ok', {role: 'status'}, icon('check'), h('div', h('strong', t('setup.security.set')), h('p', t('setup.security.setHint'))))
      : [passwordForm({submit: t('setup.security.save'), beforeLogin: () => history.replaceState(null, '', stepHref('space')), onSaved: () => {}}), infoNote(t('setup.security.note'))],
    foot: set ? [linkButton(t('setup.next'), stepHref('space'), {variant: ''})] : []});
}

/* ---- 2. Space ---- */
function space(ctx) {
  // Services that were added first go on with sharing.
  const linked = () => goWith(services().length ? nextStep(services().filter(s => !s.disabled).at(-1)) : stepHref('discover'), t('setup.space.linked'));
  return frame(ctx, 'space', {title: t('setup.space.title'), hint: t('setup.space.hint'),
    body: bound() ? h('div.setup-ok', {role: 'status'}, icon('check'), h('div', h('strong', t('setup.space.linked')), h('p', t('setup.space.linkedHint', {name: store.platform.connectorName || 'Connector'}))))
      : [pairingPanel(ctx, 'bind', {onDone: linked}), h('div.setup-info', h('strong', t('setup.space.safe')), h('p', t('setup.space.safeHint')))],
    foot: linkButton(t(bound() ? 'setup.next' : 'setup.space.skip'), stepHref('discover'), {variant: bound() ? '' : 'outline'})});
}

/* ---- 3. Discover ---- */
function discover(ctx) {
  const manual = ctx.query.has('manual');
  const pickHref = ({software, ...pick}) => '#/setup/check?' + new URLSearchParams({software, ...pick});
  const saved = painted(ctx, () => services().map(s => [s.id, s.name, s.software, s.type, s.shared, s.remote, s.check?.state]), () => services().length ? h('section.setup-saved', h('h2', t('setup.discover.saved')), h('div.opx-list', services().map(s =>
    h('div.opx-row', h('div.svc-name', softwareMark(softwareOf(s)), h('div', h('strong', s.name), h('p', serviceURL(s)))), linkButton(t('setup.discover.continue'), nextStep(s), {size: 'sm'}))))) : null);
  let list;
  if (manual) {
    list = ['search', 'download', 'watch', 'other'].map(category => h('section.opx-stack', h('h2.svc-heading', categoryName(category)), h('div.svc-tiles', catalog.filter(item => item.category === category).map(item =>
      h('a.svc-tile', {href: '#/setup/check?software=' + item.id}, softwareMark(item), h('span', h('strong', softwareName(item)), h('small', t('services.catalog.about.' + item.id))), icon('arrow'))))));
  } else {
    list = h('div', {onclick: event => {
      // The list links to the pages of the manager; stay in the wizard.
      const href = event.target.closest?.('a[href^="#/services/"]')?.getAttribute('href');
      if (!href) return;
      event.preventDefault();
      const s = service(href.split('/')[2]);
      go(s ? nextStep(s) : '#/setup/discover?manual=1');
    }}, discoveryList({cleanup: ctx.cleanup, onPick: pick => go(pickHref(pick))}));
  }
  const offer = store.platform.managed?.services.some(item => !item.installed && !item.problem) && h('div.setup-info', h('strong', t('setup.discover.install')), h('p', t('setup.discover.installHint')),
    h('div.opx-actions', button(t('setup.discover.installAction'), () => { postponeSetup(); go('#/services/install'); }, {variant: '', size: 'sm'})));
  return frame(ctx, 'discover', {title: t('setup.discover.title'), hint: t(manual ? 'setup.discover.manualHint' : 'setup.discover.hint'), body: [saved, offer, list],
    foot: [linkButton(t(manual ? 'setup.discover.scan' : 'setup.discover.manual'), '#/setup/discover' + (manual ? '' : '?manual=1')), linkButton(t('setup.discover.skip'), stepHref('done'), {variant: 'ghost'})]});
}

/* ---- 4. Test ---- */
function check(ctx) {
  const {software, ...prefill} = Object.fromEntries(ctx.query), id = prefill.id;
  const saved = id ? service(id) : prefill.host && addedService({host: prefill.host, port: Number(prefill.port), device: prefill.host});
  // Going back after saving must not add the service a second time.
  if (saved && !id) return redirect(stepHref('check', saved.id));
  const item = saved ? softwareOf(saved) : softwareById(software);
  if (!item || id && !saved) return redirect(stepHref('discover'));
  const form = serviceForm({software: item.id, prefill, service: saved || null, onSaved: ({service: s}) => go(stepHref('share', s.id))});
  return frame(ctx, 'check', {id: saved?.id, title: t('setup.check.title', {name: saved ? saved.name : softwareName(item)}), hint: t('setup.check.hint', {name: softwareName(item)}), body: form.node,
    foot: saved ? linkButton(t('setup.next'), stepHref('share', saved.id)) : []});
}

/* ---- 5. Share ---- */
function share(ctx) {
  const s = service(ctx.query.get('id'));
  if (!s) return redirect(stepHref('discover'));
  const base = {id: s.id, title: t('setup.share.title'), hint: t('setup.share.hint')};
  if (s.shared) return frame(ctx, 'share', {...base, body: h('div.setup-ok', {role: 'status'}, icon('check'), h('div', h('strong', t('setup.share.already', {name: s.name})), h('p', t('setup.share.undoHint')))), foot: linkButton(t('setup.next'), stepHref('remote', s.id), {variant: ''})});
  const localOnly = linkButton(t('setup.share.localOnly'), stepHref('done', s.id));
  let checking = false, shown = '';
  const consent = checkbox(t('setup.share.agree', {name: s.name}));
  const confirm = button(t('setup.share.confirm'), null, {type: 'submit', disabled: true});
  const picker = bound() && s.type === 'mcp' ? toolPicker(s, {onReady: () => queueMicrotask(paint)}) : null;
  const result = h('div', {role: 'status'});
  async function run() {
    checking = true;
    paint();
    try { await call('platform/check', {id: s.id}); await refresh(); } catch (error) { notice(errorText(error), 'destructive'); } finally { checking = false; paint(); }
  }
  function paint() {
    const now = service(s.id);
    if (!now) return;
    const failed = failedStep(now.check), passed = now.check?.state === 'passed';
    confirm.disabled = checking || !passed || now.disabled || !consent.input.checked || !!picker && !picker.ready();
    const key = JSON.stringify([checking, now.check]);
    if (key === shown) return;
    shown = key;
    const again = button(t('services.check.retry'), run, {variant: 'outline', size: 'sm'});
    result.replaceChildren(checking ? h('div.svc-banner', h('strong', t('setup.share.checking')))
      : passed ? h('div.svc-banner', {data: {tone: 'success'}}, h('strong', t('setup.share.passed')), h('p', t('setup.share.passedHint')))
        : h('div.svc-banner', {data: {tone: 'error'}}, h('strong', t(failed ? 'setup.share.failed' : 'setup.share.unchecked')), h('p', t('setup.share.kept')), failed && [checkSteps(now.check), helpText(failed.code) && h('p', helpText(failed.code))],
          h('div.opx-actions', again, linkButton(t('setup.share.edit'), stepHref('check', s.id), {size: 'sm'}))));
  }
  consent.input.addEventListener('change', paint);
  const watch = ctx.live(() => { paint(); return null; });
  if (!s.check) run(); else paint();
  const target = h('div.svc-target', softwareMark(softwareOf(s)), h('div', h('strong', s.name), h('p', serviceURL(s))));
  if (!bound()) {
    return frame(ctx, 'share', {...base, body: [watch, target, result, h('div.setup-info', h('strong', t('setup.share.needSpace')), h('p', t('setup.share.needSpaceHint')))],
      foot: [localOnly, linkButton(t('setup.share.link'), stepHref('space'), {variant: ''})]});
  }
  return h('form', {onsubmit: act(async () => {
    if (picker) await picker.save();
    await send('services/share', {id: s.id, shared: true});
    go(stepHref('remote', s.id));
  })}, frame(ctx, 'share', {...base, body: [watch, target, result,
    h('section.setup-box', h('h2', t('setup.share.what')), shareConsent(s), s.hasPassword && !softwareOf(s).adapter && !store.platform.spaceKey && warningNote(t('setup.share.noKey')), s.disabled && warningNote(t('services.share.isDisabled'))),
    picker && card(t('services.tools.title'), t('services.tools.hint'), picker.node),
    h('div.setup-consent', consent.node), h('div.setup-info', h('strong', t('setup.share.undo')), h('p', t('setup.share.undoHint')))], foot: [localOnly, confirm]}));
}

/* ---- 6. Remote ---- */
function remote(ctx) {
  const id = ctx.query.get('id'), s = service(id);
  if (!s) return redirect(stepHref('discover'));
  if (!s.shared) return redirect(stepHref('share', id));
  let waiting = !s.remote;
  const state = painted(ctx, () => { const now = service(id); return [now?.check?.state, now?.synced, now?.remote, now?.shared, bound()]; }, () => {
    const now = service(id);
    if (!now?.shared) { queueMicrotask(() => go(now ? stepHref('share', id) : stepHref('discover'), true)); return null; }
    if (now.remote && waiting) { waiting = false; queueMicrotask(() => goWith(stepHref('done', id), t('setup.remote.success', {name: now.name}))); }
    const row = (title, detail, value, label) => stepRow({title, detail, state: value, label});
    return h('div.setup-rows', row(t('setup.remote.local'), t('setup.remote.localHint', {name: now.name}), now.check?.state || 'waiting'),
      row(t('setup.remote.space'), t(now.synced ? 'setup.remote.spaceDone' : 'setup.remote.spaceWait'), now.synced ? 'passed' : 'pending', t(now.synced ? 'setup.remote.registered' : 'setup.remote.registering')),
      row(t('setup.remote.app'), t(now.remote ? 'setup.remote.appDone' : 'setup.remote.appWait'), now.remote ? 'passed' : 'pending', t(now.remote ? 'state.verified' : 'state.pending')));
  });
  return frame(ctx, 'remote', {id, title: t(s.remote ? 'setup.remote.verified' : 'setup.remote.title'), hint: t(s.remote ? 'setup.remote.verifiedHint' : 'setup.remote.hint'),
    body: [h('div', {role: 'status'}, state), !s.remote && h('div.setup-todo', h('strong', t('setup.remote.how')), h('ol', [1, 2, 3].map(n => h('li', t('setup.remote.how' + n, {name: s.name})))), h('p', t('setup.remote.fail') + ' ', h('a', {href: '#/diagnosis'}, t('setup.remote.diagnose'))))],
    foot: s.remote ? linkButton(t('setup.next'), stepHref('done', id), {variant: ''}) : linkButton(t('setup.remote.skip'), stepHref('done', id))});
}

/* ---- Summary ---- */
function done(ctx) {
  if (store.needsPassword) return redirect(stepHref('security'));
  postponeSetup();
  return h('div.setup', painted(ctx, () => [bound(), services().map(s => [s.id, s.name, s.shared, s.remote, s.disabled])], () => {
    const all = services().filter(s => !s.disabled), shared = all.filter(s => s.shared), verified = shared.filter(s => s.remote), complete = bound() && verified.length > 0;
    const row = (title, detail, ok, label, href, action) => h('div.opx-row', h('div', h('strong', title), h('p', detail)), h('div.opx-actions', badge(label, ok ? 'success' : 'secondary'), !ok && href && linkButton(action, href, {size: 'sm'})));
    const share = all.find(s => !s.shared), verify = shared.find(s => !s.remote);
    return h('div.setup-card', h('div.setup-title', h('h1', {tabIndex: -1}, t(complete ? 'setup.finish.title' : 'setup.finish.partTitle')), h('p', t(complete ? 'setup.finish.hint' : 'setup.finish.partHint'))),
      h('div.setup-body', h('div.opx-list', row(t('setup.step.security'), t('setup.finish.password'), true, t('setup.done')),
        row(t('setup.step.space'), t(bound() ? 'setup.finish.space' : 'setup.finish.noSpace'), bound(), t(bound() ? 'setup.done' : 'setup.open'), stepHref('space'), t('setup.finish.link')),
        row(t('setup.finish.services'), all.length ? t('setup.finish.count', {total: all.length, shared: shared.length}) : t('setup.finish.noServices'), all.length > 0 && (!bound() || shared.length > 0), t(all.length && (!bound() || shared.length) ? 'setup.done' : 'setup.open'), share ? stepHref('share', share.id) : stepHref('discover'), t(share ? 'setup.finish.share' : 'setup.finish.find')),
        row(t('setup.step.remote'), verified.length ? t('setup.finish.verified', {names: verified.map(s => s.name).join(', ')}) : t('setup.finish.notVerified'), verified.length > 0, t(verified.length ? 'setup.done' : 'setup.open'), verify && stepHref('remote', verify.id), t('setup.finish.verify')))),
      h('div.setup-foot', all.length > 0 && linkButton(t('setup.finish.more'), stepHref('discover')), h('span.opx-grow'), linkButton(t('setup.finish.open'), '#/overview', {variant: ''})));
  }));
}

const render = {security, space, discover, check, share, remote, done};
page('#/setup', {title: 'setup.title', bare: true, render: () => redirect(nextStep())});
page('#/setup/:step', {title: 'setup.title', bare: true, render(ctx) {
  const {step} = ctx.params;
  if (!Object.hasOwn(render, step)) return redirect('#/setup');
  // Nothing can be set up before the manager is protected.
  if (store.needsPassword && step !== 'security') return redirect(stepHref('security'));
  return render[step](ctx);
}});
