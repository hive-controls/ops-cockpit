// Applies the saved theme choice before first paint. Loaded as a blocking
// same-origin script (the CSP forbids an inline one). It reads one
// non-secret preference and nothing else.
(function () {
  try {
    var t = window.localStorage.getItem("cockpit.theme");
    if (t === "light" || t === "dark") document.documentElement.setAttribute("data-theme", t);
  } catch {
    /* storage unavailable: follow the OS */
  }
})();
