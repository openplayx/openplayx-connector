// Settings, and the parts they share with the first-run wizard: the pairing
// panel and the password form.
//
// pairingPanel(ctx, 'bind' | 'space_key', {onDone})  asks for a code and shows it
//   until the App has approved it; onDone runs once, when that happens.
// passwordForm({onSaved, submit})  sets or changes the password and stays signed in.
// painted(ctx, key, draw)  draws again only when key() changes, so inputs and
//   focus survive the polling. draw returns nodes.
import {act, api, badge, button, card, confirmDialog, copyText, field, h, linkButton, login, logout, notice, page, pageHead, refresh, services, signedOut, store, t, timeAgo} from './core.js';
import {call, errorText, goWith, infoNote, send, warningNote} from './catalog.js';

export function painted(ctx, key, draw) {
  const node = h('div.setup-paint');
  let last = null;
  const update = () => {
    const now = JSON.stringify(key());
    if (now === last) return null;
    const focused = node.contains(document.activeElement);
    last = now;
    node.replaceChildren(...[draw()].flat(Infinity).filter(Boolean));
    if (focused) node.querySelector('button:not([disabled]),input,a[href]')?.focus({preventScroll: true});
    return null;
  };
  return [ctx.live(update), node];
}

/* ---- First run ---- */
// "Later" is remembered in this browser only; without storage, until a reload.
const later = 'opx-connector-setup-later';
let postponed = false;
export function postponeSetup() {
  postponed = true;
  try { localStorage.setItem(later, '1'); } catch { /* private mode */ }
}
export function setupPostponed() {
  if (postponed) return true;
  try { return localStorage.getItem(later) === '1'; } catch { return false; }
}

/* ---- Pairing ---- */
const clock = left => Math.floor(left / 60) + ':' + String(left % 60).padStart(2, '0');

export function pairingPanel(ctx, purpose, {onDone = () => {}} = {}) {
  const keys = purpose === 'space_key', path = keys ? 'space-key' : 'bind';
  const finished = () => !!(keys ? store.platform.spaceKey : store.platform.bound);
  const wasFinished = finished();
  let told = false, expires = 0, left = null, asked = false;
  const tick = () => {
    if (!expires || !left) return;
    const seconds = Math.max(0, Math.ceil((expires - Date.now()) / 1000));
    left.textContent = seconds ? t('setup.pair.left', {time: clock(seconds)}) : t('setup.pair.ending');
    // The server decides when a code has ended; ask it once instead of waiting for the next poll.
    if (!seconds && !asked) { asked = true; refresh().catch(() => {}); }
  };
  const timer = setInterval(tick, 1000);
  ctx.cleanup(() => clearInterval(timer));
  const renew = variant => button(t('setup.pair.renew'), () => send(path, {renew: true}), variant);
  const cancel = label => button(label, () => send('pairing/cancel'), {variant: 'ghost'});

  // The same text as the QR code, for an App on a device without a camera.
  function linkCopy(link) {
    const box = h('div.setup-copy'), text = h('code.setup-link', {tabIndex: 0, 'aria-label': t('setup.pair.link')}, link), status = h('p', {role: 'status'});
    box.append(h('p', t('setup.pair.linkHint')), text,
      h('div.opx-actions', button(t('setup.pair.copy'), async () => { status.textContent = t(await copyText(link, box, text) ? 'setup.pair.copied' : 'setup.pair.copyFailed'); }, {variant: 'outline', size: 'sm'})), status);
    return box;
  }

  function draw() {
    const state = store.platform, pairing = state.pairing?.purpose === purpose ? state.pairing : {state: 'none'};
    expires = 0; left = null; asked = false;
    if (finished()) return [];
    if (!keys && state.enrollmentName) return h('div.setup-box', {role: 'status'}, h('div', badge(t('setup.pair.connecting'), 'info')), h('p', t('setup.pair.enrolling', {name: state.enrollmentName})));
    if (pairing.state === 'expired' || pairing.state === 'rejected') {
      return h('div.setup-box', {role: 'status'}, h('div', badge(t('setup.pair.invalid'), 'warning')), h('h3', t('setup.pair.invalidTitle')), h('p', t('setup.pair.invalidHint')),
        h('div.opx-actions', renew(), cancel(t('setup.pair.dismiss'))));
    }
    if (pairing.state === 'waiting') {
      expires = Date.parse(pairing.expiresAt);
      left = h('p.setup-left');
      tick();
      const qr = h('div.setup-box', h('h3', t('setup.pair.scan')), state.pairingQR && h('img.setup-qr', {src: state.pairingQR, width: 220, height: 220, alt: t('setup.pair.qrAlt')}),
        h('p', t(keys ? 'setup.pair.scanKeyHint' : 'setup.pair.scanHint')), state.pairingLink && linkCopy(state.pairingLink));
      const side = h('div.setup-box', h('h3', t(keys ? 'setup.pair.inApp' : 'setup.pair.manual')),
        keys ? h('p', t('setup.pair.keyNeedsScan')) : [h('p', t('setup.pair.manualHint')), h('strong.setup-code', state.userCode || ''), h('p', t('setup.pair.manualKeys'))],
        h('hr'), h('div', {role: 'status'}, badge(t('setup.pair.waiting'), 'warning')), left, h('p', t('setup.pair.admin')),
        h('div.opx-actions', renew({variant: 'outline', size: 'sm'}), cancel(t('shell.cancel'))), h('p', t('setup.pair.newest')),
        !keys && state.approvalURL && h('p', h('a.opx-link', {href: state.approvalURL, target: '_blank', rel: 'noopener noreferrer'}, t('setup.pair.email'))));
      return h('div.setup-boxes', qr, side);
    }
    if (keys) return h('div', button(t('settings.key.request'), () => send(path), {variant: 'outline'}));
    // 40 characters stay below the 128 bytes the platform accepts.
    const name = field(t('setup.pair.name'), {value: state.connectorName || t('setup.pair.defaultName'), required: true, maxLength: 40, autocomplete: 'off', hint: t('setup.pair.nameHint')});
    return h('form.setup-inline', {onsubmit: act(async () => { await send(path, {name: name.input.value.trim()}); })}, name.node, button(t('setup.pair.create'), null, {type: 'submit'}));
  }
  return painted(ctx, () => {
    const state = store.platform;
    if (finished() && !wasFinished && !told) { told = true; queueMicrotask(onDone); }
    return [finished(), state.pairing, state.enrollmentName, state.pairingQR, state.pairingLink, state.userCode, state.approvalURL, state.connectorName];
  }, draw);
}

/* ---- Password ---- */
function secret(label, props) {
  const item = field(label, {type: 'password', required: true, maxLength: 256, ...props}), error = h('p.opx-error', {id: item.input.id + 'e'});
  item.node.append(error);
  item.fail = text => {
    error.textContent = text;
    if (text) { item.input.setAttribute('aria-invalid', 'true'); item.input.setAttribute('aria-describedby', error.id); } else { item.input.removeAttribute('aria-invalid'); item.input.removeAttribute('aria-describedby'); }
  };
  item.input.addEventListener('input', () => item.fail(''));
  return item;
}

export function passwordForm({submit, onSaved, beforeLogin = () => {}, extra = []}) {
  const change = !store.needsPassword;
  const current = change && secret(t('settings.password.current'), {autocomplete: 'current-password'});
  const next = secret(t(change ? 'settings.password.next' : 'settings.password.first'), {autocomplete: 'new-password', hint: t('settings.password.rule')});
  const again = secret(t('settings.password.again'), {autocomplete: 'new-password'});
  const save = async () => {
    for (const item of [current, next, again]) item && item.fail('');
    const wrong = (item, text) => { item.fail(text); item.input.focus(); };
    if (current && !current.input.value) return wrong(current, t('settings.password.needCurrent'));
    if ([...next.input.value].length < 8) return wrong(next, t('settings.password.short'));
    if (next.input.value !== again.input.value) return wrong(again, t('settings.password.differ'));
    const password = next.input.value;
    try { await api('password', change ? {password, currentPassword: current.input.value} : {password}); } catch (error) {
      if (error.code === 'wrongPassword') return wrong(current, error.message);
      throw error;
    }
    // Every session ended, this one too: sign in again with the new password.
    store.needsPassword = false;
    beforeLogin();
    try { await login(password); } catch { signedOut(); notice(t('settings.password.signIn'), 'success'); return; }
    onSaved();
  };
  return h('form.opx-stack.setup-password', {noValidate: true, onsubmit: act(save)}, current && current.node, next.node, again.node, h('div.opx-actions', button(submit, null, {type: 'submit'}), extra));
}

/* ---- Settings ---- */
const shortId = id => id ? id.length > 14 ? id.slice(0, 8) + '…' + id.slice(-4) : id : '–';
const definition = (label, value, title) => h('div', h('dt', label), h('dd', {title}, value));
const nodeName = node => node ? [node.name, node.region].filter(Boolean).join(' · ') : '';
const sharedCount = () => services().filter(s => s.shared).length;

function tabs(current) {
  return h('nav.setup-tabs', {'aria-label': t('settings.title')}, [['general', '#/settings'], ['advanced', '#/settings/advanced']].map(([id, href]) => h('a', {href, 'aria-current': id === current ? 'page' : null}, t('settings.tab.' + id))));
}
const head = (title, ...side) => h('header.setup-head', h('h2', title), h('div', side));

async function unbind() {
  const count = sharedCount();
  const sure = await confirmDialog({title: t('settings.space.unbindTitle'), body: [count ? t('settings.space.unbindShared', {count}) : t('settings.space.unbindNone'), t('settings.space.unbindKeep')], warning: t('settings.space.unbindAgain'), confirm: t('settings.space.unbind'), danger: true});
  if (!sure) return;
  // Someone who unlinks on purpose is not a new user.
  postponeSetup();
  await send('unbind', {confirm: true});
  notice(t('settings.space.unbound'), 'success');
}

function spaceCard(ctx) {
  const section = h('section.opx-stack');
  const state = painted(ctx, () => [store.platform.bound, services().length > 0], () => {
    const kept = !store.platform.bound && services().length > 0;
    return store.platform.bound ? badge(t('settings.space.linked'), 'success') : badge(t(kept ? 'settings.space.kept' : 'settings.space.notLinked'), kept ? 'warning' : 'secondary');
  });
  const facts = painted(ctx, () => { const s = store.platform; return [s.bound, s.spaceId, s.connectorId, s.connectorName, s.nodeId, s.nodes, services().length, s.environment]; }, () => {
    const s = store.platform, count = services().length;
    if (!s.bound) return count ? h('div.svc-note', {data: {tone: 'warning'}}, h('strong', t('settings.space.keptTitle', {count})), h('p', t('settings.space.keptHint'))) : h('p.opx-muted', t('settings.space.notLinkedHint'));
    return [h('div.setup-facts', h('dl.opx-dl.svc-dl', definition(t('settings.space.device'), s.connectorName || 'Connector'), definition(t('settings.space.id'), shortId(s.spaceId), s.spaceId), definition(t('settings.space.connectorId'), shortId(s.connectorId), s.connectorId),
      definition(t('settings.space.node'), nodeName((s.nodes || []).find(node => node.nodeId === s.nodeId)) || t('settings.space.nodeWaiting'))), button(t('settings.space.unbind'), unbind, {variant: 'outline', tone: 'danger'})),
      h('p.opx-small', t('settings.space.hint')), s.environment === 'production' && h('p.opx-small', h('a.opx-link', {href: 'https://openplayx.com/account/', target: '_blank', rel: 'noopener noreferrer'}, t('settings.space.cloud')))];
  });
  const linked = () => services().length ? goWith('#/services', t('settings.space.chooseShare')) : goWith('#/settings', t('settings.space.linkedNow'));
  section.append(...facts, ...painted(ctx, () => [store.platform.bound], () => store.platform.bound ? null : pairingPanel(ctx, 'bind', {onDone: linked})));
  return h('section.card', head(t('settings.space.title'), state), section);
}

function keyCard(ctx) {
  return painted(ctx, () => [store.platform.bound, store.platform.spaceKey], () => {
    if (!store.platform.bound) return null;
    const ready = store.platform.spaceKey;
    return h('section.card', head(t('settings.key.title'), badge(t(ready ? 'settings.key.on' : 'settings.key.off'), ready ? 'success' : 'warning')),
      h('section.opx-stack', h('p.opx-muted', t(ready ? 'settings.key.onHint' : 'settings.key.offHint')), ready ? null : pairingPanel(ctx, 'space_key', {onDone: () => notice(t('settings.key.done'), 'success')})));
  });
}

function securityCard() {
  const content = h('section.opx-stack'), set = !store.needsPassword;
  const closed = focus => {
    const open = button(t(set ? 'settings.password.change' : 'settings.password.set'), show, {variant: 'outline'});
    content.replaceChildren(h('div.setup-row', h('p.opx-muted', t('settings.security.hint')), h('div.opx-actions', open, button(t('settings.security.signOut'), logout, {variant: 'ghost'}))));
    if (focus) open.focus();
  };
  const show = () => {
    const form = passwordForm({submit: t('settings.password.save'), onSaved: () => notice(t('settings.password.saved'), 'success'), extra: button(t('shell.cancel'), () => closed(true), {variant: 'ghost'})});
    content.replaceChildren(infoNote(t('settings.password.others')), form);
    form.querySelector('input').focus();
  };
  closed(false);
  return h('section.card', head(t('settings.security.title'), badge(t(set ? 'settings.security.set' : 'settings.security.notSet'), set ? 'success' : 'warning')), content);
}

function startupRow(ctx) {
  const holder = h('div.setup-paint');
  let gone = false;
  ctx.cleanup(() => { gone = true; });
  // Installed as a service or in a container, the system decides: no switch then.
  api('platform/startup').then(state => {
    if (gone || !state.supported) return;
    const input = h('input.input', {type: 'checkbox', role: 'switch', id: 'startup', checked: state.enabled, 'aria-describedby': 'startup-hint', onchange: async () => {
      const enabled = input.checked;
      input.disabled = true;
      try { input.checked = (await call('platform/startup', {enabled})).enabled; notice(''); } catch (error) { input.checked = !enabled; notice(errorText(error), 'destructive'); }
      input.disabled = false;
      input.focus();
    }});
    holder.append(h('div.opx-row', h('div', h('label', {htmlFor: 'startup'}, h('strong', t('settings.run.startup'))), h('p', {id: 'startup-hint'}, t('settings.run.startupHint'))), input));
  }).catch(() => {});
  return holder;
}

page('#/settings', {nav: 'settings', title: 'settings.title', render(ctx) {
  return h('div.opx-stack.mgr-page', pageHead(t('settings.title'), t('settings.hint')), tabs('general'), spaceCard(ctx), keyCard(ctx), securityCard(),
    h('section.card', head(t('settings.run.title')), h('section.opx-list', startupRow(ctx),
      h('div.opx-row', h('div', h('strong', t('settings.run.version')), h('p', 'OpenPlayX Connector v' + store.platform.version))),
      h('div.opx-row', h('div', h('strong', t('settings.run.setup')), h('p', t('settings.run.setupHint'))), linkButton(t('settings.run.openSetup'), '#/setup', {size: 'sm'})),
      h('div.opx-row', h('div', h('strong', t('settings.tab.advanced')), h('p', t('settings.run.advancedHint'))), linkButton(t('settings.run.openAdvanced'), '#/settings/advanced', {size: 'sm'})))));
}});

function nodesCard(ctx) {
  return card(t('settings.nodes.title'), t('settings.nodes.hint'), painted(ctx, () => { const s = store.platform; return [s.bound, s.nodes, s.nodeHealth, s.nodeId, s.reportedNodeId]; }, () => {
    const s = store.platform, nodes = s.nodes || [];
    if (!nodes.length) return h('p.opx-muted', t(s.bound ? 'settings.nodes.none' : 'settings.nodes.afterLink'));
    return h('div.opx-list', nodes.map(node => {
      const health = s.nodeHealth?.[node.nodeId], current = node.nodeId === s.nodeId;
      return h('div.opx-row', h('div', h('strong', nodeName(node)), h('p', [node.host, health && (health.ok ? t('settings.nodes.latency', {ms: health.rttMs}) : t('settings.nodes.unreachable'))].filter(Boolean).join(' · '))),
        current ? badge(t(s.reportedNodeId === node.nodeId ? 'settings.nodes.current' : 'settings.nodes.pending'), s.reportedNodeId === node.nodeId ? 'success' : 'warning') : badge(t('settings.nodes.standby')));
    }));
  }));
}

function environmentCard() {
  const current = store.platform.environment || 'production', name = id => t(id === 'test' ? 'settings.environment.test' : 'settings.environment.production');
  const choice = field(t('settings.environment.label'), {value: current, options: ['production', 'test'].map(id => [id, name(id)])});
  const submit = button(t('settings.environment.switch'), null, {type: 'submit', variant: 'outline', disabled: true});
  choice.input.addEventListener('change', () => { submit.disabled = choice.input.value === current; });
  return card(t('settings.environment.title'), t('settings.environment.hint'), h('form.setup-inline', {onsubmit: act(async () => {
    const environment = choice.input.value, count = sharedCount();
    if (environment === current) return;
    const sure = await confirmDialog({title: t('settings.environment.confirmTitle', {name: name(environment)}), body: [store.platform.bound && count ? t('settings.environment.stops', {count}) : t('settings.environment.stopsNone'), t('settings.environment.keeps', {name: name(current)})], warning: t('settings.environment.first'), confirm: t('settings.environment.switch')});
    if (!sure) return;
    postponeSetup();
    await send('environment', {environment, confirm: true});
    goWith('#/settings', t('settings.environment.done', {name: name(environment)}));
  })}, choice.node, submit), h('p.opx-small', t('settings.environment.address') + ' ', h('span.opx-mono', store.platform.apiOrigin || '–')), current === 'test' && warningNote(t('settings.environment.testHint')));
}

page('#/settings/advanced', {nav: 'settings', title: 'settings.tab.advanced', render(ctx) {
  const running = value => t(value === 'active' ? 'settings.local.running' : value === 'failed' ? 'settings.local.failed' : 'settings.local.stopped');
  return h('div.opx-stack.mgr-page', pageHead(t('settings.tab.advanced'), t('settings.advancedHint')), tabs('advanced'), nodesCard(ctx),
    // Another tab can switch it too; the form must then show the new one.
    painted(ctx, () => [store.platform.environment], environmentCard),
    card(t('settings.local.title'), null, painted(ctx, () => { const s = store.platform; return [s.components, s.version, s.lastSync && timeAgo(s.lastSync), s.bound]; }, () => {
      const s = store.platform, synced = s.lastSync && !s.lastSync.startsWith('0001');
      return h('dl.opx-dl', definition(t('settings.local.address'), h('span.opx-mono', location.origin)), definition(t('settings.run.version'), 'v' + s.version),
        definition(t('settings.local.connection'), running(s.components?.['sing-box'])), definition(t('settings.local.forwarding'), running(s.components?.frpc)), s.bound && definition(t('settings.local.sync'), synced ? timeAgo(s.lastSync) : t('settings.local.never')));
    }), h('p.opx-small', t('settings.local.hint'))));
}});
