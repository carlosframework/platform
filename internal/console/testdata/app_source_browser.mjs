import {spawn} from 'node:child_process';
import assert from 'node:assert/strict';
import {writeFile} from 'node:fs/promises';
import {captureClaim, watchClaimCSP} from './demo_claim_layout.mjs';

const [binary, profile, origin, cookie, token, appPath, screenshots] = process.argv.slice(2);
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

const timer=setTimeout(()=>{chrome.kill('SIGKILL');process.exitCode=1},80000);
try {
 const created=await call('Target.createTarget',{url:'about:blank'},false);
 session=(await call('Target.attachToTarget',{targetId:created.targetId,flatten:true},false)).sessionId;
 await call('Page.enable');
 await call('Page.addScriptToEvaluateOnNewDocument',{source:watchClaimCSP});
 await call('Browser.grantPermissions',{origin,permissions:['clipboardReadWrite','clipboardSanitizedWrite']},false);
 await call('Network.setCookie',{name:'carlos_demo_claim_flow',value:cookie,url:origin,path:'/demo/claim'});
 await call('Network.setCookie',{name:'carlos_console_session',value:token,url:origin,path:'/'});
 await call('Page.navigate',{url:origin+'/demo/claim'});
 await until('document.readyState === "complete" && document.querySelector(".claim-next [data-copy-target]")?.hidden === false');
 assert.equal(await evaluate('document.querySelector(".claim-command").open'),false);
 await captureClaim(call,evaluate,screenshots,'done-closed');
 await evaluate('document.querySelector(".claim-command").open=true');
 await captureClaim(call,evaluate,screenshots,'done-open');
 const ids=await evaluate('Array.from(document.querySelectorAll(".claim-next [data-copy-target]"),b=>b.dataset.copyTarget)');
 assert.equal(ids.length,4);
 for (const id of ids) {
  const expected=await evaluate(`document.getElementById(${JSON.stringify(id)}).textContent`);
  await call('Runtime.evaluate',{expression:`document.querySelector('[data-copy-target="${id}"]').click()`,userGesture:true});
  await new Promise(resolve=>setTimeout(resolve,100));
  const copied=await call('Runtime.evaluate',{expression:'navigator.clipboard.readText()',awaitPromise:true,returnByValue:true,userGesture:true});
  assert.equal(copied.result.value,expected);
 }
 await call('Page.navigate',{url:origin+appPath});
 await until('document.readyState === "complete" && Array.from(document.querySelectorAll("a")).some(a=>a.textContent==="Download source")');
 assert.equal(await evaluate('Array.from(document.querySelectorAll("a")).find(a=>a.textContent==="Download source").getAttribute("href")'),appPath+'/source');
 await captureClaim(call,evaluate,screenshots,'app-source');
 assert.deepEqual(await evaluate('window.claimCSPViolations'),[]);
 process.stdout.write('12 screenshots; four Copy buttons; zero CSP violations\n');
} finally {
 clearTimeout(timer);
 await call('Browser.close',{},false).catch(()=>{});
 chrome.kill();
}
