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
// Every document the tab's main frame commits, in order (fragment excluded).
const commits = [];

chrome.stdio[4].on('data', bytes => {
  buffered += bytes.toString();
  let end;
  while ((end = buffered.indexOf('\0')) !== -1) {
    const message = JSON.parse(buffered.slice(0, end));
    buffered = buffered.slice(end + 1);
    if (message.method === 'Page.frameNavigated' && message.sessionId === session && !message.params.frame.parentId) commits.push(message.params.frame.url);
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
// Page.navigate answers before its navigation commits (Chromium 151,
// measured 2026-11-19), most steps here move between /demo/claim pages that
// meet the same condition, and a submitted choice posts after the page's
// 650 ms hold. A command that reaches the outgoing document as the next one
// commits fails with -32000 "Inspected target navigated or closed", and a
// condition polled too soon can pass on the outgoing page. So a step that
// navigates waits, sending nothing, until the main frame has committed
// exactly the documents it expects, and only then polls the page.
async function committed(since, urls) {
  for (let i = 0; i < 150 && commits.length - since < urls.length; i++) await new Promise(resolve => setTimeout(resolve, 100));
  assert.deepEqual(commits.slice(since), urls);
}
async function navigate(url, urls = [url]) {
  const since = commits.length;
  await call('Page.navigate', {url});
  await committed(since, urls);
}
async function key(key, code, number) {
  await call('Input.dispatchKeyEvent', {type:key === 'Enter' ? 'keyDown' : 'rawKeyDown', key, code, windowsVirtualKeyCode:number, ...(key === 'Enter' ? {text:'\r', unmodifiedText:'\r'} : {})});
  await call('Input.dispatchKeyEvent', {type:'keyUp', key, code, windowsVirtualKeyCode:number});
}
async function capture(state) {
  await captureClaim(call, evaluate, screenshots, state, [360, 1280]);
  await captureClaim(call, evaluate, '', state, [1100]);
  assert.equal(security.length, 0, JSON.stringify(security));
}
const timer = setTimeout(() => { chrome.kill('SIGKILL'); process.exitCode = 1; }, 175000);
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
      // A manual choice submits from the visible list with its button
      // disabled; a resumed one from the progress view, with no list at all.
      claimSubmitted(JSON.stringify({
        disabled:form.querySelector('button[type=submit]')?.disabled ?? null,
        list:!!document.querySelector('#claim input[type=radio]'),
        auto:!!document.querySelector('#claim-progress[data-pending]'),
        account:new FormData(form).get('accountId')
      }));
    });
  `});
  const single = JSON.parse(singleJSON);
  await call('Network.setCookies', {cookies:[
    {name:'carlos_console_session',value:single.session,url:single.target,path:'/',httpOnly:true,sameSite:'Lax'},
    {name:'carlos_demo_claim_flow',value:single.cookie,url:single.target,path:'/demo/claim',httpOnly:true,secure:true,sameSite:'Lax'}
  ]});
  await navigate(single.target+'/demo/claim');
  await until('document.readyState === "complete" && !!document.querySelector("#claim input[type=hidden][name=accountId]")');
  assert.equal(await evaluate('document.querySelectorAll("#claim input[type=radio]").length'),0);
  assert.equal(await evaluate('document.querySelector("#claim button[type=submit]").textContent'),'Keep in shop');
  assert.equal(await evaluate('document.querySelector(".claim-single").innerText.includes("Has room")'),true);
  assert.equal(await evaluate('document.querySelector(".claim-single").innerText.includes("apps and instances")'),false);
  await capture('one');
  await navigate(single.target+'/demo/claim?long=1');
  await until('document.readyState === "complete" && document.querySelectorAll(".claim-card").length === 2');
  assert.equal(await evaluate('document.querySelector(".claim-card .claim-row-name").textContent.length > 100'), true);
  assert.equal(await evaluate('document.querySelector(".claim-address .claim-old").textContent.length > 100'), true);
  await evaluate('document.querySelector(".claim-card input").click()');
  await capture('long-name');
  await call('Network.setCookies', {cookies:[
    {name:'carlos_console_session',value:single.capacitySession,url:single.capacityTarget,path:'/',httpOnly:true,sameSite:'Lax'},
    {name:'carlos_demo_claim_flow',value:single.capacityCookie,url:single.capacityTarget,path:'/demo/claim',httpOnly:true,secure:true,sameSite:'Lax'}
  ]});
  await navigate(single.capacityTarget+'/demo/claim');
  await until('document.readyState === "complete" && document.querySelectorAll(".claim-card").length === 2');
  const capacityCards = await evaluate('Array.from(document.querySelectorAll(".claim-card"), card => ({text:card.innerText,disabled:card.querySelector("input").disabled}))');
  assert(capacityCards.every(card=>card.disabled));
  assert(capacityCards.some(card=>card.text.includes('Full') && card.text.includes('3 of 3 running')));
  assert(capacityCards.some(card=>card.text.includes('No room') && card.text.includes('2 of 3 running') && card.text.includes('Needs room for an app and its instance.')));
  await capture('capacity');
  // The thirty-account picker: one line per account, no sentinel, no meter,
  // the accounts that can take it first, and a search box that filters.
  await call('Network.setCookies', {cookies:[
    {name:'carlos_console_session',value:single.pickerSession,url:single.pickerTarget,path:'/',httpOnly:true,sameSite:'Lax'},
    {name:'carlos_demo_claim_flow',value:single.pickerCookie,url:single.pickerTarget,path:'/demo/claim',httpOnly:true,secure:true,sameSite:'Lax'}
  ]});
  await navigate(single.pickerTarget+'/demo/claim');
  await until('document.readyState === "complete" && document.querySelectorAll(".claim-card").length === 30');
  assert.equal(await evaluate('document.body.innerText.includes("2305843009213693951") || !!document.querySelector("meter")'), false, 'sentinel or meter shown');
  assert.equal(await evaluate('document.querySelector(".claim-search").hidden'), false, 'script did not reveal the search box');
  assert.deepEqual(await evaluate('(() => { const d = Array.from(document.querySelectorAll(".claim-card input"), i => i.disabled); return d.indexOf(true) === -1 || d.slice(d.indexOf(true)).every(Boolean); })()'), true, 'eligible rows must come first');
  assert.equal(await evaluate('Array.from(document.querySelectorAll(".claim-card")).some(c => c.innerText.includes("17 running") && c.innerText.includes("Has room"))'), true, 'sponsored row');
  assert.equal(await evaluate('Array.from(document.querySelectorAll(".claim-card")).some(c => c.innerText.includes("View only") && c.innerText.includes("Ask an owner"))'), true, 'viewer row');
  // A row is one line at desktop width: its height is a single line plus padding.
  await call('Emulation.setDeviceMetricsOverride', {width:1280, height:900, deviceScaleFactor:1, mobile:false});
  assert.equal(await evaluate('Array.from(document.querySelectorAll(".claim-card:has(input:not(:disabled))")).every(c => c.getBoundingClientRect().height < 56)'), true, 'eligible rows wrap at desktop width');
  await captureClaim(call, evaluate, screenshots, 'picker-30', [360, 1280]);
  await evaluate('document.querySelector(".claim-card input:not(:disabled)").click()');
  const pickedLabel = await evaluate('document.querySelector("#claim button[type=submit]").textContent');
  await evaluate('document.getElementById("claim-search").focus()');
  for (const ch of 'TEAM-2') await call('Input.insertText', {text:ch});
  await until('Array.from(document.querySelectorAll(".claim-card")).filter(c => !c.hidden).length === 10');
  assert.equal(await evaluate('Array.from(document.querySelectorAll(".claim-card")).filter(c => !c.hidden).every(c => c.querySelector(".claim-row-name").textContent.startsWith("team-2"))'), true);
  assert.equal(await evaluate('document.querySelector(".claim-card input:checked")?.closest("label").hidden'), true, 'test needs the chosen row filtered out');
  assert.equal(await evaluate('document.querySelector("#claim button[type=submit]").textContent'), pickedLabel, 'filtering changed the choice');
  const submissionsBefore = submissions.length;
  await key('Enter', 'Enter', 13);
  await new Promise(r => setTimeout(r, 300));
  assert.equal(submissions.length, submissionsBefore, 'Enter in the search box submitted the form');
  assert.equal(await evaluate('location.pathname + location.search'), '/demo/claim');
  await captureClaim(call, evaluate, screenshots, 'picker-search', [360, 1280]);
  for (const ch of 'zz') await call('Input.insertText', {text:ch});
  await until('document.getElementById("claim-search-empty").hidden === false');
  assert.equal(await evaluate('document.querySelectorAll(".claim-card:not([hidden])").length'), 0);
  assert.equal(await evaluate('!!document.querySelector(".claim-card input:checked")'), true, 'a filtered-out choice was cleared');
  await captureClaim(call, evaluate, screenshots, 'picker-empty', [360]);
  process.stdout.write('picker: thirty rows, eligible first, search filters, Enter stays put\n');
  await call('Network.setCookies', {cookies:[
    {name:'carlos_console_session',value:sessionToken,url:target,path:'/',httpOnly:true,sameSite:'Lax'},
    {name:'carlos_demo_claim_flow',value:flowCookie,url:target,path:'/demo/claim',httpOnly:true,secure:true,sameSite:'Lax'}
  ]});
  await call('Network.setBlockedURLs', {urls:['*demo_claim.js*']});
  await navigate(target+'/demo/claim');
  await until('document.readyState === "complete" && !!document.querySelector("input[type=radio][name=accountId]")');
  assert.equal(await evaluate('document.querySelector("button[type=submit]").disabled'),false,'script failure disabled the manual fallback');
  assert.equal(await evaluate('document.querySelector("form").getBoundingClientRect().height > 0'),true,'script failure hid the form');
  assert.equal(await evaluate('document.querySelector("#claim form").checkValidity()'),false,'native required radio missing');
  await call('Network.setBlockedURLs', {urls:[]});
  await navigate(target+'/demo/claim?csp=before');
  await until('document.readyState === "complete" && !!document.querySelector("input[type=radio][name=accountId]")');
  const blocked = commits.length;
  await evaluate(`document.querySelector('input[value='+${JSON.stringify(account)}+']').click(); document.querySelector('form[action="/demo/claim/select"]').requestSubmit()`);
  for (let i=0; i<50 && !security.some(s=>s.includes('form-action')); i++) await new Promise(r=>setTimeout(r,100));
  assert(security.some(s=>s.includes('form-action')), 'Chromium did not reproduce redirect CSP block: '+JSON.stringify(security));
  // The blocked post commits nothing: this is still the ?csp=before page.
  assert.deepEqual(commits.slice(blocked), [], 'the blocked post committed a document');
  assert.equal(await evaluate('location.origin'), target);
  process.stdout.write('before: Chromium blocked the cross-port Keymail redirect\n');
  security = [];
  submissions.length = 0;
  await navigate(target+'/demo/claim');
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
  assert.equal(await evaluate('Array.from(document.querySelectorAll(".claim-card:has(input:not(:disabled))")).every(card => card.innerText.includes("Has room") && card.innerText.includes(" running"))'),true);
  assert.deepEqual(await evaluate('Array.from(document.querySelectorAll(".claim-card:has(input:disabled) .chip, .claim-card:has(input:disabled) .claim-row-note")).map(el => el.textContent)'),['View only', 'Ask an owner to add apps.']);
  assert.equal(await evaluate('document.querySelector(".claim-card:last-of-type input").disabled'),true,'the view-only account must sort last');
  assert.equal(await evaluate('!!document.querySelector(".claim-search")'),false,'three accounts need no search box');
  await capture('many');
  // The page cancels the submit event and posts the form itself after its
  // 650 ms hold, through HTMLFormElement.prototype.submit, so the listener's
  // preventDefault alone does not stop that post. Stub it: this submission
  // must not choose the account, nor race the check and navigation below.
  await evaluate(`HTMLFormElement.prototype.submit = function() {}; const form = document.querySelector('form[action="/demo/claim/select"]'); form.addEventListener('submit', event => event.preventDefault(), {once:true}); form.requestSubmit(); document.querySelector('#claim input[type=radio]:not(:disabled)').click()`);
  assert.equal(await evaluate('document.querySelector("#claim button[type=submit]").disabled'),true,'radio change re-enabled submitted button');
  await navigate(target+'/demo/claim');
  await until('document.readyState === "complete" && !!document.querySelector("input[type=radio][name=accountId]")');
  await evaluate(`document.querySelector('input[value='+${JSON.stringify(account)}+']').click()`);
  submissions.length = 0;
  // The choice posts after the page's hold, and fresh auth sends it through
  // Keymail and the step-up callback, all redirects, back to /demo/claim:
  // the resumed first paint, which posts the same account itself after the
  // hold and lands on /demo/claim again, the progress view.
  const chosen = commits.length;
  await evaluate(`const button = document.querySelector('form[action="/demo/claim/select"] button'); button.click(); button.click()`);
  await committed(chosen, [target+'/demo/claim', target+'/demo/claim']);
  await until(`!!document.querySelector("p[role=status]") && !document.querySelector('form[action="/demo/claim/select"]')`);
  assert.equal(await evaluate('location.pathname'),'/demo/claim');
  assert.equal(await evaluate('location.hash'),'');
  assert.equal(security.length,0,JSON.stringify(security));
  assert.deepEqual(submissions, [
    {disabled:true,list:true,auto:false,account},
    {disabled:null,list:false,auto:true,account}
  ],'a manual choice disables its button; a resumed one posts the same account from the progress view, with no list painted');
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
  assert.equal(await evaluate('document.querySelector(".claim-result .claim-console").textContent'),'Open in the console');
  assert.equal(await evaluate('document.querySelector(".claim-result .claim-console").pathname.startsWith('+JSON.stringify('/a/'+account+'/apps/')+')'),true,'console link must name the claimed account');
  assert.equal(await evaluate('document.querySelector(".claim-result .claim-open").target'),'_blank');
  assert.equal(await evaluate('new URL(document.querySelector(".claim-result .claim-open").href).origin === document.querySelector(".claim-result .claim-open-address").textContent'),true);
  assert.equal(await evaluate('document.querySelector(".claim-result .claim-open svg").getAttribute("aria-hidden")'),'true');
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
  await navigate(target+'/demo/claim');
  await until('document.readyState === "complete" && !!document.querySelector("[data-copy-target=claim-cli-command]")');
  assert.equal(await evaluate('document.querySelector("[data-copy-target=claim-cli-command]").getBoundingClientRect().height'), 0);
  assert.equal(await evaluate('document.getElementById("claim-cli-command").textContent'), "carlos auth login --console '"+target+"'");
  await call('Page.removeScriptToEvaluateOnNewDocument', {identifier:noClipboard.identifier});
  await call('Network.setBlockedURLs', {urls:['*demo_claim.js*']});
  await navigate(target+'/demo/claim');
  await until('document.readyState === "complete" && !!document.querySelector("[data-copy-target=claim-cli-command]")');
  assert.equal(await evaluate('document.querySelector("[data-copy-target=claim-cli-command]").getBoundingClientRect().height'), 0);
  assert.equal(await evaluate('document.getElementById("claim-cli-command").textContent'), "carlos auth login --console '"+target+"'");
  await call('Network.setBlockedURLs', {urls:[]});
  assert.deepEqual(await evaluate('window.claimCSPViolations'), []);
  process.stdout.write('clipboard: copied command, reset label, hidden without clipboard or script\n');
  const requestsAtDone=statusRequests;
  await new Promise(r=>setTimeout(r,3500));
  assert.equal(statusRequests,requestsAtDone,'done kept polling');
  await navigate(target+'/demo/claim?testProgress=fail');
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
  await navigate(target+'/demo/claim');
  await until('document.readyState === "complete" && !!document.getElementById("claim-reload")');
  assert.equal(await evaluate('document.getElementById("claim-reload").getBoundingClientRect().height > 0'),true,'no-script reload link hidden');
  await call('Network.setBlockedURLs',{urls:[]});
  await navigate(target+'/demo/claim?testProgress=abort');
  await until('!!document.getElementById("claim-progress")');
  const beforeAbort=statusRequests;
  await until('document.getElementById("claim-status")?.textContent === document.getElementById("claim-progress")?.dataset.aborted');
  assert.equal(await evaluate('getComputedStyle(document.getElementById("claim-status")).clipPath'),'none','abort message hidden');
  assert.equal(await evaluate('document.querySelectorAll("[aria-current=step]").length'),0);
  await new Promise(r=>setTimeout(r,3500));
  assert.equal(statusRequests-beforeAbort,1,'aborted kept polling');
  assert.equal(security.length,0,JSON.stringify(security));
  await navigate(target+'/demo/claim?testProgress=stopping');
  await until('document.querySelector("li[aria-current=step]")?.dataset.step === "2"');
  await until('document.getElementById("claim-status")?.textContent === document.getElementById("claim-progress")?.dataset.stopping');
  assert.equal(await evaluate('document.querySelectorAll("[aria-current=step]").length'),0);
  assert.equal(await evaluate('getComputedStyle(document.getElementById("claim-status")).clipPath'),'none');
  assert.equal(await evaluate('!!document.querySelector(".claim-steps .is-failed")'),true);
  await capture('stopping-live');
  await until('document.getElementById("claim-status")?.textContent === document.getElementById("claim-progress")?.dataset.aborted');
  await navigate(target+'/demo/claim?testProgress=unknown');
  await until('!!document.getElementById("claim-progress") && document.querySelectorAll("[aria-current=step]").length === 0');
  const unknownPolls = statusRequests;
  await new Promise(r=>setTimeout(r,6500));
  assert(statusRequests >= unknownPolls + 2, 'neutral progress stopped polling');
  assert.equal(await evaluate('document.getElementById("claim-status").textContent'),'Keeping your demo in the account you chose…');
  assert.equal(await evaluate('document.querySelectorAll("[aria-current=step]").length'),0);
  process.stdout.write('fallback: stopped after three failures, retained no-script reload, stopped on abort; no CSP violations\n');
  // A long "Starting your app": the bar sits inside the step's band and
  // never goes back, and the step's detail rotates through reassurance.
  await navigate(target+'/demo/claim?testProgress=starting');
  await until('document.querySelector("li[aria-current=step]")?.dataset.step === "2"');
  const original = await evaluate('document.querySelector("li[aria-current=step] .claim-step-detail").textContent');
  const bar = 'Number(document.querySelector(".claim-bar").getAttribute("aria-valuenow"))';
  const first = await evaluate(bar);
  assert(first >= 55 && first < 100, 'bar outside the starting band: '+first);
  await until('document.querySelector("li[aria-current=step] .claim-step-detail").textContent !== '+JSON.stringify(original));
  const later = await evaluate(bar);
  assert(later >= first && later < 100, 'bar went back or finished early: '+first+' then '+later);
  assert.equal(await evaluate('document.getElementById("claim-elapsed").hidden'),true,'elapsed shown before 30 s');
  assert.equal(await evaluate('document.getElementById("claim-stuck").hidden'),true,'stuck before the deadline');
  await capture('starting-hint');
  // Past the server's deadline plus grace, still reporting progress: stuck.
  await navigate(target+'/demo/claim?testProgress=stuck');
  await until('!!document.getElementById("claim-progress")');
  assert.equal(await evaluate('document.getElementById("claim-stuck").hidden'),true,'stuck before polling');
  await until('document.getElementById("claim-stuck")?.hidden === false');
  assert.equal(await evaluate('document.getElementById("claim-stuck").getAttribute("role")'),'alert');
  assert.equal(await evaluate('document.querySelector("#claim-stuck a").getAttribute("href")'),'/demo/claim');
  assert.equal(await evaluate('document.querySelectorAll("#claim-stuck a").length'),1,'only the really-long case offers Check again');
  assert.equal(await evaluate('document.getElementById("claim-progress").hasAttribute("data-stuck")'),true);
  assert.equal(await evaluate('document.querySelector("li[aria-current=step] .claim-step-detail").textContent'),original,'stuck page still rotates reassurance');
  await capture('stuck');
  assert.equal(security.length,0,JSON.stringify(security));
  process.stdout.write('reassurance: bar in band and monotonic, hints rotate, stuck after the deadline\n');
  // Past the irreversible commit the rollback deadline does not apply: an
  // overdue committed claim says it is the person's and still finishing,
  // never that it will be undone.
  await navigate(target+'/demo/claim?testProgress=committed');
  await until('!!document.getElementById("claim-progress")?.dataset.committedFor');
  const committedPolls = statusRequests;
  await until('document.getElementById("claim-finishing")?.hidden === false');
  assert(statusRequests >= committedPolls + 2, 'finishing shown before two polls');
  assert.equal(await evaluate('document.getElementById("claim-stuck").hidden'),true,'committed claim shown the rollback box');
  assert.equal(await evaluate('document.getElementById("claim-progress").hasAttribute("data-stuck")'),false);
  assert.equal(await evaluate('document.getElementById("claim-finishing").innerText.includes("undone")'),false);
  assert.equal(await evaluate('document.getElementById("claim-finishing").getAttribute("role")'),'status');
  // The page re-checks by itself; a finishing claim offers nothing to press.
  assert.equal(await evaluate('document.querySelectorAll("#claim-finishing a, #claim-finishing button").length'),0,'finishing box has an action');
  const finishingPolls = statusRequests;
  for (let i=0; i<120 && statusRequests === finishingPolls; i++) await new Promise(r=>setTimeout(r,100));
  assert(statusRequests > finishingPolls, 'finishing box stopped checking');
  assert(await evaluate(bar) >= 90, 'committed bar below its band');
  await capture('committed-finishing');
  assert.equal(await evaluate('document.getElementById("claim-stuck").hidden'),true,'rollback box appeared later');
  assert.equal(security.length,0,JSON.stringify(security));
  process.stdout.write('committed: no rollback promise past the commit; finishing message instead\n');
} finally {
  clearTimeout(timer);
  const closed = new Promise(resolve => chrome.once('exit',resolve));
  chrome.kill('SIGTERM');
  await closed;
}
