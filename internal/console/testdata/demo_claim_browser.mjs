import {spawn} from 'node:child_process';
import assert from 'node:assert/strict';
import {writeFile} from 'node:fs/promises';
import {captureClaim, watchClaimCSP} from './demo_claim_layout.mjs';
import {checkClaimMotion} from './demo_claim_motion.mjs';

// The page holds each stage, and a working button, at least 650 ms by its
// own timers. Each stage's hold is checked on the page's own clock: the page
// records the reading its hold counted from and the reading as the next
// state showed (data-stage-held). Timing the stages from a MutationObserver
// here measured when the observer ran, which a loaded CI worker delays by an
// arbitrary amount: 649.8 ms and 648.5 ms (2026-11-11, #897), then 638.9 ms
// against 10 ms of slack (2026-11-19). What remains is the page's own
// rounding: setTimeout drops the fraction of the delay the page asks for
// (under 1 ms), and Chromium coarsens performance.now() to 100 µs with
// jitter, under 0.1 ms on each of the two readings that do not cancel out.
// The working button's hold is a whole 650 ms timer, bracketed by readings
// taken before the submit and in it, so the same bound holds there.
const minimum = 650;
const heldAtLeast = minimum - 1 - 0.2;

// assertHeld checks the page showed stages 1 to 4 in order and held each of
// the first three for the minimum by its own clock. Each hold must start in
// its own stage, at or after the previous stage ended: a hold counted from
// an earlier stage's start (a reset of since lost) would pass on duration
// alone while the later stages flashed by.
async function assertHeld() {
  const stages = await evaluate('window.claimStages');
  const holds = await evaluate('window.claimHolds');
  const report = JSON.stringify({stages, holds});
  let previous;
  for (const stage of [1,2,3]) {
    const at = stages.indexOf(stage);
    assert(at >= 0 && stages[at+1] === stage+1, report);
    const hold = holds.find(row => row.stage === stage);
    assert(hold && Number.isFinite(hold.held), report);
    assert(hold.held >= heldAtLeast, report);
    if (previous) assert(hold.from >= previous.to, report);
    previous = hold;
  }
}

const [binary, profile, target, screenshots, expectedError] = process.argv.slice(2);
const chrome = spawn(binary, ['--headless', '--no-sandbox', '--disable-gpu',
  '--disable-dev-shm-usage', '--disable-background-networking', '--disable-component-update',
  '--disable-default-apps', '--disable-extensions', '--disable-sync', '--no-proxy-server',
  '--no-first-run', '--no-default-browser-check', '--remote-debugging-pipe',
  '--user-data-dir=' + profile], {stdio: ['ignore', 'ignore', 'ignore', 'pipe', 'pipe']});
let sequence = 0, buffered = '', session;
const pending = new Map();
// Every document the tab's main frame commits, in order (fragment excluded).
const commits = [];
chrome.stdio[4].on('data', bytes => {
  buffered += bytes.toString();
  let end;
  while ((end = buffered.indexOf('\0')) !== -1) {
    const message = JSON.parse(buffered.slice(0, end));
    buffered = buffered.slice(end + 1);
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
// Page.navigate and Page.reload both answer before their navigation
// commits (Chromium 151, measured 2026-11-19), the token shell replaces
// itself with /demo/claim once its exchange lands, and a submitted form
// posts after the page's 650 ms hold. A command that reaches the outgoing
// document as the next one commits fails with -32000 "Inspected target
// navigated or closed", and a condition polled too soon can pass on the
// outgoing page. So a step that navigates waits, sending nothing, until
// the main frame has committed exactly the documents it expects, and only
// then polls the page.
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
const timer = setTimeout(() => { chrome.kill('SIGKILL'); process.exitCode = 1; }, target.startsWith("[") ? 230000 : 40000);
try {
  const created = await call('Target.createTarget', {url:'about:blank'}, false);
  session = (await call('Target.attachToTarget', {targetId:created.targetId, flatten:true}, false)).sessionId;
  await call('Page.enable');
  await call('Page.addScriptToEvaluateOnNewDocument', {source:watchClaimCSP});
  if (target.startsWith('[')) {
    await runUX(JSON.parse(target));
  } else {
  // The fragment is the token: a refused one stays on the shell, an accepted
  // one replaces the shell with /demo/claim.
  const page = target.split('#')[0];
  await navigate(target, expectedError ? [page] : [page, page]);
  if (expectedError) {
    await until('location.hash === "" && document.getElementById("claim-error")?.hidden === false');
    assert.equal(await evaluate('document.getElementById("claim-error").textContent'), expectedError);
    assert.equal(await evaluate('document.activeElement.id'), 'claim-heading');
    assert.equal(await evaluate('getComputedStyle(document.activeElement).outlineStyle'), 'none');
    assert.equal(await evaluate('document.getElementById("claim-error").hasAttribute("tabindex")'), false);
    assert.deepEqual(await evaluate('window.claimCSPViolations'), []);
    const history = await call('Page.getNavigationHistory');
    assert(history.entries.every(entry => !entry.url.includes('#')));
    process.stdout.write('expired message, fragment cleared, zero CSP violations passed\n');
  } else {
  await until('location.hash === "" && !!document.getElementById("email")');
  await captureClaim(call, evaluate, screenshots, 'email', [390, 1280]);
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
  // Each address posts to /demo/claim/prove, which sends the browser back
  // to /demo/claim.
  let since = commits.length;
  await key('Enter','Enter',13);
  await committed(since, [page]);
  await until('!!document.getElementById("code")');
  assert.equal(await evaluate('document.querySelector("label[for=code]") !== null'), true);
  await captureClaim(call, evaluate, screenshots, 'code', [390, 1280]);
  assert.equal(await evaluate('document.querySelectorAll("#claim button[type=submit]:not(.btn-secondary)").length'), 1);
  assert.equal(await evaluate('document.querySelector(".claim-email-change").open'), false);
  await evaluate('document.querySelector(".claim-email-change summary").click(); document.getElementById("email").focus()');
  await call('Input.insertText', {text:'another@example.com'});
  await key('Tab','Tab',9);
  since = commits.length;
  await key('Enter','Enter',13);
  await committed(since, [page]);
  await until('!!document.getElementById("code") && !document.querySelector(".claim-email-change").open');
  assert.deepEqual(await evaluate('window.claimCSPViolations'), []);
  await evaluate('document.getElementById("code").focus()');
  await call('Input.insertText', {text:'123456'});
  assert.equal(await evaluate('document.getElementById("code").form.checkValidity()'), true);
  await key('Tab','Tab',9);
  assert.equal(await evaluate('document.activeElement.textContent'), 'Confirm');
  // The page cancels the submit event and posts the form itself after its
  // 650 ms hold, through HTMLFormElement.prototype.submit, so the listener's
  // preventDefault alone does not stop that post. Stub it: the reads below
  // must not race a navigation to the code's result.
  await evaluate(`HTMLFormElement.prototype.submit = function() {};
  document.getElementById('code').form.addEventListener('submit', event => {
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
  }
} finally {
  clearTimeout(timer);
  const closed = new Promise(resolve => chrome.once('exit', resolve));
  chrome.kill('SIGTERM');
  await closed;
}

async function runUX(scenes) {
  await call('Network.enable');
  for (const scene of scenes) {
    await call('Network.clearBrowserCookies');
    const origin = new URL(scene.URL).origin;
    const cookies = [];
    if (scene.Cookie) cookies.push({name:'carlos_demo_claim_flow',value:scene.Cookie,url:origin,path:'/demo/claim',secure:true,httpOnly:true});
    if (scene.Session) cookies.push({name:'carlos_console_session',value:scene.Session,url:origin,path:'/',httpOnly:true});
    await call('Network.setCookies',{cookies});
    if (scene.Name === 'missing') await call('Network.setBlockedURLs',{urls:['*demo_claim.js*']});
    // Each scene is a fresh /demo/claim (on its own server); a scene's
    // fragment is a refused token, so the shell stays put.
    await navigate(scene.URL,[origin+'/demo/claim']);
    await until('document.readyState === "complete" && !!document.getElementById("claim")');
    assert.equal(await evaluate('document.getElementById("claim").dataset.state'),scene.State,scene.Name);
    if (scene.Name === 'motion') {
      await checkClaimMotion(call, evaluate, until, navigate, screenshots, scene.URL, scene);
      process.stdout.write('live progress: centred rings/dots/ticks, spin, flowing path, calm breathe, zero CSP violations; '+(scene.Widths ?? [390,1280]).join('/')+' '+(scene.Themes ?? ['light','dark']).join('/')+' passed\n');
      continue;
    }
    if (scene.Text) {
      await until('document.getElementById("claim-error").hidden === false');
      assert.equal(await evaluate('document.getElementById("claim-error").textContent'),scene.Text);
      assert.equal(await evaluate('!document.getElementById("claim-missing") || document.getElementById("claim-missing").hidden'),true);
      assert.equal(await evaluate('document.querySelector(".claim-ticket")'),null,'spent token disclosed a ticket');
      if (scene.Name === 'expired') {
        assert.equal(await evaluate('document.getElementById("claim-heading").textContent'),'This demo has ended');
        assert.equal(await evaluate('document.getElementById("claim-expired-next").hidden'),false);
      }
      if (scene.Name === 'kept') {
        assert.equal(await evaluate('document.getElementById("claim-heading").textContent'),'This app has already been kept');
        assert.equal(await evaluate('document.getElementById("claim-kept-next").hidden'),false);
      }
    }
    if (scene.Name === 'missing') {
      assert.equal(await evaluate('document.getElementById("claim-opening").getBoundingClientRect().height > 0'),true,'loader depends on script');
    }
    if (scene.Name === 'fast') {
      await until('document.getElementById("claim").dataset.state === "claimed"');
      await assertHeld();
      assert.equal(await evaluate('window.claimBlankFrames'),0,'blank progress frame');
      await captureClaim(call,evaluate,screenshots,'live-done',[390,1280]);
      const since = commits.length;
      await call('Page.reload');
      await committed(since,[origin+'/demo/claim']);
      await until('document.readyState === "complete" && document.getElementById("claim")?.dataset.state === "claimed"');
      assert.equal(await evaluate('document.getElementById("claim").classList.contains("is-celebrating")'),false);
      assert.equal(await evaluate('document.querySelector(".claim-command")?.open ?? false'),false);
    }
    await captureClaim(call,evaluate,screenshots,scene.Name,[390,1280]);
    if (scene.Name === 'fast') await liveMotion(scene);
    assert.equal(await evaluate(`Array.from(document.getAnimations()).some(a => a.playState === 'running' && !['claim-fade','claim-dot-breathe'].includes(a.animationName))`),false,'reduced motion travels');
    if (['email','code','one','many'].includes(scene.Name)) {
      await evaluate(`(() => {
        const form = document.querySelector('#claim form');
        if (document.getElementById('email') && !document.getElementById('code')) document.getElementById('email').value='reader@example.com';
        if (document.getElementById('code')) document.getElementById('code').value='123456';
        const radio = form.querySelector('input[type=radio]:not(:disabled)');
        if (radio) radio.click();
        HTMLFormElement.prototype.submit = function() { window.claimSubmitEnd=performance.now(); };
        window.claimSubmitStart=performance.now(); form.requestSubmit();
      })()`);
      assert.equal(await evaluate('!!document.querySelector("button.is-working[aria-busy=true]")'),true);
      assert.notEqual(await evaluate('getComputedStyle(document.querySelector("button.is-working")).color'),'rgba(0, 0, 0, 0)','working label is transparent');
      assert.equal(await evaluate('getComputedStyle(document.querySelector("button.is-working"),"::after").display'),'none','shared spinner covers the working label');
      assert.equal(await evaluate('document.querySelector("button.is-working").textContent === document.querySelector("button.is-working").dataset.working'),true);
      await new Promise(resolve=>setTimeout(resolve,500));
      assert.equal(await evaluate('window.claimSubmitEnd === undefined'),true,'button submitted before 650ms');
      await until('window.claimSubmitEnd !== undefined');
      assert(await evaluate('window.claimSubmitEnd-window.claimSubmitStart >= '+heldAtLeast));
      await captureClaim(call,evaluate,screenshots,scene.Name+'-working',[390,1280]);
    }
    await call('Network.setBlockedURLs',{urls:[]});
    process.stdout.write(scene.Name+' screenshots and CSP passed\n');
  }
}

async function liveMotion(scene) {
  for (const width of scene.Widths ?? [390,1280]) for (const theme of scene.Themes ?? ['light','dark']) for (const motion of ['no-preference','reduce']) {
    await call('Emulation.setDeviceMetricsOverride',{width,height:900,deviceScaleFactor:1,mobile:false});
    await call('Emulation.setEmulatedMedia',{features:[{name:'prefers-color-scheme',value:theme},{name:'prefers-reduced-motion',value:motion}]});
    await navigate(scene.URL+'?replay=1');
    await until('document.readyState === "complete" && document.getElementById("claim")?.dataset.state === "claiming"');
    await until('document.getElementById("claim")?.dataset.state === "claimed"');
    assert.equal(await evaluate('document.getElementById("claim").classList.contains("is-celebrating")'),true);
    if (motion === 'reduce') {
      assert.equal(await evaluate('getComputedStyle(document.querySelector(".claim-burst")).display'),'none');
      assert.equal(await evaluate(`document.getAnimations().some(a=>a.animationName==='claim-burst'||a.animationName==='claim-wipe-in')`),false);
    } else {
      assert.equal(await evaluate(`document.getAnimations().some(a=>a.animationName==='claim-burst')`),true);
    }
    await assertHeld();
    assert.equal(await evaluate('window.claimBlankFrames'),0);
    await new Promise(resolve=>setTimeout(resolve,450));
    if (screenshots) {
      const shot=await call('Page.captureScreenshot',{format:'png',captureBeyondViewport:true});
      await writeFile(screenshots+'/reveal-'+motion+'-'+theme+'-'+width+'.png',Buffer.from(shot.data,'base64'));
    }
    assert.deepEqual(await evaluate('window.claimCSPViolations'),[]);
    // The page replaced ?replay=1 with /demo/claim, so that is what reloads.
    const since = commits.length;
    await call('Page.reload');
    await committed(since,[new URL(scene.URL).origin+'/demo/claim']);
    await until('document.readyState === "complete" && document.getElementById("claim")?.dataset.state === "claimed"');
    assert.equal(await evaluate('document.getElementById("claim").classList.contains("is-celebrating")'),false);
    assert.equal(await evaluate('document.getAnimations().length'),0);
  }
}
