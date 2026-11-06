import {spawn} from 'node:child_process';
import assert from 'node:assert/strict';
import {writeFile} from 'node:fs/promises';

const [binary, profile, target, sessionToken, flowCookie, account, screenshots] = process.argv.slice(2);
const chrome = spawn(binary, ['--headless', '--no-sandbox', '--disable-gpu',
  '--disable-dev-shm-usage', '--disable-background-networking', '--disable-component-update',
  '--disable-default-apps', '--disable-extensions', '--disable-sync', '--no-proxy-server',
  '--no-first-run', '--no-default-browser-check', '--remote-debugging-pipe',
  '--user-data-dir=' + profile], {stdio: ['ignore', 'ignore', 'ignore', 'pipe', 'pipe']});
let sequence = 0, buffered = '', session;
const pending = new Map();
let security = [];
const submissions = [];

chrome.stdio[4].on('data', bytes => {
  buffered += bytes.toString();
  let end;
  while ((end = buffered.indexOf('\0')) !== -1) {
    const message = JSON.parse(buffered.slice(0, end));
    buffered = buffered.slice(end + 1);
    if (message.method === 'Log.entryAdded' && message.params.entry.source === 'security') security.push(message.params.entry.text);
    if (message.method === 'Runtime.bindingCalled' && message.params.name === 'claimSubmitted') submissions.push(JSON.parse(message.params.payload));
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
const timer = setTimeout(() => { chrome.kill('SIGKILL'); process.exitCode = 1; }, 35000);
try {
  const created = await call('Target.createTarget', {url:'about:blank'}, false);
  session = (await call('Target.attachToTarget', {targetId:created.targetId, flatten:true}, false)).sessionId;
  await call('Page.enable');
  await call('Runtime.enable');
  await call('Log.enable');
  await call('Network.enable');
  await call('Runtime.addBinding', {name:'claimSubmitted'});
  await call('Page.addScriptToEvaluateOnNewDocument', {source:`
    window.addEventListener('submit', event => {
      const form = event.target;
      if (form.getAttribute('action') !== '/demo/claim/select') return;
      claimSubmitted(JSON.stringify({
        disabled:form.querySelector('button[type=submit]').disabled,
        visible:form.getBoundingClientRect().height > 0,
        auto:!document.getElementById('claim-resuming').hidden,
        account:new FormData(form).get('accountId')
      }));
    });
  `});
  await call('Network.setCookies', {cookies:[
    {name:'carlos_console_session',value:sessionToken,url:target,path:'/',httpOnly:true,sameSite:'Lax'},
    {name:'carlos_demo_claim_flow',value:flowCookie,url:target,path:'/demo/claim',httpOnly:true,secure:true,sameSite:'Lax'}
  ]});
  await call('Network.setBlockedURLs', {urls:['*demo_claim.js*']});
  await call('Page.navigate', {url:target+'/demo/claim'});
  await until('document.readyState === "complete" && !!document.querySelector("select[name=accountId]")');
  assert.equal(await evaluate('document.querySelector("button[type=submit]").disabled'),false,'script failure disabled the manual fallback');
  assert.equal(await evaluate('document.querySelector("form").getBoundingClientRect().height > 0'),true,'script failure hid the form');
  await call('Network.setBlockedURLs', {urls:[]});
  await call('Page.navigate', {url:target+'/demo/claim?csp=before'});
  await until('!!document.querySelector("select[name=accountId]")');
  await evaluate(`document.querySelector('select').value = ${JSON.stringify(account)}; document.querySelector('form[action="/demo/claim/select"]').requestSubmit()`);
  for (let i=0; i<50 && !security.some(s=>s.includes('form-action')); i++) await new Promise(r=>setTimeout(r,100));
  assert(security.some(s=>s.includes('form-action')), 'Chromium did not reproduce redirect CSP block: '+JSON.stringify(security));
  assert.equal(await evaluate('location.origin'), target);
  process.stdout.write('before: Chromium blocked the cross-port Keymail redirect\n');
  security = [];
  submissions.length = 0;
  await call('Page.navigate', {url:target+'/demo/claim'});
  await until('!!document.querySelector("select[name=accountId]")');
  await evaluate(`document.querySelector('select').value = ${JSON.stringify(account)}`);
  assert.equal(await evaluate('document.querySelectorAll("script").length'),1);
  if (screenshots) {
    for (const scheme of ['light','dark']) {
      await call('Emulation.setEmulatedMedia',{features:[{name:'prefers-color-scheme',value:scheme}]});
      await new Promise(r=>setTimeout(r,150));
      const shot = await call('Page.captureScreenshot',{format:'png',captureBeyondViewport:true});
      await writeFile(screenshots+'/'+scheme+'.png',Buffer.from(shot.data,'base64'));
    }
  }
  await evaluate(`const button = document.querySelector('form[action="/demo/claim/select"] button'); button.click(); button.click()`);
  await until(`!!document.querySelector("p[role=status]") && !document.querySelector('form[action="/demo/claim/select"]')`);
  assert.equal(await evaluate('location.pathname'),'/demo/claim');
  assert.equal(await evaluate('location.hash'),'');
  assert.equal(security.length,0,JSON.stringify(security));
  assert.deepEqual(submissions, [
    {disabled:true,visible:true,auto:false,account},
    {disabled:true,visible:true,auto:true,account}
  ],'manual and automatic submissions must disable the button, retain the form and preserve the selected account');
  process.stdout.write('after: redirect, callback, JS auto-submit, claiming state; no CSP violations\n');
} finally {
  clearTimeout(timer);
  const closed = new Promise(resolve => chrome.once('exit',resolve));
  chrome.kill('SIGTERM');
  await closed;
}
