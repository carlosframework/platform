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
    const setStage = async n => {
      stage = n;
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
      for (const link of claim.querySelectorAll("a.claim-new, .claim-open")) link.href = url.href;
      const address = claim.querySelector(".claim-address .claim-new");
      if (address) address.textContent = url.host;
      claim.querySelector(".claim-result-address").textContent = url.href;
      heading.textContent = claim.dataset.completeHeading;
      claim.dataset.state = "claimed";
      claim.querySelector(".claim-ticket")?.classList.add("is-settled");
      claim.classList.add("is-celebrating");
      finished.hidden = false;
      progress.hidden = true;
      setTimeout(() => claim.classList.remove("is-celebrating"), 1500);
    };
    reload.hidden = true;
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
              (result.state === "claimed" && result.step === 3))) throw new Error();
        if (result.state === "stopping" || result.state === "aborted") {
          await hold();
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
        }
        failures = 0;
      } catch (_) {
        if (++failures >= 3) {
          status.classList.remove("claim-sr-only");
          setStatus(progress.dataset.pollFailed);
          reload.hidden = false;
          return;
        }
      }
      setTimeout(poll, 3000);
    };
    // The initial stage is already painted by the server.
    paint().then(() => { since = performance.now(); setTimeout(poll, minimum); });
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
    const selection = document.querySelector("form[data-auto-submit]");
    if (selection) {
      selection.removeAttribute("data-auto-submit");
      const status = document.getElementById("claim-resuming");
      try {
        if (selection.checkValidity()) { status.hidden = false; selection.requestSubmit(); }
      } catch (_) { status.hidden = true; }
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
