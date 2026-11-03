const assert = require('node:assert/strict');
const vm = require('node:vm');
const { test } = require('node:test');
const fixtures = JSON.parse(require('node:fs').readFileSync(0, 'utf8'));

function harness(name) {
  const fixture = fixtures[name];
  let now = 0, calls = 0, response = fixture.response;
  const timers = [], writes = [];
  const elements = Object.fromEntries(Object.entries(fixture.elements).map(([id, value]) => [id, {
    ...value, dataset: {}, classList: { toggle() {} },
    setAttribute() {}, removeAttribute() {},
    get textContent() { return this.text; },
    set textContent(text) { writes.push([id, text]); this.text = text; }
  }]));
  elements['purchase-steps'].querySelectorAll = () => Array.from({ length: 4 }, () => ({
    dataset: {}, setAttribute() {}, removeAttribute() {}
  }));
  vm.runInNewContext(fixture.script, {
    document: { getElementById: id => elements[id] || null },
    Date: { now: () => now },
    setTimeout: (fn, delay) => timers.push({ fn, delay }),
    fetch: async () => {
      calls++;
      if (response === 'error') throw new Error('offline');
      return { ok: true, json: async () => response };
    }
  });
  return {
    elements, timers, writes,
    get calls() { return calls; },
    async settle() { await new Promise(resolve => setImmediate(resolve)); },
    async advance(time, next = response) {
      now = time; response = next;
      const timer = timers.shift();
      assert.ok(timer, 'poll should be scheduled');
      await timer.fn();
    }
  };
}

test('unchanged first poll does not rewrite server-rendered content', async () => {
  const h = harness('registering');
  await h.settle();
  assert.deepEqual(h.writes, []);
});

test('omitted domain state and unchanged active step do not re-announce', async () => {
  const h = harness('registering');
  await h.settle();
  await h.advance(3000, { state: 'registering' });
  assert.deepEqual(h.writes, []);
  await h.advance(6000, { state: 'zone_ready' });
  await h.advance(600000, { state: 'registering' });
  assert.deepEqual(h.writes.filter(([id]) => id === 'purchase-status'), []);
});

test('announces the active step and then the terminal title', async () => {
  const h = harness('registering');
  await h.settle();
  for (const [state, domain_state, text] of [
    ['registered', '', fixtures.copy.stepDNS],
    ['done', 'issuing-cert', fixtures.copy.stepHTTPS],
    ['done', 'live', 'shop.com is live']
  ]) {
    await h.advance(3000, { state, domain_state });
    assert.equal(h.elements['purchase-status'].textContent, text);
  }
  assert.equal(h.timers.length, 0);
});

test('awaiting payment errors keep the last state silently', async () => {
  const h = harness('awaiting_payment');
  await h.settle();
  h.writes.length = 0;
  await h.advance(3000, 'error');
  assert.equal(h.elements['purchase-error'].hidden, true);
  assert.deepEqual(h.writes, []);
  assert.equal(h.timers.length, 1);
});

test('progress errors recover and continue polling', async () => {
  const h = harness('registering');
  await h.settle();
  await h.advance(3000, 'error');
  assert.equal(h.elements['purchase-error'].hidden, false);
  assert.equal(h.elements['purchase-error'].textContent, fixtures.copy.pollError);
  await h.advance(6000, { state: 'registered', domain_state: '' });
  assert.equal(h.elements['purchase-error'].hidden, true);
  assert.equal(h.elements['purchase-status'].textContent, fixtures.copy.stepDNS);
});

for (const response of ['error', { state: 'registering', domain_state: '' }]) {
  test(`polling stops at one hour after ${JSON.stringify(response)}`, async () => {
    const h = harness('registering');
    await h.settle();
    await h.advance(600000, response);
    assert.equal(h.elements['purchase-lede'].textContent, fixtures.copy.slowLede);
    assert.equal(h.timers[0].delay, 30000);
    const calls = h.calls;
    await h.advance(3600000, response);
    assert.equal(h.calls, calls, 'no request at or after the deadline');
    assert.equal(h.timers.length, 0);
    assert.equal(h.elements['purchase-lede'].textContent, fixtures.copy.slowLede);
  });
}

for (const state of ['live', 'failed', 'expired', 'unpaid']) {
  test(`no polling when initially ${state}`, async () => {
    const h = harness(state);
    await h.settle();
    assert.equal(h.calls, 0);
    assert.equal(h.timers.length, 0);
  });
}

for (const state of ['failed', 'expired', 'unpaid']) {
  test(`announces ${state} and stops polling`, async () => {
    const h = harness('registering');
    await h.settle();
    await h.advance(3000, { state });
    assert.equal(h.elements['purchase-status'].textContent, fixtures[state].elements['purchase-title'].text);
    assert.equal(h.timers.length, 0);
  });
}
