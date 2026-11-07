import {spawn} from 'node:child_process';
import assert from 'node:assert/strict';
import {captureClaim, watchClaimCSP} from './demo_claim_layout.mjs';

const [binary, profile, target, screenshots, expectedError] = process.argv.slice(2);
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
async function key(key, code, number) {
  await call('Input.dispatchKeyEvent', {type:key === 'Enter' ? 'keyDown' : 'rawKeyDown', key, code, windowsVirtualKeyCode:number, ...(key === 'Enter' ? {text:'\r', unmodifiedText:'\r'} : {})});
  await call('Input.dispatchKeyEvent', {type:'keyUp', key, code, windowsVirtualKeyCode:number});
}
const timer = setTimeout(() => { chrome.kill('SIGKILL'); process.exitCode = 1; }, 25000);
try {
  const created = await call('Target.createTarget', {url:'about:blank'}, false);
  session = (await call('Target.attachToTarget', {targetId:created.targetId, flatten:true}, false)).sessionId;
  await call('Page.enable');
  await call('Page.addScriptToEvaluateOnNewDocument', {source:watchClaimCSP});
  await call('Page.navigate', {url:target});
  if (expectedError) {
    await until('location.hash === "" && document.getElementById("claim-error")?.hidden === false');
    assert.equal(await evaluate('document.getElementById("claim-error").textContent'), expectedError);
    assert.equal(await evaluate('document.activeElement.id'), 'claim-error');
    assert.deepEqual(await evaluate('window.claimCSPViolations'), []);
    const history = await call('Page.getNavigationHistory');
    assert(history.entries.every(entry => !entry.url.includes('#')));
    process.stdout.write('expired message, fragment cleared, zero CSP violations passed\n');
  } else {
  await until('location.hash === "" && !!document.getElementById("email")');
  await captureClaim(call, evaluate, screenshots, 'email', [360, 390, 1100]);
  const history = await call('Page.getNavigationHistory');
  assert(history.entries.every(entry => !entry.url.includes('#') && !entry.url.includes('claimToken')));
  assert(!String(await evaluate('document.referrer')).includes('#'));
  assert(!String(await evaluate('document.referrer')).includes('claimToken'));
  assert.equal(await evaluate('localStorage.length'), 0);
  for (let i=0; i<8 && await evaluate('document.activeElement.id') !== 'email'; i++) await key('Tab','Tab',9);
  assert.equal(await evaluate('document.activeElement.id'), 'email');
  await call('Input.insertText', {text:'shop@example.com'});
  await key('Tab','Tab',9);
  assert.equal(await evaluate('document.activeElement.tagName'), 'BUTTON');
  await key('Enter','Enter',13);
  await until('!!document.getElementById("code")');
  assert.equal(await evaluate('document.querySelector("label[for=code]") !== null'), true);
  await captureClaim(call, evaluate, screenshots, 'code', [360, 390, 1100]);
  assert.equal(await evaluate('document.querySelectorAll("#claim button[type=submit]:not(.btn-secondary)").length'), 1);
  assert.equal(await evaluate('document.querySelector(".claim-email-change").open'), false);
  await evaluate('document.querySelector(".claim-email-change summary").click(); document.getElementById("email").focus()');
  await call('Input.insertText', {text:'another@example.com'});
  await key('Tab','Tab',9);
  await key('Enter','Enter',13);
  await until('!!document.getElementById("code") && !document.querySelector(".claim-email-change").open');
  assert.deepEqual(await evaluate('window.claimCSPViolations'), []);
  await evaluate('document.getElementById("code").focus()');
  await call('Input.insertText', {text:'123456'});
  assert.equal(await evaluate('document.getElementById("code").form.checkValidity()'), true);
  await key('Tab','Tab',9);
  assert.equal(await evaluate('document.activeElement.textContent'), 'Confirm email');
  await evaluate(`document.getElementById('code').form.addEventListener('submit', event => {
    event.preventDefault();
    const form = event.target;
    window.claimCodeSubmission = {
      code:new FormData(form).get('code'), nonce:new FormData(form).get('nonce'),
      action:form.getAttribute('action'), method:form.method,
      disabled:form.querySelector('button').disabled
    };
  }, {once:true})`);
  await key('Enter','Enter',13);
  await until('!!window.claimCodeSubmission');
  const submitted = await evaluate('window.claimCodeSubmission');
  assert(submitted.nonce);
  assert.equal(submitted.code, '123456');
  assert.equal(submitted.action, '/demo/claim/prove');
  assert.equal(submitted.method, 'post');
  assert.equal(submitted.disabled, true);
  assert.deepEqual(await evaluate('window.claimCSPViolations'), []);
  process.stdout.write('email/code mobile layouts, secondary email and code submissions, CSP passed\n');
  process.stdout.write('fragment_cleared post_exchange keyboard_email_submit passed\n');
  }
} finally {
  clearTimeout(timer);
  const closed = new Promise(resolve => chrome.once('exit', resolve));
  chrome.kill('SIGTERM');
  await closed;
}
