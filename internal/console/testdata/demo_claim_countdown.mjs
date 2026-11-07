import assert from 'node:assert/strict';
import {readFile} from 'node:fs/promises';
import vm from 'node:vm';

const source = await readFile(new URL('../static/demo_claim.js', import.meta.url), 'utf8');
const cases = JSON.parse(process.argv[2]);
function fixture(remaining, state = 'proof') {
  const expiry = 2000000000000;
  let now = expiry - remaining;
  const visible = {textContent:''}, accessible = {textContent:''};
  const clock = {dateTime:new Date(expiry).toISOString(), querySelector:s => s === '[aria-hidden]' ? visible : accessible};
  const claim = {dataset:{state}, querySelector:() => clock};
  const timers = [];
  vm.runInNewContext(source, {
    location:{hash:''}, history:{replaceState(){}}, addEventListener(){},
    document:{getElementById:id => id === 'claim' ? claim : null, querySelectorAll:() => [], querySelector:() => null},
    Date:class extends Date {static now() {return now;}},
    setTimeout(fn, delay) {timers.push({fn, delay});},
    setInterval() {throw Error('countdown must align each timeout');}
  });
  return {visible, accessible, timers, claim, tick(late = 0) {const timer = timers.shift(); assert(timer); now += timer.delay+late; timer.fn();}};
}
for (const tc of cases) {
  const f = fixture(tc.Seconds*1000);
  assert.equal(f.visible.textContent, tc.Visible);
  assert.equal(f.accessible.textContent, tc.Accessible);
  if (tc.Seconds <= 0) assert.equal(f.timers.length, 0);
}
const minute = fixture(3700250);
assert.equal(minute.visible.textContent, '1 h 1 m left');
assert.equal(minute.timers[0].delay, 40251);
minute.tick();
assert.equal(minute.visible.textContent, '1 h 0 m left');
assert.equal(minute.timers[0].delay, 60000);
minute.tick();
assert.equal(minute.visible.textContent, '59 min left');
const last = fixture(300000);
assert.equal(last.visible.textContent, '5 min left');
assert.equal(last.timers[0].delay, 1);
last.tick();
assert.equal(last.visible.textContent, '4 min 59 s left');
assert.equal(last.timers[0].delay, 1000);
last.tick(120000);
assert.equal(last.visible.textContent, '2 min 58 s left');
assert.equal(last.timers[0].delay, 1000);
last.claim.dataset.state = 'claimed';
last.tick();
assert.equal(last.timers.length, 0);
assert.equal(fixture(7200000, 'claimed').timers.length, 0);
console.log('countdown formats, accessibility, minute alignment, last-five-minute switch, delayed callbacks and stopping passed');
