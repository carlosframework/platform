import {spawn} from 'node:child_process';
import assert from 'node:assert/strict';
import {captureClaim, watchClaimCSP} from './demo_claim_layout.mjs';
const [binary, profile, target, screenshots, checksJSON] = process.argv.slice(2);
const chrome = spawn(binary, ['--headless', '--no-sandbox', '--disable-gpu',
  '--disable-dev-shm-usage', '--disable-background-networking', '--disable-component-update',
  '--disable-default-apps', '--disable-extensions', '--disable-sync', '--no-proxy-server',
  '--no-first-run', '--no-default-browser-check', '--remote-debugging-pipe',
  '--user-data-dir=' + profile], {stdio: ['ignore', 'ignore', 'ignore', 'pipe', 'pipe']});
let sequence = 0, buffered = '', session;
const pending = new Map();
chrome.stdio[4].on('data', bytes => {
  buffered += bytes.toString();
  let end;
  while ((end = buffered.indexOf('\0')) !== -1) {
    const message = JSON.parse(buffered.slice(0, end));
    buffered = buffered.slice(end + 1);
    const resolve = pending.get(message.id);
    if (resolve) { pending.delete(message.id); resolve(message); }
  }
});
async function call(method, params = {}, attached = true) {
  const id = ++sequence;
  const result = new Promise(resolve => pending.set(id, resolve));
  chrome.stdio[3].write(JSON.stringify({id, method, params, ...(attached && session ? {sessionId:session} : {})}) + '\0');
  const message = await result;
  assert.equal(message.error, undefined, JSON.stringify(message.error));
  return message.result;
}
async function evaluate(expression) {
  const result = await call('Runtime.evaluate', {expression, returnByValue:true});
  assert.equal(result.exceptionDetails, undefined);
  return result.result.value;
}
async function until(expression) {
  for (let i = 0; i < 150; i++) {
    if (await evaluate(expression)) return;
    await new Promise(resolve => setTimeout(resolve, 100));
  }
  throw Error('browser_condition_timeout: ' + await evaluate('JSON.stringify({text:document.body.innerText,email:document.getElementById("email")?.value,focus:document.activeElement.tagName,valid:document.querySelector("form")?.checkValidity()})'));
}

const timer = setTimeout(() => { chrome.kill('SIGKILL'); process.exitCode = 1; }, 90000);
try {
  const created = await call('Target.createTarget', {url:'about:blank'}, false);
  session = (await call('Target.attachToTarget', {targetId:created.targetId, flatten:true}, false)).sessionId;
  await call('Page.enable');
  await call('Network.enable');
  await call('Page.addScriptToEvaluateOnNewDocument', {source:watchClaimCSP});
  for (const scene of JSON.parse(target)) {
    await call('Network.clearBrowserCookies');
    if (scene.Cookie) await call('Network.setCookies', {cookies:[{
      name:'carlos_demo_claim_flow', value:scene.Cookie, url:scene.URL, path:'/demo/claim', httpOnly:true
    }]});
    let fake;
    if (scene.Surface === 'ticket') {
      fake = await call('Page.addScriptToEvaluateOnNewDocument', {source:`
        window.countdownNow = ${scene.Expiry*1000-scene.Seconds*1000-250};
        Date.now = () => window.countdownNow;
        window.countdownTimers = [];
        window.setTimeout = (fn, delay) => { window.countdownTimers.push({fn, delay}); };
      `});
    }
    await call('Page.navigate', {url:scene.URL});
    if (scene.Surface === 'ticket') {
      await until('!!document.querySelector("time .claim-sr-only") && window.countdownTimers.length === 1');
      assert.equal(await evaluate('document.querySelector("time [aria-hidden]").textContent'), scene.Visible);
      assert.equal(await evaluate('document.querySelector("time .claim-sr-only").textContent'), scene.Accessible);
      assert.equal(await evaluate('Date.parse(document.querySelector("time").dateTime)'), scene.Expiry*1000);
      assert.equal(await evaluate('document.querySelector("time").closest("[aria-live], [role=status], [role=alert]")'), null);
      assert.equal(await evaluate('document.querySelector(".claim-clock").getAttribute("aria-hidden")'), 'true');
    } else {
      await until('!!document.querySelector(".carlos-demo-left")');
      assert.equal(await evaluate('document.querySelector(".carlos-demo-left").textContent'), scene.Visible);
      assert.equal(await evaluate('document.querySelector("#carlos-demo-warning summary").textContent'),
        'Made by an AI. Temporary. Don’t enter real passwords. '+scene.Visible);
      assert.equal(await evaluate('document.scripts.length'), 0);
    }
    assert.equal(await evaluate('document.querySelectorAll("[style]").length'), 0);
    await captureClaim(call, evaluate, screenshots, scene.Name);
    if (scene.Surface === 'banner') {
      await call('Emulation.setDeviceMetricsOverride', {width:390, height:900, deviceScaleFactor:1, mobile:false});
      assert.equal(await evaluate(`(() => {
        const line = document.querySelector('.carlos-demo-line').getBoundingClientRect();
        const left = document.querySelector('.carlos-demo-left').getBoundingClientRect();
        const chevron = document.querySelector('.carlos-demo-chevron').getBoundingClientRect();
        return left.top >= line.bottom && chevron.left >= left.right && chevron.bottom <= left.bottom;
      })()`), true, 'mobile banner keeps the time below the warning and the chevron beside both');
    }
    if (scene.Surface === 'ticket') {
      for (const tc of JSON.parse(checksJSON)) {
        await evaluate(`window.countdownNow = ${scene.Expiry*1000-tc.Seconds*1000}; window.countdownTimers.shift().fn()`);
        assert.equal(await evaluate('document.querySelector("time [aria-hidden]").textContent'), tc.Visible);
        assert.equal(await evaluate('document.querySelector("time .claim-sr-only").textContent'), tc.Accessible);
      }
      assert.equal(await evaluate('window.countdownTimers.length'), 0);
      await call('Page.removeScriptToEvaluateOnNewDocument', {identifier:fake.identifier});
    }
    assert.deepEqual(await evaluate('window.claimCSPViolations'), []);
  }
  console.log('Chromium countdown formats, accessible units, no live countdown, exact expiry, no inline styles, zero CSP violations; 390/1280 light/dark captures passed');
} finally {
  clearTimeout(timer);
  const closed = new Promise(resolve => chrome.once('exit', resolve));
  chrome.kill('SIGTERM');
  await closed;
}
