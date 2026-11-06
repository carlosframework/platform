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
  fetch("/demo/claim/intent", {
    method: "POST",
    credentials: "same-origin",
    mode: "same-origin",
    cache: "no-store",
    body: form
  }).then(response => {
    form.delete("claimToken");
    if (!response.ok) throw new Error();
    location.replace("/demo/claim");
  }).catch(() => {
    form.delete("claimToken");
    const error = document.getElementById("claim-error");
    error.textContent = document.getElementById("claim").dataset.failed;
    error.hidden = false;
    error.focus();
  });
})();
