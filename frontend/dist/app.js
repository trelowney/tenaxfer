"use strict";
/* Tenaxfer – the window UI (two panels: this PC | server, the queue below). Backend: window.go.main.App (Wails). */
/* The app was called Spojka up to v0.4.1: take over its saved UI state (spojka.* → tenaxfer.*) once. */
for (const k of Object.keys(localStorage)) {
  if (k.startsWith("spojka.")) {
    const nk = "tenaxfer." + k.slice(7);
    if (localStorage.getItem(nk) === null) localStorage.setItem(nk, localStorage.getItem(k));
    localStorage.removeItem(k);
  }
}


const A = () => window.go.main.App;
// errors in the window go to tenaxfer.log (a broken window must never be silent)
const uiLog = (m) => { try { window.go?.main?.App?.LogUI(String(m)).catch(() => {}); } catch (_) {} };
window.addEventListener("error", (e) => uiLog(`error: ${e.message} at ${(e.filename || "").split("/").pop()}:${e.lineno}:${e.colno}${e.error?.stack ? "\n" + e.error.stack : ""}`));
window.addEventListener("unhandledrejection", (e) => uiLog(`unhandled: ${e.reason?.stack || e.reason?.message || e.reason}`));
const $ = (s, el = document) => el.querySelector(s);
const $$ = (s, el = document) => [...el.querySelectorAll(s)];
const esc = (s) => String(s ?? "").replace(/[&<>"']/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" }[c]));

/* ---------- formatting ---------- */
// number/date formats follow the UI language (Czech → cs-CZ, English → the Windows regional format)
const LOCALE = () => (LANG === "cs" ? "cs-CZ" : undefined);
let nf1_, dtf_;
const nf1 = { format: (n) => (nf1_ ||= new Intl.NumberFormat(LOCALE(), { maximumFractionDigits: 1 })).format(n) };
// free space in the panels: during transfers refresh at most once per 10 s, right away when they finish
let freeAt = 0, freeBusy = false;
function freeTick() {
  const busy = st.queue.some((x) => ACTIVE.includes(x.status));
  const now = Date.now();
  if ((busy && now - freeAt >= 10000) || (freeBusy && !busy)) {
    freeAt = now;
    for (const p of [panes.L, panes.R]) if (p.ready && p.dir) p.loadFree();
  }
  freeBusy = busy;
}

function bytes(n) {
  if (n == null || isNaN(n)) return "";
  const u = ["B", "kB", "MB", "GB", "TB"];
  let i = 0;
  while (n >= 1024 && i < u.length - 1) { n /= 1024; i++; }
  return (i === 0 ? n : nf1.format(n)) + " " + u[i];
}
function dur(s) {
  if (!isFinite(s) || s < 0) return "";
  s = Math.round(s);
  if (s < 60) return s + " s";
  if (s < 3600) return Math.floor(s / 60) + " min " + (s % 60) + " s";
  return Math.floor(s / 3600) + " h " + Math.floor((s % 3600) / 60) + " min";
}
const dtf = { format: (d) => (dtf_ ||= new Intl.DateTimeFormat(LOCALE(), { day: "numeric", month: "numeric", year: "numeric", hour: "2-digit", minute: "2-digit" })).format(d) };
const date = (u) => (u ? dtf.format(new Date(u * 1000)) : "");
let coll_;
const coll = { compare: (a, b) => (coll_ ||= new Intl.Collator(LOCALE(), { numeric: true, sensitivity: "base" })).compare(a, b) };
const rjoin = (d, n) => (d.endsWith("/") ? d : d + "/") + n;
const rparent = (p) => { if (p === "/" || !p.includes("/")) return p; const x = p.replace(/\/+$/, "").split("/"); x.pop(); return x.join("/") || "/"; };
const mbToKB = (v) => { const f = parseFloat(String(v).replace(",", ".")); return f > 0 ? Math.max(10, Math.round(f * 1024)) : 0; };
const kbToMB = (kb) => (kb > 0 ? Math.round((kb / 1024) * 10) / 10 : "");

/* ---------- toast, modal, menu ---------- */
let toastT;
function toast(msg, err = false) {
  const tb = $("#toast");
  tb.textContent = msg;
  tb.className = "toast" + (err ? " err" : "");
  tb.hidden = false;
  clearTimeout(toastT);
  toastT = setTimeout(() => (tb.hidden = true), err ? 6000 : 3000);
}
const fail = (e) => toast(String(e?.message ?? e), true);

let modalResolve = null;
function modal(html, onReady, wide = false) {
  if (modalResolve) closeModal(null);
  return new Promise((res) => {
    modalResolve = res;
    const m = $("#modal");
    m.className = "modal" + (wide ? " wide" : "");
    delete m.dataset.sticky;
    m.innerHTML = html;
    // × in the corner = Cancel (like Escape or a click outside; not while the window must stay, e.g. updating)
    if ($("h2", m)) {
      m.insertAdjacentHTML("afterbegin", `<button class="mclose ghost" title="${t("Close")}" aria-label="${t("Close")}">×</button>`);
      $(".mclose", m).onclick = () => { if (!m.dataset.sticky) closeModal(null); };
    }
    $("#modalBack").hidden = false;
    onReady && onReady(m, closeModal);
    const first = $("[autofocus]", m) || $("input, select, button:not(.mclose)", m);
    first && first.focus();
  });
}
function closeModal(v) {
  $("#modalBack").hidden = true;
  $("#modal").innerHTML = "";
  const r = modalResolve;
  modalResolve = null;
  r && r(v);
}
const modalOpen = () => !$("#modalBack").hidden;
$("#modalBack").addEventListener("mousedown", (e) => { if (e.target.id === "modalBack" && !$("#modal").dataset.sticky) closeModal(null); });

function confirmBox(title, text, okLabel = "OK", danger = false) {
  return modal(`<h2>${esc(title)}</h2><p>${text}</p><div class="foot">
    <button class="ghost" data-x="0">${t("Cancel")}</button><button class="${danger ? "danger" : ""}" data-x="1" autofocus>${esc(okLabel)}</button></div>`,
    (m, close) => $$("[data-x]", m).forEach((b) => (b.onclick = () => close(b.dataset.x === "1"))));
}
function promptBox(title, label, value = "") {
  return modal(`<h2>${esc(title)}</h2><div class="row"><label>${esc(label)}</label><input type="text" id="pv" value="${esc(value)}" autofocus spellcheck="false"></div>
    <div class="foot"><button class="ghost" data-x="0">${t("Cancel")}</button><button data-x="1">OK</button></div>`,
    (m, close) => {
      const i = $("#pv", m);
      const dot = value.lastIndexOf(".");
      setTimeout(() => i.setSelectionRange(0, dot > 0 ? dot : value.length));
      const ok = () => close(i.value.trim() === "" ? null : i.value.trim());
      i.onkeydown = (e) => { if (e.key === "Enter") ok(); };
      $('[data-x="1"]', m).onclick = ok;
      $('[data-x="0"]', m).onclick = () => close(null);
    });
}

// MEGA two-factor sign-in: the code from the authenticator app; signIn(code) throws on a wrong code (the
// window stays open with the error), true = signed in, null = cancelled.
function megaCodeBox(user, signIn) {
  return modal(`<h2>${t("Two-factor sign-in")}</h2>
    <p>${t("MEGA asks for the code from your authenticator app for <b>{0}</b>. Tenaxfer then keeps the session, so you enter it again only when MEGA ends it.", esc(user))}</p>
    <div class="row"><label>${t("Code")}</label><input type="text" id="mfa" inputmode="numeric" autocomplete="one-time-code" maxlength="8" spellcheck="false" autofocus></div>
    <p class="hint bad" id="mfa-err" hidden></p>
    <div class="foot"><button class="ghost" data-x="0">${t("Cancel")}</button><button id="mfa-ok">${t("Sign in")}</button></div>`,
    (m, close) => {
      const i = $("#mfa", m), b = $("#mfa-ok", m), err = $("#mfa-err", m);
      const ok = async () => {
        const code = i.value.replace(/\s/g, "");
        if (!/^\d{6,8}$/.test(code)) { err.hidden = false; err.textContent = t("Enter the 6 digits from the app."); i.focus(); return; }
        b.disabled = i.disabled = true; err.hidden = true;
        try {
          const e = await signIn(code);
          if (e) throw e;
          close(true);
        } catch (e) {
          b.disabled = i.disabled = false;
          err.hidden = false; err.textContent = String(e?.message || e);
          i.select(); i.focus();
        }
      };
      i.onkeydown = (e) => { if (e.key === "Enter") ok(); };
      b.onclick = ok;
      $('[data-x="0"]', m).onclick = () => close(null);
    });
}

// shortcut as the system writes it: on a Mac ⌘ instead of Ctrl, ⌘⌫ for Delete
const keyLabel = (k) => (MAC ? k.replace(/^Ctrl\+/, "⌘").replace(/^Delete$/, "⌘⌫").replace(/^Enter$/, "↩") : k);
function showMenu(x, y, items) {
  const m = $("#menu");
  m.innerHTML = "";
  let lastSep = true;
  for (const it of items) {
    if (!it) continue;
    if (it === "-") { if (!lastSep) m.appendChild(document.createElement("hr")); lastSep = true; continue; }
    lastSep = false;
    const d = document.createElement("div");
    d.innerHTML = `<span>${esc(it.label)}</span>${it.key ? `<kbd>${esc(keyLabel(it.key))}</kbd>` : ""}`;
    if (it.danger) d.classList.add("danger");
    if (it.disabled) d.classList.add("dis");
    d.onclick = () => { hideMenu(); it.run(); };
    m.appendChild(d);
  }
  if (m.lastChild?.tagName === "HR") m.lastChild.remove();
  m.hidden = false;
  const r = m.getBoundingClientRect();
  m.style.left = Math.max(4, Math.min(x, innerWidth - r.width - 6)) + "px";
  m.style.top = Math.max(4, Math.min(y, innerHeight - r.height - 6)) + "px";
}
const hideMenu = () => ($("#menu").hidden = true);
document.addEventListener("mousedown", (e) => { if (!e.target.closest("#menu")) hideMenu(); });

/* ---------- state ---------- */
const st = {
  servers: [], cur: "", connected: false, settings: null, queue: [], edits: [],
  focus: "R", // "L" | "R" | "Q"
  tab: "queue", qsel: new Set(), qanchor: null, expanded: new Set(), qfilter: "",
};

/* =========================================================
   Panel (shared by this PC and the server)
   ========================================================= */
class Pane {
  constructor(el, side) {
    this.el = el; this.side = side; this.local = side === "L";
    this.dir = ""; this.entries = []; this.sel = new Set(); this.anchor = null;
    this.sort = { key: "name", rev: false }; this.filter = ""; this.hidden = false; this.free = -1;
    this.tb = $("tbody", el); this.wrap = $(".listwrap", el);
    this.bind();
  }
  get ready() { return this.local || (st.cur && st.connected); }

  bind() {
    const el = this.el;
    el.addEventListener("mousedown", () => { if (st.focus !== this.side) setFocus(this.side); }, true);
    $(".up", el).onclick = () => this.up();
    $(".fav", el).onclick = () => this.toggleFav();
    const pl = $(".places", el);
    pl.onchange = () => { if (pl.value) this.load(pl.value); pl.value = ""; };
    $(".refresh", el).onclick = () => this.load(this.dir, true);
    const path = $(".path", el);
    path.onkeydown = (e) => { if (e.key === "Enter") { this.load(path.value.trim()); path.blur(); } if (e.key === "Escape") { path.value = this.dir; path.blur(); } };
    $(".filter", el).oninput = (e) => { this.filter = e.target.value; this.render(); };
    const ht = $(".hidden-t", el);
    if (ht) ht.onchange = (e) => { this.hidden = e.target.checked; this.render(); };
    $$(".pane-actions [data-act]", el).forEach((b) => (b.onclick = () => this.action(b.dataset.act)));
    $$("th", el).forEach((th) => (th.onclick = () => {
      const k = th.dataset.sort;
      this.sort = { key: k, rev: this.sort.key === k ? !this.sort.rev : false };
      this.render();
    }));
    this.tb.addEventListener("mousedown", (e) => this.onRowDown(e));
    this.tb.addEventListener("click", (e) => this.onRowClick(e));
    this.tb.addEventListener("contextmenu", (e) => { e.preventDefault(); const tr = e.target.closest("tr"); if (tr?.dataset.up) this.bgMenu(e); else if (tr) this.rowMenu(e); });
    this.wrap.addEventListener("contextmenu", (e) => { if (e.target.closest("tbody tr")) return; e.preventDefault(); this.bgMenu(e); });
    // a click on empty space clears the selection – re-render only when something was selected (a re-render
    // replaces the panel's content, so a button in it, e.g. "Open .nzb…", would lose its click)
    this.wrap.addEventListener("mousedown", (e) => { if (this.sel.size && !e.target.closest("tr, button") && e.target.closest(".listwrap") && !e.target.closest("thead")) { this.sel.clear(); this.render(); } });
    // dragging between panels
    this.tb.addEventListener("dragstart", (e) => {
      const tr = e.target.closest("tr");
      if (!tr || !this.sel.has(tr.dataset.p)) { e.preventDefault(); return; }
      e.dataTransfer.setData("application/x-tenaxfer", JSON.stringify({ side: this.side, paths: [...this.sel] }));
      e.dataTransfer.effectAllowed = "copy";
    });
    el.addEventListener("dragover", (e) => {
      if (!e.dataTransfer.types.includes("application/x-tenaxfer")) return;
      e.preventDefault();
      el.classList.add("dropping");
    });
    el.addEventListener("dragleave", (e) => { if (!el.contains(e.relatedTarget)) el.classList.remove("dropping"); });
    el.addEventListener("drop", (e) => {
      el.classList.remove("dropping");
      const raw = e.dataTransfer.getData("application/x-tenaxfer");
      if (!raw) return;
      e.preventDefault();
      const d = JSON.parse(raw);
      if (d.side === this.side) return;
      if (this.local) download(d.paths, this.dir); else upload(d.paths, this.dir);
    });
  }

  // load: returns true when the folder loaded. quiet = no message (checking whether it exists).
  // busy: a line above the panel's footer while a slow operation runs ("Deleting … 12 s"), so a slow server
  // or disk never looks like nothing is happening. Shown after 400 ms (quick ones do not flicker).
  // info: an object whose .text (set from outside while fn runs) is shown after the label – e.g. a count
  async busy(label, fn, info) {
    const ops = (this.ops = this.ops || []);
    const op = { label, t0: Date.now(), info };
    ops.push(op);
    const show = () => {
      let b = $(".pane-busy", this.el);
      const cur = ops[ops.length - 1];
      if (!cur) { b?.remove(); return; }
      if (Date.now() - cur.t0 < 400 && !b) return;
      if (!b) { b = document.createElement("div"); b.className = "pane-busy"; b.innerHTML = `<span class="spin"></span><span class="txt"></span>`; $(".pane-foot", this.el).before(b); }
      const sec = Math.floor((Date.now() - cur.t0) / 1000);
      $(".txt", b).textContent = cur.label + (cur.info?.text ? " · " + cur.info.text : "") + (sec >= 1 ? " · " + t("{0} s", sec) : "");
    };
    const tick = setInterval(show, 250);
    try { return await fn(); }
    finally { clearInterval(tick); ops.splice(ops.indexOf(op), 1); show(); }
  }
  async load(dir, keepSel = false, quiet = false) {
    if (!this.ready) { this.render(); return false; }
    const seq = (this.loadSeq = (this.loadSeq || 0) + 1);
    try {
      const list = await this.busy(t("Loading folder {0}…", dir), () => (this.local ? A().ListLocal(dir) : A().ListDir(st.cur, dir)));
      if (seq !== this.loadSeq) return undefined; // a newer folder was asked for meanwhile – an older listing never overwrites it
      const same = dir === this.dir;
      if (!same) this.free = -1;
      this.dir = dir;
      this.entries = list || [];
      if (!same || !keepSel) { this.sel.clear(); this.anchor = null; }
      const names = new Set(this.entries.map((x) => x.path));
      this.sel = new Set([...this.sel].filter((p) => names.has(p)));
      if (!same) { this.filter = ""; $(".filter", this.el).value = ""; this.wrap.scrollTop = 0; }
      $(".path", this.el).value = dir;
      if (dir) this.pushHistory(dir);
      this.render();
      if (st.compare) other(this).render();
      if (this.local && dir) rememberLocal(dir);
      if (!this.local && dir && st.cur) rememberRemote(st.cur, dir);
      this.loadFree();
      return true;
    } catch (e) {
      if (seq !== this.loadSeq) return undefined;
      if (!quiet) fail(e);
      $(".path", this.el).value = this.dir;
      return false;
    } finally {
      if (seq === this.loadSeq) this.upTo = null;
    }
  }
  // loadNearest: the last opened folder may no longer exist → tries parents until
  // one opens; finally a fallback (home / start). Returns true when something opened.
  async loadNearest(dir, fallback) {
    for (let d = dir, i = 0; d && i < 64; i++) {
      const r = await this.load(d, false, true);
      if (r || r === undefined) return true; // opened – or the user already went elsewhere
      const p = this.local ? await A().LocalParent(d).catch(() => "") : rparent(d);
      if (!p || p === d) break;
      d = p;
    }
    return fallback ? this.load(fallback) : false;
  }
  get root() { return this.local && this.dir === ""; } // "This PC": drives and known folders
  get hasParent() { return this.local ? !!this.dir : !!this.dir && this.dir !== "/"; }
  // up: from the folder already on its way (fast repeated "..") – not from the one still shown
  async up() {
    if (!this.ready) return;
    if (this.local) {
      // parents one after another (the 2nd ".." must start from the 1st one's result, which is asynchronous)
      this.upChain = (this.upChain || Promise.resolve()).then(async () => {
        const from = this.upTo ?? this.dir;
        if (!from) return; // "This PC"
        this.upTo = await A().LocalParent(from);
        this.load(this.upTo);
      }).catch(() => {});
      return this.upChain;
    }
    {
      const from = this.upTo ?? this.dir;
      if (!from || from === "/") return;
      this.upTo = rparent(from);
      this.load(this.upTo);
    }
  }

  visible() {
    let l = this.entries;
    if (!this.local && !this.hidden) l = l.filter((e) => !e.name.startsWith("."));
    if (this.filter) { const f = this.filter.toLowerCase(); l = l.filter((e) => e.name.toLowerCase().includes(f)); }
    const { key, rev } = this.sort;
    return [...l].sort((a, b) => {
      if (a.isDir !== b.isDir) return a.isDir ? -1 : 1;
      let r = key === "name" ? coll.compare(a.name, b.name) : key === "mode" ? coll.compare(a.mode, b.mode) : a[key] - b[key];
      if (r === 0) r = coll.compare(a.name, b.name);
      return rev ? -r : r;
    });
  }
  entry(p) { return this.entries.find((e) => e.path === p); }

  /* --- favourite and recent folders --- */
  histKey() { return this.local ? "tenaxfer.hist.L" : "tenaxfer.hist.R." + st.cur; }
  history() { try { return JSON.parse(localStorage.getItem(this.histKey())) || []; } catch (_) { return []; } }
  pushHistory(dir) {
    const h = [dir, ...this.history().filter((x) => x !== dir)].slice(0, 15);
    localStorage.setItem(this.histKey(), JSON.stringify(h));
  }
  favs() {
    if (this.local) return st.settings?.localBookmarks || [];
    return st.servers.find((x) => x.id === st.cur)?.bookmarks || [];
  }
  async toggleFav() {
    if (!this.ready || !this.dir) return;
    const f = this.favs();
    const list = f.includes(this.dir) ? f.filter((x) => x !== this.dir) : [...f, this.dir];
    try {
      if (this.local) {
        const cur = await A().GetSettings();
        st.settings = await A().SetSettings({ ...cur, localBookmarks: list });
      } else {
        await A().SetBookmarks(st.cur, list);
        const sv = st.servers.find((x) => x.id === st.cur);
        if (sv) sv.bookmarks = list;
      }
      toast(list.includes(this.dir) ? t("Added to favourites") : t("Removed from favourites"));
      this.renderNav();
    } catch (e) { fail(e); }
  }
  renderNav() {
    const pl = $(".places", this.el), fav = $(".fav", this.el);
    const favs = this.favs();
    const on = this.ready && favs.includes(this.dir);
    fav.textContent = on ? "★" : "☆";
    fav.classList.toggle("on", on);
    fav.disabled = !this.ready || !this.dir;
    pl.disabled = !this.ready;
    const opt = (p, label) => `<option value="${esc(p)}">${esc(label || p)}</option>`;
    let html = `<option value="">${this.local ? t("Go to…") : t("Favourites…")}</option>`;
    if (this.local && localPlaces.length) html += `<optgroup label="${t("Drives and folders")}">${localPlaces.map((p) => opt(p.path, p.kind === "drive" ? t("Drive {0}", p.name) : p.name)).join("")}</optgroup>`;
    if (favs.length) html += `<optgroup label="${t("Favourites")}">${favs.map((p) => opt(p)).join("")}</optgroup>`;
    const hist = this.ready ? this.history().filter((p) => p !== this.dir).slice(0, 10) : [];
    if (hist.length) html += `<optgroup label="${t("Recent")}">${hist.map((p) => opt(p)).join("")}</optgroup>`;
    if (!favs.length && !this.local) html += `<option value="" disabled>${t("(☆ adds the open folder)")}</option>`;
    pl.innerHTML = html;
  }

  /* --- comparison with the other panel: only here / different size / same --- */
  cmpClass(e) {
    if (!st.compare || !this.ready || !other(this).ready || newsOpen()) return ""; // a news server has nothing to compare with
    const o = other(this).byName();
    const m = o.get(this.local ? e.name.toLowerCase() : e.name.toLowerCase());
    if (!m) return "cmp-only";
    if (e.isDir || m.isDir) return e.isDir === m.isDir ? "cmp-same" : "cmp-diff";
    return m.size === e.size ? "cmp-same" : "cmp-diff";
  }
  byName() {
    if (this._byNameFor !== this.entries) {
      this._byName = new Map(this.entries.map((x) => [x.name.toLowerCase(), x]));
      this._byNameFor = this.entries;
    }
    return this._byName;
  }
  selected() { return [...this.sel].map((p) => this.entry(p)).filter(Boolean); }

  render() {
    const empty = $(".empty", this.el);
    if (!this.ready) {
      this.tb.innerHTML = "";
      if (st.servers.length) empty.textContent = t("Pick a server at the top and click Connect.");
      else {
        empty.innerHTML = `<p>${t("No server yet.")}</p><p><button id="addFirst">${t("Add a server…")}</button></p>`;
        $("#addFirst", empty).onclick = () => editServer(null, true);
      }
      empty.classList.add("show");
      $(".path", this.el).value = "";
      this.foot();
      this.updateActions();
      this.renderNav();
      return;
    }
    if (!this.local && st.caps?.news) {
      // a news server has nothing to browse
      this.tb.innerHTML = "";
      empty.innerHTML = `<p>${t("A Usenet news server has no folders to browse.")}</p><p>${t("Open an .nzb file – or drag it here, or double-click it in Explorer – and its files download into the folder open on the left.")}</p><p><button id="nzbHere">${t("Open .nzb…")}</button></p>`;
      empty.classList.add("show");
      $("#nzbHere", empty).onclick = () => pickNzb();
      $(".pane-foot", this.el).textContent = "";
      this.updateActions();
      this.renderNav();
      return;
    }
    const rows = this.visible();
    // ".." like in Total Commander: double-click = one folder up (not an item, cannot be selected or transferred)
    const upRow = this.hasParent ? `<tr class="updir" data-up="1" title="${t("Up one folder (Backspace)")}"><td class="c-name"><span class="ico dir">▴</span>..</td><td class="c-size"></td><td class="c-date"></td>${this.local ? "" : `<td class="c-mode"></td>`}</tr>` : "";
    this.tb.innerHTML = upRow + rows.map((e) => `
      <tr data-p="${esc(e.path)}" class="${this.sel.has(e.path) ? "sel" : ""} ${this.anchor === e.path ? "cur" : ""} ${this.cmpClass(e)}" draggable="true">
        <td class="c-name"><span class="ico ${e.isDir ? "dir" : ""}">${e.isDir ? "▸" : "·"}</span>${esc(e.name)}${e.isLink ? ` <span class="muted">↪</span>` : ""}</td>
        <td class="c-size">${e.isDir ? "" : bytes(e.size)}</td>
        <td class="c-date">${date(e.mtime)}</td>
        ${this.local ? "" : `<td class="c-mode">${esc(e.mode)}</td>`}
      </tr>`).join("");
    $$("th", this.el).forEach((th) => {
      th.classList.toggle("sorted", th.dataset.sort === this.sort.key);
      th.classList.toggle("rev", th.dataset.sort === this.sort.key && this.sort.rev);
    });
    empty.textContent = rows.length ? "" : this.filter ? t("Nothing matches the filter.") : t("Empty folder.");
    empty.classList.toggle("show", !rows.length);
    this.foot();
    this.updateActions();
    this.renderNav();
  }
  // free space: fetched outside the listing (a slow server does not delay it); -1 = unknown
  async loadFree() {
    const dir = this.dir, id = st.cur;
    if (!this.local && newsOpen()) { this.free = -1; this.foot(); return; }
    if (!dir) { this.free = -1; this.foot(); return; }
    const n = await (this.local ? A().LocalFree(dir) : A().FreeSpace(id, dir)).catch(() => -1);
    if (dir !== this.dir || (!this.local && id !== st.cur)) return;
    this.free = n; this.foot();
  }
  foot() {
    const f = $(".pane-foot", this.el);
    if (!this.ready || (!this.local && newsOpen())) { f.textContent = ""; return; } // news server: no files, no free space
    this.footMain(f);
    if (this.free >= 0 && this.dir) f.insertAdjacentHTML("beforeend", `<span class="free" title="${this.local ? t("Free space on the disk") : t("Free space on the server")}">${t("{0} free", bytes(this.free))}</span>`);
  }
  footMain(f) {
    const files = this.entries.filter((e) => !e.isDir);
    const sel = this.selected();
    const sb = sel.reduce((a, e) => a + (e.isDir ? 0 : e.size), 0);
    f.textContent = sel.length
      ? t("{0} selected", sel.length) + (sb ? " · " + bytes(sb) : "")
      : t("{0} folders, {1} files", this.entries.length - files.length, files.length) + " · " + bytes(files.reduce((a, e) => a + e.size, 0));
    if (st.compare && other(this).ready && !newsOpen()) {
      const c = { only: 0, diff: 0 };
      for (const e of this.entries) { const k = this.cmpClass(e); if (k === "cmp-only") c.only++; else if (k === "cmp-diff") c.diff++; }
      f.innerHTML = `<span class="cmp-legend"><span><i style="background:var(--accent)"></i>${t("only here {0}", c.only)}</span><span><i style="background:var(--warn)"></i>${t("different size {0}", c.diff)}</span><span>${t("grey = same")}</span></span>`;
    }
  }
  updateActions() {
    const news = st.connected && st.caps?.news; // nothing to browse or upload on a news server
    const can = this.ready && other(this).ready && !news;
    if (news && !this.local) { $$(".pane-actions [data-act]", this.el).forEach((b) => (b.disabled = true)); return; }
    $$(".pane-actions [data-act]", this.el).forEach((b) => {
      const a = b.dataset.act;
      if (a === "download") b.disabled = !can || !this.sel.size || other(this).root;
      else if (a === "upload") b.disabled = !can || !this.sel.size;
      else if (a === "sync" && this.root) b.disabled = true;
      else if (a === "mkdir" && this.root) b.disabled = true;
      else if (a === "downloadTo") b.disabled = !this.ready || !this.sel.size;
      else if (a === "sync") b.disabled = !can;
      else b.disabled = !this.ready;
    });
  }

  // only recolour the selection – do NOT rebuild rows (a new row under the mouse = the double-click would not pair)
  paintSel() {
    for (const tr of this.tb.rows) {
      const p = tr.dataset.p;
      tr.classList.toggle("sel", this.sel.has(p));
      tr.classList.toggle("cur", this.anchor === p);
    }
    this.foot();
    this.updateActions();
  }
  onRowDown(e) {
    const tr = e.target.closest("tr");
    if (!tr) return;
    if (tr.dataset.up) {
      this.pendingSingle = null;
      // every 2nd click of a fast series: 4 clicks = 2 folders up (the browser counts 1,2,3,4 – not 1,2,1,2)
      if (e.button === 0 && e.detail >= 2 && e.detail % 2 === 0) return this.up();
      if (e.button === 0 && !MOD(e) && !e.shiftKey) { this.sel.clear(); this.anchor = null; this.paintSel(); }
      return;
    }
    const p = tr.dataset.p;
    if (e.button === 0 && e.detail >= 2 && e.detail % 2 === 0 && !MOD(e) && !e.shiftKey) { // double-click = open
      this.pendingSingle = null;
      this.sel = new Set([p]); this.anchor = p;
      return this.activate(this.entry(p));
    }
    if (e.button === 2 && this.sel.has(p)) return;
    // click on an already selected row without modifiers: the selection changes only on "click" (so several files can be dragged)
    if (e.button === 0 && this.sel.has(p) && !MOD(e) && !e.shiftKey) { this.pendingSingle = p; return; }
    this.pendingSingle = null;
    const rows = this.visible().map((x) => x.path);
    if (e.shiftKey && this.anchor) {
      const a = rows.indexOf(this.anchor), b = rows.indexOf(p);
      if (!MOD(e)) this.sel.clear();
      rows.slice(Math.min(a, b), Math.max(a, b) + 1).forEach((x) => this.sel.add(x));
    } else if (MOD(e)) {
      this.sel.has(p) ? this.sel.delete(p) : this.sel.add(p);
      this.anchor = p;
    } else {
      this.sel = new Set([p]);
      this.anchor = p;
    }
    this.paintSel();
  }
  onRowClick(e) {
    const tr = e.target.closest("tr");
    if (tr && this.pendingSingle === tr.dataset.p) {
      this.sel = new Set([tr.dataset.p]);
      this.anchor = tr.dataset.p;
      this.paintSel();
    }
    this.pendingSingle = null;
  }

  activate(en) {
    if (!en) return;
    if (en.isDir) return this.load(en.path);
    if (this.local) A().OpenLocal(en.path);
    else openRemote(en);
  }

  action(a) {
    const paths = [...this.sel];
    switch (a) {
      case "upload": return upload(paths, panes.R.dir);
      case "download": return download(paths, panes.L.dir);
      case "downloadTo": return downloadTo(paths);
      case "mkdir": return this.mkdir();
      case "sync": return syncDialog();
    }
  }

  async mkdir() {
    if (this.root) return;
    const n = await promptBox(t("New folder"), t("Name"));
    if (!n) return;
    try {
      await this.busy(t("Creating folder {0}…", n), () => (this.local ? A().LocalMkdir(this.dir, n) : A().Mkdir(st.cur, this.dir, n)));
      await this.load(this.dir);
      const p = this.entries.find((e) => e.name === n)?.path;
      if (p) { this.sel = new Set([p]); this.anchor = p; this.render(); }
    } catch (e) { fail(e); }
  }
  async rename(en) {
    if (this.root) return;
    const n = await promptBox(t("Rename"), t("New name"), en.name);
    if (!n || n === en.name) return;
    try {
      await this.busy(t("Renaming {0}…", en.name), () => (this.local ? A().LocalRename(en.path, n) : A().Rename(st.cur, en.path, n)));
      await this.load(this.dir, true);
    } catch (e) { fail(e); }
  }
  async del(sel) {
    if (!sel.length || this.root) return;
    const dirs = sel.filter((x) => x.isDir).length;
    const what = sel.length === 1 ? `<b>${esc(sel[0].name)}</b>` : t("{0} items", sel.length);
    // the Recycle Bin can be off (Windows settings, network or USB drive) – then Windows deletes permanently
    const trash = this.local && (await A().LocalTrash(sel.map((x) => x.path)).catch(() => false));
    const ok = this.local
      ? trash
        ? await confirmBox(t("Delete"), t("Move {0} to the Recycle Bin?", what), t("Move to Recycle Bin"), true)
        : await confirmBox(t("Delete permanently"), (OS === "win" ? t("The Recycle Bin is off for this drive (in Windows, or it is a network / USB drive) – {0} will be deleted permanently.", what) : t("This disk has no Trash (a network disk) – {0} will be deleted permanently.", what)) + (dirs ? " " + t("Folders are deleted with their contents.") : "") + " <b>" + t("This cannot be undone.") + "</b>", t("Delete permanently"), true)
      : await confirmBox(t("Delete from server"), t("Really delete {0} on the server?", what) + (dirs ? " " + t("Folders are deleted with their contents.") : "") + " <b>" + t("This cannot be undone.") + "</b>", t("Delete"), true);
    if (!ok) return;
    // how many files are gone so far (the Recycle Bin is one Windows operation – no count there)
    const job = "del" + Date.now() + Math.random().toString(36).slice(2), info = {}, paths = sel.map((x) => x.path);
    const off = window.runtime.EventsOn("delprog", (p) => { if (p.job === job && p.files > 0) info.text = t("deleted files: {0}", p.files.toLocaleString(LOCALE())); });
    try {
      const name = sel.length === 1 ? sel[0].name : t("{0} items", sel.length);
      await this.busy(!this.local ? t("Deleting {0} on the server…", name) : trash ? t("Moving {0} to the Recycle Bin…", name) : t("Deleting {0}…", name),
        () => (!this.local ? A().Delete(st.cur, paths, job) : trash ? A().LocalDelete(paths) : A().LocalDeleteForever(paths, job)), info);
      await this.load(this.dir, true);
    } catch (e) { fail(e); }
    finally { off(); }
  }

  rowMenu(e) {
    const sel = this.selected();
    if (!sel.length) return;
    const one = sel.length === 1 ? sel[0] : null;
    const can = other(this).ready;
    const copy = () => { A().CopyText(sel.map((x) => x.path).join("\n")); toast(t("Copied")); };
    const items = this.root ? [
      one && { label: t("Open"), key: "Enter", run: () => this.activate(one) },
      { label: t("Show in Explorer"), run: () => A().OpenLocal(sel[0].path) },
    ] : this.local ? [
      one && { label: t("Open"), key: "Enter", run: () => this.activate(one) },
      { label: t("Upload to server →"), disabled: !can, run: () => upload(sel.map((x) => x.path), panes.R.dir) },
      "-",
      one && { label: t("Rename…"), key: "F2", run: () => this.rename(one) },
      { label: t("Show in Explorer"), run: () => A().ShowInFolder(sel[0].path) },
      { label: sel.length > 1 ? t("Copy paths") : t("Copy path"), key: "Ctrl+C", run: copy },
      one && { label: t("Info"), run: () => info(one, this) },
      "-",
      { label: t("Delete…"), key: "Delete", danger: true, run: () => this.del(sel) },
    ] : [
      one && { label: t("Open"), key: "Enter", run: () => this.activate(one) },
      one && !one.isDir && { label: t("Edit in editor"), run: () => editRemote(one) },
      { label: t("← Download"), disabled: !can, run: () => download(sel.map((x) => x.path), panes.L.dir) },
      { label: t("Download to…"), run: () => downloadTo(sel.map((x) => x.path)) },
      one && one.isDir && { label: t("Synchronize folder…"), disabled: !can, run: () => syncDialog(one.path) },
      "-",
      one && { label: t("Rename…"), key: "F2", run: () => this.rename(one) },
      st.caps?.chmod !== false && { label: t("Permissions…"), run: () => chmod(sel) },
      { label: sel.length > 1 ? t("Copy paths") : t("Copy path"), key: "Ctrl+C", run: copy },
      one && { label: t("Info"), run: () => info(one, this) },
      "-",
      { label: t("Delete…"), key: "Delete", danger: true, run: () => this.del(sel) },
    ];
    showMenu(e.clientX, e.clientY, items);
  }
  bgMenu(e) {
    if (!this.ready || this.root) return;
    showMenu(e.clientX, e.clientY, [
      { label: t("New folder…"), key: "F7", run: () => this.mkdir() },
      !this.local && { label: t("Upload files…"), run: async () => { const f = await A().PickFiles(t("Upload files")); if (f?.length) upload(f, this.dir); } },
      !this.local && { label: t("Synchronize…"), disabled: !other(this).ready, run: () => syncDialog() },
      "-",
      { label: t("Refresh"), key: "F5", run: () => this.load(this.dir, true) },
      { label: t("Copy folder path"), run: () => { A().CopyText(this.dir); toast(t("Copied")); } },
      this.local && { label: t("Open in Explorer"), run: () => A().OpenLocal(this.dir) },
    ]);
  }

  key(e) {
    if (!this.ready) return;
    const sel = this.selected();
    const rows = this.visible().map((x) => x.path);
    const move = (i, extend) => {
      if (!rows.length) return;
      i = Math.max(0, Math.min(rows.length - 1, i));
      if (extend) this.sel.add(rows[i]); else this.sel = new Set([rows[i]]);
      this.anchor = rows[i];
      this.paintSel();
      $(`tr[data-p="${CSS.escape(rows[i])}"]`, this.tb)?.scrollIntoView({ block: "nearest" });
    };
    const cur = rows.indexOf(this.anchor);
    switch (e.key) {
      case "F5": e.preventDefault(); return this.load(this.dir, true);
      case "Backspace": e.preventDefault(); return MAC && e.metaKey ? sel.length && this.del(sel) : this.up();
      case "Delete": e.preventDefault(); return sel.length && this.del(sel);
      case "F2": e.preventDefault(); return sel.length === 1 && this.rename(sel[0]);
      case "F7": e.preventDefault(); return this.mkdir();
      case "Enter": return sel.length === 1 && this.activate(sel[0]);
      case "ArrowDown": e.preventDefault(); return move(cur + 1, e.shiftKey);
      case "ArrowUp": e.preventDefault(); return move(cur < 0 ? 0 : cur - 1, e.shiftKey);
      case "Home": e.preventDefault(); return move(0, false);
      case "End": e.preventDefault(); return move(rows.length - 1, false);
      case "PageDown": e.preventDefault(); return move(cur + 15, false);
      case "PageUp": e.preventDefault(); return move(cur - 15, false);
      case "Escape": this.sel.clear(); return this.paintSel();
      case "Tab": e.preventDefault(); return setFocus(e.shiftKey ? (this.local ? "Q" : "L") : (this.local ? "R" : "Q"));
    }
    if (MOD(e) && (e.key === "a" || e.key === "A")) { e.preventDefault(); this.sel = new Set(rows); this.paintSel(); }
    else if (MOD(e) && (e.key === "c" || e.key === "C") && sel.length) { A().CopyText(sel.map((x) => x.path).join("\n")); toast(t("Path copied")); }
    else if (e.key.length === 1 && !MOD(e) && !e.altKey && e.key !== " ") { // jump to an item starting with the letter
      const ch = e.key.toLowerCase();
      const list = this.visible();
      const start = cur + 1;
      const hit = [...list.slice(start), ...list.slice(0, start)].find((x) => x.name.toLowerCase().startsWith(ch));
      if (hit) move(rows.indexOf(hit.path), false);
    }
  }
}

let localPlaces = [];
const newsOpen = () => st.connected && !!st.caps?.news;
const panes = { L: new Pane($("#pL"), "L"), R: new Pane($("#pR"), "R") };
const other = (p) => (p.side === "L" ? panes.R : panes.L);

function setFocus(f) {
  st.focus = f;
  $("#pL").classList.toggle("focus", f === "L");
  $("#pR").classList.toggle("focus", f === "R");
  $("#transfers").classList.toggle("focus", f === "Q");
  if (f === "Q") $("#trList").focus({ preventScroll: true });
  else if (document.activeElement === $("#trList")) document.activeElement.blur();
}

let saveLocalT;
// last folder on the server – separately for each server
const remoteKey = (id) => "tenaxfer.remoteDir." + id;
let saveRemoteT;
function rememberRemote(id, dir) { clearTimeout(saveRemoteT); saveRemoteT = setTimeout(() => localStorage.setItem(remoteKey(id), dir), 300); }
function rememberLocal(dir) { clearTimeout(saveLocalT); saveLocalT = setTimeout(() => localStorage.setItem("tenaxfer.localDir", dir), 300); }

/* ---------- transfer actions ---------- */
function enqMsg(r, what) {
  if (!r) return;
  const parts = [];
  if (r.added) parts.push(`${r.added} ${what}`);
  if (r.existing) parts.push(t("{0} of them already exist at the destination – they are verified and only missing data is transferred", r.existing));
  if (r.skipped) parts.push(t("{0} skipped (already exist)", r.skipped));
  if (r.dupes) parts.push(t("{0} already queued", r.dupes));
  if (r.added && r.need >= 0) parts.push(t("{0} to transfer", bytes(r.need)));
  if (parts.length) toast(t("Queued: {0}", parts.join(" · ")));
}
// queue; when it does not fit on the disk / into the data limit, ask and possibly queue anyway
async function enqueueChecked(call, what) {
  try {
    let r = await call(false);
    if (r.confirm) {
      const ok = await confirmBox(t("Transfer anyway?"), esc(r.warn).replace(/\n/g, "<br>"), t("Transfer anyway"));
      if (!ok) return;
      r = await call(true);
    }
    enqMsg(r, what);
  } catch (e) { fail(e); }
}
function download(paths, localDir) {
  if (!paths.length || !st.connected) return;
  if (!localDir) return toast(t("First open the download folder in the left panel"), true);
  const id = st.cur;
  return enqueueChecked((force) => A().Download(id, paths, localDir, force), t("to download"));
}
// .nzb → its files into the folder open on the left (subfolder named after the .nzb), from the selected news server
async function openNzb(paths) {
  if (!st.servers.some(isNews)) return toast(t("Add a news server first: Servers… at the top → New server → type Usenet."), true);
  const dir = panes.L.dir;
  if (!dir) return toast(t("First open the download folder in the left panel"), true);
  const id = isNews(st.servers.find((s) => s.id === st.cur)) ? st.cur : "";
  for (const p of paths) await enqueueChecked((force) => A().OpenNZB(id, p, dir, force), t("to download"));
}
async function pickNzb() {
  const f = await A().PickNZB();
  if (f?.length) openNzb(f);
}
/* ---------- web links: pasted links, .dlc containers and lists ---------- */
const LINK_SUP = () => ({
  ok: [t("works"), t("Segments and resuming")],
  one: [t("1 connection"), t("The service allows one connection and one file at a time")],
  try: [t("will try"), t("Unknown service: a direct file link works (with segments when the server allows it), most file-hosting pages too")],
  no: [t("cannot"), ""],
});
function linkHostsHtml(hosts) {
  const group = (sup) => hosts.filter((h) => h.support === sup);
  const li = (h) => `<li><b>${esc(h.name)}</b>${h.why ? ` – ${esc(t(h.why))}` : ""}</li>`;
  return `<div class="lk-hosts-body">
    <p><span class="lk-sup ok">${t("works")}</span> ${t("with segments and resuming:")}</p><ul>${group("ok").map(li).join("")}
      <li>${t("direct links to files on any web server (e.g. nginx, Apache) – with segments when the server supports it")}</li>
      <li>${t("other services built on XFileSharing (a “Free download” page with a countdown) are tried – most of them now ask for a captcha, and such a download ends with a clear message")}</li></ul>
    <p><span class="lk-sup one">${t("1 connection")}</span> ${t("one file at a time, waits before each download:")}</p><ul>${group("one").map(li).join("")}</ul>
    <p><span class="lk-sup no">${t("cannot")}</span> ${t("without a premium account:")}</p><ul>${group("no").map(li).join("")}</ul>
    <p class="muted">${t("Links that need a captcha, a password or a browser check fail with a clear message.")}</p></div>`;
}
async function linksDialog(files = [], text = "") {
  const dir = panes.L.dir;
  if (!dir) return toast(t("First open the download folder in the left panel"), true);
  const [s, hosts] = await Promise.all([A().GetSettings(), A().LinkHosts()]);
  let lists = [...files], chk = null, checking = false;
  const f0 = s.linkFiles || s.maxFiles, s0 = s.linkSegments || s.segments;
  const res = await modal(`<h2>${t("Add links")}</h2>
    <div class="row"><label>${t("Links")}</label><textarea id="lk-text" rows="4" spellcheck="false" placeholder="${t("Paste links – one per line, or any text with links in it")}">${esc(text)}</textarea></div>
    <div class="row"><label>${t("Lists")}</label><div class="inline"><button class="ghost" id="lk-pick">${t("Open a list (.dlc, .txt)…")}</button><span id="lk-lists" class="muted"></span></div></div>
    <div class="row"><label></label><div class="inline"><button id="lk-check">${t("Check links")}</button><span id="lk-sum" class="muted"></span></div></div>
    <div id="lk-table" class="lk-table" hidden></div>
    <div class="row"><label>${t("Save to")}</label><div class="inline lk-dest"><span class="muted" title="${esc(dir)}">${esc(dir)}</span><input type="text" id="lk-sub" placeholder="${t("subfolder (optional)")}" spellcheck="false"></div></div>
    <div class="row"><label>${t("Web links")}</label><div class="inline"><input type="number" class="lk-n" id="lk-nf" min="1" max="32" value="${f0}"><span class="muted">${t("files at once")}</span>
      <input type="number" class="lk-n" id="lk-ns" min="1" max="32" value="${s0}"><span class="muted">${t("segments per file")}</span></div>
      <div class="hint">${t("For all web links (also in Settings → Transfers). A service that allows one connection always gets one file and one connection.")}</div></div>
    <details class="lk-hosts"><summary>${t("What can Tenaxfer download from?")}</summary>${linkHostsHtml(hosts)}</details>
    <div class="foot"><button class="ghost" data-x="0">${t("Cancel")}</button><button id="lk-add" disabled>${t("Download")}</button></div>`,
    (m, close) => {
      const ta = $("#lk-text", m), add = $("#lk-add", m), sum = $("#lk-sum", m), tbl = $("#lk-table", m), sub = $("#lk-sub", m), btn = $("#lk-check", m);
      const showLists = () => ($("#lk-lists", m).textContent = lists.map((p) => p.split(/[\\/]/).pop()).join(", "));
      const stale = () => { chk = null; add.disabled = true; sum.textContent = ""; };
      const check = async () => {
        if (checking) return;
        if (!ta.value.trim() && !lists.length) { sum.textContent = t("Paste links or open a list first."); return; }
        checking = true;
        btn.disabled = true;
        sum.textContent = t("Checking…");
        const off = window.runtime?.EventsOn?.("linkcheck", (p) => { if (checking) sum.textContent = t("Checking… {0}/{1}", p.done, p.total); });
        try { chk = await A().CheckLinks(ta.value, lists); } catch (e) { chk = null; sum.textContent = String(e?.message ?? e); }
        if (chk) { chk.files = chk.files || []; chk.errors = chk.errors || []; }
        checking = false;
        if (typeof off === "function") off();
        btn.disabled = false;
        if (!chk) return;
        const sup = LINK_SUP();
        const ok = chk.files.filter((f) => f.support !== "no");
        const known = ok.reduce((a, f) => a + (f.size > 0 ? f.size : 0), 0);
        const no = chk.files.length - ok.length;
        tbl.hidden = !chk.files.length && !(chk.errors || []).length;
        tbl.innerHTML = (chk.errors || []).map((e) => `<div class="lk-err">${esc(e)}</div>`).join("") + (chk.files.length ? `<table><thead><tr><th>${t("Name")}</th><th>${t("Size")}</th><th>${t("Service")}</th><th></th></tr></thead><tbody>` +
          chk.files.slice(0, 1000).map((f) => `<tr class="${f.support === "no" ? "off" : ""}"><td title="${esc(f.url)}">${esc(f.name || f.url)}</td><td>${f.size > 0 ? bytes(f.size) : "?"}</td><td>${esc(f.host)}</td>
            <td><span class="lk-sup ${f.support}" title="${esc(f.why ? t(f.why) : sup[f.support][1])}">${esc(sup[f.support][0])}</span>${f.why && f.support === "no" ? ` <span class="muted">${esc(t(f.why))}</span>` : ""}</td></tr>`).join("") +
          (chk.files.length > 1000 ? `<tr><td colspan="4" class="muted">${t("… and {0} more", chk.files.length - 1000)}</td></tr>` : "") + "</tbody></table>" : "");
        sum.textContent = chk.files.length ? t("{0} files", ok.length) + (known ? " · " + bytes(known) : "") + (no ? " · " + t("{0} cannot be downloaded", no) : "") : "";
        if (chk.package && !sub.value) sub.value = chk.package;
        add.disabled = !ok.length;
        add.textContent = ok.length ? t("Download {0} files", ok.length) : t("Download");
      };
      ta.addEventListener("input", stale);
      btn.onclick = check;
      $("#lk-pick", m).onclick = async () => {
        const f = await A().PickLinkLists();
        if (f?.length) { lists = [...new Set([...lists, ...f])]; showLists(); stale(); check(); }
      };
      $('[data-x="0"]', m).onclick = () => close(null);
      add.onclick = () => {
        if (!chk) return;
        close({ files: chk.files.filter((f) => f.support !== "no"), sub: sub.value.trim(), nf: +$("#lk-nf", m).value, ns: +$("#lk-ns", m).value });
      };
      showLists();
      if (lists.length || text) check();
    }, true);
  if (!res) return;
  if (res.nf !== f0 || res.ns !== s0) { // saved only when changed: an untouched dialog keeps "like other transfers"
    const cur = await A().GetSettings();
    const next = { ...cur };
    if (res.nf !== f0 && res.nf >= 1 && res.nf <= 32) next.linkFiles = res.nf;
    if (res.ns !== s0 && res.ns >= 1 && res.ns <= 32) next.linkSegments = res.ns;
    try { fillQuick(await A().SetSettings(next)); } catch (e) { fail(e); }
  }
  return enqueueChecked((force) => A().AddLinks(res.files, dir, res.sub, force), t("to download"));
}
async function downloadTo(paths) {
  const d = await A().PickFolder(t("Download to…"));
  if (d) return download(paths, d);
}
function upload(paths, remoteDir) {
  if (!paths.length) return;
  if (!st.connected) return toast(t("Connect to a server first"), true);
  const id = st.cur;
  return enqueueChecked((force) => A().UploadPaths(id, remoteDir, paths, force), t("to upload"));
}
async function openRemote(en) { try { await A().OpenRemote(st.cur, en.path); toast(t("Downloading {0} – it opens when done", en.name)); } catch (e) { fail(e); } }
async function editRemote(en) {
  try { await A().EditRemote(st.cur, en.path); toast(t("{0}: opens after download; every save is uploaded back", en.name)); } catch (e) { fail(e); }
}

async function chmod(sel) {
  if (!sel.length) return;
  const p0 = sel[0].perm & 0o777;
  const bits = [[t("Owner"), 6], [t("Group"), 3], [t("Others"), 0]];
  const res = await modal(`<h2>${t("Permissions")}</h2><p class="muted">${sel.length === 1 ? esc(sel[0].name) : t("{0} items", sel.length)}</p>
    <div class="perm-grid"><span></span><span>${t("read")}</span><span>${t("write")}</span><span>${t("execute")}</span>
    ${bits.map(([l, sh]) => `<span>${l}</span>` + [4, 2, 1].map((b) => `<input type="checkbox" data-b="${b << sh}" ${p0 & (b << sh) ? "checked" : ""}>`).join("")).join("")}
    </div><div class="row"><label>${t("Octal")}</label><input type="text" id="oct" value="${p0.toString(8).padStart(3, "0")}"></div>
    <div class="foot"><button class="ghost" data-x="0">${t("Cancel")}</button><button data-x="1">${t("Set")}</button></div>`,
    (m, close) => {
      const boxes = $$("[data-b]", m);
      const calc = () => boxes.reduce((a, b) => a | (b.checked ? +b.dataset.b : 0), 0);
      boxes.forEach((b) => (b.onchange = () => ($("#oct", m).value = calc().toString(8).padStart(3, "0"))));
      $("#oct", m).oninput = () => { const v = parseInt($("#oct", m).value, 8); if (!isNaN(v)) boxes.forEach((b) => (b.checked = !!(v & +b.dataset.b))); };
      $('[data-x="0"]', m).onclick = () => close(null);
      $('[data-x="1"]', m).onclick = () => close(parseInt($("#oct", m).value, 8));
    });
  if (res == null || isNaN(res)) return;
  try { await panes.R.busy(t("Changing permissions…"), () => A().Chmod(st.cur, sel.map((x) => x.path), res)); await panes.R.load(panes.R.dir, true); } catch (e) { fail(e); }
}
// Info. A folder's total size is counted only while this window is open – closing it stops the counting
// (on a server: one extra connection, one folder listing at a time, so the server is barely loaded).
function info(en, pane) {
  const job = "ds" + Date.now() + Math.random().toString(36).slice(2, 6);
  const sizeRow = en.isDir
    ? `<div class="row"><label>${t("Size")}</label><span id="ds-size" class="muted">${t("Counting…")}</span></div>
       <div class="row"><label>${t("Contains")}</label><span id="ds-cnt" class="muted">…</span></div>`
    : `<div class="row"><label>${t("Size")}</label><span>${bytes(en.size)} (${en.size.toLocaleString(LOCALE())} B)</span></div>`;
  let off = null, live = true;
  const show = (p, done) => {
    if (!live) return;
    const sz = $("#ds-size"), cnt = $("#ds-cnt");
    if (!sz) return;
    sz.className = done ? "" : "muted";
    sz.textContent = `${bytes(p.bytes)} (${p.bytes.toLocaleString(LOCALE())} B)` + (done ? "" : " – " + t("still counting…"));
    cnt.className = done ? "" : "muted";
    cnt.textContent = t("{0} files, {1} folders", p.files.toLocaleString(LOCALE()), p.dirs.toLocaleString(LOCALE())) + (p.skipped ? " · " + t("{0} folders could not be read", p.skipped) : "");
  };
  const closed = modal(`<h2>${esc(en.name)}</h2>
    <div class="row"><label>${t("Path")}</label><code>${esc(en.path)}</code></div>
    <div class="row"><label>${t("Type")}</label><span>${en.isDir ? t("folder") : t("file")}${en.isLink ? " (" + t("link") + ")" : ""}</span></div>
    ${sizeRow}
    <div class="row"><label>${t("Modified")}</label><span>${date(en.mtime)}</span></div>
    ${en.mode ? `<div class="row"><label>${t("Permissions")}</label><code>${esc(en.mode)} (${(en.perm & 0o7777).toString(8)})</code></div>` : ""}
    <div class="foot"><button data-x="1" autofocus>${t("Close")}</button></div>`,
    (m, close) => ($("[data-x]", m).onclick = () => close()));
  if (!en.isDir || en.isLink) {
    if (en.isDir) { $("#ds-size").textContent = t("a link – not followed"); $("#ds-cnt").textContent = "–"; }
    return;
  }
  off = window.runtime.EventsOn("dirsize", (p) => { if (p.job === job) show(p, false); });
  A().DirSize(job, pane?.local ? "" : st.cur, en.path)
    .then((p) => { if (p?.done) show(p, true); })
    .catch((e) => { if (live && $("#ds-size")) { $("#ds-size").className = "err"; $("#ds-size").textContent = String(e?.message || e); } })
    .finally(() => off && off());
  closed.then(() => { live = false; A().CancelDirSize(job); });
}

/* ---------- synchronization ---------- */
function syncDialog(remoteDir) {
  remoteDir = remoteDir || panes.R.dir;
  const localDir = panes.L.dir;
  return modal(`<h2>${t("Synchronize folders")}</h2>
    <div class="row"><label>${t("On the server")}</label><code>${esc(remoteDir)}</code></div>
    <div class="row"><label>${t("On this PC")}</label><code>${esc(localDir)}</code></div>
    <div class="row"><label>${t("Direction")}</label><select id="sy-dir">
      <option value="down">${t("server → this PC")}</option><option value="up">${t("this PC → server")}</option></select></div>
    <p class="muted">${t("Transfers only files that are missing or different on the other side (size, newer time). Nothing is deleted.")}</p>
    <div id="sy-out"></div>
    <div class="foot"><button class="ghost" data-x="0">${t("Close")}</button><button class="ghost" id="sy-plan">${t("Compare again")}</button><button id="sy-run" disabled>${t("Transfer")}</button></div>`,
    (m, close) => {
      let plan = null;
      const out = $("#sy-out", m);
      const doPlan = async () => {
        out.innerHTML = `<p class="muted">${t("Comparing…")}</p>`;
        $("#sy-run", m).disabled = true;
        try {
          plan = await A().PlanSync(st.cur, remoteDir, localDir, $("#sy-dir", m).value === "up");
          const f = plan.files || [];
          out.innerHTML = `<p>${t("<b>{0}</b> files to transfer ({1}), {2} unchanged.", f.length, bytes(plan.bytes), plan.same)}</p>` +
            (f.length ? `<div class="sync-list">${f.slice(0, 300).map((x) => `<div><span>${esc(plan.dir === "down" ? x.remote : x.local)}</span><span>${esc(x.why)}</span><span>${bytes(x.size)}</span></div>`).join("")}${f.length > 300 ? `<div><span class="muted">${t("… and {0} more", f.length - 300)}</span></div>` : ""}</div>` : "");
          $("#sy-run", m).disabled = !f.length;
        } catch (e) { out.innerHTML = ""; fail(e); }
      };
      $("#sy-plan", m).onclick = doPlan;
      $("#sy-dir", m).onchange = doPlan;
      $("#sy-run", m).onclick = async () => { if (plan) { enqMsg(await A().RunSync(plan), t("to synchronize")); close(true); } };
      $('[data-x="0"]', m).onclick = () => close(null);
      doPlan();
    }, true);
}

/* =========================================================
   Servers
   ========================================================= */
async function loadServers() {
  st.servers = (await A().Servers()) || [];
  if (st.cur && !st.servers.some((s) => s.id === st.cur)) st.cur = "";
  if (!st.cur && st.servers.length) {
    const last = localStorage.getItem("tenaxfer.server");
    st.cur = st.servers.some((s) => s.id === last) ? last : st.servers[0].id;
  }
  $("#srvSel").innerHTML = st.servers.length
    ? st.servers.map((s) => `<option value="${esc(s.id)}" ${s.id === st.cur ? "selected" : ""}>${esc(s.name)} (${esc(srvLabel(s).replace(/^sftp:\/\//, ""))})</option>`).join("")
    : `<option value="">${t("— no server —")}</option>`;
  $("#openNzb").hidden = !st.servers.some(isNews);
  updateConn();
}
function updateConn(state) {
  const c = $("#connState");
  c.className = "conn" + (st.connected ? " on" : state === "busy" ? " busy" : "");
  $(".txt", c).textContent = state === "busy" ? t("connecting…") : st.connected ? t("connected") : t("not connected");
  $("#srvConnect").textContent = st.connected ? t("Disconnect") : t("Connect");
  $("#srvConnect").disabled = !st.cur || state === "busy";
  $("#pR .pane-title").textContent = st.connected ? st.servers.find((s) => s.id === st.cur)?.name || t("Server") : t("Server");
  panes.L.updateActions(); panes.R.updateActions();
}
function disconnect() {
  if (st.cur) A().Disconnect(st.cur);
  st.connected = false;
  panes.R.entries = []; panes.R.dir = ""; panes.R.sel.clear();
  panes.R.render();
  updateConn();
}
$("#srvSel").onchange = (e) => {
  if (st.connected) disconnect();
  st.cur = e.target.value;
  localStorage.setItem("tenaxfer.server", st.cur);
  connect();
};
$("#srvConnect").onclick = () => (st.connected ? disconnect() : connect());
$("#srvEdit").onclick = () => editServer(st.servers.find((s) => s.id === st.cur), !st.servers.length);

async function connect() {
  if (!st.cur) return;
  updateConn("busy");
  const id = st.cur;
  try {
    let r = await A().Connect(id);
    if (r.hostKey) {
      const ok = await confirmBox(r.hostKey.cert ? t("Unverified certificate") : t("Unknown server"), r.hostKey.cert
        ? t("The certificate of <b>{0}</b> is not signed by a trusted authority (own / self-signed). Certificate fingerprint:<br><br><code>{1}</code><br><br>Trust and remember it? (If the certificate changes later, Tenaxfer will not connect and will warn you.)", esc(r.hostKey.host), esc(r.hostKey.fingerprint))
        : t("You are connecting to <b>{0}</b> for the first time. Server key fingerprint:<br><br><code>{1}</code><br><br>Trust and remember it? (If the server key changes later, Tenaxfer will not connect and will warn you.)", esc(r.hostKey.host), esc(r.hostKey.fingerprint)), t("Trust"));
      if (!ok) { updateConn(); return; }
      await A().AcceptHost(id, r.hostKey.fingerprint);
      r = await A().Connect(id);
    }
    if (r.megaCode) { // MEGA two-factor sign-in (asked only when MEGA has ended the kept session)
      const s = st.servers.find((x) => x.id === id);
      if (!(await megaCodeBox(s?.user || "", (code) => A().MegaSignIn(id, code)))) { updateConn(); return; }
      r = await A().Connect(id);
    }
    if (st.cur !== id) return;
    st.caps = r.caps || {};
    st.connected = true;
    updateConn();
    const s = st.servers.find((x) => x.id === id);
    panes.R.dir = "";
    // the last opened folder; if it does not exist, the nearest parent; otherwise the server start / home
    const last = localStorage.getItem(remoteKey(id)) || s?.remoteDir || r.home || "/";
    await panes.R.loadNearest(last, r.home || "/");
    if (s?.localDir) panes.L.load(s.localDir);
  } catch (e) {
    st.connected = false;
    updateConn();
    panes.R.render();
    fail(e);
  }
}

async function ifaceOptions(cur, curDesc, extra) {
  const list = (await A().Interfaces()) || [];
  let html = extra.map(([v, l]) => `<option value="${esc(v)}" data-desc="" ${cur === v ? "selected" : ""}>${esc(l)}</option>`).join("");
  let found = extra.some(([v]) => v === cur);
  for (const n of list) {
    const sel = !found && (n.name === cur || (curDesc && n.desc === curDesc));
    if (sel) found = true;
    const lbl = `${n.name}${n.desc && n.desc !== n.name ? " – " + n.desc : ""}${n.addrs?.length ? " (" + n.addrs.join(", ") + ")" : " (" + t("no IP") + ")"}`;
    html += `<option value="${esc(n.name)}" data-desc="${esc(n.desc || "")}" ${sel ? "selected" : ""}>${esc(lbl)}</option>`;
  }
  if (!found && cur) html += `<option value="${esc(cur)}" data-desc="${esc(curDesc || "")}" selected>${esc(cur)}${curDesc ? " – " + esc(curDesc) : ""} (${t("not connected now")})</option>`;
  return html;
}
const ifaceVal = (sel) => [sel.value, sel.selectedOptions[0]?.dataset.desc || ""];

// server types: SFTP is the default and primary one
const PROTOS = () => [["sftp", "SFTP (SSH)"], ["ftps", t("FTPS – FTP with encryption (AUTH TLS)")], ["ftpsi", t("FTPS implicit (port 990)")], ["ftp", t("FTP without encryption")],
  ["davs", "WebDAV (HTTPS) – Nextcloud, NAS…"], ["dav", t("WebDAV without encryption (HTTP)")], ["s3", "S3 – AWS, Backblaze B2, Wasabi, R2, MinIO…"], ["azure", "Azure Blob Storage"], ["mega", "MEGA (mega.nz)"], ["rclone", t("Cloud – OneDrive, Dropbox, Google Drive, Box, pCloud and more")], ["smb", t("SMB – Windows / NAS shared folder")],
  ["nntps", t("Usenet – news server (encrypted)")], ["nntp", t("Usenet – news server without encryption")]];
const PORT = { sftp: 22, ftp: 21, ftps: 21, ftpsi: 990, dav: 80, davs: 443, s3: 0, azure: 0, mega: 0, rclone: 0, smb: 445, nntps: 563, nntp: 119 };
const isNews = (s) => s && (s.proto === "nntps" || s.proto === "nntp");

// Settings: the news servers for .nzb in order – 1st = main, 2nd and 3rd = backups or "none".
function nzbOrderRows(cur) {
  const news = st.servers.filter(isNews);
  if (!news.length) return "";
  const opt = (s, v) => `<option value="${esc(s.id)}" ${v === s.id ? "selected" : ""}>${esc(s.name || s.host)}</option>`;
  const sel = (i) => {
    const v = cur[i] || "";
    const first = i === 0 ? `<option value="">${t("automatic – the one chosen at the top, then all the others")}</option>` : `<option value="">${t("none")}</option>`;
    return `<select class="nzb-ord" data-i="${i}" ${i > 0 && !cur[0] ? "disabled" : ""}>${first}${news.map((s) => opt(s, v)).join("")}</select>`;
  };
  return `<div class="row"><label>${t("News servers in order")}</label><div class="nzb-order">
      <div class="inline"><span class="muted">1.</span>${sel(0)}</div>
      <div class="inline"><span class="muted">2.</span>${sel(1)}</div>
      <div class="inline"><span class="muted">3.</span>${sel(2)}</div></div>
    <div class="hint">${t("What the 1st server does not have comes from the 2nd, then the 3rd. A news server not chosen here is never used for .nzb files.")}</div></div>`;
}
function nzbOrderValue(m) {
  const v = $$(".nzb-ord", m).map((x) => x.value);
  if (!v.length || !v[0]) return [];
  return [...new Set(v.filter(Boolean))];
}
// 2nd / 3rd only make sense with a 1st one chosen
document.addEventListener("change", (e) => {
  if (!e.target.classList?.contains("nzb-ord")) return;
  const all = $$(".nzb-ord");
  const off = !all[0]?.value;
  all.slice(1).forEach((x) => { x.disabled = off; if (off) x.value = ""; });
});
const PROTO_HINT = {
  ftp: "Warning: the password and data travel unencrypted. Files are verified by hash only if the server supports HASH, otherwise by data samples.",
  ftps: "Files are verified by hash when the server supports it (FileZilla Server, ProFTPD…), otherwise by data samples. Uploads use one stream and resume.",
  ftpsi: "Files are verified by hash when the server supports it, otherwise by data samples. Uploads use one stream and resume.",
  dav: "Warning: the password and data travel unencrypted. Files are verified by data samples. An interrupted upload starts over.",
  davs: "Files are verified by data samples (WebDAV provides no hash). An interrupted upload starts over.",
  s3: "Folders = buckets and prefixes. Verified by MD5 (ETag), large objects by data samples. An interrupted upload starts over. Google Cloud Storage: server storage.googleapis.com and an HMAC key (Cloud Storage → Settings → Interoperability).",
  rclone: "Most services sign you in in your browser – Tenaxfer never sees that password; the rest with an app password or a key. Tenaxfer keeps only the sign-in, encrypted. Works through rclone (a free tool, downloaded on first use, about 32 MB). Verified by the service's own checksum. An interrupted download resumes, an interrupted upload starts over.",
  mega: "Sign in with the e-mail and password of your MEGA account; with two-factor sign-in Tenaxfer asks for the code when connecting. Data is encrypted on this PC; files are verified by MEGA's own checksum. An interrupted download resumes, an interrupted upload starts over.",
  azure: "Folders = containers and prefixes. Sign in with the storage account name and an access key, or a SAS token. Verified by MD5. An interrupted upload starts over.",
  smb: "Files are verified by data samples. SMB is usually blocked on the internet – use it at home or over a VPN.",
  nntps: "Downloads the files of .nzb files (no unpacking or repair). Every article is checked by its CRC32; an interrupted download continues from the articles already on disk. What this server lacks is fetched from your other news servers.",
  nntp: "Warning: the password and data travel unencrypted. Downloads the files of .nzb files (no unpacking or repair); every article is checked by its CRC32.",
};

// Servers: every saved server in a list (left), the selected one's settings (right) – like FileZilla's
// Site Manager. Type is chosen for a new server; any server can be tested before saving. Changes to several
// servers are kept until Save / Connect (Cancel drops them all).
const srvLabel = (s) => s.proto === "rclone" ? s.host : s.proto === "mega" ? `mega://${s.user}` : `${s.proto ? s.proto : "sftp"}://${s.user ? s.user + "@" : ""}${s.host}`;
const blankServer = () => ({ proto: "", name: "", host: "", port: 22, user: "", auth: "password", keyPath: "", remoteDir: "", localDir: "", interface: "", ifaceDesc: "", path: "", region: "", backend: "" });

async function editServer(start, addNew = false) {
  // drafts: one per server shown (saved ones + new ones); .srv = values in the form, .secret = typed password
  const drafts = st.servers.map((s) => ({ key: s.id, orig: s, srv: { ...s }, secret: "", isNew: false }));
  let nNew = 0;
  const addDraft = (base) => {
    const d = { key: "new" + ++nNew, orig: null, srv: { ...(base || blankServer()), id: "" }, secret: base ? "" : "", isNew: true };
    if (base) d.srv.name = base.name ? base.name + " (" + t("copy") + ")" : "";
    drafts.push(d);
    return d;
  };
  let cur = addNew || !drafts.length ? addDraft() : drafts.find((d) => d.key === start?.id) || drafts[0];
  const dirty = (d) => d.isNew || d.secret !== "" || JSON.stringify(normSrv(d.srv)) !== JSON.stringify(normSrv(d.orig));
  // a new entry nothing was filled in yet (e.g. the one the dialog opens with when there is no server): never
  // blocks saving the others, and "New server" reuses it instead of adding a second empty one
  const blank = (d) => d.isNew && !d.secret && !["host", "user", "name"].some((k) => String(d.srv[k] || "").trim()) && (d.srv.proto || "sftp") === (blankServer().proto || "sftp");

  const res = await modal(`
    <h2>${t("Servers")}</h2>
    <div class="srvman">
      <div class="srvlist"><ul id="sm-list" tabindex="0"></ul>
        <div class="srvlist-btns"><button class="ghost" id="sm-new">${t("New server")}</button><button class="ghost" id="sm-dup">${t("Duplicate")}</button><button class="ghost" id="sm-del" style="color:var(--err)">${t("Delete")}</button></div></div>
      <div class="srvform" id="sm-form"></div>
    </div>
    <div class="srvtest" id="sm-test" hidden></div>
    <div class="foot"><button class="ghost" id="sm-testbtn">${t("Test")}</button>
      <button class="ghost" data-x="0">${t("Cancel")}</button><button class="ghost" id="sm-save">${t("Save")}</button><button id="sm-conn">${t("Save and connect")}</button></div>`,
    (m, close) => {
      const list = $("#sm-list", m), form = $("#sm-form", m), out = $("#sm-test", m);
      const status = (html, kind) => { out.hidden = !html; out.className = "srvtest " + (kind || ""); out.innerHTML = html || ""; };
      // updated in place: re-creating the rows while the mouse is pressed on one would lose that click
      // (leaving a field fires "change" → renderList between mousedown and click)
      const renderList = () => {
        const lis = [...list.children];
        if (lis.length !== drafts.length || lis.some((li, i) => li.dataset.k !== drafts[i].key))
          list.innerHTML = drafts.map((d) => `<li data-k="${d.key}"><b></b><span></span></li>`).join("");
        drafts.forEach((d, i) => {
          const li = list.children[i];
          li.classList.toggle("sel", d === cur);
          setT($("b", li), (d.srv.name || d.srv.host || t("New server")) + (dirty(d) ? " •" : ""));
          setT($("span", li), d.srv.host ? srvLabel(d.srv) : t("not filled in yet"));
        });
        $("#sm-dup", m).disabled = !cur; $("#sm-del", m).disabled = !cur;
        $("#sm-testbtn", m).disabled = $("#sm-save", m).disabled = $("#sm-conn", m).disabled = !cur;
      };
      // the form is built asynchronously: only the latest show() fills it – an earlier one finishing later
      // (a slow machine, quick clicks) must not replace a form that is already being typed into
      let showSeq = 0;
      const show = async (d) => {
        const my = ++showSeq;
        if (cur && form.firstChild) readInto(cur);
        cur = d; status("");
        delete $("#sm-del", m).dataset.armed; $("#sm-del", m).textContent = t("Delete");
        renderList();
        const html = d ? await serverForm(d) : `<p class="muted">${t("No server yet – add one with “New server”.")}</p>`;
        if (my !== showSeq) return;
        form.innerHTML = html;
        if (d) bindServerForm(form, d, () => { readInto(d); renderList(); });
        $("#f-host", form)?.focus();
      };
      const readInto = (d) => { if (!$("#f-host", form)) return; const r = readServerForm(form, d); d.srv = r.srv; d.secret = r.secret; };
      list.onclick = (e) => { const li = e.target.closest("li"); if (li) show(drafts.find((d) => d.key === li.dataset.k)); };
      list.onkeydown = (e) => {
        if (e.key !== "ArrowDown" && e.key !== "ArrowUp") return;
        e.preventDefault();
        const i = drafts.indexOf(cur) + (e.key === "ArrowDown" ? 1 : -1);
        if (drafts[i]) show(drafts[i]).then(() => list.focus());
      };
      $("#sm-new", m).onclick = () => {
        readInto(cur);
        const d = drafts.find(blank) || addDraft();
        if (d === cur && form.firstChild) return $("#f-host", form)?.focus(); // already shown – keep what is typed
        show(d);
      };
      $("#sm-dup", m).onclick = () => { readInto(cur); show(addDraft(cur.srv)); };
      $("#sm-del", m).onclick = async (e) => {
        const b = e.currentTarget;
        if (cur.isNew) { drafts.splice(drafts.indexOf(cur), 1); return show(drafts[0] || null); }
        if (!b.dataset.armed) { b.dataset.armed = "1"; b.textContent = t("Really delete “{0}”?", cur.orig.name); return; }
        try {
          if (st.cur === cur.key) disconnect();
          await A().DeleteServer(cur.key);
          if (st.cur === cur.key) st.cur = "";
          drafts.splice(drafts.indexOf(cur), 1);
          await loadServers(); panes.R.render();
          show(drafts[0] || null);
        } catch (err) { status(esc(String(err?.message || err)), "bad"); delete b.dataset.armed; b.textContent = t("Delete"); }
      };
      const runTest = async (code) => {
        readInto(cur);
        const d = cur, r = readServerForm(form, d);
        if (r.error) return status(esc(r.error), "bad");
        status(t("Testing the connection…"), "busy");
        try {
          let hk = await A().TestServer({ ...r.srv, id: d.isNew ? "" : d.key }, r.secret, r.setSecret, code || "");
          if (hk?.megaCode) { // MEGA two-factor sign-in: the code right here
            status(`${hk.codeError ? `<span class="bad">✗ ${esc(hk.codeError)}</span><br>` : ""}${t("MEGA asks for the code from your authenticator app.")}
              <div class="inline"><input type="text" id="sm-mfa" inputmode="numeric" autocomplete="one-time-code" maxlength="8" placeholder="${t("Code")}"><button id="sm-mfa-ok">${t("Sign in")}</button></div>`, "warn");
            const i = $("#sm-mfa", m), go = () => i.value.trim() && runTest(i.value.trim());
            i.focus(); i.onkeydown = (e) => { if (e.key === "Enter") go(); };
            $("#sm-mfa-ok", m).onclick = go;
            return;
          }
          if (hk) {
            status(`${hk.cert ? t("The certificate of <b>{0}</b> is not signed by a trusted authority.", esc(hk.host)) : t("Server <b>{0}</b> is new to this PC.", esc(hk.host))} ${t("Fingerprint:")}<br><code>${esc(hk.fingerprint)}</code><br><button id="sm-trust">${t("Trust and test again")}</button>`, "warn");
            $("#sm-trust", m).onclick = async () => { await A().TrustTestedHost(hk.fingerprint); runTest(); };
            return;
          }
          if (cur === d) status("✓ " + (isNews(r.srv) ? t("Works – signed in to the news server.") : t("Works – signed in and the folder can be read.")), "ok");
        } catch (err) { if (cur === d) status("✗ " + esc(String(err?.message || err)), "bad"); }
      };
      $("#sm-testbtn", m).onclick = () => runTest();
      const saveAll = async () => {
        readInto(cur);
        for (const d of drafts.filter((d) => dirty(d) && !blank(d))) {
          const r = readServerForm(null, d);
          if (r.error) { await show(d); status(esc(r.error), "bad"); return false; }
          try {
            const saved = await A().SaveServer({ ...r.srv, id: d.isNew ? "" : d.key }, r.secret, r.setSecret);
            if (st.connected && st.cur === saved.id) disconnect();
            d.key = saved.id; d.orig = saved; d.srv = { ...saved }; d.secret = ""; d.isNew = false;
          } catch (err) { await show(d); status(esc(String(err?.message || err)), "bad"); return false; }
        }
        return true;
      };
      $("#sm-save", m).onclick = async () => { if (await saveAll()) close({ saved: true }); };
      $("#sm-conn", m).onclick = async () => { const d = cur; if (await saveAll()) close({ saved: true, connect: d.key }); };
      $('[data-x="0"]', m).onclick = () => close(null);
      show(cur);
    }, true);
  A().RcloneCancelSignIn(); // closed while waiting for the browser
  await loadServers(); panes.R.render();
  if (res?.connect) {
    if (st.connected) disconnect();
    st.cur = res.connect;
    localStorage.setItem("tenaxfer.server", st.cur);
    await loadServers();
    connect();
  } else if (res?.saved && st.cur && !st.connected) connect();
}

// the fields that matter for "changed?" (the form fills in a few defaults)
const normSrv = (s) => s && { proto: s.proto || "", name: s.name || "", host: s.host || "", port: +s.port || 0, user: s.user || "", auth: s.auth || "password", keyPath: s.keyPath || "",
  remoteDir: s.remoteDir || "", localDir: s.localDir || "", interface: s.interface || "", ifaceDesc: s.interface ? s.ifaceDesc || "" : "", path: s.path || "", region: s.region || "", conns: +s.conns || 0, backend: s.backend || "" };

let rcloneSvc = null;
async function rcloneOpts(cur) {
  rcloneSvc ||= await A().RcloneServices();
  // grouped – the big ones first, the rest by how you sign in (not one long list)
  const groups = [["popular", t("Most used")], ["browser", t("More – sign-in in the browser")], ["login", t("More – name and password or a key")]];
  return `<option value="" ${cur ? "" : "selected"} disabled>${t("choose…")}</option>` + groups.map(([g, label]) => {
    const l = rcloneSvc.filter((r) => r.group === g);
    return l.length ? `<optgroup label="${esc(label)}">${l.map((r) => `<option value="${esc(r.backend)}" ${r.backend === cur ? "selected" : ""}>${esc(r.name)}</option>`).join("")}</optgroup>` : "";
  }).join("");
}
// what the chosen service asks for (a name and password, a key, Google Drive's own app) – only to sign in
function rcloneFields(backend, kept) {
  const svc = rcloneSvc?.find((r) => r.backend === backend);
  if (!svc?.fields?.length) return "";
  const rows = svc.fields.map((f) => `<div class="row"><label>${t(f.label)}</label><input type="${f.secret ? "password" : "text"}" data-k="${esc(f.key)}" autocomplete="off" spellcheck="false" placeholder="${f.keep && kept ? t("unchanged") : ""}"></div>`).join("");
  const hint = svc.hint ? t(svc.hint, `<a href="#" class="rguide">${t("guide")}</a>`) : t("Filled in to sign in; Tenaxfer keeps only the sign-in, encrypted.");
  return rows + `<div class="row"><label></label><div class="hint" style="margin:0">${hint}</div></div>`;
}
const GAPP_GUIDE = "https://github.com/trelowney/tenaxfer#google-drive";

async function serverForm(d) {
  const s = d.srv, isNew = d.isNew;
  const pr0 = s.proto || "sftp";
  const protoOpts = PROTOS().map(([v, l]) => `<option value="${v}" ${v === pr0 ? "selected" : ""}>${l}</option>`).join("");
  const ifOpts = await ifaceOptions(s.interface || "", s.ifaceDesc, [["", t("As in Settings")], ["-", t("Automatic (as Windows decides)")]]);
  return `
    <div class="row"><label>${t("Type")}</label><select id="f-proto">${protoOpts}</select>
      <div class="hint" id="h-proto"></div></div>
    <div class="row" id="r-backend"><label>${t("Service")}</label><select id="f-backend">${await rcloneOpts(s.backend)}</select></div>
    <div id="r-rfields"></div>
    <div class="row" id="r-signin"><label>${t("Account")}</label><div class="inline"><span id="signin-st" class="muted"></span><button id="f-signin">${t("Sign in")}</button></div></div>
    <div class="row"><label>${t("Name")}</label><input type="text" id="f-name" value="${esc(s.name)}" placeholder="${t("e.g. Seedbox (optional)")}"></div>
    <div class="row"><label>${t(t("Server"))}</label><input type="text" id="f-host" value="${esc(s.host)}" placeholder="${t("example.com or IP")}" spellcheck="false"></div>
    <div class="row"><label>${t(t("Port"))}</label><input type="number" id="f-port" value="${s.port || ""}" min="1" max="65535" placeholder="${t("default")}"></div>
    <div class="row" id="r-path"><label>${t("Path (root)")}</label><input type="text" id="f-path" value="${esc(s.path || "")}" placeholder="${t("e.g. /remote.php/dav/files/name")}" spellcheck="false">
      <div class="hint">${t("The part of the address after the server where WebDAV starts (Nextcloud: /remote.php/dav/files/&lt;name&gt;). Empty = root.")}</div></div>
    <div class="row" id="r-region"><label>${t(t("Region"))}</label><input type="text" id="f-region" value="${esc(s.region || "")}" placeholder="${t("e.g. eu-central-1 (optional)")}" spellcheck="false"></div>
    <div class="row"><label id="l-user">${t("User")}</label><input type="text" id="f-user" value="${esc(s.user)}" spellcheck="false"></div>
    <div class="row" id="r-auth"><label>${t("Sign-in")}</label><select id="f-auth">
      <option value="password" ${s.auth !== "key" ? "selected" : ""}>${t("Password")}</option>
      <option value="key" ${s.auth === "key" ? "selected" : ""}>${t("SSH key")}</option></select></div>
    <div class="row" id="r-key"><label>${t("Key file")}</label><div class="inline"><input type="text" id="f-key" value="${esc(s.keyPath)}" spellcheck="false"><button class="ghost" id="pickKey">${t("Browse…")}</button></div>
      <div class="hint">${t("OpenSSH format (id_ed25519, id_rsa). Convert a PuTTY .ppk in PuTTYgen (Conversions → Export OpenSSH key).")}</div></div>
    <div class="row"><label id="l-secret">${t("Password")}</label><input type="password" id="f-secret" value="${esc(d.secret)}" placeholder="${isNew ? "" : t("unchanged")}"></div>
    <div class="row" id="r-conns"><label>${t("Connections")}</label><input type="number" id="f-conns" value="${s.conns || ""}" min="1" max="100">
      <div class="hint" id="h-conns"></div></div>
    <div class="row"><label></label><div class="hint" style="margin:0">${t("Stored encrypted in Tenaxfer's data folder (not in Windows).")}</div></div>
    <div class="section">${t("Default folders and network")}</div>
    <div class="row" id="r-rdir"><label>${t("On the server")}</label><input type="text" id="f-rdir" value="${esc(s.remoteDir)}" placeholder="${t("home folder")}" spellcheck="false"></div>
    <div class="row"><label>${t("On this PC")}</label><div class="inline"><input type="text" id="f-ldir" value="${esc(s.localDir)}" placeholder="${t("unchanged")}" spellcheck="false"><button class="ghost" id="pickL">${t("Browse…")}</button></div></div>
    <div class="row"><label>${t("Network interface")}</label><select id="f-if">${ifOpts}</select></div>`;
}

function bindServerForm(m, d, changed) {
  const auth = $("#f-auth", m), proto = $("#f-proto", m), port = $("#f-port", m);
  let prev = proto.value;
  const upd = () => {
    const p = proto.value, sftp = p === "sftp";
    $("#r-auth", m).style.display = sftp ? "" : "none";
    $("#r-key", m).style.display = sftp && auth.value === "key" ? "" : "none";
    $("#r-path", m).style.display = p === "dav" || p === "davs" ? "" : "none";
    $("#r-region", m).style.display = p === "s3" ? "" : "none";
    const news = p === "nntps" || p === "nntp";
    // connections: every server has its own number; empty = news 8 / others the default from before
    const defConns = st.settings?.maxConnsPerServer || 12;
    $("#f-conns", m).placeholder = news ? "8" : t("default: {0}", defConns);
    $("#h-conns", m).textContent = news
      ? t("How many connections your Usenet provider allows (often 20–50). Fewer is gentler on a slow or mobile link.")
      : t("How many connections at once this server allows (some allow only a few). Empty = {0}.", defConns);
    $("#r-rdir", m).style.display = news ? "none" : "";
    const mega = p === "mega", cloud = p === "rclone"; // one service / sign-in in the browser: no address or port
    $("#f-host", m).closest(".row").style.display = mega || cloud ? "none" : "";
    $("#f-port", m).closest(".row").style.display = mega || cloud ? "none" : "";
    $("#f-user", m).closest(".row").style.display = cloud ? "none" : "";
    $("#f-secret", m).closest(".row").style.display = cloud ? "none" : "";
    $("#r-backend", m).style.display = $("#r-signin", m).style.display = cloud ? "" : "none";
    const rf = $("#r-rfields", m), be = cloud ? $("#f-backend", m).value : "";
    if (rf.dataset.b !== be) { // re-drawn only when the service changes (keeps what is typed)
      rf.dataset.b = be;
      rf.innerHTML = rcloneFields(be, !d.isNew && d.orig?.backend === be);
      $$(".rguide", rf).forEach((a) => (a.onclick = (e) => { e.preventDefault(); window.runtime.BrowserOpenURL(GAPP_GUIDE); }));
    }
    $("#f-if", m).closest(".row").style.display = cloud ? "none" : ""; // a connection inside this PC
    if (cloud) signinState();
    $("#l-user", m).textContent = p === "s3" ? "Access key" : p === "azure" ? t("Storage account") : p === "mega" ? t("E-mail") : t("User");
    $("#l-secret", m).textContent = sftp && auth.value === "key" ? t("Key passphrase") : p === "s3" ? "Secret key" : p === "azure" ? t("Access key or SAS") : t("Password");
    $("#h-proto", m).textContent = t(PROTO_HINT[p] || "");
    $("#f-host", m).placeholder = p === "s3" ? "s3.eu-central-1.amazonaws.com (http://… = " + t("no TLS") + ")" : p === "azure" ? t("empty = <account>.blob.core.windows.net") : t("example.com or IP");
    $("#f-user", m).placeholder = p === "smb" ? t("user or DOMAIN\\user") : "";
    $("#f-rdir", m).placeholder = p === "s3" ? t("/bucket/folder") : p === "azure" ? t("/container/folder") : p === "mega" ? t("empty = Cloud Drive") : p === "rclone" ? t("empty = the whole drive") : p === "smb" ? t("/share") : t("home folder");
    // port: default by type (keep a custom one)
    if (!port.value || +port.value === PORT[prev]) port.value = PORT[p] || "";
    prev = p;
  };
  // cloud through rclone: the sign-in happens in the browser; the entry is saved first (it needs an id)
  const signinState = async () => {
    const el = $("#signin-st", m), b = $("#f-signin", m);
    if (b.dataset.busy) return;
    const ok = !d.isNew && d.orig?.backend === $("#f-backend", m).value && await A().RcloneSignedIn(d.key);
    el.textContent = ok ? "✓ " + t("signed in") : t("not signed in");
    el.className = ok ? "ok" : "muted";
    b.textContent = ok ? t("Sign in again") : t("Sign in");
  };
  $("#f-backend", m).onchange = () => { upd(); changed(); };
  $("#f-signin", m).onclick = async () => {
    const b = $("#f-signin", m), el = $("#signin-st", m);
    if (b.dataset.busy) { A().RcloneCancelSignIn(); return; }
    const r = readServerForm(m, d);
    if (r.error) { el.textContent = r.error; el.className = "bad"; return; }
    b.dataset.busy = "1"; b.textContent = t("Cancel");
    const svc = rcloneSvc?.find((x) => x.backend === r.srv.backend);
    el.textContent = svc?.group === "login" ? t("Signing in…") : t("Waiting for the browser – allow access there…"); el.className = "busy";
    try {
      // saved first (the sign-in belongs to an entry) – a failed sign-in then leaves one saved entry, not one per try
      const saved = await A().SaveServer({ ...r.srv, id: d.isNew ? "" : d.key }, "", false);
      if (st.connected && st.cur === saved.id) disconnect();
      Object.assign(d, { key: saved.id, orig: saved, srv: { ...saved }, secret: "", isNew: false });
      $("#f-name", m).value = saved.name; // the name filled in on saving (the service)
      changed();
      const vals = {};
      $$("#r-rfields [data-k]", m).forEach((i) => (vals[i.dataset.k] = i.value));
      await A().RcloneSignIn(saved.id, vals);
      $$("#r-rfields [data-k]", m).forEach((i) => { i.value = ""; if (i.placeholder === "" && rcloneSvc?.find((x) => x.backend === saved.backend)?.fields?.find((f) => f.key === i.dataset.k)?.keep) i.placeholder = t("unchanged"); });
      delete b.dataset.busy;
      await signinState();
      changed();
      await loadServers();
    } catch (err) {
      delete b.dataset.busy;
      await signinState();
      const msg = String(err?.message || err);
      el.textContent = msg === "cancelled" ? t("Sign-in cancelled") : "✗ " + msg;
      el.className = msg === "cancelled" ? "muted" : "bad";
    }
  };
  auth.onchange = upd; proto.onchange = upd; upd();
  m.oninput = changed; m.onchange = changed;
  $("#pickKey", m).onclick = async () => { const f = await A().PickKeyFile(); if (f) { $("#f-key", m).value = f; changed(); } };
  $("#pickL", m).onclick = async () => { const p = await A().PickFolder(t("Default folder on this PC")); if (p) { $("#f-ldir", m).value = p; changed(); } };
}

// the form → a server (m == null: from the draft as it was last read)
function readServerForm(m, d) {
  let srv = d.srv, secret = d.secret;
  if (m) {
    const proto = $("#f-proto", m).value, news = proto === "nntps" || proto === "nntp";
    const [ifn, ifd] = ifaceVal($("#f-if", m));
    secret = $("#f-secret", m).value;
    srv = { ...d.srv, proto: proto === "sftp" ? "" : proto, name: $("#f-name", m).value.trim(), host: $("#f-host", m).value.trim(),
      port: +$("#f-port", m).value || 0, user: $("#f-user", m).value.trim(), auth: proto === "sftp" ? $("#f-auth", m).value : "password",
      path: $("#f-path", m).value.trim(), region: $("#f-region", m).value.trim(),
      keyPath: $("#f-key", m).value.trim(), remoteDir: $("#f-rdir", m).value.trim(), localDir: $("#f-ldir", m).value.trim(),
      interface: ifn, ifaceDesc: ifd, conns: news ? Math.max(1, Math.min(100, +$("#f-conns", m).value || 8)) : +$("#f-conns", m).value ? Math.max(1, Math.min(100, +$("#f-conns", m).value)) : 0 };
  }
  if (srv.proto === "mega") srv = { ...srv, host: "mega.nz", port: 0 };
  if (srv.proto === "rclone") { // the service is the address; the sign-in (not a password) is the secret
    const backend = m ? $("#f-backend", m).value : srv.backend;
    const svc = rcloneSvc?.find((r) => r.backend === backend);
    srv = { ...srv, backend, host: svc ? svc.name : "", port: 0, user: "", auth: "password", keyPath: "" };
    return { srv, secret: "", setSecret: false, error: svc ? "" : t("Choose the cloud service") };
  }
  if (!srv.host && srv.proto === "azure" && srv.user) srv = { ...srv, host: srv.user + ".blob.core.windows.net" };
  const news = isNews(srv);
  const error = !srv.host || (!srv.user && !news) ? t("Fill in the server and user") : "";
  return { srv, secret, setSecret: d.isNew || secret !== "", error };
}

/* =========================================================
   Transfers: tabs, groups (folders), selection, keys
   ========================================================= */
const statusLabel = new Proxy({}, { get: (_, k) => ({ queued: t("waiting"), running: "", retrying: t("resuming"), verifying: t("verifying"), spare: t("in reserve"), repairing: t(".par2 check"), paused: t("stopped"), done: t("done"), error: t("error") })[k] });
const ACTIVE = ["running", "retrying", "verifying", "repairing"];
const STOPPABLE = ["running", "retrying", "verifying", "queued"];
// Done and failed have their own tabs. The queue takes done items only for folder totals (progress, remaining) – it does not show them.
const inTab = (it, tab) => (tab === "done" ? it.status === "done" : tab === "error" ? it.status === "error" : it.status !== "error");

$$(".tab").forEach((tab) => (tab.onclick = () => {
  st.tab = tab.dataset.tab;
  $$(".tab").forEach((x) => x.classList.toggle("active", x === tab));
  st.qsel.clear();
  $("#trList").innerHTML = "";
  renderQueue();
}));
$("#transfers").addEventListener("mousedown", (e) => { if (!e.target.closest("input, select")) setFocus("Q"); }, true);

// rows: a group (downloaded folder) or a single file; a group's files only when it is expanded
function buildRows() {
  let items = st.queue.filter((it) => inTab(it, st.tab));
  if (st.qfilter) { // search: a flat list of matching files (also from folders)
    const f = st.qfilter.toLowerCase();
    return items.filter((it) => (st.tab !== "queue" || it.status !== "done") && (it.name.toLowerCase().includes(f) || (it.group || "").toLowerCase().includes(f) || it.remote.toLowerCase().includes(f)));
  }
  const rows = [];
  const groups = new Map();
  for (const it of items) {
    if (it.groupId) {
      let g = groups.get(it.groupId);
      if (!g) { g = { isGroup: true, id: "g:" + it.groupId, gid: it.groupId, name: it.group, dir: it.dir, serverName: it.serverName, items: [] }; groups.set(it.groupId, g); rows.push(g); }
      g.items.push(it);
    } else rows.push(it);
  }
  const fin = (r) => (r.isGroup ? r.items.every((x) => x.status === "done") : r.status === "done") ? 1 : 0;
  const doneLast = (a) => a.map((r, i) => [r, i]).sort((x, y) => fin(x[0]) - fin(y[0]) || x[1] - y[1]).map((x) => x[0]);
  const out = [];
  const hideDone = st.tab === "queue"; // done items are in the Done tab
  for (const r of doneLast(rows)) {
    if (hideDone && fin(r)) continue;
    if (r.isGroup && r.items.length === 1) { out.push(r.items[0]); continue; }
    out.push(r);
    if (r.isGroup && st.expanded.has(r.gid)) {
      const MAX = 400;
      const kids = hideDone ? r.items.filter((x) => x.status !== "done") : doneLast(r.items);
      kids.slice(0, MAX).forEach((it) => out.push({ ...it, child: true, id: it.id }));
      if (kids.length > MAX) out.push({ more: true, id: "m:" + r.gid, n: kids.length - MAX });
    }
  }
  return out;
}

function groupAgg(g) {
  let outages = 0, downMs = 0;
  for (const it of g.items) { outages += it.outages || 0; downMs += it.downMs || 0; }
  let size = 0, done = 0, speed = 0, avg = 0, nDone = 0, nErr = 0, nRetry = 0, nRun = 0, nPause = 0, nQueue = 0, nRep = 0;
  for (const it of g.items) {
    if (it.status === "spare") continue; // recovery files in reserve: not part of the download (yet)
    if (it.status === "repairing") nRep++;
    size += it.size; done += it.done; speed += it.speed || 0;
    if (ACTIVE.includes(it.status)) avg += itemAvg(it);
    if (it.status === "done") nDone++; else if (it.status === "error") nErr++; else if (it.status === "retrying") nRetry++;
    else if (ACTIVE.includes(it.status)) nRun++; else if (it.status === "paused") nPause++; else nQueue++;
  }
  const status = nRetry ? "retrying" : nRun > nRep ? "running" : nRep ? "repairing" : nQueue ? "queued" : nPause ? "paused" : nErr ? "error" : "done";
  return { size, done, speed, avg, status, nDone, nErr, nRun, nRetry, n: g.items.length, outages, downMs };
}

const avgSpeed = new Map(); // id → moving average of speed
function updateAvg(q) {
  const seen = new Set();
  for (const it of q) {
    if (!ACTIVE.includes(it.status)) continue;
    seen.add(it.id);
    const v = it.speed || 0, a = avgSpeed.get(it.id);
    avgSpeed.set(it.id, a == null ? v : a * 0.96 + v * 0.04);
  }
  for (const id of avgSpeed.keys()) if (!seen.has(id)) avgSpeed.delete(id);
}
const itemAvg = (it) => avgSpeed.get(it.id) ?? (it.speed || 0);

const qIds = (row) => (row.isGroup ? row.items.map((x) => x.id) : [row.id]);

function renderQueue() {
  const box = $("#trList");
  const counts = { queue: 0, done: 0, error: 0 };
  for (const it of st.queue) counts[it.status === "done" ? "done" : it.status === "error" ? "error" : "queue"]++;
  $$(".tab").forEach((tab) => {
    const k = tab.dataset.tab;
    const n = k === "edits" ? st.edits.length : counts[k];
    const s = $(".n", tab);
    s.textContent = n ? `(${n})` : "";
    s.classList.toggle("has", k === "error" && n > 0);
  });
  summary();
  if (st.tab === "edits") return renderEdits();
  const out = buildRows();
  if (!out.length) {
    box.innerHTML = `<div class="tr-empty">${st.qfilter ? t("Nothing matches the search.") : st.tab === "queue" ? t("The queue is empty. Select files or folders and choose Download / Upload, or drag them from one panel to the other.") : st.tab === "done" ? t("Nothing finished yet.") : t("No errors.")}</div>`;
    return;
  }
  $(".tr-empty", box)?.remove();
  $$(".tr[data-l]", box).forEach((x) => x.remove());
  const now = Date.now();
  const seen = new Set();
  out.forEach((row, idx) => {
    const key = (row.child ? "c:" : "") + row.id;
    seen.add(key);
    let el = box.querySelector(`[data-id="${CSS.escape(key)}"]`);
    if (row.more) {
      if (!el) { el = document.createElement("div"); el.className = "more"; el.dataset.id = key; }
      el.textContent = t("… and {0} more files", row.n);
    } else {
      if (!el) {
        el = document.createElement("div");
        el.dataset.id = key;
        el.innerHTML = `<span class="tw"></span><span class="dir"></span>
          <div class="mid"><div class="l1"><span class="name"></span><span class="badge"></span><span class="stat"></span></div>
          <div class="l2"><div class="bar"><div></div></div></div><div class="msg"></div></div><div class="btns"></div>`;
      }
      fillRow(el, row, now);
    }
    if (box.children[idx] !== el) box.insertBefore(el, box.children[idx] || null);
  });
  $$("[data-id]", box).forEach((r) => { if (!seen.has(r.dataset.id)) r.remove(); });
}

const setT = (e, v) => { if (e.textContent !== v) e.textContent = v; };
const setA = (e, k, v) => { if (e[k] !== v) e[k] = v; };
function fillRow(el, row, now) {
  const g = row.isGroup ? groupAgg(row) : null;
  const status = g ? g.status : row.status;
  const size = g ? g.size : row.size, done = g ? g.done : row.done, speed = g ? g.speed : row.speed || 0;
  const ids = qIds(row);
  const selected = ids.length > 0 && ids.every((id) => st.qsel.has(id));
  const nobar = done <= 0 && !ACTIVE.includes(status); // waiting with nothing downloaded: an empty bar makes no sense
  setA(el, "className", `tr ${status}${row.child ? " child" : ""}${selected ? " sel" : ""}${nobar ? " nobar" : ""}`);
  setT($(".tw", el), row.isGroup ? (st.expanded.has(row.gid) ? "▾" : "▸") : "");
  setA($(".tw", el), "title", row.isGroup ? t("Expand / collapse (Enter, arrows ← →)") : "");
  setT($(".dir", el), row.dir === "down" ? "↓" : "↑");
  setA($(".dir", el), "title", row.dir === "down" ? t("download") : t("upload"));
  const nm = $(".name", el);
  const nmHtml = row.isGroup
    ? `${esc(row.name)}<small>${t("folder · {0}/{1} files", g.nDone, g.n)}${g.nErr ? " · " + t("{0} failed", g.nErr) : ""} · ${esc(row.serverName || "")}</small>`
    : `${esc(row.name)}${row.child ? "" : `<small>${esc(row.serverName || "")}</small>`}`;
  if (nm.innerHTML !== nmHtml) nm.innerHTML = nmHtml;
  setA(nm, "title", (!g && row.note ? row.note + "\n" : "") + (row.isGroup ? row.name : row.dir === "down" ? `${row.remote}\n→ ${row.local}` : `${row.local}\n→ ${row.remote}`));
  const pct = size > 0 ? (done / size) * 100 : status === "done" ? 100 : 0;
  const bar = $(".bar > div", el), tf = `scaleX(${(pct / 100).toFixed(3)})`;
  if (bar.style.transform !== tf) bar.style.transform = tf; // compositing only, no layout recalculation
  const b = $(".badge", el);
  setA(b, "className", "badge " + status);
  let lbl = statusLabel[status] ?? status;
  if (!g && status === "retrying" && row.nextTry > now) lbl += " " + t("in {0} s", Math.ceil((row.nextTry - now) / 1000));
  if (!g && status === "done") lbl = { ok: t("done · SHA-256 matches"), md5: t("done · MD5 matches"), mac: t("done · MEGA checksum matches"), sha1: t("done · SHA-1 matches"), sample: t("done · size and samples match"), skipped: t("done · not verified"), crc: t("done · every article checked (CRC32)"), par2: t("done · checked with .par2") }[row.verified] || t("done");
  if (g && status === "retrying") lbl = t("resuming ({0})", g.nRetry);
  if (!g && status === "verifying" && row.hashWait) lbl = t("waiting for verification");
  if (!g && status === "repairing" && row.note) lbl = row.note; // "checking 42 %" / "repairing 17 %"
  setA(b, "title", !g && status === "spare" ? t("A recovery file: downloaded only if the .par2 check finds something to repair.") : !g && status === "verifying" ? (row.hashWait ? t("Another file is being verified on the server right now. Only one at a time is verified so the server is not overloaded; this one is next.") : t("Comparing the SHA-256 checksum of the file on this PC and on the server.")) : "");
  setT(b, lbl);
  let s = t("{0} of {1}", bytes(done), bytes(size));
  if (size > 0 && status !== "done") s += " · " + t("{0}%", Math.floor(pct));
  const avg = g ? g.avg : itemAvg(row);
  if (ACTIVE.includes(status) && status !== "verifying" && status !== "repairing" && (speed > 0 || avg > 0)) {
    s += ` · ${bytes(speed)}/s`;
    if (avg > 0) s += " " + t("(avg {0}/s) · {1} left", bytes(avg), dur((size - done) / avg));
    if (!g && row.total > 1) s += " · " + t("{0}/{1} connections", row.active, row.total);
  }
  const outN = g ? g.outages : row.outages || 0, outMs = g ? g.downMs : row.downMs || 0;
  if (outN) s += " · " + t("outages {0}× ({1})", outN, dur(outMs / 1000) || "0 s");
  setT($(".stat", el), s);
  const msgEl = $(".msg", el);
  let msg = "", note = false;
  if (!g) {
    if (status === "retrying") msg = row.error ? t("{0} (attempt {1})", row.error, row.attempts) : "";
    else if (status === "error") msg = row.error || "";
    else if (row.note) { note = true; }
  } else if (g.nErr && st.tab !== "done") msg = t("{0} file(s) failed – details in the Errors tab", g.nErr);
  setT(msgEl, msg);
  msgEl.classList.toggle("note", note);
  const key = `${status}|${row.isGroup ? "g" : ""}|${row.dir}`;
  const btns = $(".btns", el);
  if (btns.dataset.k !== key) {
    btns.dataset.k = key;
    const bs = [];
    if (STOPPABLE.includes(status)) bs.push(`<button class="mini" data-a="stop" title="${t("Stop and disconnect (Space)")}">${t("Stop")}</button>`);
    if (["paused", "error"].includes(status)) bs.push(`<button class="mini" data-a="resume" title="${t("Continue where it stopped (Space)")}">${t("Resume")}</button>`);
    if (status === "done" && row.dir === "down" && !row.isGroup) bs.push(`<button class="mini" data-a="show" title="${t("Show in folder")}">${t("Folder")}</button>`);
    bs.push(`<button class="mini x" data-a="remove" title="${status === "done" ? t("Remove from list") : t("Remove from queue")} (Delete)">✕</button>`);
    btns.innerHTML = bs.join("");
  }
  el._row = row;
}

// average total speed over the last 5 minutes of transfer (from the graph) – like JDownloader
function avgTotal() {
  const p = speedPts.filter((x) => x.act);
  return p.length ? p.reduce((a, x) => a + x.v, 0) / p.length : 0;
}
// The queue toolbar wraps only by window width: the summary and tabs get a fixed width
// for the longest possible text, so changing counts/speed never re-wraps the bar.
async function fixHeadWidths() {
  try { await document.fonts.ready; } catch {}
  const sum = $("#trSummary"), tabs = $(".tr-head .tabs");
  const keepS = sum.textContent, ns = $$(".tab .n", tabs), keepN = ns.map((n) => n.textContent);
  sum.style.width = tabs.style.width = "";
  sum.textContent = t("running {0}, waiting {1}", 12, 999) + " · " + t("now {0}/s", "1 023,9 MB") + " · " + t("avg {0}/s · {1} left in total ({2})", "1 023,9 MB", "99 h 59 min", "1 023,9 MB");
  ns.forEach((n) => (n.textContent = "(999)"));
  sum.style.width = Math.ceil(sum.scrollWidth) + 2 + "px";
  tabs.style.width = Math.ceil(tabs.getBoundingClientRect().width) + 1 + "px";
  sum.textContent = keepS; ns.forEach((n, i) => (n.textContent = keepN[i]));
}

function summary() {
  let speed = 0, act = 0, left = 0, waiting = 0;
  for (const it of st.queue) {
    if (ACTIVE.includes(it.status)) { act++; speed += it.speed || 0; }
    if (it.status === "queued") waiting++;
    if (!["done", "error", "paused"].includes(it.status)) left += Math.max(0, it.size - it.done);
  }
  const avg = avgTotal();
  const el = $("#trSummary");
  if (!act && !waiting) { el.textContent = ""; return; }
  el.textContent = (waiting ? t("running {0}, waiting {1}", act, waiting) : t("running {0}", act)) + " · " + t("now {0}/s", bytes(speed)) +
    (avg > 0 ? " · " + t("avg {0}/s · {1} left in total ({2})", bytes(avg), dur(left / avg), bytes(left)) : left > 0 ? " · " + t("{0} left in total", bytes(left)) : "");
  el.title = t("{0} left to transfer (queue without stopped items)\nThe remaining time uses the average speed of the last 5 minutes, outages included.", bytes(left));
}

const toggleGroup = (row) => { st.expanded.has(row.gid) ? st.expanded.delete(row.gid) : st.expanded.add(row.gid); renderQueue(); };
const visibleRows = () => $$("#trList .tr").map((x) => x._row).filter(Boolean);

$("#trList").addEventListener("click", (e) => {
  const el = e.target.closest(".tr");
  if (!el || !el._row) return;
  const row = el._row;
  const btn = e.target.closest("button");
  if (btn) { if (btn.dataset.a) rowAction(btn.dataset.a, row); return; }
  if (e.target.closest(".tw") && row.isGroup) return toggleGroup(row);
  const rows = visibleRows();
  const ids = qIds(row);
  if (e.shiftKey && st.qanchor) {
    const a = rows.findIndex((r) => r.id === st.qanchor), b = rows.findIndex((r) => r.id === row.id);
    if (!MOD(e)) st.qsel.clear();
    rows.slice(Math.min(a, b), Math.max(a, b) + 1).forEach((r) => qIds(r).forEach((id) => st.qsel.add(id)));
  } else if (MOD(e)) {
    const all = ids.every((id) => st.qsel.has(id));
    ids.forEach((id) => (all ? st.qsel.delete(id) : st.qsel.add(id)));
    st.qanchor = row.id;
  } else {
    st.qsel = new Set(ids);
    st.qanchor = row.id;
  }
  renderQueue();
});
// Drag rows with the mouse to change the order (Queue tab): the selected rows move before / after the row
// under the pointer – a line shows where. A drag that does not move far enough is an ordinary click.
(() => {
  const box = $("#trList");
  let drag = null, eatClick = false;
  const line = document.createElement("div");
  line.className = "qdrop";
  const target = (ev) => {
    const el = document.elementFromPoint(ev.clientX, ev.clientY)?.closest("#trList .tr");
    if (!el?._row || el._row.more) return null;
    const r = el.getBoundingClientRect(), after = ev.clientY > r.top + r.height / 2;
    const ids = qIds(el._row);
    if (ids.some((id) => drag.ids.has(id))) return { el, none: true };
    return { el, after, id: after ? ids[ids.length - 1] : ids[0] };
  };
  const scroll = (ev) => {
    const r = box.getBoundingClientRect();
    if (ev.clientY < r.top + 24) box.scrollTop -= 12; else if (ev.clientY > r.bottom - 24) box.scrollTop += 12;
  };
  box.addEventListener("mousedown", (e) => {
    eatClick = false;
    if (e.button !== 0 || st.tab !== "queue" || e.shiftKey || MOD(e) || e.target.closest("button, .tw, input")) return;
    const el = e.target.closest(".tr");
    if (!el?._row || el._row.more) return;
    drag = { x: e.clientX, y: e.clientY, row: el._row, on: false };
    const mv = (ev) => {
      if (!drag.on) {
        if (Math.abs(ev.clientY - drag.y) + Math.abs(ev.clientX - drag.x) < 6) return;
        const ids = qIds(drag.row);
        if (!ids.every((id) => st.qsel.has(id))) { st.qsel = new Set(ids); st.qanchor = drag.row.id; renderQueue(); }
        drag.ids = new Set(st.qsel);
        drag.on = true;
        box.classList.add("dragging");
        box.appendChild(line);
      }
      ev.preventDefault();
      scroll(ev);
      const tg = (drag.tg = target(ev));
      line.hidden = !tg || tg.none;
      if (tg && !tg.none) {
        const r = tg.el.getBoundingClientRect(), b = box.getBoundingClientRect();
        line.style.top = (tg.after ? r.bottom : r.top) - b.top + box.scrollTop - 1 + "px";
      }
    };
    const up = () => {
      removeEventListener("mousemove", mv); removeEventListener("mouseup", up);
      if (drag?.on) {
        eatClick = true; // the click that follows this mouseup is not a selection click
        box.classList.remove("dragging"); line.remove();
        const tg = drag.tg;
        if (tg && !tg.none) A().Move([...drag.ids], (tg.after ? "after:" : "before:") + tg.id);
      }
      drag = null;
    };
    addEventListener("mousemove", mv); addEventListener("mouseup", up);
  });
  box.addEventListener("click", (e) => { if (eatClick) { e.stopImmediatePropagation(); eatClick = false; } }, true);
})();
$("#trList").addEventListener("dblclick", (e) => {
  const el = e.target.closest(".tr");
  if (!el || !el._row || e.target.closest("button")) return;
  const row = el._row;
  if (row.isGroup) return toggleGroup(row);
  if (row.status === "done" && row.dir === "down") A().OpenLocal(row.local);
});
$("#trList").addEventListener("contextmenu", (e) => {
  e.preventDefault();
  const el = e.target.closest(".tr");
  if (!el || !el._row) return;
  const ids = qIds(el._row);
  if (!ids.every((id) => st.qsel.has(id))) { st.qsel = new Set(ids); st.qanchor = el._row.id; renderQueue(); }
  const sel = selectedItems();
  const anyRun = sel.some((x) => STOPPABLE.includes(x.status));
  const anyStopped = sel.some((x) => ["paused", "error"].includes(x.status));
  const one = sel.length === 1 ? sel[0] : null;
  const q = st.tab === "queue";
  showMenu(e.clientX, e.clientY, [
    anyRun && { label: t("Stop"), key: t("Space"), run: () => A().Stop(sel.map((x) => x.id)) },
    anyStopped && { label: t("Resume"), key: t("Space"), run: () => A().Resume(sel.map((x) => x.id)) },
    sel.some((x) => ["queued", "paused", "error"].includes(x.status)) && { label: t("Start now (skip the queue)"), run: () => A().StartNow(sel.filter((x) => ["queued", "paused", "error"].includes(x.status)).map((x) => x.id)) },
    sel.some((x) => ["done", "error"].includes(x.status)) && { label: t("Transfer again from scratch"), run: () => A().Redo(sel.filter((x) => ["done", "error"].includes(x.status)).map((x) => x.id)) },
    "-",
    q && { label: t("Move to top"), key: "Ctrl+Home", run: () => A().Move([...st.qsel], "top") },
    q && { label: t("Move up"), key: "Ctrl+↑", run: () => A().Move([...st.qsel], "up") },
    q && { label: t("Move down"), key: "Ctrl+↓", run: () => A().Move([...st.qsel], "down") },
    q && { label: t("Move to bottom"), key: "Ctrl+End", run: () => A().Move([...st.qsel], "bottom") },
    "-",
    one && one.dir === "down" && { label: t("Show in folder"), run: () => A().ShowInFolder(one.local) },
    one && { label: t("Copy server path"), run: () => { A().CopyText(one.remote); toast(t("Copied")); } },
    "-",
    { label: sel.every((x) => x.status === "done") ? t("Remove from list") : t("Remove from queue…"), key: "Delete", danger: !sel.every((x) => x.status === "done"), run: () => removeSel() },
  ]);
});

const selectedItems = () => st.queue.filter((it) => st.qsel.has(it.id));

function rowAction(a, row) {
  const ids = qIds(row);
  switch (a) {
    case "stop": return A().Stop(ids);
    case "resume": return A().Resume(ids);
    case "show": return A().ShowInFolder(row.local);
    case "remove": return removeItems(row.isGroup ? row.items : [row]);
  }
}
const removeSel = () => removeItems(selectedItems());
async function removeItems(items) {
  if (!items.length) return;
  const unfinished = items.filter((x) => x.status !== "done");
  const partial = unfinished.reduce((a, x) => a + x.done, 0);
  if (unfinished.length) {
    const what = items.length === 1 ? `<b>${esc(items[0].name)}</b>` : t("{0} transfers", items.length);
    const ok = await confirmBox(t("Remove from queue"), t("Remove {0}?", what) + (partial ? " " + t("The partial data ({0}) will be deleted.", bytes(partial)) : "") + "<br>" + t("If you only want to stop and resume later, use Stop instead."), t("Remove"), true);
    if (!ok) return;
  }
  A().Remove(items.map((x) => x.id));
  items.forEach((x) => st.qsel.delete(x.id));
}

function queueKey(e) {
  if (st.tab === "edits") return;
  if (MAC && e.metaKey && e.key === "Backspace") { const ev = e; e = { key: "Delete", target: ev.target, shiftKey: false, ctrlKey: false, metaKey: false, altKey: false, preventDefault: () => ev.preventDefault() }; } // ⌘⌫ = Delete
  const rows = visibleRows();
  const sel = selectedItems();
  const cur = rows.findIndex((r) => r.id === st.qanchor);
  const pick = (i) => {
    if (!rows.length) return;
    i = Math.max(0, Math.min(rows.length - 1, i));
    st.qsel = new Set(qIds(rows[i]));
    st.qanchor = rows[i].id;
    renderQueue();
    $$("#trList .tr").find((x) => x._row?.id === rows[i].id)?.scrollIntoView({ block: "nearest" });
  };
  if (MOD(e) && st.tab === "queue" && sel.length) {
    const map = { ArrowUp: "up", ArrowDown: "down", Home: "top", End: "bottom" };
    if (map[e.key]) { e.preventDefault(); return A().Move(sel.map((x) => x.id), map[e.key]); }
  }
  const r = rows[cur];
  switch (e.key) {
    case "Delete": e.preventDefault(); return removeSel();
    case " ":
      e.preventDefault();
      if (!sel.length) return;
      if (sel.some((x) => STOPPABLE.includes(x.status))) A().Stop(sel.map((x) => x.id));
      else A().Resume(sel.map((x) => x.id));
      return;
    case "Enter":
      if (r?.isGroup) return toggleGroup(r);
      if (r && r.status === "done" && r.dir === "down") A().OpenLocal(r.local);
      return;
    case "ArrowRight": if (r?.isGroup && !st.expanded.has(r.gid)) toggleGroup(r); return;
    case "ArrowLeft": if (r?.isGroup && st.expanded.has(r.gid)) toggleGroup(r); return;
    case "ArrowDown": e.preventDefault(); return pick(cur + 1);
    case "ArrowUp": e.preventDefault(); return pick(cur < 0 ? 0 : cur - 1);
    case "Home": e.preventDefault(); return pick(0);
    case "End": e.preventDefault(); return pick(rows.length - 1);
    case "Escape": st.qsel.clear(); return renderQueue();
    case "Tab": e.preventDefault(); return setFocus(e.shiftKey ? "R" : "L");
  }
  if (MOD(e) && (e.key === "a" || e.key === "A")) {
    e.preventDefault();
    st.qsel = new Set(st.queue.filter((it) => inTab(it, st.tab) && (st.tab !== "queue" || it.status !== "done")).map((x) => x.id));
    renderQueue();
  }
}

function renderEdits() {
  const box = $("#trList");
  if (!st.edits.length) {
    box.innerHTML = `<div class="tr-empty">${t("No files being edited. Right-click a file on the server → “Edit in editor”. Every save in the editor is uploaded back automatically.")}</div>`;
    return;
  }
  box.innerHTML = st.edits.map((e) => `<div class="tr" data-l="${esc(e.local)}"><span class="tw"></span><span class="dir">✎</span>
    <div class="mid"><div class="l1"><span class="name">${esc(e.name)}<small>${esc(e.remote)}</small></span>
    <span class="badge ${e.state === "watching" ? "done" : "queued"}">${e.state === "watching" ? t("watching") : t("downloading")}</span>
    <span class="stat">${e.uploads ? t("uploaded {0}× · last {1}", e.uploads, date(e.lastUpload)) : t("not saved yet")}</span></div></div>
    <div class="btns"><button class="ghost" data-e="open">${t("Open")}</button><button class="ghost" data-e="stop" title="${t("Stop watching for changes")}">${t("Stop editing")}</button></div></div>`).join("");
  $$("[data-e]", box).forEach((b) => (b.onclick = () => {
    const l = b.closest("[data-l]").dataset.l;
    if (b.dataset.e === "open") A().OpenLocal(l); else A().StopEdit(l);
  }));
}

$("#qSearch").addEventListener("input", (e) => { st.qfilter = e.target.value.trim(); $("#trList").innerHTML = ""; renderQueue(); });
$("#stopAll").onclick = () => A().StopAll();
$("#resumeAll").onclick = () => A().ResumeAll();
$("#clearDone").onclick = () => A().ClearDone();

/* speed graph for the last 5 minutes (red = outage) */
const speedPts = [];
let graphColors = null;
function sampleSpeed() {
  let v = 0, out = false, act = false;
  for (const it of st.queue) {
    if (ACTIVE.includes(it.status)) { act = true; v += it.speed || 0; if (it.status === "retrying") out = true; }
  }
  if (!act && !speedPts.some((p) => p.act)) return; // idle: do nothing
  speedPts.push({ v, out, act });
  if (speedPts.length > 300) speedPts.shift();
  if (!document.hidden) drawGraph();
}
function drawGraph() {
  const c = $("#speedGraph");
  const any = speedPts.some((p) => p.act);
  c.style.visibility = any ? "visible" : "hidden";
  if (!any) return;
  const dpr = devicePixelRatio || 1, W = c.clientWidth, H = c.clientHeight;
  if (c.width !== Math.round(W * dpr)) { c.width = Math.round(W * dpr); c.height = Math.round(H * dpr); }
  const g = c.getContext("2d");
  g.setTransform(dpr, 0, 0, dpr, 0, 0);
  g.clearRect(0, 0, W, H);
  const cs = graphColors ||= getComputedStyle(document.documentElement);
  const maxV = Math.max(...speedPts.map((p) => p.v), 1);
  const n = 300, step = W / (n - 1), off = n - speedPts.length;
  g.fillStyle = cs.getPropertyValue("--err").trim();
  speedPts.forEach((p, i) => { if (p.out) g.fillRect((off + i) * step - step / 2, 0, Math.max(step, 1.5), H); });
  g.beginPath();
  speedPts.forEach((p, i) => { const x = (off + i) * step, y = H - 3 - (p.v / maxV) * (H - 6); i ? g.lineTo(x, y) : g.moveTo(x, y); });
  g.strokeStyle = cs.getPropertyValue("--accent").trim();
  g.lineWidth = 1.5;
  g.stroke();
  const now = speedPts[speedPts.length - 1].v;
  const outs = speedPts.filter((p) => p.out).length;
  c.title = t("Speed over the last 5 minutes\nnow {0}/s · peak {1}/s", bytes(now), bytes(maxV)) + (outs ? "\n" + t("outages: {0} s (red)", outs) : "");
}

/* quick controls in the transfers header – apply immediately */
function fillQuick(s) {
  st.settings = s;
  const set = (id, v) => { const el = $(id); if (document.activeElement !== el) el.value = v; };
  set("#q-files", s.maxFiles); set("#q-segs", s.segments);
  set("#q-down", kbToMB(s.limitDownKB)); set("#q-up", kbToMB(s.limitUpKB));
}
let quickT;
function quickChanged() {
  clearTimeout(quickT);
  quickT = setTimeout(async () => {
    const cur = await A().GetSettings();
    const next = { ...cur, maxFiles: +$("#q-files").value || cur.maxFiles, segments: +$("#q-segs").value || cur.segments,
      limitDownKB: mbToKB($("#q-down").value), limitUpKB: mbToKB($("#q-up").value) };
    try { fillQuick(await A().SetSettings(next)); } catch (e) { fail(e); }
  }, 400);
}
["#q-files", "#q-segs", "#q-down", "#q-up"].forEach((id) => $(id).addEventListener("input", quickChanged));

/* after the queue finishes */
$("#afterDone").onchange = (e) => A().SetAfterDone(e.target.value);
async function afterDoneCountdown(mode) {
  const names = { quit: t("Quit Tenaxfer"), sleep: t("Sleep the PC"), hibernate: t("Hibernate the PC"), shutdown: t("Shut down the PC") };
  $("#afterDone").value = "";
  let left = 60, timer;
  const go = await modal(`<h2>${t("Transfers are finished")}</h2><p>${t("{0} in", esc(names[mode] || mode))}</p><div class="countdown" id="cd">60 s</div>
    <div class="foot"><button class="ghost" data-x="0" autofocus>${t("Cancel")}</button><button data-x="1">${t("Do it now")}</button></div>`,
    (m, close) => {
      m.dataset.sticky = "1";
      timer = setInterval(() => { left--; const c = $("#cd", m); if (c) c.textContent = left + " s"; if (left <= 0) close(true); }, 1000);
      $$("[data-x]", m).forEach((b) => (b.onclick = () => close(b.dataset.x === "1")));
    });
  clearInterval(timer);
  if (go) { try { await A().DoAfterDone(mode); } catch (e) { fail(e); } }
  else toast(t("Cancelled"));
}

/* ---------- updates ---------- */
// release notes: plain text with "- " bullets and **bold** (the format of CHANGELOG-release.md)
function notesHtml(md) {
  const inl = (x) => esc(x).replace(/\*\*(.+?)\*\*/g, "<b>$1</b>").replace(/`([^`]+)`/g, "<code>$1</code>");
  let html = "", list = false;
  for (const line of String(md || "").split(/\r?\n/)) {
    const li = line.match(/^\s*- (.*)/);
    if (li && !list) { html += "<ul>"; list = true; }
    if (!li && list) { html += "</ul>"; list = false; }
    if (li) html += `<li>${inl(li[1])}</li>`;
    else if (line.trim()) html += `<p>${inl(line)}</p>`;
  }
  return html + (list ? "</ul>" : "");
}
let updSeen = "", updInfo = null;
function updChip() {
  const c = $("#updChip");
  c.hidden = !updInfo;
  if (updInfo) c.textContent = t("Update {0}", updInfo.latest);
}
async function updatePrompt(info) {
  updInfo = info; updSeen = info.latest; updChip();
  await modal(`<h2>${t("Tenaxfer {0} is available", esc(info.latest))}</h2>
    <p class="muted">${t("You have {0}. The update is downloaded and verified, then Tenaxfer restarts – transfers continue where they stopped and all settings stay.", esc(info.current))}</p>
    <div class="notes">${notesHtml(info.notes)}</div>
    <div class="updprog" hidden><div class="bar"><div></div></div><span class="muted"></span></div>
    <p class="err" id="updErr" hidden></p>
    <div class="foot"><button class="ghost" data-x="0">${t("Later")}</button><button id="updGo" autofocus>${t("Update and restart")}</button></div>`,
    (m, close) => {
      $('[data-x="0"]', m).onclick = () => close(null);
      $("#updGo", m).onclick = async () => {
        const go = $("#updGo", m), later = $('[data-x="0"]', m), pr = $(".updprog", m), err = $("#updErr", m);
        go.disabled = later.disabled = true; m.dataset.sticky = "1"; err.hidden = true; pr.hidden = false;
        $("span", pr).textContent = t("Downloading…");
        try {
          await A().ApplyUpdate();
          $("span", pr).textContent = t("Restarting…");
        } catch (e) {
          err.textContent = String(e?.message ?? e); err.hidden = false; pr.hidden = true;
          go.disabled = later.disabled = false; delete m.dataset.sticky;
        }
      };
    }, true);
}
async function autoUpdateCheck() {
  if (!st.settings || st.settings.noUpdateCheck) return;
  let info;
  try { info = await A().CheckUpdate(); } catch { return; } // offline etc. – try again tomorrow
  if (!info?.available) return;
  if (info.latest === updSeen || modalOpen()) { updInfo = info; updChip(); return; } // "Later" → only the chip in the top bar
  updatePrompt(info);
}

/* ---------- top bar: data, schedule, fallback network ---------- */
async function refreshStatus() {
  try {
    const [u, s] = await Promise.all([A().Usage(), A().Status()]);
    const cfg = st.settings || {};
    let today = 0, month = 0;
    for (const x of u || []) {
      if (cfg.dataLimitIface && x.iface !== cfg.dataLimitIface) continue;
      today += x.today; month += x.month;
    }
    const chip = $("#usageChip");
    chip.textContent = t("Data: today {0} · month {1}", bytes(today), bytes(month));
    const lim = (cfg.dataLimitMB || 0) * 1048576;
    const used = cfg.dataLimitPeriod === "day" ? today : month;
    chip.classList.toggle("over", lim > 0 && used >= lim);
    chip.title = ((u || []).map((x) => t("{0}: today {1}, month {2}", x.iface, bytes(x.today), bytes(x.month))).join("\n") || t("Nothing transferred yet")) +
      (lim ? "\n" + t("Limit: {0} per {1}", bytes(lim), cfg.dataLimitPeriod === "day" ? t("day") : t("month")) : "") + "\n" + t("Click to set the limit");
    const b = [];
    if (s.schedPaused) b.push(`<span class="badge-top" title="${esc(s.schedWhy)}">${t("paused by schedule")}</span>`);
    if (s.fallback) b.push(`<span class="badge-top" title="${t("The chosen interface is down – using the fallback")}">${t("fallback interface")}</span>`);
    $("#badges").innerHTML = b.join("");
    if (s.afterDone !== undefined && document.activeElement !== $("#afterDone")) $("#afterDone").value = s.afterDone;
  } catch (_) { /* another try in a moment */ }
}

/* =========================================================
   Settings
   ========================================================= */
const DAYS = () => [t("Mon"), t("Tue"), t("Wed"), t("Thu"), t("Fri"), t("Sat"), t("Sun")];
function schedRowHtml(r) {
  const days = r.days?.length ? r.days : [1, 2, 3, 4, 5, 6, 7];
  return `<div class="sched-row">
    <div class="sr-line"><div class="days">${DAYS().map((d, i) => `<button type="button" data-d="${i + 1}" class="${days.includes(i + 1) ? "on" : ""}">${d}</button>`).join("")}</div>
    <input type="time" class="sr-from" value="${esc(r.from || "08:00")}" title="${t("from")}"><span class="muted">–</span>
    <input type="time" class="sr-to" value="${esc(r.to || "17:00")}" title="${t("to")}">
    <button type="button" class="icon sr-del" title="${t("Remove rule")}">✕</button></div>
    <div class="sr-line"><select class="sr-mode"><option value="limit" ${r.mode !== "pause" ? "selected" : ""}>${t("limit speed")}</option><option value="pause" ${r.mode === "pause" ? "selected" : ""}>${t("pause")}</option></select>
    <div class="sr-lim"><span>↓</span><input type="number" class="sr-down" min="0" step="0.1" value="${kbToMB(r.downKB)}" placeholder="∞"><span class="muted">MB/s</span>
    <span>↑</span><input type="number" class="sr-up" min="0" step="0.1" value="${kbToMB(r.upKB)}" placeholder="∞"><span class="muted">MB/s</span></div></div></div>`;
}
function bindSched(box) {
  $$(".days button", box).forEach((b) => (b.onclick = () => b.classList.toggle("on")));
  $$(".sr-del", box).forEach((b) => (b.onclick = () => b.closest(".sched-row").remove()));
  $$(".sr-mode", box).forEach((s) => { const u = () => (s.closest(".sched-row").querySelector(".sr-lim").style.visibility = s.value === "pause" ? "hidden" : ""); s.onchange = u; u(); });
}
function readSched(box) {
  return $$(".sched-row", box).map((row) => ({
    days: $$(".days button.on", row).map((b) => +b.dataset.d),
    from: $(".sr-from", row).value, to: $(".sr-to", row).value, mode: $(".sr-mode", row).value,
    downKB: mbToKB($(".sr-down", row).value), upKB: mbToKB($(".sr-up", row).value),
  }));
}

$("#openSettings").onclick = () => openSettings();
$("#usageChip").onclick = () => openSettings("data");

async function openSettings(tab = "transfer") {
  const s = await A().GetSettings();
  const [ifMain, ifFb, ifLim, usage, caps, sec, ver] = await Promise.all([
    ifaceOptions(s.interface || "", s.interfaceDesc, [["", t("Automatic (as Windows decides)")]]),
    ifaceOptions(s.fallbackIface || "", s.fallbackIfaceDesc, [["", t("none")]]),
    ifaceOptions(s.dataLimitIface || "", "", [["", t("all interfaces")]]),
    A().Usage(), A().PowerCaps(), A().SecretsState(), A().Version(),
  ]);
  const num = (id, v, min, max, label, hint) => `<div class="row"><label>${label}</label><input type="number" id="${id}" value="${v}" min="${min}" max="${max}">${hint ? `<div class="hint">${hint}</div>` : ""}</div>`;
  const res = await modal(`<h2>${t("Settings")}</h2>
    <div class="mtabs">
      <button data-t="transfer">${t("Transfers")}</button><button data-t="net">${t("Network and outages")}</button>
      <button data-t="data">${t("Data and schedule")}</button><button data-t="app">${t("App and passwords")}</button>
      <button data-t="about">${t("About and updates")}</button>
    </div>
    <div class="mtab" data-t="transfer">
      ${num("s-files", s.maxFiles, 1, 32, t("Files at once"), t("How many files transfer at the same time."))}
      <div class="row"><label>${t("Several folders queued")}</label><label class="chk"><input type="checkbox" id="s-pfold" ${s.parallelFolders ? "" : "checked"}> ${t("one at a time – the next folder starts when the previous one is done")}</label></div>
      ${num("s-segs", s.segments, 1, 32, t("Segments per file"), t("A large file is transferred in parts over several connections at once; parts are written straight to their place in the file. Changes apply immediately, even to running transfers."))}
      ${num("s-minseg", s.minSegmentMB, 1, 4096, t("Do not split files under (MB)"), t("Smaller files use one connection."))}
      <div class="row"><label>${t("Web links")}</label><div class="inline"><input type="number" id="s-lfiles" min="1" max="32" value="${s.linkFiles || ""}" placeholder="${s.maxFiles}"><span class="muted">${t("files at once")}</span>
        <input type="number" id="s-lsegs" min="1" max="32" value="${s.linkSegments || ""}" placeholder="${s.segments}"><span class="muted">${t("segments per file")}</span></div>
        <div class="hint">${t("Downloads from web links and lists (Add links…). Empty = the same as other transfers. A service that allows one connection always gets one file and one connection.")}</div></div>
      <div class="row"><label>${t("Max. connections in total")}</label><input type="number" id="s-ctot" min="1" max="500" value="${s.maxConnsTotal || ""}" placeholder="${t("no limit")}">
        <div class="hint">${t("All transfers together, on every server. Each server has its own number too (Servers… → Connections).")}</div></div>
      <div class="row"><label>${t("Download limit")}</label><div class="inline"><input type="number" id="s-ldown" min="0" step="0.1" value="${kbToMB(s.limitDownKB)}" placeholder="${t("unlimited")}"><span class="muted">MB/s</span></div></div>
      <div class="row"><label>${t("Upload limit")}</label><div class="inline"><input type="number" id="s-lup" min="0" step="0.1" value="${kbToMB(s.limitUpKB)}" placeholder="${t("unlimited")}"><span class="muted">MB/s</span></div></div>
      <div class="row"><label>${t("Verify when done")}</label><label class="chk"><input type="checkbox" id="s-verify" ${s.verify ? "checked" : ""}> ${t("verify the SHA-256 checksum (when the server supports it)")}</label></div>
      <div class="row"><label>${t("File already exists")}</label><select id="s-conf">
        <option value="resume" ${s.conflict === "resume" ? "selected" : ""}>${t("verify and resume (transfer only missing / mismatching data)")}</option>
        <option value="rename" ${s.conflict === "rename" ? "selected" : ""}>${t("save as “name (1)”")}</option>
        <option value="overwrite" ${s.conflict === "overwrite" ? "selected" : ""}>${t("overwrite")}</option>
        <option value="skip" ${s.conflict === "skip" ? "selected" : ""}>${t("skip")}</option></select></div>
      <div class="row"><label title="${t("Applies to “verify and resume”: the file on this PC differs from the server or is bigger")}">${t("When resuming is not possible")}</label><select id="s-mism">
        <option value="overwrite" ${s.mismatch !== "keep" && s.mismatch !== "rename" ? "selected" : ""}>${t("download again and overwrite (only once finished)")}</option>
        <option value="rename" ${s.mismatch === "rename" ? "selected" : ""}>${t("keep the original, save the new one as “name (1)”")}</option>
        <option value="keep" ${s.mismatch === "keep" ? "selected" : ""}>${t("keep the original and report it (Errors tab)")}</option></select></div>
      <div class="row"><label>${t("Usenet (.nzb)")}</label><label class="chk"><input type="checkbox" id="s-repair" ${s.nzbNoRepair ? "" : "checked"}> ${t("check and repair with the .par2 files")}</label>
        <div class="hint">${t("Recovery files are downloaded only when something needs repair; a repaired file keeps its name, files posted under random names get their real names back. Nothing is unpacked.")}</div></div>
      <div class="row"><label></label><label class="chk"><input type="checkbox" id="s-hopeless" ${s.nzbKeepHopeless ? "" : "checked"}> ${t("give up a download that cannot be repaired")}</label>
        <div class="hint">${t("When more is missing on your news servers than the release's .par2 files can repair, the rest is not downloaded – it would never work.")}</div></div>
      ${nzbOrderRows(s.nzbServers || [])}
    </div>
    <div class="mtab" data-t="net" hidden>
      <div class="row"><label>${t("Network interface")}</label><select id="s-if">${ifMain}</select>
        <div class="hint">${t("Remembered by adapter name, not IP – an iPhone hotspot gets a new IP on every connection.")}</div></div>
      <div class="row"><label>${t("Fallback interface")}</label><select id="s-fb">${ifFb}</select>
        <div class="hint">${t("When the chosen interface is down, new connections use the fallback; once the main one works again, they switch back.")}</div></div>
      ${num("s-fbafter", s.fallbackAfterSec, 10, 86400, t("Switch to fallback after (s)"), "")}
      <div class="section">${t("Connection outages")}</div>
      ${num("s-stall", s.stallTimeoutSec, 5, 600, t("No data for longer than (s)"), t("When almost nothing flows for this long, the connection is dropped and resumed from where it stopped."))}
      ${num("s-ka", s.keepaliveSec, 1, 120, t("Check the server every (s)"), t("How often to check that the server still responds."))}
      ${num("s-kaw", s.keepaliveWaitSec, 3, 600, t("Server not responding after (s)"), t("No reply and not a single byte → the connection is dead."))}
      ${num("s-conn", s.connectTimeoutSec, 3, 120, t("Connect timeout (s)"), "")}
      ${num("s-retries", s.maxRetries, 0, 1000000, t("Max. attempts"), t("0 = retry forever (recommended for a hotspot)."))}
      ${num("s-delay", s.retryMaxDelaySec, 1, 600, t("Max. delay between attempts (s)"), t("The delay grows 1, 2, 4, 8… s up to this cap."))}
    </div>
    <div class="mtab" data-t="data" hidden>
      <div class="section" style="margin-top:0">${t("Transferred data")}</div>
      <table class="usage-tbl"><tr><th>${t("Interface")}</th><th>${t("Today")}</th><th>${t("This month")}</th></tr>
        ${(usage || []).map((x) => `<tr><td>${esc(x.iface)}</td><td class="n">${bytes(x.today)}</td><td class="n">${bytes(x.month)}</td></tr>`).join("") || `<tr><td colspan="3" class="muted">${t("nothing yet")}</td></tr>`}</table>
      <div class="row"><label>${t("Data limit")}</label><div class="inline"><input type="number" id="s-dlim" min="0" step="0.1" value="${s.dataLimitMB ? Math.round((s.dataLimitMB / 1024) * 10) / 10 : ""}" placeholder="${t("no limit")}"><span class="muted">${t("GB per")}</span>
        <select id="s-dper" style="width:auto"><option value="day" ${s.dataLimitPeriod === "day" ? "selected" : ""}>${t("day")}</option><option value="month" ${s.dataLimitPeriod !== "day" ? "selected" : ""}>${t("month")}</option></select></div></div>
      <div class="row"><label>${t("Count")}</label><select id="s-dif">${ifLim}</select></div>
      <div class="row"><label>${t("When exceeded")}</label><select id="s-dact"><option value="warn" ${s.dataLimitAction !== "stop" ? "selected" : ""}>${t("just warn")}</option><option value="stop" ${s.dataLimitAction === "stop" ? "selected" : ""}>${t("stop all transfers")}</option></select></div>
      <div class="row"><label></label><button class="ghost" id="s-dreset" style="justify-self:start">${t("Reset counter")}</button></div>
      <div class="section">${t("Schedule")}</div>
      <div class="row"><label>${t("Schedule")}</label><label class="chk"><input type="checkbox" id="s-son" ${s.scheduleOn ? "checked" : ""}> ${t("on")}</label>
        <div class="hint">${t("At the given times the speed is limited or transfers pause, and they continue by themselves when the window ends. The first matching rule applies. “To” earlier than “from” = across midnight.")}</div></div>
      <div id="s-sched">${(s.schedule || []).map(schedRowHtml).join("")}</div>
      <button class="ghost" id="s-sadd">${t("Add rule")}</button>
    </div>
    <div class="mtab" data-t="app" hidden>
      <div class="row"><label>${t("Language")}</label><select id="s-lang"><option value="en" ${s.lang !== "cs" ? "selected" : ""}>English</option><option value="cs" ${s.lang === "cs" ? "selected" : ""}>Čeština</option></select></div>
      <div class="row"><label>${t("Appearance")}</label><select id="s-theme"><option value="" ${!s.theme ? "selected" : ""}>${t("As in Windows")}</option><option value="light" ${s.theme === "light" ? "selected" : ""}>${t("Light")}</option><option value="dark" ${s.theme === "dark" ? "selected" : ""}>${t("Dark")}</option></select></div>
      <div class="row" ${OS === "win" ? "" : 'style="display:none"'}><label>${t("Closing the window")}</label><label class="chk"><input type="checkbox" id="s-tray" ${s.closeToTray ? "checked" : ""}> ${t("hide next to the clock (transfers keep running) – only then is there an icon by the clock")}</label></div>
      <div class="row"><label>${t("Notifications")}</label><label class="chk"><input type="checkbox" id="s-notify" ${s.notify ? "checked" : ""}> ${t("done, errors, limits, network switch")}</label></div>
      <div class="row"><label>${t("On start")}</label><label class="chk"><input type="checkbox" id="s-auto" ${s.autoResume ? "checked" : ""}> ${t("resume unfinished transfers automatically")}</label></div>
      <div class="row"><label>${t("Hibernation")}</label><span class="muted">${caps.hibernate ? t("available") : esc(caps.why || t("unavailable"))}</span></div>
      <div class="section">${t("Server passwords")}</div>
      <p class="muted">${t("Passwords are stored encrypted in Tenaxfer's data folder – like FileZilla or Cyberduck, not in Windows.")}
        ${sec.master ? t("They are protected by a <b>master password</b>; nobody can read them without it.") : t("Without a master password the encryption only protects against a glance into the file – anyone with the whole folder and the program can read the passwords. With a master password they cannot.")}</p>
      <div class="inline"><button class="ghost" id="s-master">${sec.master ? t("Change master password…") : t("Set master password…")}</button>
        ${sec.master ? `<button class="ghost" id="s-nomaster">${t("Remove master password…")}</button>` : ""}</div>
    </div>
    <div class="mtab" data-t="about" hidden>
      <p class="muted" style="margin-top:0">Tenaxfer ${esc(ver)} · ${t("free software under the GNU GPL v3")} · <a href="#" id="s-gh">github.com/trelowney/tenaxfer</a></p>
      <div class="row"><label>${t("Updates")}</label><label class="chk"><input type="checkbox" id="s-upd" ${s.noUpdateCheck ? "" : "checked"}> ${t("check for a new version automatically (once a day) and offer it")}</label></div>
      <div class="inline"><button class="ghost" id="s-updnow">${t("Check now")}</button><span class="muted" id="s-updst"></span></div>
      <div class="section">${t("Diagnostics")}</div>
      <div class="inline"><button class="ghost" id="s-log">${t("Open log")}</button><button class="ghost" id="s-dir">${t("Open data folder")}</button></div>
      <p class="muted" style="margin-top:6px">${t("The log is at most 1 MB; the oldest entries are overwritten.")}</p>
    </div>
    <div class="foot"><span class="left muted">Tenaxfer ${esc(ver)}</span><button class="ghost" data-x="0">${t("Cancel")}</button><button data-x="1">${t("Save")}</button></div>`,
    (m, close) => {
      const show = (k) => { $$(".mtabs button", m).forEach((b) => b.classList.toggle("active", b.dataset.t === k)); $$(".mtab", m).forEach((d) => (d.hidden = d.dataset.t !== k)); };
      $$(".mtabs button", m).forEach((b) => (b.onclick = () => show(b.dataset.t)));
      show(tab);
      const sb = $("#s-sched", m);
      bindSched(sb);
      $("#s-sadd", m).onclick = () => { sb.insertAdjacentHTML("beforeend", schedRowHtml({ mode: "limit" })); bindSched(sb); };
      const rb = $("#s-dreset", m);
      rb.onclick = async () => {
        if (rb.dataset.arm) { await A().ResetUsage(""); rb.textContent = t("Reset"); rb.disabled = true; return; }
        rb.dataset.arm = "1"; rb.textContent = t("Really reset? Click again");
      };
      $("#s-log", m).onclick = () => A().OpenLog();
      $("#s-gh", m).onclick = (e) => { e.preventDefault(); window.runtime.BrowserOpenURL("https://github.com/trelowney/tenaxfer"); };
      $("#s-updnow", m).onclick = async () => {
        const stl = $("#s-updst", m), b = $("#s-updnow", m);
        b.disabled = true; stl.textContent = t("Checking…");
        try {
          const info = await A().CheckUpdate();
          if (info.available) { close(null); updatePrompt(info); return; }
          stl.textContent = t("You have the newest version ({0}).", info.current);
        } catch (e) { stl.textContent = String(e?.message ?? e); }
        b.disabled = false;
      };
      $("#s-dir", m).onclick = () => A().OpenDataDir();
      $("#s-master", m).onclick = () => { close(null); masterDialog(sec.master); };
      const nm = $("#s-nomaster", m);
      if (nm) nm.onclick = () => { close(null); masterDialog(true, true); };
      $('[data-x="0"]', m).onclick = () => close(null);
      $('[data-x="1"]', m).onclick = () => {
        const [ifn, ifd] = ifaceVal($("#s-if", m));
        const [fbn, fbd] = ifaceVal($("#s-fb", m));
        const dl = parseFloat(String($("#s-dlim", m).value).replace(",", "."));
        close({
          ...s, maxFiles: +$("#s-files", m).value, parallelFolders: !$("#s-pfold", m).checked, segments: +$("#s-segs", m).value, minSegmentMB: +$("#s-minseg", m).value,
          linkFiles: Math.max(0, Math.min(32, +$("#s-lfiles", m).value || 0)), linkSegments: Math.max(0, Math.min(32, +$("#s-lsegs", m).value || 0)),
          maxConnsTotal: Math.max(0, Math.min(500, +$("#s-ctot", m).value || 0)), limitDownKB: mbToKB($("#s-ldown", m).value), limitUpKB: mbToKB($("#s-lup", m).value),
          verify: $("#s-verify", m).checked, nzbKeepHopeless: !$("#s-hopeless", m).checked, nzbNoRepair: !$("#s-repair", m).checked, nzbServers: nzbOrderValue(m), conflict: $("#s-conf", m).value, mismatch: $("#s-mism", m).value,
          interface: ifn, interfaceDesc: ifd, fallbackIface: fbn, fallbackIfaceDesc: fbd, fallbackAfterSec: +$("#s-fbafter", m).value,
          stallTimeoutSec: +$("#s-stall", m).value, keepaliveSec: +$("#s-ka", m).value, keepaliveWaitSec: +$("#s-kaw", m).value,
          connectTimeoutSec: +$("#s-conn", m).value, maxRetries: +$("#s-retries", m).value, retryMaxDelaySec: +$("#s-delay", m).value,
          dataLimitMB: dl > 0 ? Math.round(dl * 1024) : 0, dataLimitPeriod: $("#s-dper", m).value, dataLimitIface: $("#s-dif", m).value,
          dataLimitAction: $("#s-dact", m).value, scheduleOn: $("#s-son", m).checked, schedule: readSched(sb),
          lang: $("#s-lang", m).value, theme: $("#s-theme", m).value, noUpdateCheck: !$("#s-upd", m).checked, closeToTray: $("#s-tray", m).checked, notify: $("#s-notify", m).checked, autoResume: $("#s-auto", m).checked,
        });
      };
    }, true);
  if (!res) return;
  try {
    const saved = await A().SetSettings(res);
    setTheme(saved.theme);
    if (saved.lang !== LANG) { location.reload(); return; } // whole UI in the new language
    fillQuick(saved); toast(t("Settings saved")); refreshStatus();
  } catch (e) { fail(e); }
}

/* ---------- master password ---------- */
async function masterDialog(has, remove = false) {
  const res = await modal(`<h2>${remove ? t("Remove master password") : has ? t("Change master password") : t("Set master password")}</h2>
    ${remove ? `<p>${t("Server passwords stay saved, just without master-password protection.")}</p>` : `<p class="muted">${t("The master password protects the saved server passwords; you enter it after every start of Tenaxfer. <b>If you forget it, you will have to enter the server passwords again.</b>")}</p>`}
    ${has ? `<div class="row"><label>${t("Current master password")}</label><input type="password" id="mp-old" autofocus></div>` : ""}
    ${remove ? "" : `<div class="row"><label>${t("New master password")}</label><input type="password" id="mp-new" ${has ? "" : "autofocus"}></div>
    <div class="row"><label>${t("Again")}</label><input type="password" id="mp-new2"></div>`}
    <div class="foot"><button class="ghost" data-x="0">${t("Cancel")}</button><button data-x="1">${remove ? t("Remove master password") : t("Save")}</button></div>`,
    (m, close) => {
      $('[data-x="0"]', m).onclick = () => close(null);
      $('[data-x="1"]', m).onclick = () => {
        const old = has ? $("#mp-old", m).value : "";
        if (remove) return close({ old, nw: "" });
        const nw = $("#mp-new", m).value, nw2 = $("#mp-new2", m).value;
        if (nw.length < 6) return toast(t("The master password must have at least 6 characters"), true);
        if (nw !== nw2) return toast(t("The passwords do not match"), true);
        close({ old, nw });
      };
    });
  if (!res) return;
  try { await A().SetMasterPassword(res.old, res.nw); toast(res.nw ? t("Master password set") : t("Master password removed")); } catch (e) { fail(e); }
}
async function unlockIfNeeded() {
  const s = await A().SecretsState();
  if (!s.locked) return;
  for (;;) {
    const pw = await modal(`<h2>${t("Master password")}</h2><p>${t("The saved server passwords are protected by a master password. Unfinished transfers wait until you enter it.")}</p>
      <div class="row"><label>${t("Master password")}</label><input type="password" id="ul" autofocus></div>
      <div class="foot"><button class="ghost" data-x="0">${t("Later")}</button><button data-x="1">${t("Unlock")}</button></div>`,
      (m, close) => {
        const ok = () => close($("#ul", m).value);
        $("#ul", m).onkeydown = (e) => { if (e.key === "Enter") ok(); };
        $('[data-x="1"]', m).onclick = ok;
        $('[data-x="0"]', m).onclick = () => close(null);
      });
    if (pw == null) return;
    try { await A().Unlock(pw); toast(t("Unlocked")); return; } catch (e) { fail(e); }
  }
}

/* ---------- drag from Explorer (Wails OnFileDrop) ---------- */
// registered by the page itself at start (boot): its listeners stop the WebView from opening a dropped file
// (an .nzb used to open as text in a new window) and hand the paths to onOsDrop – anywhere in the window
function initOsDrop() {
  window.runtime.OnFileDrop((x, y, paths) => onOsDrop({ x, y, paths }), false);
  const hint = (e) => { // the panel under the pointer shows its drop hint
    if (!e.dataTransfer?.types.includes("Files")) return;
    const pane = e.target.closest?.(".pane");
    $$(".pane").forEach((p) => p.classList.toggle("dropping", p === pane && e.type === "dragover"));
  };
  ["dragover", "dragleave", "drop"].forEach((k) => window.addEventListener(k, hint));
}
function onOsDrop(d) {
  $$(".pane").forEach((p) => p.classList.remove("dropping"));
  const nzb = (d.paths || []).filter((p) => /\.nzb$/i.test(p));
  if (nzb.length) return openNzb(nzb); // anywhere in the window
  const dlc = (d.paths || []).filter((p) => /\.dlc$/i.test(p));
  if (dlc.length) return linksDialog(dlc); // a link container – anywhere in the window
  const el = document.elementFromPoint(d.x, d.y);
  if (!el?.closest("#pR")) return toast(t("Drag from Explorer onto the right panel (server) – that uploads the files."));
  upload(d.paths || [], panes.R.dir);
}

/* ---------- keys ---------- */
document.addEventListener("keydown", (e) => {
  if (modalOpen()) { if (e.key === "Escape" && !$("#modal").dataset.sticky) closeModal(null); return; }
  if (e.key === "Escape" && !$("#menu").hidden) return hideMenu();
  if (e.target.matches("input, select, textarea")) return;
  if (e.target.matches("button") && (e.key === "Enter" || e.key === " ")) return;
  if (st.focus === "Q") return queueKey(e);
  panes[st.focus].key(e);
});

/* ---------- panel splitters ---------- */
function dragSplit(handle, onMove) {
  handle.addEventListener("mousedown", (e) => {
    e.preventDefault();
    const mv = (ev) => onMove(ev);
    const up = () => { removeEventListener("mousemove", mv); removeEventListener("mouseup", up); };
    addEventListener("mousemove", mv); addEventListener("mouseup", up);
  });
}
dragSplit($("#split"), (ev) => {
  const r = $("#panes").getBoundingClientRect();
  const f = Math.max(0.2, Math.min(0.8, (ev.clientX - r.left) / r.width));
  $("#pL").style.flex = `0 0 ${f * 100}%`; $("#pR").style.flex = "1 1 0";
  localStorage.setItem("tenaxfer.split", f);
});
dragSplit($("#hsplit"), (ev) => {
  const h = Math.max(140, Math.min(innerHeight - 220, innerHeight - ev.clientY));
  $("#transfers").style.height = h + "px";
  localStorage.setItem("tenaxfer.qh", h);
});

/* ---------- start ---------- */
// step: one part of the start-up. A slow one is written to the log (with its name) and a failed one never
// stops the others – the servers and the queue must show even when e.g. a disk does not answer.
async function step(name, fn, warnMs = 5000) {
  const t0 = performance.now();
  const warn = setTimeout(() => uiLog(`start: "${name}" still waiting after ${warnMs / 1000} s`), warnMs);
  try { return await fn(); }
  catch (e) { uiLog(`start: "${name}" failed: ${e?.stack || e?.message || e}`); return undefined; }
  finally { clearTimeout(warn); const d = performance.now() - t0; if (d > warnMs) uiLog(`start: "${name}" took ${(d / 1000).toFixed(1)} s`); }
}

async function boot() {
  const t0 = performance.now();
  initOsDrop();
  // the program may still be loading its saved state (a big queue takes a while) – wait until it is ready
  await step("program start", () => A().Ready(), 10000);
  const cfg0 = (await step("settings", () => A().GetSettings())) || {}; // language + theme before anything renders
  setLang(cfg0.lang); setTheme(cfg0.theme); translateDOM(document.body);
  const f = parseFloat(localStorage.getItem("tenaxfer.split"));
  if (f) { $("#pL").style.flex = `0 0 ${f * 100}%`; $("#pR").style.flex = "1 1 0"; }
  const qh = parseFloat(localStorage.getItem("tenaxfer.qh"));
  if (qh) $("#transfers").style.height = Math.max(140, Math.min(qh, innerHeight - 220)) + "px";

  window.runtime.EventsOn("queue", (q) => { st.queue = q || []; updateAvg(st.queue); if (!document.hidden) renderQueue(); freeTick(); });
  document.addEventListener("visibilitychange", () => { if (!document.hidden) { renderQueue(); drawGraph(); } });
  window.runtime.EventsOn("edits", (l) => { st.edits = l || []; renderQueue(); });
  window.runtime.EventsOn("nzb", (paths) => openNzb(paths || []));
  $("#openNzb").onclick = pickNzb;
  $("#addLinks").onclick = () => linksDialog();
  window.runtime.EventsOn("afterdone", afterDoneCountdown);
  window.runtime.EventsOn("update", (p) => {
    const pr = $("#modal .updprog");
    if (!pr) return;
    $(".bar > div", pr).style.transform = `scaleX(${p.total ? p.done / p.total : 0})`;
    $("span", pr).textContent = t("Downloading… {0} of {1}", bytes(p.done), bytes(p.total));
  });
  $("#updChip").onclick = () => updInfo && updatePrompt(updInfo);
  setTimeout(autoUpdateCheck, 8000);
  setInterval(autoUpdateCheck, 24 * 3600 * 1000);
  window.runtime.EventsOn("event", (ev) => { toast(ev.msg, ev.kind === "datalimit" || ev.kind === "nzb"); refreshStatus(); });
  setInterval(() => { if (!document.hidden) refreshStatus(); }, 4000);
  setInterval(sampleSpeed, 1000);
  fillQuick(cfg0);
  st.compare = localStorage.getItem("tenaxfer.compare") === "1";
  $("#cmpToggle").checked = st.compare;
  $("#cmpToggle").onchange = (e) => { st.compare = e.target.checked; localStorage.setItem("tenaxfer.compare", st.compare ? "1" : "0"); panes.L.render(); panes.R.render(); };
  setFocus("R");

  // two independent branches: this PC (disks can be slow) | servers + queue (never wait for a disk)
  const local = (async () => {
    await step("power options", async () => {
      const caps = await A().PowerCaps();
      const hib = $('#afterDone option[value="hibernate"]');
      if (!caps.hibernate) { hib.disabled = true; hib.textContent += " (" + (OS === "win" ? t("disabled in Windows") : t("not available")) + ")"; }
    });
    localPlaces = (await step("drives and folders", () => A().LocalPlaces())) || [];
    const saved = localStorage.getItem("tenaxfer.localDir");
    if (saved) await step("last local folder", () => panes.L.loadNearest(saved));
    if (!panes.L.dir) await step("start folder", async () => panes.L.load(await A().LocalStart()));
  })();
  const remote = (async () => {
    await step("servers", loadServers);
    panes.R.render();
    st.queue = (await step("queue", () => A().Queue())) || st.queue;
    st.edits = (await step("edited files", () => A().Edits())) || st.edits;
    renderQueue();
    refreshStatus();
    fixHeadWidths();
    uiLog(`ready in ${Math.round(performance.now() - t0)} ms (servers ${st.servers.length}, queue ${st.queue.length})`);
    await step("master password", unlockIfNeeded, 24 * 3600 * 1000); // waits for the user
    if (st.cur) connect();
    const nzb = await step("opened .nzb", () => A().PendingNZB()); // started by double-clicking an .nzb in Explorer
    if (nzb?.length) openNzb(nzb);
  })();
  await Promise.all([local, remote]);
}
if (window.go && window.runtime) boot();
else window.addEventListener("load", () => { const iv = setInterval(() => { if (window.go && window.runtime) { clearInterval(iv); boot(); } }, 30); });
