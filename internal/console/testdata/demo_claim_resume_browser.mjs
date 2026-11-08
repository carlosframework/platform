import {spawn} from 'node:child_process';
import assert from 'node:assert/strict';
import {captureClaim, watchClaimCSP} from './demo_claim_layout.mjs';

const [binary, profile, target, sessionToken, flowCookie, account, screenshots, singleJSON] = process.argv.slice(2);
const chrome = spawn(binary, ['--headless', '--no-sandbox', '--disable-gpu',
  '--disable-dev-shm-usage', '--disable-background-networking', '--disable-component-update',
  '--disable-default-apps', '--disable-extensions', '--disable-sync', '--no-proxy-server',
  '--no-first-run', '--no-default-browser-check', '--remote-debugging-pipe',
  '--user-data-dir=' + profile], {stdio: ['ignore', 'ignore', 'ignore', 'pipe', 'pipe']});
let sequence = 0, buffered = '', session;
const pending = new Map();
let security = [], statusRequests = 0;
const submissions = [];

chrome.stdio[4].on('data', bytes => {
  buffered += bytes.toString();
  let end;
  while ((end = buffered.indexOf('\0')) !== -1) {
    const message = JSON.parse(buffered.slice(0, end));
    buffered = buffered.slice(end + 1);
    if (message.method === 'Network.requestWillBeSent' && new URL(message.params.request.url).pathname === '/demo/claim/status') statusRequests++;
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
async function capture(state) {
  await captureClaim(call, evaluate, screenshots, state);
  await captureClaim(call, evaluate, '', state, [1100]);
  assert.equal(security.length, 0, JSON.stringify(security));
}
const timer = setTimeout(() => { chrome.kill('SIGKILL'); process.exitCode = 1; }, 115000);
try {
  const created = await call('Target.createTarget', {url:'about:blank'}, false);
  session = (await call('Target.attachToTarget', {targetId:created.targetId, flatten:true}, false)).sessionId;
  await call('Page.enable');
  await call('Runtime.enable');
  await call('Log.enable');
  await call('Network.enable');
  await call('Page.addScriptToEvaluateOnNewDocument', {source:watchClaimCSP});
  const clipboardStub = await call('Page.addScriptToEvaluateOnNewDocument', {source:`
    Object.defineProperty(navigator, 'clipboard', {configurable:true, value:{
      writeText:async text => { window.claimClipboard = text; }
    }});
  `});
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
  const single = JSON.parse(singleJSON);
  await call('Network.setCookies', {cookies:[
    {name:'carlos_console_session',value:single.session,url:single.target,path:'/',httpOnly:true,sameSite:'Lax'},
    {name:'carlos_demo_claim_flow',value:single.cookie,url:single.target,path:'/demo/claim',httpOnly:true,secure:true,sameSite:'Lax'}
  ]});
  await call('Page.navigate',{url:single.target+'/demo/claim'});
  await until('document.readyState === "complete" && !!document.querySelector("#claim input[type=hidden][name=accountId]")');
  assert.equal(await evaluate('document.querySelectorAll("#claim input[type=radio]").length'),0);
  assert.equal(await evaluate('document.querySelector("#claim button[type=submit]").textContent'),'Keep in shop');
  assert.equal(await evaluate('document.querySelector(".claim-single").innerText.includes("Has room")'),true);
  assert.equal(await evaluate('document.querySelector(".claim-single").innerText.includes("apps and instances")'),false);
  await capture('one');
  await call('Page.navigate',{url:single.target+'/demo/claim?long=1'});
  await until('document.readyState === "complete" && document.querySelectorAll(".claim-card").length === 2');
  assert.equal(await evaluate('document.querySelector(".claim-card strong").textContent.length > 100'), true);
  assert.equal(await evaluate('document.querySelector(".claim-address .claim-old").textContent.length > 100'), true);
  await evaluate('document.querySelector(".claim-card input").click()');
  await capture('long-name');
  await call('Network.setCookies', {cookies:[
    {name:'carlos_console_session',value:single.capacitySession,url:single.capacityTarget,path:'/',httpOnly:true,sameSite:'Lax'},
    {name:'carlos_demo_claim_flow',value:single.capacityCookie,url:single.capacityTarget,path:'/demo/claim',httpOnly:true,secure:true,sameSite:'Lax'}
  ]});
  await call('Page.navigate',{url:single.capacityTarget+'/demo/claim'});
  await until('document.readyState === "complete" && document.querySelectorAll(".claim-card").length === 2');
  const capacityCards = await evaluate('Array.from(document.querySelectorAll(".claim-card"), card => ({text:card.innerText,disabled:card.querySelector("input").disabled}))');
  assert(capacityCards.every(card=>card.disabled));
  assert(capacityCards.some(card=>card.text.includes('Full: 3 of 3 apps and instances in use')));
  assert(capacityCards.some(card=>card.text.includes('Not enough room: 2 of 3 apps and instances in use. This demo needs room for one app and its instance.')));
  await capture('capacity');
  await call('Network.setCookies', {cookies:[
    {name:'carlos_console_session',value:sessionToken,url:target,path:'/',httpOnly:true,sameSite:'Lax'},
    {name:'carlos_demo_claim_flow',value:flowCookie,url:target,path:'/demo/claim',httpOnly:true,secure:true,sameSite:'Lax'}
  ]});
  await call('Network.setBlockedURLs', {urls:['*demo_claim.js*']});
  await call('Page.navigate', {url:target+'/demo/claim'});
  await until('document.readyState === "complete" && !!document.querySelector("input[type=radio][name=accountId]")');
  assert.equal(await evaluate('document.querySelector("button[type=submit]").disabled'),false,'script failure disabled the manual fallback');
  assert.equal(await evaluate('document.querySelector("form").getBoundingClientRect().height > 0'),true,'script failure hid the form');
  assert.equal(await evaluate('document.querySelector("#claim form").checkValidity()'),false,'native required radio missing');
  await call('Network.setBlockedURLs', {urls:[]});
  await call('Page.navigate', {url:target+'/demo/claim?csp=before'});
  await until('document.readyState === "complete" && !!document.querySelector("input[type=radio][name=accountId]")');
  await evaluate(`document.querySelector('input[value='+${JSON.stringify(account)}+']').click(); document.querySelector('form[action="/demo/claim/select"]').requestSubmit()`);
  for (let i=0; i<50 && !security.some(s=>s.includes('form-action')); i++) await new Promise(r=>setTimeout(r,100));
  assert(security.some(s=>s.includes('form-action')), 'Chromium did not reproduce redirect CSP block: '+JSON.stringify(security));
  assert.equal(await evaluate('location.origin'), target);
  process.stdout.write('before: Chromium blocked the cross-port Keymail redirect\n');
  security = [];
  submissions.length = 0;
  await call('Page.navigate', {url:target+'/demo/claim'});
  await until('document.readyState === "complete" && !!document.querySelector("input[type=radio][name=accountId]")');
  assert.equal(await evaluate('document.querySelector("#claim button[type=submit]").disabled'),true);
  assert.equal(await evaluate('document.querySelector("#claim button[type=submit]").textContent'),'Choose an account');
  await evaluate('document.querySelector("#claim input[type=radio]:not(:disabled)").focus()');
  await key(' ', 'Space', 32);
  await until('!!document.querySelector("#claim input[type=radio]:checked")');
  const firstLabel = await evaluate('document.querySelector("#claim button[type=submit]").textContent');
  await key('ArrowDown','ArrowDown',40);
  assert.notEqual(await evaluate('document.querySelector("#claim button[type=submit]").textContent'), firstLabel);
  assert.equal(await evaluate('document.querySelector("#claim button[type=submit]").disabled'),false);
  assert.equal(await evaluate('!!document.querySelector("#claim input:disabled:checked")'),false);
  assert.equal(await evaluate('getComputedStyle(document.activeElement.closest("label")).outlineStyle'),'solid');
  await evaluate(`document.querySelector('input[value='+${JSON.stringify(account)}+']').click()`);
  assert.equal(await evaluate('document.querySelectorAll("script").length'),1);
  assert.equal(await evaluate('document.querySelector("#claim button[type=submit]").textContent'), 'Keep in Personal projects');
  assert.equal(await evaluate('Array.from(document.querySelectorAll(".claim-card:has(input:not(:disabled))")).every(card => card.innerText.includes("Has room") && !card.innerText.includes("apps and instances"))'),true);
  assert.deepEqual(await evaluate('Array.from(document.querySelectorAll(".claim-card:has(input:disabled) .claim-detail")).map(el => el.textContent)'),['Free plan', 'You can view this account but not add apps. Ask one of its owners.']);
  await capture('many');
  await evaluate(`const form = document.querySelector('form[action="/demo/claim/select"]'); form.addEventListener('submit', event => event.preventDefault(), {once:true}); form.requestSubmit(); document.querySelector('#claim input[type=radio]:not(:disabled)').click()`);
  assert.equal(await evaluate('document.querySelector("#claim button[type=submit]").disabled'),true,'radio change re-enabled submitted button');
  await call('Page.navigate', {url:target+'/demo/claim'});
  await until('document.readyState === "complete" && !!document.querySelector("input[type=radio][name=accountId]")');
  await evaluate(`document.querySelector('input[value='+${JSON.stringify(account)}+']').click()`);
  submissions.length = 0;
  await evaluate(`const button = document.querySelector('form[action="/demo/claim/select"] button'); button.click(); button.click()`);
  await until(`!!document.querySelector("p[role=status]") && !document.querySelector('form[action="/demo/claim/select"]')`);
  assert.equal(await evaluate('location.pathname'),'/demo/claim');
  assert.equal(await evaluate('location.hash'),'');
  assert.equal(security.length,0,JSON.stringify(security));
  assert.deepEqual(submissions, [
    {disabled:true,visible:true,auto:false,account},
    {disabled:true,visible:true,auto:true,account}
  ],'manual and automatic submissions must disable the button, retain the form and preserve the selected account');
  process.stdout.write('after: keyboard choice, redirect, callback, JS auto-submit; no CSP violations\n');
  await until('document.querySelector("li[aria-current=step]")?.dataset.step === "2"');
  assert.equal(await evaluate('document.getElementById("claim-status").textContent'),'Starting your app');
  assert.equal(await evaluate('document.getElementById("claim-status").getAttribute("aria-live")'),'polite');
  assert.equal(await evaluate('getComputedStyle(document.getElementById("claim-status")).clipPath'),'inset(50%)');
  assert.equal(await evaluate('document.querySelector("li[aria-current=step]").getBoundingClientRect().height > 1'),true);
  await capture('progress');
  await evaluate('window.liveWrites = 0; new MutationObserver(records => window.liveWrites += records.length).observe(document.getElementById("claim-status"), {childList:true,subtree:true,characterData:true})');
  const repeatedPoll = statusRequests;
  await until('document.querySelector("li[aria-current=step]")?.dataset.step === "2"');
  for (let i=0; i<40 && statusRequests === repeatedPoll; i++) await new Promise(r=>setTimeout(r,100));
  await new Promise(r=>setTimeout(r,200));
  assert.equal(await evaluate('window.liveWrites'),0,'unchanged poll rewrote live region');
  await until('document.getElementById("claim").dataset.state === "claimed"');
  await capture('done');
  assert.equal(await evaluate('document.querySelector(".claim-result a").textContent'),'Open your app');
  assert.equal(await evaluate('document.querySelector("#claim h1").textContent.endsWith(" is yours")'),true);
  assert.equal(await evaluate('document.querySelector(".claim-command").open'),false);
  await evaluate('document.querySelector(".claim-command").open = true');
  assert.equal(security.length,0,JSON.stringify(security));
  process.stdout.write('progress: polled to step 2 and done automatically; no CSP violations\n');
  assert.equal(await evaluate('document.querySelector("[data-copy-target=claim-cli-command]").hidden'), false);
  await evaluate('document.querySelector("[data-copy-target=claim-cli-command]").click()');
  await until('document.querySelector("[data-copy-target=claim-cli-command]").textContent === "Copied"');
  assert.equal(await evaluate('window.claimClipboard'), "carlos auth login --console '"+target+"'");
  await until('document.querySelector("[data-copy-target=claim-cli-command]").textContent === "Copy"');
  await call('Page.removeScriptToEvaluateOnNewDocument', {identifier:clipboardStub.identifier});
  const noClipboard = await call('Page.addScriptToEvaluateOnNewDocument', {source:
    "Object.defineProperty(navigator, 'clipboard', {value:undefined})"});
  await call('Page.navigate', {url:target+'/demo/claim'});
  await until('document.readyState === "complete" && !!document.querySelector("[data-copy-target=claim-cli-command]")');
  assert.equal(await evaluate('document.querySelector("[data-copy-target=claim-cli-command]").getBoundingClientRect().height'), 0);
  assert.equal(await evaluate('document.getElementById("claim-cli-command").textContent'), "carlos auth login --console '"+target+"'");
  await call('Page.removeScriptToEvaluateOnNewDocument', {identifier:noClipboard.identifier});
  await call('Network.setBlockedURLs', {urls:['*demo_claim.js*']});
  await call('Page.navigate', {url:target+'/demo/claim'});
  await until('document.readyState === "complete" && !!document.querySelector("[data-copy-target=claim-cli-command]")');
  assert.equal(await evaluate('document.querySelector("[data-copy-target=claim-cli-command]").getBoundingClientRect().height'), 0);
  assert.equal(await evaluate('document.getElementById("claim-cli-command").textContent'), "carlos auth login --console '"+target+"'");
  await call('Network.setBlockedURLs', {urls:[]});
  assert.deepEqual(await evaluate('window.claimCSPViolations'), []);
  process.stdout.write('clipboard: copied command, reset label, hidden without clipboard or script\n');
  const requestsAtDone=statusRequests;
  await new Promise(r=>setTimeout(r,3500));
  assert.equal(statusRequests,requestsAtDone,'done kept polling');
  await call('Page.navigate',{url:target+'/demo/claim?testProgress=fail'});
  await until('!!document.getElementById("claim-progress")');
  const beforeFailure=statusRequests;
  await until('document.getElementById("claim-reload")?.hidden === false');
  assert.equal(statusRequests-beforeFailure,3,'did not stop after three failures');
  assert.equal(await evaluate('document.getElementById("claim-status").textContent'),await evaluate('document.getElementById("claim-progress").dataset.pollFailed'));
  assert.equal(await evaluate('getComputedStyle(document.getElementById("claim-status")).clipPath'),'none','failure message hidden');
  assert.equal(await evaluate('document.querySelectorAll("#claim img").length'),0,'untrusted status rendered markup');
  await new Promise(r=>setTimeout(r,3500));
  assert.equal(statusRequests-beforeFailure,3,'failure fallback kept polling');
  await call('Network.setBlockedURLs',{urls:['*demo_claim.js*']});
  await call('Page.navigate',{url:target+'/demo/claim'});
  await until('document.readyState === "complete" && !!document.getElementById("claim-reload")');
  assert.equal(await evaluate('document.getElementById("claim-reload").getBoundingClientRect().height > 0'),true,'no-script reload link hidden');
  await call('Network.setBlockedURLs',{urls:[]});
  await call('Page.navigate',{url:target+'/demo/claim?testProgress=abort'});
  await until('!!document.getElementById("claim-progress")');
  const beforeAbort=statusRequests;
  await until('document.getElementById("claim-status")?.textContent === document.getElementById("claim-progress")?.dataset.aborted');
  assert.equal(await evaluate('getComputedStyle(document.getElementById("claim-status")).clipPath'),'none','abort message hidden');
  assert.equal(await evaluate('document.querySelectorAll("[aria-current=step]").length'),0);
  await new Promise(r=>setTimeout(r,3500));
  assert.equal(statusRequests-beforeAbort,1,'aborted kept polling');
  assert.equal(security.length,0,JSON.stringify(security));
  await call('Page.navigate',{url:target+'/demo/claim?testProgress=stopping'});
  await until('document.querySelector("li[aria-current=step]")?.dataset.step === "2"');
  await until('document.getElementById("claim-status")?.textContent === document.getElementById("claim-progress")?.dataset.stopping');
  assert.equal(await evaluate('document.querySelectorAll("[aria-current=step]").length'),0);
  assert.equal(await evaluate('getComputedStyle(document.getElementById("claim-status")).clipPath'),'none');
  assert.equal(await evaluate('!!document.querySelector(".claim-steps .is-failed")'),true);
  await capture('stopping-live');
  await until('document.getElementById("claim-status")?.textContent === document.getElementById("claim-progress")?.dataset.aborted');
  await call('Page.navigate',{url:target+'/demo/claim?testProgress=unknown'});
  await until('!!document.getElementById("claim-progress") && document.querySelectorAll("[aria-current=step]").length === 0');
  const unknownPolls = statusRequests;
  await new Promise(r=>setTimeout(r,6500));
  assert(statusRequests >= unknownPolls + 2, 'neutral progress stopped polling');
  assert.equal(await evaluate('document.getElementById("claim-status").textContent'),'Keeping your demo in the account you chose…');
  assert.equal(await evaluate('document.querySelectorAll("[aria-current=step]").length'),0);
  process.stdout.write('fallback: stopped after three failures, retained no-script reload, stopped on abort; no CSP violations\n');
} finally {
  clearTimeout(timer);
  const closed = new Promise(resolve => chrome.once('exit',resolve));
  chrome.kill('SIGTERM');
  await closed;
}
