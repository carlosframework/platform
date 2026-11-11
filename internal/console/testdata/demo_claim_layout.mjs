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
  window.claimStageTimes = [];
  window.claimBlankFrames = 0;
  document.addEventListener('DOMContentLoaded', () => {
    const claim = document.getElementById('claim');
    const progress = document.getElementById('claim-progress');
    if (!progress) return;
    let last;
    const record = () => {
      const stage = claim.dataset.state === 'claimed' ? 4 : Number(progress.dataset.stage);
      if (stage === last) return;
      // The server-rendered stage is on screen from the first contentful
      // paint, which a cold or busy browser can reach before this event
      // fires. The page counts its 650 ms from its own paint, so timing the
      // first stage from here would short it (644.9 ms on CI, 2026-11-10).
      let time = performance.now();
      if (last === undefined) time = Math.min(time, performance.getEntriesByName('first-contentful-paint')[0]?.startTime ?? time);
      window.claimStageTimes.push({stage,time});
      last = stage;
    };
    record();
    new MutationObserver(record).observe(claim,{attributes:true,subtree:true,attributeFilter:['data-stage','data-state']});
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
