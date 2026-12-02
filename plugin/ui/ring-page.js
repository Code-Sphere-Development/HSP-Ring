// @ts-nocheck -- plain browser JS served as-is by the core
// ring-page: the Ring accounts and devices of this system (overview, remove)
// and, inside the "Gerät hinzufügen" dialog, the sign-in with the Ring account
// (ring-add-page): email + password, the 2FA code, then the devices to take
// over. The plugin validates everything again; DOM is built with
// createElement/textContent only. The page never sees a token: the sign-in
// keeps the tokens in the plugin and hands out a session ID; the password is
// sent once and dropped from the page.
const PLUGIN_ID = 'ring';
const REFRESH_MS = 10000;

let texts = {};

// Texts: window.smarthome.t first (in the sandboxed iframe of an installed
// plugin the core answers with the plugin's own translations); the
// config-schema fetch is only a fallback outside the sandbox, where the page
// can reach /api. Inside the sandbox the page has an opaque origin and the
// fetch simply fails.
const viaCore = (key) => {
  const t = window.smarthome && window.smarthome.t;
  if (typeof t !== 'function') return undefined;
  try {
    const v = t(key);
    return v && v !== key ? v : undefined;
  } catch {
    return undefined;
  }
};

async function loadTexts() {
  if (viaCore('ring.ui.refresh') !== undefined) return; // the core translates
  try {
    const res = await fetch(`/api/v1/admin/plugins/${PLUGIN_ID}/config-schema`, { credentials: 'same-origin' });
    if (!res.ok) return;
    const tr = (await res.json()).translations || {};
    const lang = (document.documentElement.lang || 'de').slice(0, 2);
    texts = { ...(tr.de || {}), ...(tr[lang] || {}) };
  } catch {
    texts = {};
  }
}

function tr(key, params) {
  let msg = viaCore(key);
  if (msg === undefined) msg = texts[key];
  if (msg === undefined) msg = key;
  if (params) msg = msg.replace(/\{(\w+)\}/g, (whole, name) => (name in params ? String(params[name]) : whole));
  return msg;
}

const call = (action, payload) => window.smarthome.pluginAction(PLUGIN_ID, action, payload || {});

/** The plugin's own error code ("plugin_no_answer" -> "no_answer"). */
function errorCode(e) {
  const code = e && e.code ? String(e.code) : '';
  return code.startsWith('plugin_') ? code.slice('plugin_'.length) : code;
}

function errorText(e) {
  const code = errorCode(e);
  if (code) {
    const known = viaCore(`ring.err.${code}`);
    if (known !== undefined) return known;
    if (texts[`ring.err.${code}`] !== undefined) return texts[`ring.err.${code}`];
  }
  return e && e.message ? e.message : String(e);
}

/** Enter in a text field of box runs fn (no form submit in the sandbox). */
function onEnter(box, fn) {
  box.addEventListener('keydown', (ev) => {
    if (ev.key === 'Enter' && ev.target && ev.target.tagName === 'INPUT') {
      ev.preventDefault();
      fn();
    }
  });
}

const validEmail = (s) => /^[^\s@]+@[^\s@]+$/.test(String(s).trim());
const validCode = (s) => /^[0-9]{4,10}$/.test(String(s).replace(/\s+/g, ''));

function el(tag, props = {}, ...children) {
  const node = document.createElement(tag);
  Object.assign(node, props);
  node.append(...children);
  return node;
}

function button(label, onClick, className = '') {
  const b = el('button', { type: 'button', textContent: label, className });
  b.addEventListener('click', onClick);
  return b;
}

const style = `
  :host { display: block; padding: 1rem; font-family: inherit; }
  h3 { margin: 1rem 0 .5rem; font-size: 1rem; }
  section { border: 1px solid var(--color-border, #8884); border-radius: .5rem; padding: .75rem; margin-block: .75rem; }
  .row { display: flex; flex-wrap: wrap; gap: .5rem; align-items: center; }
  .meta { color: var(--color-text-muted, #888); font-size: .85rem; }
  .error { color: var(--color-problem, #c00); }
  .ok { color: var(--color-accent, #080); }
  .notice { border: 1px solid var(--color-warn, #b80); border-radius: .5rem; padding: .6rem .75rem; background: color-mix(in srgb, var(--color-warn, #b80) 15%, transparent); }
  .table-wrap { overflow-x: auto; }
  table { border-collapse: collapse; width: 100%; }
  th, td { text-align: left; padding: .35rem .6rem; border-bottom: 1px solid var(--color-border, #8883); white-space: nowrap; }
  tr.known { opacity: .55; }
  td.actions { display: flex; gap: .5rem; align-items: center; }
  label.field { display: grid; gap: .35rem; margin-block: .6rem; max-width: 28rem; }
  input, select {
    font: inherit; padding: var(--space-2, .5rem) var(--space-3, .75rem); min-height: var(--control-height, 2.5rem); box-sizing: border-box;
    border-radius: var(--radius-m, .625rem); border: 1px solid var(--color-border, #8884);
    background: var(--color-surface-raised, #fff); color: var(--color-text, inherit); max-width: 100%;
  }
  input[aria-invalid="true"] { border-color: var(--color-problem, #c00); }
  input:focus-visible, select:focus-visible { outline: 2px solid var(--color-accent, #0c625c); outline-offset: 1px; }
  button {
    font: inherit; font-weight: 600; cursor: pointer; padding: var(--space-1, .25rem) var(--space-3, .75rem); min-height: 2rem;
    border-radius: var(--radius-m, .625rem); border: 1px solid var(--color-border, #8884);
    background: var(--color-surface-raised, #fff); color: var(--color-text, inherit);
  }
  button:focus-visible { outline: 2px solid var(--color-accent, #0c625c); outline-offset: 2px; }
  button:disabled { opacity: .55; cursor: default; }
  button.primary, button.danger { min-height: var(--control-height, 2.5rem); padding-inline: var(--space-4, 1rem); border-color: transparent; }
  button.primary { background: var(--color-accent, #0c625c); color: var(--color-accent-text, #fff); }
  button.danger { background: var(--color-problem, #c0392b); color: #fff; }
`;

const collator = new Intl.Collator(undefined, { sensitivity: 'base', numeric: true });

function messageNodes(message) {
  if (!message) return [];
  return [el('p', { className: message.kind, role: message.kind === 'error' ? 'alert' : 'status', textContent: message.text })];
}

class RingPage extends HTMLElement {
  data = null; // {accounts, devices}
  message = null;
  confirm = null; // 'a:<account>' or 'd:<account>:<id>'

  async connectedCallback() {
    this.attachShadow({ mode: 'open' });
    await loadTexts();
    await this.refresh();
    this.timer = setInterval(() => this.refresh(true), REFRESH_MS);
  }

  disconnectedCallback() {
    clearInterval(this.timer);
  }

  async refresh(quiet = false) {
    try {
      this.data = await call('list');
      if (!quiet) this.message = this.message && this.message.kind === 'ok' ? this.message : null;
    } catch (e) {
      if (!quiet) this.message = { kind: 'error', text: `${tr('ring.ui.error')}: ${errorText(e)}` };
    }
    this.render();
  }

  render() {
    const parts = [el('style', { textContent: style }), el('p', { className: 'notice', textContent: tr('ring.ui.unofficial') }), ...messageNodes(this.message)];
    if (this.data) {
      if (this.data.devices.length === 0 && this.data.accounts.length === 0) parts.push(el('p', { className: 'meta', textContent: tr('ring.ui.empty') }));
      else parts.push(this.accountsTable(), this.devicesTable());
    }
    parts.push(el('p', {}, button(tr('ring.ui.refresh'), () => this.refresh())));
    this.shadowRoot.replaceChildren(...parts);
  }

  accountsTable() {
    const th = (k) => el('th', { textContent: tr(k) });
    const rows = [...this.data.accounts].sort((a, b) => collator.compare(a.email, b.email)).map((a) => {
      const key = `a:${a.id}`;
      const acts = this.confirm === key
        ? [el('span', { textContent: tr('ring.ui.remove_account_confirm', { name: a.email }) }),
          button(tr('ring.ui.remove_yes'), () => this.removeAccount(a), 'danger'),
          button(tr('ring.ui.remove_no'), () => { this.confirm = null; this.render(); })]
        : [button(tr('ring.ui.remove_account'), () => { this.confirm = key; this.render(); })];
      return el('tr', {}, el('td', { textContent: a.email }), el('td', { textContent: tr(`ring.ui.state.${a.state}`) }), el('td', { className: 'actions' }, ...acts));
    });
    return el('div', {}, el('h3', { textContent: tr('ring.ui.accounts') }), el('div', { className: 'table-wrap' }, el('table', {},
      el('thead', {}, el('tr', {}, th('ring.ui.col.account'), th('ring.ui.col.state'), el('th'))), el('tbody', {}, ...rows))));
  }

  devicesTable() {
    const th = (k) => el('th', { textContent: tr(k) });
    const list = [...this.data.devices].sort((a, b) => collator.compare(a.name, b.name) || a.id - b.id);
    const rows = list.map((d) => {
      const online = d.online === null || d.online === undefined ? tr('ring.ui.online.unknown') : tr(d.online ? 'ring.ui.online.yes' : 'ring.ui.online.no');
      const status = [online, d.battery !== null && d.battery !== undefined ? tr('ring.ui.battery', { value: Math.round(d.battery) }) : ''].filter(Boolean).join(' · ');
      const key = `d:${d.account}:${d.id}`;
      const acts = this.confirm === key
        ? [el('span', { textContent: tr('ring.ui.remove_confirm', { name: d.name }) }),
          button(tr('ring.ui.remove_yes'), () => this.remove(d), 'danger'),
          button(tr('ring.ui.remove_no'), () => { this.confirm = null; this.render(); })]
        : [button(tr('ring.ui.remove'), () => { this.confirm = key; this.render(); })];
      return el('tr', {}, el('td', { textContent: d.name }), el('td', { textContent: d.model || '' }), el('td', { textContent: d.email }),
        el('td', { textContent: status }), el('td', { className: 'actions' }, ...acts));
    });
    return el('div', {}, el('h3', { textContent: tr('ring.ui.devices') }), el('div', { className: 'table-wrap' }, el('table', {},
      el('thead', {}, el('tr', {}, th('ring.ui.col.name'), th('ring.ui.col.model'), th('ring.ui.col.account'), th('ring.ui.col.status'), el('th'))),
      el('tbody', {}, ...rows))));
  }

  async remove(d) {
    this.confirm = null;
    this.message = null;
    try {
      await call('remove', { account: d.account, id: d.id });
      this.message = { kind: 'ok', text: tr('ring.ui.removed', { name: d.name }) };
    } catch (e) {
      this.message = { kind: 'error', text: errorText(e) };
    }
    await this.refresh(true);
  }

  async removeAccount(a) {
    this.confirm = null;
    this.message = null;
    try {
      await call('remove_account', { account: a.id });
      this.message = { kind: 'ok', text: tr('ring.ui.removed', { name: a.email }) };
    } catch (e) {
      this.message = { kind: 'error', text: errorText(e) };
    }
    await this.refresh(true);
  }
}

if (!customElements.get('ring-page')) customElements.define('ring-page', RingPage);

/** The "Gerät hinzufügen" dialog: sign in, 2FA code, pick devices. */
class RingAddPage extends HTMLElement {
  message = null;
  form = { email: '', password: '', code: '' };
  busy = false;
  step = 'login'; // login | code | devices
  session = null;
  codeHint = null; // {method, phone}
  listing = null; // {account, email, devices}
  selected = new Set();
  accounts = null; // connected accounts

  async connectedCallback() {
    this.attachShadow({ mode: 'open' });
    await loadTexts();
    this.render();
    try {
      this.accounts = (await call('list')).accounts;
    } catch {
      this.accounts = [];
    }
    this.render();
  }

  field(name, type, label, props = {}) {
    const input = el('input', { type, value: this.form[name], autocomplete: 'off', spellcheck: false, ...props });
    input.disabled = this.busy;
    input.addEventListener('input', () => { this.form[name] = input.value; });
    return el('label', { className: 'field' }, el('span', { className: 'meta', textContent: tr(label) }), input);
  }

  loginSection() {
    const submit = button(this.busy ? tr('ring.add.logging_in') : tr('ring.add.login'), () => this.login(), 'primary');
    submit.disabled = this.busy;
    const box = el('div', {}, this.field('email', 'text', 'ring.add.email', { autocomplete: 'username' }),
      this.field('password', 'password', 'ring.add.password', { autocomplete: 'current-password' }), el('div', { className: 'row' }, submit));
    onEnter(box, () => this.login());
    return el('section', {}, el('h3', { textContent: tr('ring.add.title') }), el('p', { className: 'meta', textContent: tr('ring.add.hint') }), box);
  }

  codeSection() {
    const h = this.codeHint || {};
    const hint = h.method === 'sms' ? tr('ring.add.code_sms', { phone: h.phone ? ` (${h.phone})` : '' })
      : h.method === 'totp' ? tr('ring.add.code_totp') : tr('ring.add.code_other');
    const submit = button(this.busy ? tr('ring.add.logging_in') : tr('ring.add.code_submit'), () => this.sendCode(), 'primary');
    submit.disabled = this.busy;
    const box = el('div', {}, el('p', { textContent: hint }), this.field('code', 'text', 'ring.add.code', { inputMode: 'numeric', maxLength: 12, autocomplete: 'one-time-code' }),
      el('div', { className: 'row' }, submit));
    onEnter(box, () => this.sendCode());
    return el('section', {}, el('h3', { textContent: tr('ring.add.code_title') }), box);
  }

  devicesSection() {
    const l = this.listing;
    const kids = [el('h3', { textContent: tr('ring.add.devices_title', { email: l.email }) })];
    if (l.devices.length === 0) {
      kids.push(el('p', { className: 'meta', textContent: tr('ring.add.devices_empty') }));
      return el('section', {}, ...kids);
    }
    const rows = [...l.devices].sort((a, b) => collator.compare(a.name, b.name) || a.id - b.id).map((d) => {
      const box = el('input', { type: 'checkbox', checked: this.selected.has(d.id), disabled: d.known || this.busy });
      box.addEventListener('change', () => { if (box.checked) this.selected.add(d.id); else this.selected.delete(d.id); });
      return el('tr', { className: d.known ? 'known' : '' }, el('td', {}, box), el('td', { textContent: d.name }),
        el('td', { textContent: [tr(`ring.add.class.${d.class}`), d.model].filter(Boolean).join(' · ') }),
        el('td', { className: 'meta', textContent: d.known ? tr('ring.add.known') : '' }));
    });
    kids.push(el('div', { className: 'table-wrap' }, el('table', {}, el('tbody', {}, ...rows))));
    const all = button(tr('ring.add.add_all'), () => this.add(true), 'primary');
    const some = button(tr('ring.add.add_selected'), () => this.add(false));
    all.disabled = some.disabled = this.busy || l.devices.every((d) => d.known);
    kids.push(el('div', { className: 'row' }, all, some));
    return el('section', {}, ...kids);
  }

  connectedSection() {
    if (!this.accounts || this.accounts.length === 0 || this.step !== 'login') return null;
    const rows = [...this.accounts].sort((a, b) => collator.compare(a.email, b.email)).map((a) =>
      el('tr', {}, el('td', { textContent: a.email }), el('td', {}, button(tr('ring.add.show_devices'), () => this.showAccount(a)))));
    return el('section', {}, el('h3', { textContent: tr('ring.add.connected') }), el('div', { className: 'table-wrap' }, el('table', {}, el('tbody', {}, ...rows))));
  }

  async run(fn) {
    this.busy = true;
    this.message = null;
    this.render();
    try {
      await fn();
    } catch (e) {
      this.message = { kind: 'error', text: errorText(e) };
    }
    this.busy = false;
    this.render();
  }

  applyLogin(res) {
    this.form.password = ''; // the password is not kept in the page either
    this.form.code = '';
    this.session = res.session;
    if (res.status === '2fa_required') {
      this.step = 'code';
      this.codeHint = { method: res.method, phone: res.phone };
    } else {
      this.step = 'devices';
      this.listing = { account: res.account, email: res.email, devices: res.devices || [] };
      this.selected = new Set();
    }
  }

  login() {
    if (!validEmail(this.form.email)) { this.message = { kind: 'error', text: tr('ring.add.val.email') }; this.render(); return; }
    if (!this.form.password) { this.message = { kind: 'error', text: tr('ring.add.val.password') }; this.render(); return; }
    return this.run(async () => {
      try {
        this.applyLogin(await call('login', { email: this.form.email.trim(), password: this.form.password }));
      } catch (e) {
        this.form.password = '';
        throw e;
      }
    });
  }

  sendCode() {
    if (!validCode(this.form.code)) { this.message = { kind: 'error', text: tr('ring.add.val.code') }; this.render(); return; }
    return this.run(async () => {
      try {
        this.applyLogin(await call('login_code', { session: this.session, code: this.form.code.replace(/\s+/g, '') }));
      } catch (e) {
        if (errorCode(e) === 'session_expired') { this.step = 'login'; this.session = null; }
        throw e;
      }
    });
  }

  showAccount(a) {
    return this.run(async () => {
      const res = await call('account_devices', { account: a.id });
      this.session = null;
      this.step = 'devices';
      this.listing = { account: res.account, email: res.email, devices: res.devices || [] };
      this.selected = new Set();
    });
  }

  add(all) {
    if (!all && this.selected.size === 0) { this.message = { kind: 'error', text: tr('ring.add.select_none') }; this.render(); return; }
    return this.run(async () => {
      const payload = this.session ? { session: this.session } : { account: this.listing.account };
      if (all) payload.all = true; else payload.ids = [...this.selected];
      const res = await call('add', payload);
      this.message = { kind: 'ok', text: tr('ring.add.success', { names: (res.added || []).join(', ') }) };
      const acct = res.account;
      this.session = null;
      this.accounts = (await call('list')).accounts;
      const again = await call('account_devices', { account: acct });
      this.listing = { account: acct, email: again.email, devices: again.devices || [] };
      this.selected = new Set();
    });
  }

  render() {
    const parts = [el('style', { textContent: style }), el('p', { className: 'notice', textContent: tr('ring.ui.unofficial') }), ...messageNodes(this.message)];
    if (this.step === 'login') parts.push(this.loginSection());
    else if (this.step === 'code') parts.push(this.codeSection());
    else parts.push(this.devicesSection());
    const connected = this.connectedSection();
    if (connected) parts.push(connected);
    this.shadowRoot.replaceChildren(...parts);
  }
}

if (!customElements.get('ring-add-page')) customElements.define('ring-add-page', RingAddPage);
