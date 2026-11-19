import {spawn} from 'node:child_process';
import assert from 'node:assert/strict';
import {writeFile} from 'node:fs/promises';
import {watchClaimCSP} from './demo_claim_layout.mjs';

const [binary, profile, target, screenshots, expectedError] = process.argv.slice(2);
const chrome = spawn(binary, ['--headless', '--no-sandbox', '--disable-gpu',
  '--disable-dev-shm-usage', '--disable-background-networking', '--disable-component-update',
  '--disable-default-apps', '--disable-extensions', '--disable-sync', '--no-proxy-server',
  '--no-first-run', '--no-default-browser-check', '--remote-debugging-pipe',
  '--user-data-dir=' + profile], {stdio: ['ignore', 'ignore', 'ignore', 'pipe', 'pipe']});
let sequence = 0, buffered = '', session;
const pending = new Map();
const violations = [];
// Every document the tab's main frame commits, in order (fragment excluded).
const commits = [];
chrome.stdio[4].on('data', bytes => {
  buffered += bytes.toString();
  let end;
  while ((end = buffered.indexOf('\0')) !== -1) {
    const message = JSON.parse(buffered.slice(0, end));
    buffered = buffered.slice(end + 1);
    if (message.method === 'Runtime.bindingCalled' && message.params.name === 'keptCSP') violations.push(message.params.payload);
    if (message.method === 'Page.frameNavigated' && message.sessionId === session && !message.params.frame.parentId) commits.push(message.params.frame.url);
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
// The kept shell replaces itself with /demo/claim once its exchange lands,
// and Page.reload answers before its navigation commits. A command that
// reaches the outgoing document as the next one commits fails with -32000
// "Inspected target navigated or closed" (main CI, 2026-11-19), and a
// condition polled too soon can pass on the outgoing page. So a step that
// navigates waits, sending nothing, until the main frame has committed
// exactly the documents it expects, and only then polls the page.
async function committed(since, urls) {
  for (let i = 0; i < 150 && commits.length - since < urls.length; i++) await new Promise(resolve => setTimeout(resolve, 100));
  assert.deepEqual(commits.slice(since), urls);
}

const timer = setTimeout(() => { chrome.kill('SIGKILL'); process.exitCode = 1; }, 170000);
try {
  const created = await call('Target.createTarget', {url:'about:blank'}, false);
  session = (await call('Target.attachToTarget', {targetId:created.targetId, flatten:true}, false)).sessionId;
  await call('Page.enable');
  await call('Runtime.enable');
  await call('Network.enable');
  await call('Runtime.addBinding', {name:'keptCSP'});
  await call('Page.addScriptToEvaluateOnNewDocument', {source:watchClaimCSP+`
    document.addEventListener('securitypolicyviolation', event => keptCSP(event.violatedDirective));
    window.keptReveals = 0;
    document.addEventListener('DOMContentLoaded', () => {
      const claim = document.getElementById('claim');
      if (!claim) return;
      let celebrating = false;
      new MutationObserver(() => {
        const now = claim.classList.contains('is-celebrating');
        if (now && !celebrating) window.keptReveals++;
        celebrating = now;
      }).observe(claim,{attributes:true,attributeFilter:['class']});
    });
  `});
  for (const scene of JSON.parse(target)) {
    await call('Network.clearBrowserCookies');
    await call('Emulation.setDeviceMetricsOverride', {width:scene.Width,height:900,deviceScaleFactor:1,mobile:false});
    await call('Emulation.setEmulatedMedia',{features:[{name:'prefers-color-scheme',value:scene.Theme},{name:'prefers-reduced-motion',value:'no-preference'}]});
    const origin = new URL(scene.URL).origin;
    let since = commits.length;
    await call('Page.navigate',{url:scene.URL});
    await committed(since,[origin+'/demo/claim/kept',origin+'/demo/claim']);
    if (scene.Mode === 'live') {
      await until('location.hash === "" && document.getElementById("claim")?.dataset.state === "claiming"');
      await shot(scene,'progress');
      await call('Runtime.evaluate',{expression:'fetch("/__test_complete")',awaitPromise:true});
    }
    await until('document.getElementById("claim")?.classList.contains("is-celebrating")');
    assert.equal(await evaluate('location.hash'), '');
    assert.equal(await evaluate('document.getElementById("claim").dataset.state'), 'claimed');
    await new Promise(resolve => setTimeout(resolve,650));
    await shot(scene,'reveal');
    await until('!document.getElementById("claim").classList.contains("is-celebrating")');
    assert.equal(await evaluate('window.keptReveals'),1);
    const history = await call('Page.getNavigationHistory');
    assert(history.entries.every(entry => !entry.url.includes('#')));
    assert.equal(await evaluate('document.documentElement.outerHTML.includes('+JSON.stringify(new URL(scene.URL).hash.slice(3))+')'),false);
    const cookies = (await call('Network.getCookies')).cookies;
    assert(cookies.every(cookie => cookie.name !== 'carlos_console_session'));
    const statusCookie = cookies.find(cookie => cookie.name === 'carlos_demo_claim_flow');
    assert(statusCookie?.httpOnly && statusCookie.secure && statusCookie.path === '/demo/claim');
    since = commits.length;
    await call('Page.reload',{ignoreCache:true});
    await committed(since,[origin+'/demo/claim']);
    await until('document.readyState === "complete" && document.getElementById("claim")?.dataset.state === "claimed"');
    await new Promise(resolve => setTimeout(resolve,1800));
    assert.equal(await evaluate('window.keptReveals'),0);
    assert.equal(await evaluate('document.getElementById("claim").hasAttribute("data-reveal")'),false);
    await shot(scene,'settled');
    assert.deepEqual(violations,[]);
  }
  process.stdout.write('kept live/done: reveal once, settled reload, cleared fragments, scoped cookies, zero CSP violations; 390/1280 light/dark passed\n');
} finally {
  clearTimeout(timer);
  const closed = new Promise(resolve => chrome.once('exit', resolve));
  chrome.kill('SIGTERM');
  await closed;
}
async function shot(scene,state) {
  assert.equal(await evaluate('document.documentElement.scrollWidth <= document.documentElement.clientWidth'),true);
  assert.deepEqual(await evaluate('window.claimCSPViolations'),[]);
  if (screenshots) {
    const shot=await call('Page.captureScreenshot',{format:'png',captureBeyondViewport:true});
    await writeFile(`${screenshots}/kept-${scene.Mode}-${state}-${scene.Theme}-${scene.Width}.png`,Buffer.from(shot.data,'base64'));
  }
}
