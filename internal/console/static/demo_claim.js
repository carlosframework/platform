(() => {
  "use strict";
  let token = location.hash.slice(1);
  history.replaceState(null, "", "/demo/claim");
  for (const form of document.querySelectorAll("form")) {
    form.addEventListener("submit", () => {
      for (const button of form.querySelectorAll('button[type="submit"]')) {
        button.disabled = true;
      }
    });
  }
  const copy = document.getElementById("claim-copy");
  const command = document.getElementById("claim-cli-command");
  if (copy && command && typeof navigator.clipboard?.writeText === "function") {
    copy.hidden = false;
    let reset;
    copy.addEventListener("click", async () => {
      try {
        await navigator.clipboard.writeText(command.textContent);
        copy.textContent = copy.dataset.copied;
        clearTimeout(reset);
        reset = setTimeout(() => { copy.textContent = copy.dataset.copy; }, 2000);
      } catch (_) {
        copy.hidden = true;
      }
    });
  }
  const choice = document.querySelector('form[action="/demo/claim/select"]');
  if (choice) {
    const radios = choice.querySelectorAll('input[type="radio"]:not(:disabled)');
    const button = choice.querySelector('button[type="submit"]');
    let submitted = false;
    choice.addEventListener("submit", () => { submitted = true; });
    const update = () => {
      if (submitted) return;
      const selected = choice.querySelector('input[type="radio"]:checked:not(:disabled)');
      button.disabled = !selected;
      button.textContent = selected ? selected.dataset.button : button.dataset.neutral;
    };
    if (radios.length) {
      choice.addEventListener("change", update);
      update();
    }
  }
  const progress = document.getElementById("claim-progress");
  if (progress && !token) {
    const status = document.getElementById("claim-status");
    const reload = document.getElementById("claim-reload");
    const labels = [progress.dataset.neutral, progress.dataset.copying, progress.dataset.starting, progress.dataset.done];
    const setStatus = text => {
      if (status.textContent !== text) status.textContent = text;
    };
    let failures = 0;
    reload.hidden = true;
    const poll = async () => {
      try {
        const response = await fetch("/demo/claim/status", {
          credentials: "same-origin", mode: "same-origin", cache: "no-store",
          signal: AbortSignal.timeout(10000)
        });
        if (!response.ok) throw new Error();
        const result = await response.json();
        if (result.state === "aborted" && result.step === 0) {
          for (const step of progress.querySelectorAll("[data-step]")) step.removeAttribute("aria-current");
          status.classList.remove("claim-sr-only");
          setStatus(progress.dataset.aborted);
          return;
        }
        if (!((result.state === "claiming" && [0, 1, 2].includes(result.step)) ||
              (result.state === "stopping" && result.step === 0) ||
              (result.state === "claimed" && result.step === 3))) throw new Error();
        for (const step of progress.querySelectorAll("[data-step]")) {
          if (Number(step.dataset.step) === result.step) step.setAttribute("aria-current", "step");
          else step.removeAttribute("aria-current");
        }
        status.classList.toggle("claim-sr-only", result.step > 0);
        setStatus(result.state === "stopping" ? progress.dataset.stopping : labels[result.step]);
        if (result.state === "claimed") {
          location.replace("/demo/claim");
          return;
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
    setTimeout(poll, 3000);
  }
  if (!token) {
    const selection = document.querySelector("form[data-auto-submit]");
    if (selection) {
      selection.removeAttribute("data-auto-submit");
      const status = document.getElementById("claim-resuming");
      try {
        if (selection.checkValidity()) {
          status.hidden = false;
          selection.requestSubmit();
        }
      } catch (_) {
        status.hidden = true;
      }
    }
    return;
  }
  const form = new URLSearchParams({
    claimToken: token,
    nonce: document.querySelector('input[name="nonce"]').value,
    csrf: document.querySelector('input[name="csrf"]').value
  });
  token = "";
  const showError = reason => {
    const copy = document.getElementById("claim").dataset;
    const messages = new Map([
      ["expired", copy.expired], ["kept", copy.kept],
      ["taken-down", copy.takenDown], ["invalid", copy.invalid]
    ]);
    const error = document.getElementById("claim-error");
    error.textContent = messages.get(reason) || copy.failed;
    error.hidden = false;
    error.focus();
  };
  fetch("/demo/claim/intent", {
    method: "POST",
    credentials: "same-origin",
    mode: "same-origin",
    cache: "no-store",
    body: form
  }).then(async response => {
    form.delete("claimToken");
    if (!response.ok) {
      const result = await response.json();
      showError(result && typeof result === "object" ? result.reason : undefined);
      return;
    }
    location.replace("/demo/claim");
  }).catch(() => {
    form.delete("claimToken");
    showError();
  });
})();
