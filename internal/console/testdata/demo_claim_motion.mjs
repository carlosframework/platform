import assert from 'node:assert/strict';
import {writeFile} from 'node:fs/promises';

const wait = ms => new Promise(resolve => setTimeout(resolve, ms));
const near = (actual, expected, message) => assert(Math.abs(actual - expected) < .05, `${message}: ${actual} != ${expected}`);

// Chromium's box model includes generated content; measuring only the parent
// would miss a dot or arc orbiting outside an otherwise stationary ring.
async function indicatorBoxes(call) {
  const {root} = await call('DOM.getDocument');
  const {nodeIds} = await call('DOM.querySelectorAll', {nodeId:root.nodeId, selector:'.claim-node'});
  const box = async nodeId => {
    const {model} = await call('DOM.getBoxModel', {nodeId});
    const q = model.border;
    return {x:(q[0]+q[2]+q[4]+q[6])/4, y:(q[1]+q[3]+q[5]+q[7])/4,
      width:Math.max(q[0],q[2],q[4],q[6])-Math.min(q[0],q[2],q[4],q[6]),
      height:Math.max(q[1],q[3],q[5],q[7])-Math.min(q[1],q[3],q[5],q[7])};
  };
  const result = [];
  for (const nodeId of nodeIds) {
    const {node} = await call('DOM.describeNode', {nodeId, depth:1});
    const {nodeId:tick} = await call('DOM.querySelector', {nodeId, selector:'svg'});
    const pseudo = type => node.pseudoElements.find(p => p.pseudoType === type).nodeId;
    result.push({ring:await box(nodeId), arc:await box(pseudo('before')), dot:await box(pseudo('after')), tick:await box(tick)});
  }
  return result;
}

const motionState = `(() => {
  const current = document.querySelectorAll('.claim-steps [aria-current="step"]');
  const node = current[0]?.querySelector('.claim-node');
  const before = getComputedStyle(node, '::before');
  const after = getComputedStyle(node, '::after');
  const path = getComputedStyle(document.querySelector('.claim-track'));
  return {
    time:performance.now(), stage:document.getElementById('claim-progress').dataset.stage,
    current:[...current].map(li => li.dataset.step),
    spin:before.animationName, spinState:before.animationPlayState, transform:before.transform,
    arcWidth:before.width, arcHeight:before.height, origin:before.transformOrigin,
    arcColor:before.borderTopColor, ringColor:getComputedStyle(node).borderTopColor,
    dot:after.animationName, dotState:after.animationPlayState, duration:after.animationDuration,
    opacity:Number(after.opacity), dotTransform:after.transform,
    path:path.animationName, pathState:path.animationPlayState, position:path.backgroundPositionX,
    running:document.getAnimations().filter(a => a.playState === 'running').map(a => a.animationName)
  };
})()`;

// only.Widths and only.Themes narrow the run to some of the variants, so the
// Go side can split them across tests; absent, every variant runs. navigate
// loads a page and returns once that document has committed.
export async function checkClaimMotion(call, evaluate, until, navigate, screenshots, url, only = {}) {
  // Change the fixture's operation, then let the real status endpoint and page
  // script advance the UI. Never manufacture the state attributes in the test.
  const phase = async value => {
    const response = await fetch(new URL('/__test_claim_phase?phase='+value, url), {method:'POST'});
    assert.equal(response.status, 204);
  };
  for (const width of only.Widths ?? [390,1280]) for (const theme of only.Themes ?? ['light','dark']) for (const motion of ['no-preference','reduce']) {
    await navigate('about:blank');
    await phase('future-phase');
    await call('Emulation.setDeviceMetricsOverride', {width,height:900,deviceScaleFactor:1,mobile:false});
    await call('Emulation.setEmulatedMedia', {features:[
      {name:'prefers-color-scheme',value:theme}, {name:'prefers-reduced-motion',value:motion}
    ]});
    await navigate(url);
    await until('document.readyState === "complete" && document.getElementById("claim-progress")?.dataset.stage === "0"');
    assert.equal(await evaluate('document.querySelectorAll(".claim-steps [aria-current]").length'), 0);
    let baseline;
    for (const [stage, serverPhase, label] of [[1,'copying','copying'],[2,'verifying','starting']]) {
      await phase(serverPhase);
      await until(`document.getElementById('claim-progress').dataset.stage === '${stage}'`);
      const name = `live-${label}-${motion}-${theme}-${width}`;
      const sequence = width === 1280 && theme === 'dark';
      const count = sequence ? (motion === 'reduce' ? 4 : 8) : 3;
      const duration = sequence ? 2000 : 400;
      const samples = [];
      const start = performance.now();
      for (let frame = 0; frame < count; frame++) {
        await wait(Math.max(0, start + frame*duration/(count-1) - performance.now()));
        const state = await evaluate(motionState);
        const boxes = await indicatorBoxes(call);
        baseline ??= boxes;
        assert.equal(state.stage, String(stage), name);
        assert.deepEqual(state.current, [String(stage)], name);
        assert.equal(state.dot, 'claim-dot-breathe', name);
        assert.equal(state.dotState, 'running', name);
        assert(state.running.includes('claim-dot-breathe'), name);
        assert.equal(state.dotTransform, 'none', name+' dot must not travel');
        assert.equal(state.duration, motion === 'reduce' ? '2s' : '1.2s', name);
        assert.equal(state.arcWidth, '26px', name);
        assert.equal(state.arcHeight, '26px', name);
        assert.equal(state.origin, '13px 13px', name);
        if (motion === 'reduce') {
          assert.equal(state.spin, 'none', name);
          assert.equal(state.transform, 'none', name);
          assert.equal(state.path, 'none', name);
          assert.deepEqual(state.running, ['claim-dot-breathe'], name+' only opacity may animate');
        } else {
          assert.equal(state.spin, 'claim-spin', name);
          assert.equal(state.spinState, 'running', name);
          assert.equal(state.path, 'claim-flow', name);
          assert.equal(state.pathState, 'running', name);
          assert(state.running.includes('claim-spin') && state.running.includes('claim-flow'), name);
          assert.notEqual(state.arcColor, state.ringColor, name+' arc disappears into ring');
        }
        boxes.forEach((parts, i) => {
          for (const part of ['arc','dot','tick']) {
            near(parts[part].x, parts.ring.x, name+' '+part+' horizontal centre');
            near(parts[part].y, parts.ring.y, name+' '+part+' vertical centre');
          }
          for (const [part, size] of [['ring',26],['dot',8],['tick',16]]) {
            near(parts[part].width, size, name+' '+part+' width');
            near(parts[part].height, size, name+' '+part+' height');
            for (const key of ['x','y','width','height']) near(parts[part][key], baseline[i][part][key], name+' '+part+' moved across frames/states');
          }
        });
        samples.push({...state, boxes});
        assert.equal(await evaluate('document.documentElement.scrollWidth <= innerWidth'), true, name+' overflow');
        assert.deepEqual(await evaluate('window.claimCSPViolations'), [], name+' CSP');
        if (screenshots && (sequence || frame === 0)) {
          const shot = await call('Page.captureScreenshot', {format:'png',captureBeyondViewport:true});
          const suffix = sequence ? '-frame-'+String(frame+1).padStart(2,'0') : '';
          await writeFile(`${screenshots}/${name}${suffix}.png`, Buffer.from(shot.data,'base64'));
        }
      }
      assert(Math.max(...samples.map(s => s.opacity))-Math.min(...samples.map(s => s.opacity)) > .05, name+' dot opacity is static');
      if (motion === 'no-preference') {
        assert(new Set(samples.map(s => s.transform)).size > 1, name+' arc is static');
        assert(new Set(samples.map(s => s.position)).size > 1, name+' path is static');
        const frames = await evaluate(`document.querySelector('.claim-track').getAnimations()[0].effect.getKeyframes().map(f => [f.backgroundPositionX, f.backgroundPositionY])`);
        assert.deepEqual(frames, [['0%','0%'], ['12px','0px']], name+' dashes must travel right toward server');
      }
      if (screenshots) await writeFile(`${screenshots}/${name}.json`, JSON.stringify(samples,null,2)+'\n');
    }
    await phase('aborting');
    await until('document.getElementById("claim-progress").dataset.stage === "0" && !!document.querySelector(".is-failed")');
    assert.equal(await evaluate('document.querySelectorAll(".claim-steps [aria-current]").length'), 0);
    assert.equal(await evaluate('document.getAnimations().length'), 0, 'failure still animates');
    assert.deepEqual(await evaluate('window.claimCSPViolations'), []);
  }
}
