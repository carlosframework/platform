// Drives headless Chromium over CDP against configseal_test.go's local
// server: for each scene it loads the page, fills the fields, clicks one
// button and waits for the post to land. The Go side counts the posts.
//
//   node configseal_browser.mjs <chromium> <profile dir> <scenes JSON>
//   scene: {url, fill: {id: value}, tick: [id], click: <button value>,
//           input: fire input events on the filled fields, check: a JS
//           expression that must be true before the click, noscript: load
//           and drive the page with its scripts disabled}
import {spawn} from 'node:child_process';
import assert from 'node:assert/strict';

const [binary, profile, scenesJSON] = process.argv.slice(2);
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
  chrome.stdio[3].write(JSON.stringify({id, method, params, ...(attached && session ? {sessionId: session} : {})}) + '\0');
  const message = await result;
  assert.equal(message.error, undefined, JSON.stringify(message.error));
  return message.result;
}
async function evaluate(expression) {
  const result = await call('Runtime.evaluate', {expression, returnByValue: true, awaitPromise: true});
  assert.equal(result.exceptionDetails, undefined, JSON.stringify(result.exceptionDetails));
  return result.result.value;
}
async function until(expression) {
  for (let i = 0; i < 100; i++) {
    try { if (await evaluate(expression)) return; } catch {}
    await new Promise(r => setTimeout(r, 50));
  }
  throw Error('browser_condition_timeout: ' + expression);
}

const timer = setTimeout(() => { chrome.kill('SIGKILL'); process.exitCode = 1; }, 60000);
try {
  const created = await call('Target.createTarget', {url: 'about:blank'}, false);
  session = (await call('Target.attachToTarget', {targetId: created.targetId, flatten: true}, false)).sessionId;
  await call('Page.enable');
  for (const scene of JSON.parse(scenesJSON)) {
    // Page scripts off or on before the load, so the parser reads
    // <noscript> as the page would with JavaScript disabled. This
    // driver's own evaluations still run.
    await call('Emulation.setScriptExecutionDisabled', {value: !!scene.noscript});
    await call('Page.navigate', {url: scene.url});
    await until('document.readyState === "complete" && !!document.querySelector("form[data-seal-pub]")');
    if (!scene.noscript) {
      assert.equal(await evaluate('[...document.querySelectorAll("[data-secret-input],[data-secret-toggle]")].every(e => !e.disabled)'), true);
      assert.equal(await evaluate('window.isSecureContext && !!crypto.subtle'), true);
    }
    await evaluate(`(() => {
      const fill = ${JSON.stringify(scene.fill || {})}, tick = ${JSON.stringify(scene.tick || [])};
      for (const [id, v] of Object.entries(fill)) {
        const el = document.getElementById(id);
        el.value = v;
        if (${!!scene.input}) el.dispatchEvent(new Event('input', {bubbles: true}));
      }
      for (const id of tick) document.getElementById(id).checked = true;
    })()`);
    if (scene.check) assert.equal(await evaluate(scene.check), true, 'scene check: ' + scene.check);
    await evaluate(`document.querySelector('button[value="${scene.click}"]').click()`);
    await until('location.pathname === "/posted"');
    // Leave time for a stray second submit to show up on the Go side.
    await new Promise(r => setTimeout(r, 300));
  }
} finally {
  clearTimeout(timer);
  // SIGTERM and wait, so Chromium is done with the profile before the Go
  // test removes it.
  const closed = new Promise(resolve => chrome.exitCode !== null ? resolve() : chrome.once('exit', resolve));
  chrome.kill('SIGTERM');
  await closed;
}
