/* UI language. Source strings are English; other languages map English → translation.
   t("Copied {0} files", n) – {0}, {1}… are replaced by the arguments. */
let LANG = "en";
const I18N = { cs: {} }; // filled by i18n-cs.js

// The system: the texts are written for Windows; on macOS and Linux its own names are used (osText).
const OS = /^Win/i.test(navigator.platform) ? "win" : /^Mac/i.test(navigator.platform) ? "mac" : "linux";
const MAC = OS === "mac";
// the system's shortcut key: ⌘ on a Mac, Ctrl elsewhere
const MOD = (e) => (MAC ? e.metaKey : e.ctrlKey);
const OS_WORDS = OS === "win" ? null : {
  en: [
    [/\bShow in Explorer\b/g, MAC ? "Show in Finder" : "Show in the file manager"],
    [/\bOpen in Explorer\b/g, MAC ? "Open in Finder" : "Open in the file manager"],
    [/\bExplorer\b/g, MAC ? "Finder" : "the file manager"],
    [/\bThis PC\b/g, MAC ? "This Mac" : "This computer"],
    [/\b(this|the) PC\b/g, "$1 computer"],
    [/\bthe Recycle Bin\b/g, "the Trash"], [/\bRecycle Bin\b/g, "Trash"],
    [/As in Windows/g, "As in the system"], [/as Windows decides/g, "as the system decides"],
    [/\(not in Windows\)/g, MAC ? "(not in the Keychain)" : "(not in the system keyring)"],
    [/, not in Windows\./g, MAC ? ", not in the Keychain." : ", not in the system keyring."],
  ],
  cs: [
    [/Ukázat v Průzkumníku/g, MAC ? "Ukázat ve Finderu" : "Ukázat ve správci souborů"],
    [/Otevřít v Průzkumníku/g, MAC ? "Otevřít ve Finderu" : "Otevřít ve správci souborů"],
    [/v Průzkumníku/g, MAC ? "ve Finderu" : "ve správci souborů"],
    [/Z Průzkumníka/g, MAC ? "Z Finderu" : "Ze správce souborů"],
    [/Tento počítač/g, MAC ? "Tento Mac" : "Tento počítač"],
    [/na tomto PC/g, "v tomto počítači"], [/ PC\b/g, " počítač"],
    [/Podle Windows/g, "Podle systému"], [/\(podle Windows\)/g, "(podle systému)"],
    [/\(ne do Windows\)/g, MAC ? "(ne do Klíčenky)" : "(ne do systémové klíčenky)"],
    [/, ne ve Windows\./g, MAC ? ", ne v Klíčence." : ", ne v systémové klíčence."],
  ],
};
function osText(s) {
  if (!OS_WORDS) return s;
  for (const [re, to] of OS_WORDS[LANG] || OS_WORDS.en) s = s.replace(re, to);
  return s;
}

function t(s, ...a) {
  const tr = osText((I18N[LANG] && I18N[LANG][s]) || s);
  return a.length ? tr.replace(/\{(\d+)\}/g, (m, i) => (a[i] ?? m)) : tr;
}

// Static HTML (index.html) is written in English; translate its text nodes and attributes.
function translateDOM(root) {
  if (LANG === "en" && !OS_WORDS) return;
  const d = I18N[LANG] || {};
  const w = document.createTreeWalker(root, NodeFilter.SHOW_TEXT);
  for (let n; (n = w.nextNode()); ) {
    const k = n.nodeValue.trim();
    if (k) n.nodeValue = n.nodeValue.replace(k, osText(d[k] || k));
  }
  for (const el of root.querySelectorAll("[title],[placeholder],[label]"))
    for (const a of ["title", "placeholder", "label"]) {
      const v = el.getAttribute(a);
      if (v) el.setAttribute(a, osText(d[v] || v));
    }
}

function setLang(l) {
  LANG = I18N[l] || l === "en" ? l : "en";
  document.documentElement.lang = LANG;
}

// Theme: "" = follow the system, "light", "dark" (CSS uses :root[data-theme]).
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
