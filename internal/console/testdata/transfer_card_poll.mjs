// The transfer card's polling script (templates/domain_buy.html), run in a
// fake page: a controlled clock, timers, fetch and visibility. Argument 1
// is the rendered script's path.
import assert from 'node:assert/strict';
import {readFile} from 'node:fs/promises';
import vm from 'node:vm';

const source = await readFile(process.argv[2], 'utf8');
const hour = 3600000;

function page() {
  let now = 1_800_000_000_000;
  const timers = [], listeners = {};
  const el = () => ({textContent: '', hidden: true, dataset: {}, setAttribute() {}, removeAttribute() {}});
  const nodes = {};
  for (const id of ['purchase-title', 'purchase-lede', 'purchase-note', 'purchase-error', 'purchase-status', 'purchase-stale']) nodes[id] = el();
  const rows = [0, 1, 2, 3].map(() => ({dataset: {}, setAttribute() {}, removeAttribute() {}, querySelector: () => el()}));
  nodes['purchase-steps'] = {...el(), querySelectorAll: () => rows};
  const p = {
    nodes, timers, fetches: 0, reloads: 0,
    answer: () => ({ok: true, status: 200, redirected: false, json: async () => ({kind: 'transfer', stage: 'waiting'})}),
    document: {
      visibilityState: 'visible',
      getElementById: id => nodes[id] ?? null,
      addEventListener(type, fn) { (listeners[type] ??= []).push(fn); },
    },
    elapsed: () => now - start,
    async settle() { for (let i = 0; i < 5; i++) await new Promise(r => setImmediate(r)); },
    // fire runs the next timer, after its delay, then lets the poll finish.
    async fire() {
      const t = timers.shift();
      assert(t, 'no timer pending');
      now += t.delay;
      t.fn();
      await p.settle();
      return t.delay;
    },
    async show(state) {
      p.document.visibilityState = state;
      for (const fn of listeners.visibilitychange ?? []) fn();
      await p.settle();
    },
  };
  const start = now;
  vm.runInNewContext(source, {
    document: p.document,
    location: {reload() { p.reloads++; }},
    Date: class extends Date { static now() { return now; } },
    setTimeout(fn, delay) { timers.push({fn, delay}); return timers.length; },
    clearTimeout() { timers.length = 0; },
    fetch: async () => { p.fetches++; return p.answer(); },
  });
  return p;
}

// The cadence: 5 s for ten minutes, then a minute to the hour (the last
// wait landing on it), then every 5 minutes.
{
  const p = page();
  await p.settle();
  assert.equal(p.fetches, 1);
  const delays = [];
  while (p.elapsed() < hour) delays.push(await p.fire());
  assert.equal(p.elapsed(), hour, 'the fast polls end on the hour');
  assert(delays.slice(0, 120).every(d => d === 5000), 'every 5 s at first');
  assert(delays.slice(120).every(d => d === 60000), 'then every minute');
  for (let i = 0; i < 3; i++) assert.equal(await p.fire(), 300000, 'every 5 minutes after the hour');
  assert.equal(p.nodes['purchase-stale'].hidden, true);

  // Past the hour, a hidden page is not polled; seen again, it is, at once.
  await p.show('hidden');
  const before = p.fetches;
  await p.fire();
  assert.equal(p.fetches, before, 'polled while hidden');
  assert.equal(p.timers.length, 0, 'a timer kept while hidden');
  await p.show('visible');
  assert.equal(p.fetches, before + 1, 'not polled when seen again');
  assert.equal(p.timers[0].delay, 300000);
  await p.show('visible'); // a second event does not poll twice
  assert.equal(p.fetches, before + 1);
}

// In the first hour a hidden page is still polled, as before.
{
  const p = page();
  await p.settle();
  await p.show('hidden');
  await p.fire();
  assert.equal(p.fetches, 2);
}

// Five errors in a row stop it, saying so; one error alone does not.
{
  const p = page();
  await p.settle();
  p.answer = () => ({ok: false, status: 503, redirected: false});
  await p.fire();
  assert.equal(p.nodes['purchase-error'].hidden, false);
  assert.equal(p.nodes['purchase-stale'].hidden, true);
  p.answer = () => ({ok: true, status: 200, redirected: false, json: async () => ({kind: 'transfer', stage: 'waiting'})});
  await p.fire();
  assert.equal(p.nodes['purchase-error'].hidden, true);
  p.answer = () => { throw new Error('offline'); };
  for (let i = 0; i < 4; i++) await p.fire();
  assert.equal(p.nodes['purchase-stale'].hidden, true, 'stopped before five in a row');
  await p.fire();
  assert.equal(p.nodes['purchase-stale'].hidden, false, 'no stale notice after five errors');
  assert.equal(p.nodes['purchase-error'].hidden, true);
  assert.equal(p.timers.length, 0, 'still polling after it stopped');
  await p.show('visible');
  assert.equal(p.timers.length, 0);
}

// A lapsed session (sent to sign in) stops it at once.
for (const lapsed of [{ok: true, status: 200, redirected: true, json: async () => ({})}, {ok: false, status: 401, redirected: false}]) {
  const p = page();
  await p.settle();
  p.answer = () => lapsed;
  await p.fire();
  assert.equal(p.nodes['purchase-stale'].hidden, false, 'no stale notice on a lapsed session');
  assert.equal(p.timers.length, 0);
}
console.log('transfer card: cadence to the hour and after, visibility, stopping and its notice passed');
