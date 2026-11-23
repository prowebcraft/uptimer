// Uptimer UI helpers (no dependencies).
(function () {
  "use strict";
  var csrf = (document.querySelector('meta[name="csrf-token"]') || {}).content || "";

  // Periodic refresh of a fragment: <div data-refresh="/url" data-interval="10000">
  document.querySelectorAll("[data-refresh]").forEach(function (el) {
    var url = el.getAttribute("data-refresh");
    var every = parseInt(el.getAttribute("data-interval") || "10000", 10);
    setInterval(function () {
      if (document.hidden) return;
      fetch(url, { headers: { "X-Requested-With": "fetch" }, credentials: "same-origin" })
        .then(function (r) {
          if (r.status === 401) { location.href = "/login"; return null; }
          return r.ok ? r.text() : null;
        })
        .then(function (html) { if (html !== null && html !== undefined) el.innerHTML = html; })
        .catch(function () {});
    }, every);
  });

  // Confirmation for destructive forms: <form data-confirm="Sure?">
  document.querySelectorAll("form[data-confirm]").forEach(function (f) {
    f.addEventListener("submit", function (e) {
      if (!confirm(f.getAttribute("data-confirm"))) e.preventDefault();
    });
  });

  // Background POST: <form data-fetch data-reload="ms">
  document.querySelectorAll("form[data-fetch]").forEach(function (f) {
    f.addEventListener("submit", function (e) {
      e.preventDefault();
      var btn = f.querySelector("button");
      if (btn) { btn.disabled = true; btn.textContent = "Checking…"; }
      fetch(f.action, {
        method: "POST", credentials: "same-origin",
        headers: { "X-Requested-With": "fetch", "X-CSRF-Token": csrf },
      }).finally(function () {
        setTimeout(function () { location.reload(); }, parseInt(f.getAttribute("data-reload") || "2000", 10));
      });
    });
  });

  // Monitor form: show fields relevant for the selected type.
  var type = document.getElementById("type");
  if (type) {
    var url = document.querySelector('input[name="url"]');
    var httpPh = url ? url.placeholder : "";
    var apply = function () {
      document.querySelectorAll("[data-show-for]").forEach(function (el) {
        el.hidden = el.getAttribute("data-show-for") !== type.value;
      });
      if (url) url.placeholder = type.value === "vless" ? url.getAttribute("data-vless-placeholder") : httpPh;
    };
    type.addEventListener("change", apply);
    apply();
  }
})();
