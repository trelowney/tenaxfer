/* UI language. Source strings are English; other languages map English → translation.
   t("Copied {0} files", n) – {0}, {1}… are replaced by the arguments. */
let LANG = "en";
const I18N = { cs: {} }; // filled by i18n-cs.js

function t(s, ...a) {
  const tr = (I18N[LANG] && I18N[LANG][s]) || s;
  return a.length ? tr.replace(/\{(\d+)\}/g, (m, i) => (a[i] ?? m)) : tr;
}

// Static HTML (index.html) is written in English; translate its text nodes and attributes.
function translateDOM(root) {
  if (LANG === "en") return;
  const d = I18N[LANG] || {};
  const w = document.createTreeWalker(root, NodeFilter.SHOW_TEXT);
  for (let n; (n = w.nextNode()); ) {
    const k = n.nodeValue.trim();
    if (k && d[k]) n.nodeValue = n.nodeValue.replace(k, d[k]);
  }
  for (const el of root.querySelectorAll("[title],[placeholder],[label]"))
    for (const a of ["title", "placeholder", "label"]) {
      const v = el.getAttribute(a);
      if (v && d[v]) el.setAttribute(a, d[v]);
    }
}

function setLang(l) {
  LANG = I18N[l] || l === "en" ? l : "en";
  document.documentElement.lang = LANG;
}

// Theme: "" = follow Windows, "light", "dark" (CSS uses :root[data-theme]).
function setTheme(th) {
  if (th) document.documentElement.dataset.theme = th;
  else delete document.documentElement.dataset.theme;
  const r = window.runtime;
  try {
    if (th === "dark") r.WindowSetDarkTheme();
    else if (th === "light") r.WindowSetLightTheme();
    else r.WindowSetSystemDefaultTheme();
  } catch (_) {}
}
