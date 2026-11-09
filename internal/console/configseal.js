// Seals a secret in the browser with the app's public key, so its plaintext
// never reaches the console. The envelope is byte for byte what
// internal/appconfig/crypto.go writes and opens:
//
//   v1: base64(ephPub(65) || nonce(12) || ciphertext || tag(16))
//   v2: base64("CSB2" || ephPub(65) || nonce(12) || ciphertext || tag(16))
//
// ECDH P-256 with a fresh ephemeral key, shared secret = the X coordinate,
// HKDF-SHA256 (empty salt, info carlos-secrets-v1 or carlos-secrets-v2),
// AES-256-GCM. v2 authenticates the account and app as associated data:
// each of "CSB2", account, app as a 4-byte big-endian length then its bytes.
//
// Plain script, no modules: the settings page inlines it (customer pages load
// no /static assets). The page renders the secret controls disabled; this
// script enables them, so without it no secret plaintext can be typed or sent.
(function () {
  "use strict";

  var MSG = {
    chars: "A value can't contain a backslash, a quote, a line break or a NUL character.",
    empty: "A secret can't be empty.",
    seal: "The browser couldn't seal this value, so it was not sent.",
    changed: "The form changed while sealing, so nothing was sent. Check the form and save again."
  };

  // The same rule as appconfig.ValidVarValue, plus the empty-secret rule
  // the CLI and the console door apply. Returns the refusal or null.
  function validValue(s, secret) {
    if (/[\n\u0000\\'"]/.test(s)) return MSG.chars;
    if (secret && s === "") return MSG.empty;
    return null;
  }

  var SECRET_NAME = ["KEY", "TOKEN", "SECRET", "PASSWORD", "PASS", "PRIVATE", "DSN"];
  var SECRET_VALUE = ["sk_", "pk_live_", "ghp_", "github_pat_", "xox", "AKIA", "-----BEGIN"];

  // A hint only: ticks the Secret box for a value that looks like a
  // credential. The person can untick it.
  function looksSecret(name, value) {
    var n = String(name || "").toUpperCase(), v = String(value || ""), i;
    for (i = 0; i < SECRET_NAME.length; i++) if (n.indexOf(SECRET_NAME[i]) >= 0) return true;
    for (i = 0; i < SECRET_VALUE.length; i++) if (v.indexOf(SECRET_VALUE[i]) === 0) return true;
    return /^[A-Za-z0-9+\/=_-]{32,}$/.test(v);
  }

  var utf8 = new TextEncoder();

  function fromB64(s) {
    var bin = atob(s), out = new Uint8Array(bin.length);
    for (var i = 0; i < bin.length; i++) out[i] = bin.charCodeAt(i);
    return out;
  }

  function toB64(bytes) {
    var bin = "";
    for (var i = 0; i < bytes.length; i += 0x8000) {
      bin += String.fromCharCode.apply(null, bytes.subarray(i, i + 0x8000));
    }
    return btoa(bin);
  }

  function concat(parts) {
    var n = 0, i;
    for (i = 0; i < parts.length; i++) n += parts[i].length;
    var out = new Uint8Array(n), at = 0;
    for (i = 0; i < parts.length; i++) { out.set(parts[i], at); at += parts[i].length; }
    return out;
  }

  // Binding.aad in crypto.go.
  function aad(account, app) {
    var parts = [];
    ["CSB2", account, app].forEach(function (f) {
      var b = utf8.encode(f), len = new Uint8Array(4);
      new DataView(len.buffer).setUint32(0, b.length, false);
      parts.push(len, b);
    });
    return concat(parts);
  }

  async function seal(pubB64, version, account, app, plaintext) {
    var subtle = globalThis.crypto && globalThis.crypto.subtle;
    if (!subtle) throw new Error("WebCrypto is not available");
    if (version !== "1" && version !== "2") throw new Error("unknown seal version " + version);
    if (version === "2" && (!account || !app)) throw new Error("v2 sealing needs an account and an app");
    var raw = fromB64(String(pubB64).trim());
    if (raw.length !== 65 || raw[0] !== 4) throw new Error("not an uncompressed P-256 public key");
    var curve = {name: "ECDH", namedCurve: "P-256"};
    var pub = await subtle.importKey("raw", raw, curve, false, []);
    var eph = await subtle.generateKey(curve, false, ["deriveBits"]);
    var shared = await subtle.deriveBits({name: "ECDH", public: pub}, eph.privateKey, 256);
    var ikm = await subtle.importKey("raw", shared, "HKDF", false, ["deriveKey"]);
    var key = await subtle.deriveKey(
      {name: "HKDF", hash: "SHA-256", salt: new Uint8Array(0), info: utf8.encode(version === "2" ? "carlos-secrets-v2" : "carlos-secrets-v1")},
      ikm, {name: "AES-GCM", length: 256}, false, ["encrypt"]);
    var nonce = globalThis.crypto.getRandomValues(new Uint8Array(12));
    var params = {name: "AES-GCM", iv: nonce, tagLength: 128};
    if (version === "2") params.additionalData = aad(account, app);
    var sealed = new Uint8Array(await subtle.encrypt(params, key, utf8.encode(plaintext)));
    var ephPub = new Uint8Array(await subtle.exportKey("raw", eph.publicKey));
    var parts = version === "2" ? [utf8.encode("CSB2")] : [];
    parts.push(ephPub, nonce, sealed);
    return toB64(concat(parts));
  }

  globalThis.carlosConfigSeal = {validValue: validValue, seal: seal, looksSecret: looksSecret};

  if (typeof document === "undefined") return;

  // The page may word the refusals itself (data-msg-chars, -empty, -seal,
  // -changed on the form); these defaults stand in otherwise.
  function say(form, kind) {
    var d = form.dataset;
    var own = {chars: d.msgChars, empty: d.msgEmpty, seal: d.msgSeal, changed: d.msgChanged}[kind];
    return own || MSG[kind];
  }

  function errorFor(form, input) {
    var el = input.id && form.querySelector('[data-seal-error="' + input.id + '"]');
    return el || (input.parentElement && input.parentElement.querySelector("[data-seal-error]"));
  }

  function show(form, input, text) {
    var el = errorFor(form, input);
    if (el) { el.textContent = text; el.hidden = !text; }
  }

  // The plaintext inputs this submit must seal: every enabled
  // [data-secret-input] still carrying a name, and the value input a
  // ticked [data-secret-toggle] points at (data-secret-for=<id>). A
  // [data-secret-optional] input (an existing secret's Replace field) left
  // empty means "keep the secret as it is", not an empty secret.
  function secretInputs(form) {
    var out = [];
    form.querySelectorAll("[data-secret-input]").forEach(function (el) {
      if (!el.disabled && el.name) out.push({input: el, required: !el.hasAttribute("data-secret-optional")});
    });
    form.querySelectorAll("[data-secret-toggle]").forEach(function (box) {
      var el = box.checked && box.dataset.secretFor && document.getElementById(box.dataset.secretFor);
      if (!el || el.disabled || !el.name) return;
      var nameEl = box.dataset.nameFrom && document.getElementById(box.dataset.nameFrom);
      // An untouched add row (no name, no value) is not a secret being set.
      out.push({input: el, required: !!(nameEl && nameEl.value) || el.value !== ""});
    });
    return out;
  }

  // Whether any control the page marks secret would post plaintext now.
  function plaintextLeft(form) {
    return secretInputs(form).some(function (t) { return t.input.value !== ""; });
  }

  // Every control's state, to prove nothing moved while sealing. The
  // envelope fields are ours to write, so they are left out.
  function snapshot(form) {
    var out = [];
    Array.prototype.forEach.call(form.elements, function (el) {
      if (el.hasAttribute && el.hasAttribute("data-envelope-for")) return;
      out.push([el, el.name, el.value, !!el.checked, !!el.disabled]);
    });
    return out;
  }

  function unchanged(form, snap) {
    var now = snapshot(form);
    if (now.length !== snap.length) return false;
    for (var i = 0; i < snap.length; i++) {
      for (var k = 0; k < 5; k++) if (now[i][k] !== snap[i][k]) return false;
    }
    return true;
  }

  // Never let plaintext travel: blank it and drop its name.
  function strip(input) {
    input.value = "";
    input.removeAttribute("name");
  }

  // Edits are frozen while a submit seals: the form is inert, so a click or
  // keystroke cannot change what was validated. The snapshot check catches
  // anything that gets through anyway (a script, a browser without inert).
  function freeze(form) { form.dataset.sealBusy = "1"; form.inert = true; }
  function thaw(form) { delete form.dataset.sealBusy; form.inert = false; }

  function refuse(form, targets, kind) {
    targets.forEach(function (t) { show(form, t.input, say(form, kind)); });
  }

  // Submits again once the cancelled submit event has finished dispatching:
  // a browser ignores requestSubmit while that form's submit event is still
  // firing. The pass-through flag lives only for the synchronous dispatch
  // requestSubmit starts.
  function resubmit(form, submitter, targets) {
    setTimeout(function () {
      thaw(form);
      if (plaintextLeft(form)) { refuse(form, targets, "changed"); return; }
      if (form.requestSubmit) {
        form.dataset.sealed = "1";
        try {
          form.requestSubmit(submitter && submitter.form === form ? submitter : undefined);
        } finally {
          delete form.dataset.sealed;
        }
        return;
      }
      if (submitter && submitter.name) {
        var h = document.createElement("input");
        h.type = "hidden"; h.name = submitter.name; h.value = submitter.value;
        form.appendChild(h);
      }
      form.submit();
    }, 0);
  }

  async function onSubmit(form, ev) {
    if (form.dataset.sealed === "1") {
      // Our own resubmit: let it through only if no plaintext would go.
      if (plaintextLeft(form)) ev.preventDefault();
      return;
    }
    if (form.dataset.sealBusy === "1") { ev.preventDefault(); return; }
    var targets = secretInputs(form);
    if (!targets.length) return;
    ev.preventDefault();
    var submitter = ev.submitter;
    freeze(form);
    // A control that saves nothing (Remove, Discard) marks itself
    // data-seal-skip: no check, and the plaintext stays behind.
    if (submitter && submitter.hasAttribute("data-seal-skip")) {
      targets.forEach(function (t) { strip(t.input); });
      resubmit(form, submitter, targets);
      return;
    }
    // One transaction: these values are what is validated and what is
    // sealed, and the form must still match this snapshot at the end.
    var snap = snapshot(form);
    var values = targets.map(function (t) { return t.input.value; });
    var bad = false;
    targets.forEach(function (t, i) {
      var v = values[i], msg = null;
      if (v === "" && t.required) msg = say(form, "empty");
      else if (v !== "" && validValue(v, true)) msg = say(form, "chars");
      show(form, t.input, msg || "");
      if (msg) bad = true;
    });
    if (bad) { thaw(form); return; }
    var envelopes = [];
    try {
      var d = form.dataset;
      for (var i = 0; i < targets.length; i++) {
        if (values[i] === "") continue;
        var hidden = form.querySelector('[data-envelope-for="' + targets[i].input.id + '"]');
        if (!hidden) throw new Error("no envelope field for " + targets[i].input.id);
        envelopes.push([hidden, await seal(d.sealPub, d.sealVersion, d.account, d.app, values[i])]);
      }
    } catch (e) {
      thaw(form);
      refuse(form, targets, "seal");
      return;
    }
    if (!unchanged(form, snap)) {
      thaw(form);
      refuse(form, targets, "changed");
      return;
    }
    envelopes.forEach(function (e) { e[0].value = e[1]; });
    targets.forEach(function (t) { strip(t.input); });
    if (plaintextLeft(form)) { thaw(form); refuse(form, targets, "changed"); return; }
    resubmit(form, submitter, targets);
  }

  function wire(form) {
    form.addEventListener("submit", function (ev) { onSubmit(form, ev); });
    form.querySelectorAll("[data-secret-toggle]").forEach(function (box) {
      var valueEl = box.dataset.secretFor && document.getElementById(box.dataset.secretFor);
      var nameEl = box.dataset.nameFrom && document.getElementById(box.dataset.nameFrom);
      var chosen = false;
      box.addEventListener("change", function () { chosen = true; });
      function hint() {
        if (!chosen && !box.checked && looksSecret(nameEl ? nameEl.value : "", valueEl ? valueEl.value : "")) box.checked = true;
      }
      if (valueEl) valueEl.addEventListener("input", hint);
      if (nameEl) nameEl.addEventListener("input", hint);
    });
  }

  function init() {
    document.querySelectorAll("[data-secret-input], [data-secret-toggle]").forEach(function (el) { el.disabled = false; });
    document.querySelectorAll("form[data-seal-pub]").forEach(wire);
  }

  if (document.readyState === "loading") document.addEventListener("DOMContentLoaded", init);
  else init();
})();
