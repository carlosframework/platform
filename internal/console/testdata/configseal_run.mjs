// Drives the shipped configseal.js (the same file the console embeds) under
// node's WebCrypto for configseal_test.go.
//
//   node configseal_run.mjs predicate <cases.json>   prints [{name, js}]
//   node configseal_run.mjs seal < {pub, items:[{version, account, app, plaintext}]}
//                                                    prints [envelope]
//   SEAL_PUB=<b64> node configseal_run.mjs dom      fake-DOM submit checks,
//                                                    prints {plaintext, v1, v2}
import assert from 'node:assert/strict';
import {readFile} from 'node:fs/promises';
import vm from 'node:vm';

const source = await readFile(new URL('../configseal.js', import.meta.url), 'utf8');
const mode = process.argv[2];

async function stdin() {
  const chunks = [];
  for await (const c of process.stdin) chunks.push(c);
  return Buffer.concat(chunks).toString('utf8');
}

if (mode === 'predicate' || mode === 'seal') {
  assert.equal(typeof document, 'undefined');
  vm.runInThisContext(source, {filename: 'configseal.js'});
  const api = globalThis.carlosConfigSeal;
  if (mode === 'predicate') {
    const {cases} = JSON.parse(await readFile(process.argv[3], 'utf8'));
    const out = [];
    for (const c of cases) {
      if (c.js === 'skip') continue;
      const value = (c.repeat ? c.value.repeat(c.repeat) : c.value) + (c.suffix || '');
      const r = api.validValue(value, c.secret);
      assert(r === null || (typeof r === 'string' && r.length > 0), `${c.name}: ${r}`);
      out.push({name: c.name, js: r === null ? 'ok' : 'refuse'});
    }
    process.stdout.write(JSON.stringify(out));
  } else {
    const {pub, items} = JSON.parse(await stdin());
    const out = [];
    for (const it of items) out.push(await api.seal(pub, it.version, it.account, it.app, it.plaintext));
    process.stdout.write(JSON.stringify(out));
  }
} else if (mode === 'dom') {
  process.stdout.write(JSON.stringify(await domChecks()));
} else {
  throw new Error('unknown mode ' + mode);
}

// A minimal fake DOM: one form with an always-secret input, an add row whose
// Secret box names its value input, and their envelope fields.
// Its form models the browser's rule that requestSubmit does nothing while
// that form's submit event is still being dispatched. gated holds the first
// AES-GCM encrypt until release() is called, to edit the form mid-seal.
function fakePage({secretValue = 's3cret', addName = '', addValue = '', addTicked = false, version = '1', gated = false} = {}) {
  const pub = process.env.SEAL_PUB;
  const gate = {calls: 0, release: null};
  const subtle = new Proxy(globalThis.crypto.subtle, {get(t, k) {
    const v = t[k];
    if (typeof v !== 'function') return v;
    if (k !== 'encrypt' || !gated) return v.bind(t);
    return async (...a) => {
      if (++gate.calls === 1) await new Promise(r => { gate.release = r; });
      return v.apply(t, a);
    };
  }});
  const cryptoFor = {subtle, getRandomValues: a => globalThis.crypto.getRandomValues(a)};
  function el(attrs, extra = {}) {
    const listeners = {};
    const e = {
      attrs: {...attrs}, disabled: true, hidden: true, textContent: '',
      get id() { return this.attrs.id || ''; },
      get name() { return this.attrs.name || ''; },
      hasAttribute(a) { return a in this.attrs; },
      removeAttribute(a) { delete this.attrs[a]; },
      addEventListener(t, fn) { (listeners[t] ||= []).push(fn); },
      fire(t, ev = {}) { for (const fn of listeners[t] || []) fn(ev); },
    };
    Object.defineProperties(e, Object.getOwnPropertyDescriptors(extra));
    return e;
  }
  const secret = el({id: 'r1', name: 'set.default.API_KEY', 'data-secret-input': ''}, {value: secretValue});
  const secretEnv = el({'data-envelope-for': 'r1', name: 'envelope.default.API_KEY'}, {value: ''});
  const secretErr = el({'data-seal-error': 'r1'});
  const addNameEl = el({id: 'an', name: 'add.default.name'}, {value: addName, disabled: false});
  const addValueEl = el({id: 'av', name: 'add.default.value'}, {value: addValue, disabled: false});
  const toggle = el({'data-secret-toggle': '', name: 'add.default.secret'}, {checked: addTicked, dataset: {secretFor: 'av', nameFrom: 'an'}});
  const addEnv = el({'data-envelope-for': 'av', name: 'add.default.envelope'}, {value: ''});
  const addErr = el({'data-seal-error': 'av'});
  const all = [secret, secretEnv, secretErr, addNameEl, addValueEl, toggle, addEnv, addErr];
  const byId = Object.fromEntries(all.filter(e => e.id).map(e => [e.id, e]));
  const sel = (q, e) => {
    const m = q.match(/^\[([\w-]+)(?:="([^"]*)")?\]$/);
    if (!m) throw new Error('selector ' + q);
    return m[1] in e.attrs && (m[2] === undefined || e.attrs[m[1]] === m[2]);
  };
  const submits = [];
  let firing = false;
  function dispatch(s) {
    const ev = {submitter: s, prevented: false, preventDefault() { this.prevented = true; }};
    if (firing) return ev; // native: no nested submit while one is firing
    firing = true;
    try { form.fire('submit', ev); } finally { firing = false; }
    if (!ev.prevented) {
      const fields = Object.fromEntries(controls.filter(e => e.name).map(e => [e.name, e.checked ?? e.value]));
      if (s && s.name) fields[s.name] = s.value;
      submits.push(fields);
    }
    return ev;
  }
  const controls = all.filter(e => !e.hasAttribute('data-seal-error'));
  const form = el({}, {
    inert: false,
    get elements() { return controls; },
    dataset: version === '2' ? {sealPub: pub, sealVersion: '2', account: 'bab', app: 'shop'} : {sealPub: pub, sealVersion: '1'},
    querySelectorAll(q) { return q.split(/,\s*/).flatMap(p => all.filter(e => sel(p, e))); },
    querySelector(q) { return this.querySelectorAll(q)[0] || null; },
    requestSubmit(s) { dispatch(s); },
  });
  for (const e of all) e.form = form;
  const document = {
    readyState: 'complete',
    getElementById: id => byId[id] || null,
    querySelectorAll(q) { return q.startsWith('form') ? [form] : form.querySelectorAll(q); },
    addEventListener() {},
  };
  const ctx = vm.createContext({document, TextEncoder, atob, btoa, crypto: cryptoFor, setTimeout, console});
  ctx.globalThis = ctx;
  vm.runInContext(source, ctx);
  const save = el({name: 'op'}, {form, value: 'save'});
  const button = (value, attrs = {}) => el({name: 'op', ...attrs}, {form, value});
  return {form, secret, secretEnv, secretErr, addValueEl, addNameEl, addEnv, addErr, toggle, submits, save, button, gate,
    // Like a click: fires submit, then waits for the script's deferred resubmit.
    async submit(submitter = save, wait = true) {
      const ev = dispatch(submitter);
      if (wait) await settle();
      return ev;
    },
    async whenHeld() {
      for (let i = 0; i < 200 && !gate.release; i++) await new Promise(r => setTimeout(r, 5));
      assert(gate.release, 'encrypt never started');
    }};
  async function settle() {
    for (let i = 0; i < 50 && !submits.length; i++) await new Promise(r => setTimeout(r, 10));
    await new Promise(r => setTimeout(r, 20));
  }
}

async function domChecks() {
  // Controls enabled; a sealed save posts envelopes and no plaintext.
  let p = fakePage({addName: 'DB_URL', addValue: 'postgres://x', addTicked: true});
  assert.equal(p.secret.disabled, false);
  assert.equal(p.toggle.disabled, false);
  let ev = await p.submit();
  assert.equal(ev.prevented, true);
  assert.equal(p.submits.length, 1);
  const posted = JSON.stringify(p.submits[0]);
  assert(!posted.includes('s3cret') && !posted.includes('postgres://x'), posted);
  assert.equal(p.submits[0].op, 'save');
  assert(p.secretEnv.value.length > 100 && p.addEnv.value.length > 100);
  assert.equal(p.secret.value, '');
  assert.equal(p.secret.hasAttribute('name'), false);
  assert.equal(p.addValueEl.hasAttribute('name'), false);
  const v1 = p.secretEnv.value;

  // A refused value blocks the submit, keeps the field, shows the error.
  p = fakePage({secretValue: "it's"});
  ev = await p.submit();
  assert.equal(ev.prevented, true);
  assert.equal(p.submits.length, 0);
  assert.equal(p.secretEnv.value, '');
  assert.match(p.secretErr.textContent, /quote/);
  assert.equal(p.secretErr.hidden, false);

  // An empty secret blocks with the empty text; an untouched add row does not count.
  p = fakePage({secretValue: ''});
  ev = await p.submit();
  assert.equal(p.submits.length, 0);
  assert.match(p.secretErr.textContent, /empty/);
  p = fakePage({addName: 'TOKEN', addValue: '', addTicked: true});
  await p.submit();
  assert.equal(p.submits.length, 0);
  assert.match(p.addErr.textContent, /empty/);

  // A skip control strips the plaintext and submits without sealing.
  p = fakePage();
  await p.submit(p.button('remove', {'data-seal-skip': ''}));
  assert.equal(p.submits.length, 1);
  assert.equal(p.submits[0].op, 'remove');
  assert(!JSON.stringify(p.submits[0]).includes('s3cret'));
  assert.equal(p.secretEnv.value, '');

  // Typing a credential-shaped value ticks the Secret box, until the person chooses.
  p = fakePage();
  p.addNameEl.value = 'STRIPE_SECRET';
  p.addNameEl.fire('input');
  assert.equal(p.toggle.checked, true);
  p = fakePage();
  p.toggle.fire('change');
  p.addValueEl.value = 'sk_live_abc';
  p.addValueEl.fire('input');
  assert.equal(p.toggle.checked, false);

  // A second click while sealing joins nothing: exactly one post.
  p = fakePage({gated: true});
  await p.submit(p.save, false);
  await p.whenHeld();
  assert.equal((await p.submit(p.save, false)).prevented, true);
  p.gate.release();
  await new Promise(r => setTimeout(r, 300));
  assert.equal(p.submits.length, 1, JSON.stringify(p.submits));
  assert.equal(p.gate.calls, 1);

  // Ticking Secret on the add row while the first field seals: nothing is
  // sent, the plaintext stays home, and the person is told why.
  p = fakePage({addName: 'CUSTOM', addValue: 'sensitive-new-value', gated: true});
  await p.submit(p.save, false);
  await p.whenHeld();
  assert.equal(p.form.inert, true);
  assert.equal(p.form.dataset.sealBusy, '1');
  const again = await p.submit(p.save, false); // a second click while busy
  assert.equal(again.prevented, true);
  p.toggle.checked = true;
  p.gate.release();
  await new Promise(r => setTimeout(r, 300));
  assert.equal(p.submits.length, 0, JSON.stringify(p.submits));
  assert.match(p.secretErr.textContent, /changed/);
  assert.equal(p.form.inert, false);
  assert.equal(p.addValueEl.value, 'sensitive-new-value');

  // Editing a later value to a forbidden one mid-seal: nothing is sent, and
  // saving again refuses the edited value rather than sealing it.
  p = fakePage({addName: 'X', addValue: 'initially-safe', addTicked: true, gated: true});
  await p.submit(p.save, false);
  await p.whenHeld();
  p.addValueEl.value = "now'forbidden";
  p.gate.release();
  await new Promise(r => setTimeout(r, 300));
  assert.equal(p.submits.length, 0, JSON.stringify(p.submits));
  assert.equal(p.addEnv.value, '');
  await p.submit();
  assert.equal(p.submits.length, 0);
  assert.match(p.addErr.textContent, /quote/);

  // v2 sealing through the form's data attributes.
  p = fakePage({version: '2'});
  await p.submit();
  assert.equal(p.submits.length, 1);
  assert(Buffer.from(p.secretEnv.value, 'base64').subarray(0, 4).toString() === 'CSB2');
  return {plaintext: 's3cret', v1, v2: p.secretEnv.value};
}
