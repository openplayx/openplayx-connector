// The form of one service, its connection test, and what sharing it means.
//
// serviceForm({software, prefill, service, actions, onChecked, onSaved})
//   software   catalogue id ('jellyfin', 'jackett', ...; see catalog.js)
//   prefill    {name, host, port, scheme, path} from discovery, all optional
//   service    a saved service to edit instead of adding one
//   actions    false hides the form's own buttons (then call check() and save())
//   onChecked(check)            after every test and with null when an edit makes it stale
//   onSaved({service, check})   after saving; check is null when it was not tested.
//                  An edit can end the sharing: compare service.shared with before.
// returns {node, check(), save(), result()}:
//   check()  validates and tests; resolves to the check, or null when a field is
//            wrong (it is marked and focused). check.state is passed or failed.
//   save()   validates and saves, never shares; resolves to the saved service or null.
//   result() is the current check, null when untested or stale.
// check() and save() reject only when the Connector refuses; use them inside act().
//
// checkSteps(check, running) returns the two rows of a test.
// shareConsent(service) returns the list of what goes to the Space when shared.
import {act, api, button, checkbox, codeText, field, h, icon, service, services, stepRow, t, write} from './core.js';
import {application, catalog, failedStep, helpText, infoNote, serviceBody, softwareById, softwareName, softwareOf, usesHTTP, warningNote} from './catalog.js';

export function checkSteps(check, running = false) {
  const step = id => check?.steps?.find(item => item.id === id);
  const row = (id, state) => {
    const result = running || !check ? {state} : step(id) || {state: 'skipped'};
    let detail = t('services.check.' + id + 'Hint');
    if (!running && check) detail = result.state === 'passed' ? [t('services.check.' + id + 'Passed'), result.detail].filter(Boolean).join(' · ') : [result.code && codeText(result.code), result.code?.startsWith('host_key') ? '' : result.detail].filter(Boolean).join(' · ');
    return stepRow({number: id === 'reach' ? 1 : 2, title: t('services.check.' + id), detail, state: result.state});
  };
  return h('div.svc-steps', row('reach', running ? 'running' : 'waiting'), row('auth', 'waiting'));
}

export function shareConsent(s) {
  const item = softwareOf(s);
  const line = (title, detail) => h('li', icon('check'), h('div', h('strong', title), h('p', detail)));
  const secret = item.adapter ? line(t('services.share.adapterKey'), t('services.share.adapterKeyHint', {name: softwareName(item)}))
    : s.hasPassword ? line(t(s.username ? 'services.share.password' : 'services.share.token'), t('services.share.passwordHint', {name: s.username || s.name}))
      : line(t('services.share.noPassword'), t('services.share.noPasswordHint'));
  return h('ul.svc-consent',
    line(t('services.share.access', {name: s.name}), t('services.share.accessHint')),
    line(t('services.share.info'), t(item.adapter ? 'services.share.infoAdapterHint' : 'services.share.infoHint')),
    secret);
}

const privateHost = host => host === 'localhost' || host === '::1' || /^f[cd][0-9a-f:]+$/i.test(host)
  || /^(\d{1,3}\.){3}\d{1,3}$/.test(host) && host.split('.').every(part => Number(part) < 256 && String(Number(part)) === part) && /^(127\.|10\.|192\.168\.|172\.(1[6-9]|2\d|3[01])\.)/.test(host);

// An input with a message below it that says what is wrong.
function input(label, options) {
  const item = field(label, options), id = item.input.id + 'e', error = h('p.opx-error', {id});
  item.node.append(error);
  item.fail = text => {
    error.textContent = text;
    if (text) { item.input.setAttribute('aria-invalid', 'true'); item.input.setAttribute('aria-describedby', id); } else { item.input.removeAttribute('aria-invalid'); item.input.removeAttribute('aria-describedby'); }
  };
  item.input.addEventListener('input', () => item.fail(''));
  return item;
}

function freeName(name, id) {
  const taken = new Set(services().filter(s => s.id !== id).map(s => s.name));
  let candidate = name;
  for (let n = 2; taken.has(candidate); n++) candidate = name + ' ' + n;
  return candidate;
}

export function serviceForm({software, prefill = {}, service: saved = null, actions = true, onChecked = () => {}, onSaved = () => {}}) {
  let item = saved ? softwareOf(saved) : softwareById(software);
  const app = saved ? application(saved) : {}, localAccess = saved?.sourceDescriptor?.localAccess;
  let hostKey = saved?.hostKey || '', check = null, running = false, run = 0, failure = '', offeredKey = '', hostKeyFor = '', refocus = false;

  const name = input(t('services.form.name'), {value: saved?.name || freeName(prefill.name || softwareName(item)), required: true, maxLength: 60});
  const kind = saved && field(t('services.form.software'), {value: item.id, hint: t('services.form.softwareHint'), options: catalog.map(entry => [entry.id, softwareName(entry)])});
  const scheme = field(t('services.form.scheme'), {value: app.scheme === 'https' || prefill.scheme === 'https' ? 'https' : 'http', options: [['http', 'HTTP'], ['https', 'HTTPS']]});
  const host = input(t('services.form.host'), {value: saved?.host || prefill.host || '', placeholder: '192.168.1.12', hint: t('services.form.hostHint'), autocomplete: 'off', spellcheck: false, autocapitalize: 'none'});
  const port = input(t('services.form.port'), {value: String(saved?.port || prefill.port || item.port), inputMode: 'numeric', maxLength: 5, autocomplete: 'off'});
  const tls = input(t('services.form.tls'), {value: app.tlsServerName || '', placeholder: 'media.example.com', hint: t('services.form.tlsHint'), autocomplete: 'off', spellcheck: false});
  const path = input(t('services.form.path'), {value: saved ? app.basePath || '' : prefill.path ?? item.path ?? '', autocomplete: 'off', spellcheck: false});
  const pathHint = h('p.opx-small');
  path.node.append(pathHint);
  const username = input(t('services.form.username'), {value: saved?.username || '', autocomplete: 'off', spellcheck: false, autocapitalize: 'none'});
  const usernameHint = h('p.opx-small');
  username.node.append(usernameHint);
  const domain = input(t('services.form.domain'), {value: saved?.domain || '', hint: t('services.form.domainHint'), autocomplete: 'off'});
  const password = input(t('services.form.password'), {type: 'password', autocomplete: 'new-password'});
  const passwordLabel = password.node.querySelector('label'), passwordHint = h('p.opx-small');
  password.node.append(passwordHint);
  const noToken = checkbox(t('services.form.noToken'));
  const lan = checkbox(t('services.form.lan'), !!localAccess);
  const lanURL = input(t('services.form.lanUrl'), {value: localAccess?.endpoint || '', placeholder: 'https://media.example.com:8920', autocomplete: 'off', spellcheck: false});
  const lanPin = input(t('services.form.lanPin'), {value: localAccess?.identity?.value || '', hint: t('services.form.lanPinHint'), autocomplete: 'off', spellcheck: false});
  const lanFields = h('div.opx-stack', lanURL.node, lanPin.node), lanGroup = h('div.opx-stack', lan.node, h('p.opx-small', t('services.form.lanHint')), lanFields);
  const tlsNote = h('p.svc-note', {data: {tone: 'warning'}});
  const pathMain = h('div.svc-slot'), pathMore = h('div.svc-slot'), accountGroup = h('div.opx-stack', username.node, password.node, noToken.node);
  const more = h('details.svc-more', h('summary', t('services.form.more')), h('div.opx-stack', domain.node, pathMore, lanGroup));
  more.open = !!(localAccess || saved?.domain || !pathVisible() && path.input.value);

  const addressRow = h('div.svc-address', scheme.node, host.node, port.node);
  const fields = h('div.opx-stack.svc-fields', name.node, kind?.node, addressRow, tls.node, tlsNote, pathMain, accountGroup, more);
  const capability = h('div.opx-stack'), result = h('div.opx-stack', {role: 'status', 'aria-live': 'polite'}), foot = h('div.opx-actions.end.svc-foot');
  const node = h('form.svc-form', {noValidate: true, onsubmit: act(() => check?.state === 'passed' ? save() : test())},
    h('section.card', h('section.svc-columns', fields, h('aside.svc-aside', capability, result))), actions && foot);

  function pathVisible() { return item.type === 'mcp' && !item.adapter; }
  // Which address the saved password belongs to.
  const endpoint = () => [item.type, host.input.value.trim(), port.input.value.trim(), ...(usesHTTP(item.type) ? [scheme.input.value, scheme.input.value === 'https' ? tls.input.value.trim() : ''] : [])].join('\n');
  const savedEndpoint = saved && [saved.type, saved.host, saved.port, ...(usesHTTP(saved.type) ? [app.scheme || 'http', app.tlsServerName || ''] : [])].join('\n');
  const keepsPassword = () => !!saved?.hasPassword && endpoint() === savedEndpoint;

  function layout() {
    const http = usesHTTP(item.type), secure = http && scheme.input.value === 'https';
    scheme.node.hidden = !http;
    addressRow.dataset.scheme = String(http);
    tls.node.hidden = !secure;
    tlsNote.hidden = !secure || item.type !== 'mcp' || !!item.adapter;
    tlsNote.textContent = t(saved?.tools && app.scheme !== 'https' ? 'services.form.httpsTools' : 'services.form.httpsMcp');
    (pathVisible() ? pathMain : pathMore).append(path.node);
    path.node.hidden = !http;
    pathHint.textContent = t(item.type === 'mcp' && !item.adapter ? 'services.form.pathMcpHint' : 'services.form.pathHint');
    path.input.placeholder = item.path || '/';
    accountGroup.hidden = item.auth === 'none';
    username.node.hidden = item.auth !== 'account';
    usernameHint.textContent = t(['smb', 'webdav', 'sftp'].includes(item.type) ? 'services.form.guestHint' : 'services.form.accountHint');
    domain.node.hidden = item.type !== 'smb';
    lanGroup.hidden = !http || !!item.adapter;
    lanFields.hidden = !lan.input.checked;
    more.hidden = item.type !== 'smb' && !http;
    passwordLabel.textContent = t({apiKey: 'services.form.apiKey', token: 'services.form.plexToken', bearer: 'services.form.bearer'}[item.auth] || 'services.form.password');
    const again = saved?.hasPassword && !keepsPassword();
    noToken.node.hidden = !(saved?.hasPassword && item.auth === 'bearer');
    password.input.disabled = !noToken.node.hidden && noToken.input.checked;
    password.input.placeholder = keepsPassword() ? t('services.form.passwordSaved') : '';
    passwordHint.textContent = again ? t('services.form.passwordAgain') : item.auth === 'apiKey' ? t('services.form.apiKeyHint', {name: softwareName(item)}) : item.auth === 'token' ? t('services.form.plexTokenHint') : item.auth === 'bearer' ? t('services.form.bearerHint') : t('services.form.passwordHint');
    capability.replaceChildren(h('h2', t('services.form.offers')), h('p.opx-muted', t('services.offers.' + item.id)));
  }

  // People paste whole addresses: take them apart.
  function splitAddress() {
    const value = host.input.value.trim(), parts = /^(?:([a-z][a-z0-9+.-]*):\/\/)?(?:[^@/]*@)?(\[[0-9a-f:]+\]|[^/:[\]\s]+)(?::(\d{1,5}))?(\/[^?#\s]*)?$/i.exec(value);
    host.input.value = value;
    if (!parts || !(parts[1] || parts[3] || parts[4])) return;
    const [, protocol, address, number, folder] = parts, http = usesHTTP(item.type), named = address.replace(/^\[|\]$/g, '');
    host.input.value = named;
    if (http && /^https?$/i.test(protocol || '')) {
      scheme.input.value = protocol.toLowerCase();
      if (!number) port.input.value = protocol.toLowerCase() === 'https' ? '443' : '80';
    }
    if (number) port.input.value = number;
    if (http && folder && folder !== '/') { path.input.value = folder; if (!pathVisible()) more.open = true; }
    if (http && scheme.input.value === 'https' && !privateHost(named) && /[a-z]/i.test(named)) { tls.input.value = named; host.input.value = ''; }
    layout();
  }

  function valid({onlyConnection = false} = {}) {
    splitAddress();
    const errors = [], wrong = (target, key, vars) => errors.push([target, t(key, vars)]);
    if (!onlyConnection) {
      if (!name.input.value.trim()) wrong(name, 'services.form.needName');
      else if (services().some(s => s.id !== saved?.id && s.name === name.input.value.trim())) wrong(name, 'codes.duplicate_service_name');
    }
    if (!privateHost(host.input.value)) wrong(host, host.input.value ? 'services.form.badHost' : 'services.form.needHost');
    const number = Number(port.input.value);
    if (!Number.isInteger(number) || number < 1 || number > 65535) wrong(port, 'services.form.badPort');
    if (usesHTTP(item.type)) {
      const folder = path.input.value.trim();
      if (folder && (!/^\/(?!\/)[^?#\\\s]*$/.test(folder))) { wrong(path, 'services.form.badPath'); if (!pathVisible()) more.open = true; }
      if (scheme.input.value === 'https' && !/^[a-z0-9]([a-z0-9.-]*[a-z0-9])?$/i.test(tls.input.value.trim())) wrong(tls, 'services.form.needTls');
      if (lan.input.checked && !item.adapter) {
        let url = null;
        try { url = new URL(lanURL.input.value.trim()); } catch { /* reported below */ }
        if (url?.protocol !== 'https:' || url.username || url.search || url.hash) wrong(lanURL, 'services.form.badLanUrl');
        else if (url.pathname.replace(/\/$/, '') !== folder.replace(/\/$/, '')) wrong(lanURL, 'services.form.badLanPath');
        if (!/^[a-f0-9]{64}$/i.test(lanPin.input.value.replace(/[\s:]/g, ''))) wrong(lanPin, 'services.form.badLanPin');
        if (errors.some(([target]) => target === lanURL || target === lanPin)) more.open = true;
      }
    }
    const needs = item.auth === 'apiKey' || item.auth === 'token' || item.auth === 'account' && username.input.value.trim() && saved?.hasPassword || item.auth === 'bearer' && saved?.hasPassword && !noToken.input.checked;
    if (needs && !password.input.value && !keepsPassword()) wrong(password, saved?.hasPassword ? 'codes.password_missing' : 'services.form.needKey');
    if (item.auth === 'account' && !username.input.value.trim() && password.input.value) wrong(username, 'services.form.needUsername');
    for (const target of [name, host, port, tls, path, username, password, lanURL, lanPin]) target.fail('');
    for (const [target, text] of errors) target.fail(text);
    errors[0]?.[0].input.focus();
    return !errors.length;
  }

  function descriptor() {
    if (item.type === 'other_tcp') return null;
    if (!usesHTTP(item.type)) return {schemaVersion: 1, kind: item.type, application: {scheme: item.type}};
    const value = {schemaVersion: 1, kind: item.type, application: {scheme: scheme.input.value, basePath: path.input.value.trim()}};
    if (value.application.scheme === 'https') value.application.tlsServerName = tls.input.value.trim();
    if (lan.input.checked && !item.adapter) value.localAccess = {mode: 'direct_https', endpoint: lanURL.input.value.trim(), identity: {kind: 'tls_certificate_sha256', value: lanPin.input.value.replace(/[\s:]/g, '').toLowerCase()}};
    return value;
  }
  function connection() {
    const body = {type: item.type, host: host.input.value, port: Number(port.input.value), software: item.id === 'other-tcp' ? '' : item.id, sourceDescriptor: descriptor(),
      username: item.auth === 'account' ? username.input.value.trim() : '', domain: item.type === 'smb' ? domain.input.value.trim() : ''};
    if (item.type === 'sftp') body.hostKey = hostKey;
    if (item.auth !== 'none' && !password.input.disabled && password.input.value) body.password = password.input.value;
    return body;
  }

  async function test() {
    if (!valid({onlyConnection: true})) return null;
    const mine = ++run, body = connection();
    running = true; check = null; failure = ''; offeredKey = '';
    draw();
    try {
      // Without the id the server does not fall back to the saved token.
      const reply = await api('platform/check/draft', saved && !password.input.disabled ? {...body, id: saved.id} : body);
      if (mine !== run) return null;
      check = reply.check;
      offeredKey = reply.hostKey || '';
    } catch (error) {
      if (mine !== run) return null;
      failure = error.message;
      if (!foot.isConnected) throw error;
    } finally {
      if (mine === run) { running = false; draw(); }
    }
    onChecked(check);
    return check;
  }
  async function save() {
    if (!valid()) return null;
    const body = {...connection(), name: name.input.value.trim()}, tested = check;
    let stored;
    if (saved) {
      if (password.input.disabled) body.password = '';
      const view = await write('services/update', serviceBody(service(saved.id) || saved, body));
      stored = view.services.find(s => s.id === saved.id);
    } else {
      const before = new Set(services().map(s => s.id));
      const view = await write('services', {...body, shared: false});
      stored = view.services.find(s => !s.deleted && !before.has(s.id));
    }
    onSaved({service: stored, check: tested});
    return stored;
  }

  function stale() {
    run++;
    // A fingerprint was confirmed for one server only.
    if (endpoint() !== hostKeyFor) { hostKey = ''; hostKeyFor = endpoint(); }
    if (!check && !running && !failure) return;
    running = false; check = null; failure = ''; offeredKey = '';
    draw();
    onChecked(null);
  }
  function draw() {
    const failed = failedStep(check);
    // The buttons are replaced: keep the keyboard on the main one, also across a test.
    refocus = foot.contains(document.activeElement) || result.contains(document.activeElement) || refocus && document.activeElement === document.body;
    result.replaceChildren(h('h2', t('services.check.title')), checkSteps(check, running));
    if (check?.state === 'passed') result.append(infoNote(t('services.check.passedNote')));
    if (failure) result.append(h('p.svc-note', {data: {tone: 'error'}}, failure));
    if (failed && offeredKey) {
      const changed = failed.code === 'host_key_changed';
      result.append(h('div.svc-key', h('strong', t(changed ? 'services.check.keyChanged' : 'services.check.keyNew')), h('code', offeredKey), h('p', t(changed ? 'services.check.keyChangedHint' : 'services.check.keyNewHint')),
        button(t('services.check.trust'), () => { hostKey = offeredKey; hostKeyFor = endpoint(); return test(); }, {variant: 'outline', size: 'sm'})));
    } else if (failed && helpText(failed.code)) result.append(warningNote(helpText(failed.code)));
    const problem = check?.state === 'failed' || !!failure, passed = check?.state === 'passed';
    const primary = button(t(running ? 'services.check.running' : passed ? (saved ? 'services.form.save' : 'services.form.saveNext') : problem ? 'services.check.retry' : 'services.check.start'), null, {type: 'submit', disabled: running});
    foot.replaceChildren(...[problem && h('p.opx-small.opx-grow', t(saved ? 'services.form.saveAnywayEditHint' : 'services.form.saveAnywayHint')), problem && button(t('services.form.saveAnyway'), save, {variant: 'outline'}), primary].filter(Boolean));
    if (refocus && !running) primary.focus({preventScroll: true});
  }

  const connectionFields = [scheme, host, port, tls, path, username, domain, password, noToken, lan, lanURL, lanPin];
  for (const target of connectionFields) target.input.addEventListener('input', () => { stale(); layout(); });
  scheme.input.addEventListener('change', () => {
    // Only a port that was never touched follows the protocol.
    const swap = {jellyfin: ['8096', '8920'], emby: ['8096', '8920'], webdav: ['80', '443']}[item.type], secure = scheme.input.value === 'https';
    if (swap && !saved && port.input.value === swap[secure ? 0 : 1]) port.input.value = swap[secure ? 1 : 0];
  });
  host.input.addEventListener('change', () => { splitAddress(); stale(); });
  kind?.input.addEventListener('change', () => {
    const previous = item;
    item = softwareById(kind.input.value);
    if (path.input.value === (previous.path || '')) path.input.value = item.path || '';
    stale();
    layout();
  });
  layout();
  draw();
  hostKeyFor = endpoint();
  return {node, check: test, save, result: () => check};
}
