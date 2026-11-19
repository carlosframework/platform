import assert from 'node:assert/strict';
import {writeFile} from 'node:fs/promises';

export async function captureClaim(call, evaluate, screenshots, state, widths = [390, 1280]) {
  for (const width of widths) {
    await call('Emulation.setDeviceMetricsOverride', {width, height:900, deviceScaleFactor:1, mobile:false});
    for (const theme of ['light', 'dark']) {
      await call('Emulation.setEmulatedMedia', {features:[
        {name:'prefers-color-scheme', value:theme},
        {name:'prefers-reduced-motion', value:'reduce'}
      ]});
      await new Promise(resolve => setTimeout(resolve, 150));
      const description = `${state}-${theme}-${width}`;
      assert.equal(await evaluate('document.documentElement.scrollWidth <= document.documentElement.clientWidth'), true, description+' overflows');
      const check = await evaluate(`(() => {
        const problems = [];
        for (const input of document.querySelectorAll('#email, #code')) {
          // Measure the secondary email form as well, then restore its disclosure.
          const details = input.closest('details');
          const wasOpen = details?.open;
          if (details) details.open = true;
          const rect = input.getBoundingClientRect();
          const form = input.form.getBoundingClientRect();
          const label = document.querySelector('label[for='+input.id+']').getBoundingClientRect();
          if (rect.height < 44) problems.push(input.id+' height '+rect.height);
          if (parseFloat(getComputedStyle(input).fontSize) < 16) problems.push(input.id+' font too small');
          if (Math.abs(rect.width-form.width) > 1) problems.push(input.id+' not full width');
          if (label.bottom > rect.top || Math.abs(label.left-rect.left) > 1) problems.push(input.id+' label not above');
          if (details) details.open = wasOpen;
        }
        if (innerWidth <= 640) {
          for (const button of document.querySelectorAll('#claim button[type=submit]:not(.btn-secondary)')) {
            if (Math.abs(button.getBoundingClientRect().width-button.form.getBoundingClientRect().width) > 1) problems.push('primary button not full width');
          }
        }
        const link = document.querySelector('.claim-result a');
        if (link) {
          const rect = link.getBoundingClientRect();
          if (rect.left < 0 || rect.right > innerWidth || link.scrollWidth > link.clientWidth) problems.push('result address overflows');
        }
        const footer = document.querySelector('.claim-footer');
        if (footer) {
          const links = [...footer.querySelectorAll('a')];
          if (links.length !== 2 || links[0].textContent !== 'Demo terms') problems.push('footer links missing');
          for (const link of links) {
            const rect = link.getBoundingClientRect();
            if (rect.width <= 0 || rect.left < 0 || rect.right > innerWidth || link.scrollWidth > link.clientWidth) problems.push('footer link overflows');
          }
        }
        const command = document.getElementById('claim-cli-command');
        if (command) {
          const rect = command.parentElement.getBoundingClientRect();
          if (rect.left < 0 || rect.right > innerWidth) problems.push('command overflows');
          if (getComputedStyle(command).userSelect === 'none') problems.push('command not selectable');
        }
        return problems;
      })()`);
      assert.deepEqual(check, [], description);
      assert.deepEqual(await evaluate('window.claimCSPViolations'), [], description+' CSP');
      if (screenshots) {
        const shot = await call('Page.captureScreenshot', {format:'png', captureBeyondViewport:true});
        await writeFile(`${screenshots}/${description}.png`, Buffer.from(shot.data, 'base64'));
      }
    }
  }
}

export const watchClaimCSP = `
  window.claimCSPViolations = [];
  window.claimStages = [];
  window.claimHolds = [];
  window.claimBlankFrames = 0;
  document.addEventListener('DOMContentLoaded', () => {
    const claim = document.getElementById('claim');
    const progress = document.getElementById('claim-progress');
    if (!progress) return;
    // The order of the stages shown, not their timing: an observer runs
    // some time after the page changed, later the more loaded the machine,
    // so holds timed here came up short on CI (demo_claim_browser.mjs).
    const record = () => {
      const stage = claim.dataset.state === 'claimed' ? 4 : Number(progress.dataset.stage);
      if (stage !== window.claimStages.at(-1)) window.claimStages.push(stage);
    };
    record();
    new MutationObserver(record).observe(claim,{attributes:true,subtree:true,attributeFilter:['data-stage','data-state']});
    // Each hold as the page timed it (data-stage-held, demo_claim.js): the
    // stage left, the clock reading its hold counted from, and the reading
    // as the next state showed. The page writes it once per change, at
    // least a hold apart, so each write gets its own callback.
    new MutationObserver(() => {
      const [stage, from, to] = progress.dataset.stageHeld.split(' ').map(Number);
      window.claimHolds.push({stage, from, to, held:to-from});
    }).observe(progress,{attributes:true,attributeFilter:['data-stage-held']});
    const frame = () => {
      const finished = document.getElementById('claim-finished');
      if (progress.getBoundingClientRect().height === 0 && (!finished || finished.getBoundingClientRect().height === 0)) window.claimBlankFrames++;
      if (claim.dataset.state !== 'claimed') requestAnimationFrame(frame);
    };
    requestAnimationFrame(frame);
  });
  document.addEventListener('securitypolicyviolation', event => {
    window.claimCSPViolations.push(event.violatedDirective);
  });
`;
