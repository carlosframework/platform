/*! Fiesta 2.1.0 | MPL-2.0 | https://fiesta.rastrillo.org */
(function () {
  "use strict";

  var ROOT = "[rst-shell-sidebar],[rst-shell-console],[rst-shell-topbar]";
  var INDEX = '[rst-shell-sidebar~="index"],[rst-shell-console~="index"],[rst-shell-topbar~="index"]';
  var PAGE = '[rst-shell-sidebar~="page"],[rst-shell-console~="page"],[rst-shell-topbar~="page"]';
  var BACK = "[rst-shell-back] > a[href],[rst-shell-up][href]";
  var NAV = "[rst-shell-nav] a[href]";
  var NARROW = "(max-width: 799.98px)";
  var RETURN = "rst-shell-return", WENT_BACK = "rst-shell-back", FROM = "rst-shell-from";

  function store(fn) {
    try { return fn(window.sessionStorage); } catch (e) { return null; }
  }
  function take(key) {
    return store(function (s) { var v = s.getItem(key); s.removeItem(key); return v; });
  }
  function place(href) {
    var u = new URL(href, location.href);
    return u.origin === location.origin ? u.pathname + u.search : null;
  }
  function view(sel) {
    var r = document.querySelector(ROOT);
    return !!r && r.matches(sel);
  }
  function which() { return view(INDEX) ? "index" : view(PAGE) ? "page" : null; }

  function returnFocus() {
    if (document.prerendering || !view(INDEX)) return;
    var rec = take(RETURN), links, hit = null, i, id;
    if (!matchMedia(NARROW).matches) return;
    links = document.querySelectorAll(NAV);
    for (i = 0; rec && !hit && i < links.length; i++) {
      if (place(links[i].href) === rec) hit = links[i];
    }
    if (!hit && location.hash) {
      try { id = decodeURIComponent(location.hash.slice(1)); } catch (e) { id = location.hash.slice(1); }
      hit = document.getElementById(id);
      if (hit && !hit.matches(NAV)) hit = null;
    }
    if (hit) hit.focus();
  }

  var observed = new WeakSet();
  function observeTransition(transition) {
    if (!transition || observed.has(transition)) return;
    observed.add(transition);
    ["ready", "finished", "updateCallbackDone"].forEach(function (key) {
      if (transition[key]) transition[key].catch(function (err) {
        if (!(err instanceof DOMException) ||
            ["AbortError", "InvalidStateError", "TimeoutError"].indexOf(err.name) < 0) throw err;
      });
    });
  }

  observeTransition(document.activeViewTransition);

  function reveal(e) {
    var vt = e.viewTransition, from = (take(FROM) || "").split(" "), to = which(), a = window.navigation && navigation.activation;
    observeTransition(vt);
    var back = take(WENT_BACK) === location.pathname + location.search;
    if (!back && a && a.navigationType === "traverse" && a.from && a.entry) back = a.entry.index < a.from.index;
    if (a && a.from && from[0] !== place(a.from.url)) from[1] = null;
    returnFocus();
    if (!vt) return;
    if (from[1] && to && from[1] !== to && vt.types) vt.types.add(back ? "back" : "forward");
    else vt.skipTransition();
  }
  if ("onpagereveal" in window) window.addEventListener("pagereveal", reveal);
  else window.addEventListener("pageshow", returnFocus);

  function leave(e) {
    var v = which();
    observeTransition(e.viewTransition);
    store(function (s) { if (v) s.setItem(FROM, location.pathname + location.search + " " + v); else s.removeItem(FROM); });
    if (v === "page") store(function (s) { s.setItem(RETURN, location.pathname + location.search); });
  }
  window.addEventListener("onpageswap" in window ? "pageswap" : "pagehide", leave);

  document.addEventListener("click", function (e) {
    var a = e.target.closest && e.target.closest(BACK), nav = window.navigation, cur, prev, want;
    if (!a || e.defaultPrevented || e.button !== 0 || e.ctrlKey || e.metaKey || e.shiftKey || e.altKey) return;
    want = place(a.href);
    if (want !== null) store(function (s) { s.setItem(WENT_BACK, want); });
    cur = nav && nav.currentEntry;
    if (!cur || cur.index < 1) return;
    prev = nav.entries()[cur.index - 1];
    if (want !== null && prev && !prev.sameDocument && prev.url && place(prev.url) === want) {
      e.preventDefault();
      history.back();
    }
  });

  var T = ":is([rst-shell-title],[rst-shell-brand])";
  var NAME = "[rst-shell-up]~" + T + ",[rst-shell-sidebar]:has([rst-shell-up])>[rst-shell-rail]>" + T;
  function cut(n) {
    var all = [n].concat([].slice.call(n.querySelectorAll("*"))), i;
    for (i = 0; i < all.length; i++) if (all[i].scrollWidth > all[i].clientWidth) return true;
    return false;
  }
  function fit() {
    var names = document.querySelectorAll(NAME), i, n;
    for (i = 0; i < names.length; i++) {
      n = names[i];
      n.hidden = false;
      n.hidden = matchMedia(NARROW).matches && n.getClientRects().length > 0 && cut(n);
    }
  }
  if (window.ResizeObserver) new ResizeObserver(fit).observe(document.documentElement);
  window.addEventListener("load", fit);
})();
