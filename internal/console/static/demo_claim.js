(() => {
  "use strict";
  const kept = location.pathname === "/demo/claim/kept";
  let token = location.hash.slice(1);
  if (kept) token = token.startsWith("k=") && token.length > 2 ? token.slice(2) : "invalid";
  history.replaceState(null, "", "/demo/claim");
  const claim = document.getElementById("claim");
  const minimum = 650;
  const wait = ms => new Promise(resolve => setTimeout(resolve, ms));
  const paint = () => new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve)));
  const opening = document.getElementById("claim-opening");
  const missing = document.getElementById("claim-missing");
  const heading = document.getElementById("claim-heading");

  if (token) {
    // A fragment may name a different demo from the existing cookie. Keep
    // only the exchange shell, so a refusal cannot display the previous app.
    const shell = new Set(["claim-heading", "claim-error", "claim-opening", "claim-expired-next", "claim-kept-next"]);
    for (const child of [...claim.children]) {
      if (!shell.has(child.id) && child.tagName !== "INPUT") child.remove();
    }
    heading.textContent = claim.dataset.title;
    claim.dataset.state = "missing";
    opening.hidden = false;
  }
  // One guard for the page: two forms (the code and a different address)
  // must not both go inside the working window.
  let submitted = false;
  const working = [];
  addEventListener("pageshow", event => {
    if (!event.persisted) return;
    // Back to a resumed choice's first paint: it was posted already and is
    // never posted again; read the claim's real state instead.
    if (document.querySelector("#claim-progress[data-pending]")) { location.replace("/demo/claim"); return; }
    submitted = false;
    for (const [button, label] of working) {
      button.disabled = false;
      button.classList.remove("is-working");
      button.removeAttribute("aria-busy");
      button.textContent = label;
    }
    working.length = 0;
  });
  for (const form of document.querySelectorAll("#claim form")) {
    form.addEventListener("submit", async event => {
      event.preventDefault();
      if (submitted) return;
      submitted = true;
      for (const button of form.querySelectorAll('button[type="submit"]')) {
        working.push([button, button.textContent]);
        button.disabled = true;
        button.classList.add("is-working");
        button.setAttribute("aria-busy", "true");
        button.textContent = button.dataset.working;
      }
      await paint();
      await wait(minimum);
      HTMLFormElement.prototype.submit.call(form);
    });
  }
  const bindCopies = root => {
    for (const copy of root.querySelectorAll("[data-copy-target]")) {
      const command = document.getElementById(copy.dataset.copyTarget);
      if (!command || typeof navigator.clipboard?.writeText !== "function") continue;
      copy.hidden = false;
      let reset;
      copy.addEventListener("click", async () => {
        try {
          await navigator.clipboard.writeText(command.textContent);
          copy.textContent = copy.dataset.copied;
          clearTimeout(reset);
          reset = setTimeout(() => { copy.textContent = copy.dataset.copy; }, 2000);
        } catch (_) { copy.hidden = true; }
      });
    }
  };
  bindCopies(document);
  const choice = document.querySelector('form[action="/demo/claim/select"]');
  if (choice) {
    const radios = choice.querySelectorAll('input[type="radio"]:not(:disabled)');
    const button = choice.querySelector('button[type="submit"]');
    const update = () => {
      if (button.classList.contains("is-working")) return;
      const selected = choice.querySelector('input[type="radio"]:checked:not(:disabled)');
      button.disabled = !selected;
      button.textContent = selected ? selected.dataset.button : button.dataset.neutral;
    };
    if (radios.length) { choice.addEventListener("change", update); update(); }
    // The filter only hides rows: a checked radio stays checked out of view,
    // and the search field has no name, so it is never posted.
    const search = document.getElementById("claim-search");
    if (search) {
      const rows = [...choice.querySelectorAll("#claim-accounts .claim-card")];
      const empty = document.getElementById("claim-search-empty");
      search.parentElement.hidden = false;
      search.addEventListener("keydown", event => { if (event.key === "Enter") event.preventDefault(); });
      search.addEventListener("input", () => {
        const query = search.value.trim().toLocaleLowerCase();
        let shown = 0;
        for (const row of rows) {
          const name = row.querySelector(".claim-row-name").textContent.toLocaleLowerCase();
          row.hidden = query !== "" && !name.includes(query);
          if (!row.hidden) shown++;
        }
        empty.hidden = shown > 0;
      });
    }
  }
  const clock = claim.querySelector("time[datetime]");
  if (clock) {
    const expiry = Date.parse(clock.dateTime);
    const visible = clock.querySelector("[aria-hidden]");
    const accessible = clock.querySelector(".claim-sr-only");
    const unit = (n, name) => `${n} ${name}${n === 1 ? "" : "s"}`;
    const tick = () => {
      if (claim.dataset.state === "claimed") return;
      const remaining = expiry - Date.now();
      if (!Number.isFinite(remaining)) return;
      const seconds = Math.max(0, Math.floor(remaining / 1000));
      const h = Math.floor(seconds / 3600), m = Math.floor(seconds / 60) % 60, s = seconds % 60;
      let words, spoken;
      if (seconds <= 0) {
        words = spoken = "Expired";
      } else if (seconds >= 3600) {
        words = `${h} h ${m} m left`;
        spoken = `${unit(h, "hour")} ${unit(m, "minute")} left`;
      } else if (seconds >= 300) {
        words = `${m} min left`;
        spoken = `${unit(m, "minute")} left`;
      } else if (seconds >= 60) {
        words = `${m} min ${s} s left`;
        spoken = `${unit(m, "minute")} ${unit(s, "second")} left`;
      } else {
        words = `${s} s left`;
        spoken = `${unit(s, "second")} left`;
      }
      visible.textContent = words;
      accessible.textContent = spoken;
      if (seconds <= 0) return;
      // Floor changes just after the remaining minute/second boundary.
      // Recalculate from the deadline after throttled or delayed callbacks.
      const interval = seconds >= 300 ? 60000 : 1000;
      setTimeout(tick, remaining % interval + 1);
    };
    tick();
  }
  const progress = document.getElementById("claim-progress");
  if (progress && !token) {
    const status = document.getElementById("claim-status");
    const reload = document.getElementById("claim-reload");
    const labels = [progress.dataset.neutral, progress.dataset.copying, progress.dataset.starting, progress.dataset.done];
    let stage = Number(progress.dataset.stage), since = performance.now(), failures = 0;
    const setStatus = text => { if (status.textContent !== text) status.textContent = text; };
    const hold = async () => { await wait(Math.max(0, minimum - (performance.now() - since))); };
    // Records the stage being left, the clock reading its hold counted from
    // and now, the moment the next state shows. Only the browser tests read
    // it: they check the hold on the page's own clock.
    const held = () => { progress.dataset.stageHeld = `${stage} ${since} ${performance.now()}`; };

    // Reassurance while the server works. The bar is honest: each stage owns
    // a band ending at the next stage's mark, and within it the bar eases
    // toward that mark over the stage's usual time without reaching it. It
    // never moves back. The server's stage is the only thing that crosses a mark.
    const opened = performance.now();
    const fill = progress.querySelector(".claim-bar i");
    const elapsed = document.getElementById("claim-elapsed");
    const stuck = document.getElementById("claim-stuck");
    const calm = matchMedia("(prefers-reduced-motion: reduce)");
    const marks = [0, 0.1, 0.55, 1];
    const pace = [5000, 15000, 30000];
    let entered = opened, shown = marks[Math.min(stage, 3)], rotation = 0, claimingPolls = 0, timers = [];
    // Stuck: the server undoes an unfinished claim at its deadline (5 minutes
    // after the account was chosen) and then reports "stopping". A claim
    // that, on two polls, still reports progress 90 s after that deadline is
    // stuck. With no deadline to read, 6.5 minutes without a stage change is
    // (the 5-minute deadline plus the same 90 s).
    const deadline = progress.dataset.deadlineIn === undefined ? NaN : opened + Number(progress.dataset.deadlineIn) * 1000;
    // Committed: past the irreversible commit nothing is undone and the
    // deadline no longer applies; the server finishes on its own retries,
    // which back off up to minutes apart. Two minutes after the commit the
    // page says so (the app is theirs, still finishing), never "undone".
    const finishing = document.getElementById("claim-finishing");
    const committedFor = progress.dataset.committedFor;
    let committedAt = committedFor === undefined ? NaN : opened - Number(committedFor) * 1000;
    const committed = () => Number.isFinite(committedAt);
    const isStuck = () => {
      if (committed()) return false;
      return Number.isFinite(deadline)
        ? claimingPolls >= 2 && performance.now() > deadline + 90000
        : performance.now() - entered > 390000;
    };
    const isSlowFinish = () => committed() && claimingPolls >= 2 && performance.now() - committedAt > 120000;
    const draw = () => {
      if (fill) {
        let value = 1;
        if (committed() && stage === 2) {
          // Verified and committed: only the last steps remain.
          value = 0.9 + 0.1 * 0.97 * (1 - Math.exp(-(performance.now() - Math.max(committedAt, entered)) / 10000));
        } else if (stage < 3) {
          const from = marks[stage], to = marks[stage + 1];
          value = from + (to - from) * 0.97 * (1 - Math.exp(-(performance.now() - entered) / pace[stage]));
        }
        shown = Math.max(shown, value);
        fill.style.transform = `scaleX(${Math.max(shown, 0.03)})`;
        fill.parentElement.setAttribute("aria-valuenow", String(Math.round(shown * 100)));
      }
      const seconds = Math.floor((performance.now() - opened) / 1000);
      if (elapsed && seconds >= 30) {
        elapsed.textContent = elapsed.dataset.template.replace("{elapsed}", seconds >= 60 ? `${Math.floor(seconds / 60)} min ${seconds % 60} s` : `${seconds} s`);
        elapsed.hidden = false;
      }
    };
    const restoreDetails = () => {
      rotation = 0;
      for (const detail of progress.querySelectorAll(".claim-step-detail[data-original]")) {
        detail.textContent = detail.dataset.original;
        detail.classList.remove("is-swapping");
      }
    };
    const rotate = () => {
      const step = progress.querySelector('[aria-current="step"][data-hints]');
      const detail = step?.querySelector(".claim-step-detail");
      // Once stuck, the page stops saying it is still working; once
      // committed, the starting hints (placing, checking) are already done.
      if (!detail || progress.dataset.stuck !== undefined || committed()) return;
      if (detail.dataset.original === undefined) detail.dataset.original = detail.textContent;
      const lines = [detail.dataset.original, ...step.dataset.hints.split("\n").filter(Boolean)];
      rotation = (rotation + 1) % lines.length;
      const swap = () => { detail.textContent = lines[rotation]; detail.classList.remove("is-swapping"); };
      if (calm.matches) swap();
      else { detail.classList.add("is-swapping"); setTimeout(swap, 200); }
    };
    // Stop the reassurance when the claim ends either way.
    const settle = () => {
      for (const timer of timers) clearInterval(timer);
      timers = [];
      restoreDetails();
      stuck.hidden = true;
      finishing.hidden = true;
      delete progress.dataset.stuck;
    };
    draw();
    timers.push(setInterval(draw, 500), setInterval(rotate, 4500));

    const setStage = async n => {
      held();
      stage = n;
      entered = performance.now();
      shown = Math.max(shown, marks[Math.min(n, 3)]);
      restoreDetails();
      draw();
      progress.dataset.stage = String(n);
      for (const step of progress.querySelectorAll("[data-step]")) {
        const k = Number(step.dataset.step);
        step.classList.toggle("is-done", k < n);
        if (k === n) step.setAttribute("aria-current", "step");
        else step.removeAttribute("aria-current");
      }
      status.classList.toggle("claim-sr-only", n > 0);
      setStatus(labels[n]);
      await paint();
      since = performance.now();
    };
    const advance = async target => {
      // A successful later phase proves these preceding phases completed.
      // Never advance beyond the server's last reported stage.
      while (stage < target) { await hold(); await setStage(stage + 1); }
    };
    const finish = async result => {
      const response = await fetch("/demo/claim", {credentials:"same-origin", mode:"same-origin", cache:"no-store", signal:AbortSignal.timeout(10000)});
      if (!response.ok) throw new Error();
      const page = new DOMParser().parseFromString(await response.text(), "text/html");
      if (page.getElementById("claim")?.dataset.state !== "claimed") throw new Error();
      const next = page.querySelector(".claim-next");
      const previous = claim.querySelector(".claim-next");
      if (next) {
        if (previous) previous.replaceWith(next);
        else document.getElementById("claim-finished").append(next);
        bindCopies(next);
      } else previous?.remove();
      const url = new URL(result.url);
      if (url.protocol !== "https:" || url.username || url.password) throw new Error();
      const finished = document.getElementById("claim-finished");
      // The fresh page carries the console link, which only it can name.
      const actions = page.querySelector(".claim-result");
      if (actions) claim.querySelector(".claim-result")?.replaceWith(document.importNode(actions, true));
      for (const link of claim.querySelectorAll(".claim-open")) link.href = url.href;
      for (const text of claim.querySelectorAll(".claim-open-address")) text.textContent = url.origin;
      const address = claim.querySelector(".claim-address .claim-new");
      if (address) address.textContent = url.host;
      held();
      settle();
      heading.textContent = claim.dataset.completeHeading;
      claim.dataset.state = "claimed";
      claim.querySelector(".claim-ticket")?.classList.add("is-settled");
      claim.classList.add("is-celebrating");
      finished.hidden = false;
      progress.hidden = true;
      setTimeout(() => claim.classList.remove("is-celebrating"), 1500);
    };
    if (reload) reload.hidden = true;
    const poll = async () => {
      try {
        const response = await fetch("/demo/claim/status", {
          credentials: "same-origin", mode: "same-origin", cache: "no-store",
          signal: AbortSignal.timeout(10000)
        });
        if (!response.ok) throw new Error();
        const result = await response.json();
        if (!((result.state === "claiming" && [0, 1, 2].includes(result.step)) ||
              (["stopping", "aborted"].includes(result.state) && result.step === 0) ||
              (result.state === "claimed" && result.step === 3)) ||
            (result.committed !== undefined && typeof result.committed !== "boolean")) throw new Error();
        if (result.state === "stopping" || result.state === "aborted") {
          await hold();
          held();
          settle();
          progress.querySelector(".claim-bar")?.remove();
          elapsed?.remove();
          const failed = progress.querySelector('[aria-current="step"]');
          if (failed) { failed.classList.add("is-failed"); failed.removeAttribute("aria-current"); }
          progress.dataset.stage = "0";
          status.classList.remove("claim-sr-only");
          setStatus(result.state === "stopping" ? progress.dataset.stopping : progress.dataset.aborted);
          heading.textContent = progress.dataset.failureHeading;
          if (result.state === "aborted") return;
        } else {
          await advance(result.step);
          if (result.state === "claimed") { await hold(); await finish(result); return; }
          claimingPolls++;
          // The commit is the one-way boundary: from here the rollback
          // promise is false, so its stuck box goes for good.
          if (result.committed === true && !committed()) {
            committedAt = performance.now();
            stuck.hidden = true;
            delete progress.dataset.stuck;
            restoreDetails();
          }
          if (isStuck() && stuck.hidden) { stuck.hidden = false; progress.dataset.stuck = ""; restoreDetails(); }
          if (isSlowFinish()) finishing.hidden = false;
        }
        failures = 0;
      } catch (_) {
        if (++failures >= 3) {
          settle();
          status.classList.remove("claim-sr-only");
          setStatus(progress.dataset.pollFailed);
          reload.hidden = false;
          return;
        }
      }
      // Once stuck, keep checking, more slowly: a late finish still lands.
      setTimeout(poll, stuck.hidden && finishing.hidden ? 3000 : 10000);
    };
    // The initial stage is already painted by the server. A selection still
    // to be posted has no operation to poll yet: the form below posts it.
    if (progress.dataset.pending === undefined) paint().then(() => { since = performance.now(); setTimeout(poll, minimum); });
  }
  if (!token) {
    if (claim.dataset.reveal === "true" && claim.dataset.state === "claimed") {
      claim.removeAttribute("data-reveal");
      paint().then(() => {
        claim.classList.add("is-celebrating");
        setTimeout(() => claim.classList.remove("is-celebrating"), 1500);
      });
    }
    if (opening) opening.hidden = true;
    if (missing) missing.hidden = false;
    // A resumed selection: the server painted the progress view first, so
    // post the chosen account straight away. It goes through the page's one
    // submit guard like a manual choice.
    const selection = document.querySelector("form[data-auto-submit]");
    if (selection) {
      selection.removeAttribute("data-auto-submit");
      selection.requestSubmit();
    }
    return;
  }
  const form = new URLSearchParams({
    [kept ? "keptToken" : "claimToken"]: token,
    nonce: document.querySelector('input[name="nonce"]').value,
    csrf: document.querySelector('input[name="csrf"]').value
  });
  token = "";
  const showError = reason => {
    const copy = claim.dataset;
    const messages = new Map([
      ["expired", copy.expired], ["kept", copy.kept],
      ["taken-down", copy.takenDown], ["invalid", copy.invalid]
    ]);
    if (opening) opening.hidden = true;
    if (missing) missing.hidden = true;
    if (reason === "expired") {
      heading.textContent = copy.expiredHeading;
      document.getElementById("claim-expired-next").hidden = false;
    } else if (reason === "kept") {
      heading.textContent = copy.keptHeading;
      document.getElementById("claim-kept-next").hidden = false;
    }
    const error = document.getElementById("claim-error");
    error.textContent = messages.get(reason) || copy.failed;
    error.hidden = false;
    // The heading takes focus (tabindex=-1); the message is announced by its
    // alert role, and plain text never shows a focus ring.
    heading.focus();
  };
  const visible = paint().then(() => wait(minimum));
  fetch(kept ? "/demo/claim/kept" : "/demo/claim/intent", {
    method: "POST", credentials: "same-origin", mode: "same-origin", cache: "no-store",
    // Fetch must not render the result offscreen and spend its reveal marker.
    redirect: kept ? "manual" : "follow", body: form
  }).then(async response => {
    form.delete(kept ? "keptToken" : "claimToken");
    await visible;
    if (kept && response.type === "opaqueredirect") { location.replace("/demo/claim"); return; }
    if (!response.ok) {
      const result = await response.json();
      showError(result && typeof result === "object" ? result.reason : undefined);
      return;
    }
    location.replace("/demo/claim");
  }).catch(async () => {
    form.delete(kept ? "keptToken" : "claimToken");
    await visible;
    showError();
  });
})();
