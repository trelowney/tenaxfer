"use strict";
/* Spojka – UI okna (dva panely: počítač | server, dole fronta). Backend: window.go.main.App (Wails). */

const A = () => window.go.main.App;
const $ = (s, el = document) => el.querySelector(s);
const $$ = (s, el = document) => [...el.querySelectorAll(s)];
const esc = (s) => String(s ?? "").replace(/[&<>"']/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" }[c]));

/* ---------- formátování ---------- */
const nf1 = new Intl.NumberFormat("cs-CZ", { maximumFractionDigits: 1 });
// volné místo v panelech: během přenosů obnovit nejvýš jednou za 10 s, po doběhnutí hned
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
const dtf = new Intl.DateTimeFormat("cs-CZ", { day: "numeric", month: "numeric", year: "numeric", hour: "2-digit", minute: "2-digit" });
const date = (u) => (u ? dtf.format(new Date(u * 1000)) : "");
const coll = new Intl.Collator("cs", { numeric: true, sensitivity: "base" });
const rjoin = (d, n) => (d.endsWith("/") ? d : d + "/") + n;
const rparent = (p) => { if (p === "/" || !p.includes("/")) return p; const x = p.replace(/\/+$/, "").split("/"); x.pop(); return x.join("/") || "/"; };
const mbToKB = (v) => { const f = parseFloat(String(v).replace(",", ".")); return f > 0 ? Math.max(10, Math.round(f * 1024)) : 0; };
const kbToMB = (kb) => (kb > 0 ? Math.round((kb / 1024) * 10) / 10 : "");

/* ---------- toast, modal, menu ---------- */
let toastT;
function toast(msg, err = false) {
  const t = $("#toast");
  t.textContent = msg;
  t.className = "toast" + (err ? " err" : "");
  t.hidden = false;
  clearTimeout(toastT);
  toastT = setTimeout(() => (t.hidden = true), err ? 6000 : 3000);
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
    $("#modalBack").hidden = false;
    onReady && onReady(m, closeModal);
    const first = $("[autofocus]", m) || $("input, select, button", m);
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
    <button class="ghost" data-x="0">Zrušit</button><button class="${danger ? "danger" : ""}" data-x="1" autofocus>${esc(okLabel)}</button></div>`,
    (m, close) => $$("[data-x]", m).forEach((b) => (b.onclick = () => close(b.dataset.x === "1"))));
}
function promptBox(title, label, value = "") {
  return modal(`<h2>${esc(title)}</h2><div class="row"><label>${esc(label)}</label><input type="text" id="pv" value="${esc(value)}" autofocus spellcheck="false"></div>
    <div class="foot"><button class="ghost" data-x="0">Zrušit</button><button data-x="1">OK</button></div>`,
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

function showMenu(x, y, items) {
  const m = $("#menu");
  m.innerHTML = "";
  let lastSep = true;
  for (const it of items) {
    if (!it) continue;
    if (it === "-") { if (!lastSep) m.appendChild(document.createElement("hr")); lastSep = true; continue; }
    lastSep = false;
    const d = document.createElement("div");
    d.innerHTML = `<span>${esc(it.label)}</span>${it.key ? `<kbd>${esc(it.key)}</kbd>` : ""}`;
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

/* ---------- stav ---------- */
const st = {
  servers: [], cur: "", connected: false, settings: null, queue: [], edits: [],
  focus: "R", // "L" | "R" | "Q"
  tab: "queue", qsel: new Set(), qanchor: null, expanded: new Set(), qfilter: "",
};

/* =========================================================
   Panel (společný pro počítač i server)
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
    this.wrap.addEventListener("mousedown", (e) => { if (!e.target.closest("tr") && e.target.closest(".listwrap") && !e.target.closest("thead")) { this.sel.clear(); this.render(); } });
    // přetažení mezi panely
    this.tb.addEventListener("dragstart", (e) => {
      const tr = e.target.closest("tr");
      if (!tr || !this.sel.has(tr.dataset.p)) { e.preventDefault(); return; }
      e.dataTransfer.setData("application/x-spojka", JSON.stringify({ side: this.side, paths: [...this.sel] }));
      e.dataTransfer.effectAllowed = "copy";
    });
    el.addEventListener("dragover", (e) => {
      if (!e.dataTransfer.types.includes("application/x-spojka")) return;
      e.preventDefault();
      el.classList.add("dropping");
    });
    el.addEventListener("dragleave", (e) => { if (!el.contains(e.relatedTarget)) el.classList.remove("dropping"); });
    el.addEventListener("drop", (e) => {
      el.classList.remove("dropping");
      const raw = e.dataTransfer.getData("application/x-spojka");
      if (!raw) return;
      e.preventDefault();
      const d = JSON.parse(raw);
      if (d.side === this.side) return;
      if (this.local) download(d.paths, this.dir); else upload(d.paths, this.dir);
    });
  }

  // load: vrací true, když se složka načetla. quiet = bez hlášky (zkouší se, jestli existuje).
  async load(dir, keepSel = false, quiet = false) {
    if (!this.ready) { this.render(); return false; }
    try {
      const list = this.local ? await A().ListLocal(dir) : await A().ListDir(st.cur, dir);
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
      if (!quiet) fail(e);
      $(".path", this.el).value = this.dir;
      return false;
    }
  }
  // loadNearest: naposledy otevřená složka už nemusí existovat → zkouší nadřazené, dokud
  // se nějaká neotevře; nakonec náhradní (domovská / start). Vrací true, když se něco otevřelo.
  async loadNearest(dir, fallback) {
    for (let d = dir, i = 0; d && i < 64; i++) {
      if (await this.load(d, false, true)) return true;
      const p = this.local ? await A().LocalParent(d).catch(() => "") : rparent(d);
      if (!p || p === d) break;
      d = p;
    }
    return fallback ? this.load(fallback) : false;
  }
  get root() { return this.local && this.dir === ""; } // „Tento počítač“: disky a známé složky
  get hasParent() { return this.local ? !!this.dir : !!this.dir && this.dir !== "/"; }
  async up() {
    if (!this.ready) return;
    if (this.local) { if (this.root) return; const p = await A().LocalParent(this.dir); this.load(p); }
    else this.load(rparent(this.dir));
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

  /* --- oblíbené a nedávné složky --- */
  histKey() { return this.local ? "spojka.hist.L" : "spojka.hist.R." + st.cur; }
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
      toast(list.includes(this.dir) ? "Přidáno do oblíbených" : "Odebráno z oblíbených");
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
    let html = `<option value="">${this.local ? "Přejít…" : "Oblíbené…"}</option>`;
    if (this.local && localPlaces.length) html += `<optgroup label="Disky a složky">${localPlaces.map((p) => opt(p.path, p.kind === "drive" ? "Disk " + p.name : p.name)).join("")}</optgroup>`;
    if (favs.length) html += `<optgroup label="Oblíbené">${favs.map((p) => opt(p)).join("")}</optgroup>`;
    const hist = this.ready ? this.history().filter((p) => p !== this.dir).slice(0, 10) : [];
    if (hist.length) html += `<optgroup label="Nedávné">${hist.map((p) => opt(p)).join("")}</optgroup>`;
    if (!favs.length && !this.local) html += `<option value="" disabled>(☆ přidá otevřenou složku)</option>`;
    pl.innerHTML = html;
  }

  /* --- porovnání s druhým panelem: jen tady / jiná velikost / stejné --- */
  cmpClass(e) {
    if (!st.compare || !this.ready || !other(this).ready) return "";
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
      empty.textContent = st.servers.length ? "Vyber server nahoře a dej Připojit." : "Přidej server tlačítkem ＋ nahoře.";
      empty.classList.add("show");
      $(".path", this.el).value = "";
      this.foot();
      this.updateActions();
      this.renderNav();
      return;
    }
    const rows = this.visible();
    // „..“ jako v Total Commanderu: dvojklik = o složku výš (není to položka, nejde vybrat ani přenést)
    const upRow = this.hasParent ? `<tr class="updir" data-up="1" title="O složku výš (Backspace)"><td class="c-name"><span class="ico dir">▴</span>..</td><td class="c-size"></td><td class="c-date"></td>${this.local ? "" : `<td class="c-mode"></td>`}</tr>` : "";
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
    empty.textContent = rows.length ? "" : this.filter ? "Nic neodpovídá filtru." : "Prázdná složka.";
    empty.classList.toggle("show", !rows.length);
    this.foot();
    this.updateActions();
    this.renderNav();
  }
  // volné místo: zjišťuje se mimo výpis (pomalý server ho nezdrží); -1 = nejde zjistit
  async loadFree() {
    const dir = this.dir, id = st.cur;
    if (!dir) { this.free = -1; this.foot(); return; }
    const n = await (this.local ? A().LocalFree(dir) : A().FreeSpace(id, dir)).catch(() => -1);
    if (dir !== this.dir || (!this.local && id !== st.cur)) return;
    this.free = n; this.foot();
  }
  foot() {
    const f = $(".pane-foot", this.el);
    if (!this.ready) { f.textContent = ""; return; }
    this.footMain(f);
    if (this.free >= 0 && this.dir) f.insertAdjacentHTML("beforeend", `<span class="free" title="Volné místo na ${this.local ? "disku" : "serveru"}">volno ${bytes(this.free)}</span>`);
  }
  footMain(f) {
    const files = this.entries.filter((e) => !e.isDir);
    const sel = this.selected();
    const sb = sel.reduce((a, e) => a + (e.isDir ? 0 : e.size), 0);
    f.textContent = sel.length
      ? `vybráno ${sel.length}${sb ? " · " + bytes(sb) : ""}`
      : `${this.entries.length - files.length} složek, ${files.length} souborů · ${bytes(files.reduce((a, e) => a + e.size, 0))}`;
    if (st.compare && other(this).ready) {
      const c = { only: 0, diff: 0 };
      for (const e of this.entries) { const k = this.cmpClass(e); if (k === "cmp-only") c.only++; else if (k === "cmp-diff") c.diff++; }
      f.innerHTML = `<span class="cmp-legend"><span><i style="background:var(--accent)"></i>jen tady ${c.only}</span><span><i style="background:var(--warn)"></i>jiná velikost ${c.diff}</span><span>šedě = stejné</span></span>`;
    }
  }
  updateActions() {
    const can = this.ready && other(this).ready;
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

  // jen přebarvit výběr – NEpřestavovat řádky (nový řádek pod myší = dvojklik se nespáruje)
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
      if (e.button === 0 && e.detail === 2) return this.up();
      if (e.button === 0 && !e.ctrlKey && !e.shiftKey) { this.sel.clear(); this.anchor = null; this.paintSel(); }
      return;
    }
    const p = tr.dataset.p;
    if (e.button === 0 && e.detail === 2 && !e.ctrlKey && !e.shiftKey) { // dvojklik = otevřít
      this.pendingSingle = null;
      this.sel = new Set([p]); this.anchor = p;
      return this.activate(this.entry(p));
    }
    if (e.button === 2 && this.sel.has(p)) return;
    // klik na už vybraný řádek bez modifikátorů: výběr se upraví až na "click" (aby šlo táhnout víc souborů)
    if (e.button === 0 && this.sel.has(p) && !e.ctrlKey && !e.shiftKey) { this.pendingSingle = p; return; }
    this.pendingSingle = null;
    const rows = this.visible().map((x) => x.path);
    if (e.shiftKey && this.anchor) {
      const a = rows.indexOf(this.anchor), b = rows.indexOf(p);
      if (!e.ctrlKey) this.sel.clear();
      rows.slice(Math.min(a, b), Math.max(a, b) + 1).forEach((x) => this.sel.add(x));
    } else if (e.ctrlKey) {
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
    const n = await promptBox("Nová složka", "Název");
    if (!n) return;
    try {
      if (this.local) await A().LocalMkdir(this.dir, n); else await A().Mkdir(st.cur, this.dir, n);
      await this.load(this.dir);
      const p = this.entries.find((e) => e.name === n)?.path;
      if (p) { this.sel = new Set([p]); this.anchor = p; this.render(); }
    } catch (e) { fail(e); }
  }
  async rename(en) {
    if (this.root) return;
    const n = await promptBox("Přejmenovat", "Nový název", en.name);
    if (!n || n === en.name) return;
    try {
      if (this.local) await A().LocalRename(en.path, n); else await A().Rename(st.cur, en.path, n);
      await this.load(this.dir, true);
    } catch (e) { fail(e); }
  }
  async del(sel) {
    if (!sel.length || this.root) return;
    const dirs = sel.filter((x) => x.isDir).length;
    const what = sel.length === 1 ? `<b>${esc(sel[0].name)}</b>` : `${sel.length} položek`;
    const ok = this.local
      ? await confirmBox("Smazat", `Přesunout ${what} do Koše?`, "Do Koše", true)
      : await confirmBox("Smazat ze serveru", `Opravdu smazat ${what} na serveru?${dirs ? " Složky se smažou i s obsahem." : ""} <b>Nejde to vrátit.</b>`, "Smazat", true);
    if (!ok) return;
    try {
      if (this.local) await A().LocalDelete(sel.map((x) => x.path)); else await A().Delete(st.cur, sel.map((x) => x.path));
      await this.load(this.dir, true);
    } catch (e) { fail(e); }
  }

  rowMenu(e) {
    const sel = this.selected();
    if (!sel.length) return;
    const one = sel.length === 1 ? sel[0] : null;
    const can = other(this).ready;
    const copy = () => { A().CopyText(sel.map((x) => x.path).join("\n")); toast("Zkopírováno"); };
    const items = this.root ? [
      one && { label: "Otevřít", key: "Enter", run: () => this.activate(one) },
      { label: "Ukázat v Průzkumníku", run: () => A().OpenLocal(sel[0].path) },
    ] : this.local ? [
      one && { label: "Otevřít", key: "Enter", run: () => this.activate(one) },
      { label: "Nahrát na server →", disabled: !can, run: () => upload(sel.map((x) => x.path), panes.R.dir) },
      "-",
      one && { label: "Přejmenovat…", key: "F2", run: () => this.rename(one) },
      { label: "Ukázat v Průzkumníku", run: () => A().ShowInFolder(sel[0].path) },
      { label: sel.length > 1 ? "Kopírovat cesty" : "Kopírovat cestu", key: "Ctrl+C", run: copy },
      "-",
      { label: "Smazat (do Koše)…", key: "Delete", danger: true, run: () => this.del(sel) },
    ] : [
      one && { label: "Otevřít", key: "Enter", run: () => this.activate(one) },
      one && !one.isDir && { label: "Upravit v editoru", run: () => editRemote(one) },
      { label: "← Stáhnout", disabled: !can, run: () => download(sel.map((x) => x.path), panes.L.dir) },
      { label: "Stáhnout do…", run: () => downloadTo(sel.map((x) => x.path)) },
      one && one.isDir && { label: "Synchronizovat složku…", disabled: !can, run: () => syncDialog(one.path) },
      "-",
      one && { label: "Přejmenovat…", key: "F2", run: () => this.rename(one) },
      st.caps?.chmod !== false && { label: "Práva…", run: () => chmod(sel) },
      { label: sel.length > 1 ? "Kopírovat cesty" : "Kopírovat cestu", key: "Ctrl+C", run: copy },
      one && { label: "Informace", run: () => info(one) },
      "-",
      { label: "Smazat…", key: "Delete", danger: true, run: () => this.del(sel) },
    ];
    showMenu(e.clientX, e.clientY, items);
  }
  bgMenu(e) {
    if (!this.ready || this.root) return;
    showMenu(e.clientX, e.clientY, [
      { label: "Nová složka…", key: "F7", run: () => this.mkdir() },
      !this.local && { label: "Nahrát soubory…", run: async () => { const f = await A().PickFiles("Nahrát soubory"); if (f?.length) upload(f, this.dir); } },
      !this.local && { label: "Synchronizovat…", disabled: !other(this).ready, run: () => syncDialog() },
      "-",
      { label: "Obnovit", key: "F5", run: () => this.load(this.dir, true) },
      { label: "Kopírovat cestu složky", run: () => { A().CopyText(this.dir); toast("Zkopírováno"); } },
      this.local && { label: "Otevřít v Průzkumníku", run: () => A().OpenLocal(this.dir) },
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
      case "Backspace": e.preventDefault(); return this.up();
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
    if (e.ctrlKey && (e.key === "a" || e.key === "A")) { e.preventDefault(); this.sel = new Set(rows); this.paintSel(); }
    else if (e.ctrlKey && (e.key === "c" || e.key === "C") && sel.length) { A().CopyText(sel.map((x) => x.path).join("\n")); toast("Cesta zkopírována"); }
    else if (e.key.length === 1 && !e.ctrlKey && !e.altKey && e.key !== " ") { // skok na položku začínající písmenem
      const ch = e.key.toLowerCase();
      const list = this.visible();
      const start = cur + 1;
      const hit = [...list.slice(start), ...list.slice(0, start)].find((x) => x.name.toLowerCase().startsWith(ch));
      if (hit) move(rows.indexOf(hit.path), false);
    }
  }
}

let localPlaces = [];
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
// poslední složka na serveru – zvlášť pro každý server
const remoteKey = (id) => "spojka.remoteDir." + id;
let saveRemoteT;
function rememberRemote(id, dir) { clearTimeout(saveRemoteT); saveRemoteT = setTimeout(() => localStorage.setItem(remoteKey(id), dir), 300); }
function rememberLocal(dir) { clearTimeout(saveLocalT); saveLocalT = setTimeout(() => localStorage.setItem("spojka.localDir", dir), 300); }

/* ---------- akce přenosů ---------- */
function enqMsg(r, what) {
  if (!r) return;
  const parts = [];
  if (r.added) parts.push(`${r.added} ${what}`);
  if (r.existing) parts.push(`${r.existing} z nich už v cíli je – ověří se a doplní jen chybějící data`);
  if (r.skipped) parts.push(`přeskočeno ${r.skipped} (už existují)`);
  if (r.dupes) parts.push(`${r.dupes} už ve frontě`);
  if (r.added && r.need >= 0) parts.push(`přenese se ${bytes(r.need)}`);
  if (parts.length) toast("Ve frontě: " + parts.join(" · "));
}
// zařadit; když se to nevejde na disk / do datového limitu, zeptat se a případně zařadit přesto
async function enqueueChecked(call, what) {
  try {
    let r = await call(false);
    if (r.confirm) {
      const ok = await confirmBox("Opravdu přenést?", esc(r.warn).replace(/\n/g, "<br>"), "Přenést přesto");
      if (!ok) return;
      r = await call(true);
    }
    enqMsg(r, what);
  } catch (e) { fail(e); }
}
function download(paths, localDir) {
  if (!paths.length || !st.connected) return;
  if (!localDir) return toast("V levém panelu nejdřív otevři složku, kam se má stahovat", true);
  const id = st.cur;
  return enqueueChecked((force) => A().Download(id, paths, localDir, force), "ke stažení");
}
async function downloadTo(paths) {
  const d = await A().PickFolder("Stáhnout do…");
  if (d) return download(paths, d);
}
function upload(paths, remoteDir) {
  if (!paths.length) return;
  if (!st.connected) return toast("Nejdřív se připoj k serveru", true);
  const id = st.cur;
  return enqueueChecked((force) => A().UploadPaths(id, remoteDir, paths, force), "k nahrání");
}
async function openRemote(en) { try { await A().OpenRemote(st.cur, en.path); toast(`Stahuji ${en.name} – po dokončení se otevře`); } catch (e) { fail(e); } }
async function editRemote(en) {
  try { await A().EditRemote(st.cur, en.path); toast(`${en.name}: po stažení se otevře; každé uložení se nahraje zpět`); } catch (e) { fail(e); }
}

async function chmod(sel) {
  if (!sel.length) return;
  const p0 = sel[0].perm & 0o777;
  const bits = [["Vlastník", 6], ["Skupina", 3], ["Ostatní", 0]];
  const res = await modal(`<h2>Práva</h2><p class="muted">${sel.length === 1 ? esc(sel[0].name) : sel.length + " položek"}</p>
    <div class="perm-grid"><span></span><span>čtení</span><span>zápis</span><span>spouštění</span>
    ${bits.map(([l, sh]) => `<span>${l}</span>` + [4, 2, 1].map((b) => `<input type="checkbox" data-b="${b << sh}" ${p0 & (b << sh) ? "checked" : ""}>`).join("")).join("")}
    </div><div class="row"><label>Číselně</label><input type="text" id="oct" value="${p0.toString(8).padStart(3, "0")}"></div>
    <div class="foot"><button class="ghost" data-x="0">Zrušit</button><button data-x="1">Nastavit</button></div>`,
    (m, close) => {
      const boxes = $$("[data-b]", m);
      const calc = () => boxes.reduce((a, b) => a | (b.checked ? +b.dataset.b : 0), 0);
      boxes.forEach((b) => (b.onchange = () => ($("#oct", m).value = calc().toString(8).padStart(3, "0"))));
      $("#oct", m).oninput = () => { const v = parseInt($("#oct", m).value, 8); if (!isNaN(v)) boxes.forEach((b) => (b.checked = !!(v & +b.dataset.b))); };
      $('[data-x="0"]', m).onclick = () => close(null);
      $('[data-x="1"]', m).onclick = () => close(parseInt($("#oct", m).value, 8));
    });
  if (res == null || isNaN(res)) return;
  try { await A().Chmod(st.cur, sel.map((x) => x.path), res); await panes.R.load(panes.R.dir, true); } catch (e) { fail(e); }
}
function info(en) {
  modal(`<h2>${esc(en.name)}</h2>
    <div class="row"><label>Cesta</label><code>${esc(en.path)}</code></div>
    <div class="row"><label>Typ</label><span>${en.isDir ? "složka" : "soubor"}${en.isLink ? " (odkaz)" : ""}</span></div>
    ${en.isDir ? "" : `<div class="row"><label>Velikost</label><span>${bytes(en.size)} (${en.size.toLocaleString("cs-CZ")} B)</span></div>`}
    <div class="row"><label>Změněno</label><span>${date(en.mtime)}</span></div>
    <div class="row"><label>Práva</label><code>${esc(en.mode)} (${(en.perm & 0o7777).toString(8)})</code></div>
    <div class="foot"><button data-x="1" autofocus>Zavřít</button></div>`,
    (m, close) => ($("[data-x]", m).onclick = () => close()));
}

/* ---------- synchronizace ---------- */
function syncDialog(remoteDir) {
  remoteDir = remoteDir || panes.R.dir;
  const localDir = panes.L.dir;
  return modal(`<h2>Synchronizovat složky</h2>
    <div class="row"><label>Na serveru</label><code>${esc(remoteDir)}</code></div>
    <div class="row"><label>V počítači</label><code>${esc(localDir)}</code></div>
    <div class="row"><label>Směr</label><select id="sy-dir">
      <option value="down">ze serveru do počítače</option><option value="up">z počítače na server</option></select></div>
    <p class="muted">Přenese jen soubory, které na druhé straně chybí nebo se liší (velikost, novější čas). Nic se nemaže.</p>
    <div id="sy-out"></div>
    <div class="foot"><button class="ghost" data-x="0">Zavřít</button><button class="ghost" id="sy-plan">Porovnat znovu</button><button id="sy-run" disabled>Přenést</button></div>`,
    (m, close) => {
      let plan = null;
      const out = $("#sy-out", m);
      const doPlan = async () => {
        out.innerHTML = `<p class="muted">Porovnávám…</p>`;
        $("#sy-run", m).disabled = true;
        try {
          plan = await A().PlanSync(st.cur, remoteDir, localDir, $("#sy-dir", m).value === "up");
          const f = plan.files || [];
          out.innerHTML = `<p><b>${f.length}</b> souborů k přenosu (${bytes(plan.bytes)}), ${plan.same} beze změny.</p>` +
            (f.length ? `<div class="sync-list">${f.slice(0, 300).map((x) => `<div><span>${esc(plan.dir === "down" ? x.remote : x.local)}</span><span>${esc(x.why)}</span><span>${bytes(x.size)}</span></div>`).join("")}${f.length > 300 ? `<div><span class="muted">… a dalších ${f.length - 300}</span></div>` : ""}</div>` : "");
          $("#sy-run", m).disabled = !f.length;
        } catch (e) { out.innerHTML = ""; fail(e); }
      };
      $("#sy-plan", m).onclick = doPlan;
      $("#sy-dir", m).onchange = doPlan;
      $("#sy-run", m).onclick = async () => { if (plan) { enqMsg(await A().RunSync(plan), "k synchronizaci"); close(true); } };
      $('[data-x="0"]', m).onclick = () => close(null);
      doPlan();
    }, true);
}

/* =========================================================
   Servery
   ========================================================= */
async function loadServers() {
  st.servers = (await A().Servers()) || [];
  if (st.cur && !st.servers.some((s) => s.id === st.cur)) st.cur = "";
  if (!st.cur && st.servers.length) {
    const last = localStorage.getItem("spojka.server");
    st.cur = st.servers.some((s) => s.id === last) ? last : st.servers[0].id;
  }
  $("#srvSel").innerHTML = st.servers.length
    ? st.servers.map((s) => `<option value="${esc(s.id)}" ${s.id === st.cur ? "selected" : ""}>${esc(s.name)} (${s.proto ? esc(s.proto) + "://" : ""}${esc(s.user)}@${esc(s.host)})</option>`).join("")
    : `<option value="">— žádný server —</option>`;
  updateConn();
}
function updateConn(state) {
  const c = $("#connState");
  c.className = "conn" + (st.connected ? " on" : state === "busy" ? " busy" : "");
  $(".txt", c).textContent = state === "busy" ? "připojuji…" : st.connected ? "připojeno" : "nepřipojeno";
  $("#srvConnect").textContent = st.connected ? "Odpojit" : "Připojit";
  $("#srvConnect").disabled = !st.cur || state === "busy";
  $("#srvEdit").disabled = !st.cur;
  $("#pR .pane-title").textContent = st.connected ? st.servers.find((s) => s.id === st.cur)?.name || "Server" : "Server";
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
  localStorage.setItem("spojka.server", st.cur);
  connect();
};
$("#srvConnect").onclick = () => (st.connected ? disconnect() : connect());
$("#srvAdd").onclick = () => editServer(null);
$("#srvEdit").onclick = () => editServer(st.servers.find((s) => s.id === st.cur));

async function connect() {
  if (!st.cur) return;
  updateConn("busy");
  const id = st.cur;
  try {
    let r = await A().Connect(id);
    if (r.hostKey) {
      const ok = await confirmBox(r.hostKey.cert ? "Neověřený certifikát" : "Neznámý server", r.hostKey.cert
        ? `Certifikát serveru <b>${esc(r.hostKey.host)}</b> nepodepsala žádná důvěryhodná autorita (vlastní / self-signed). Otisk certifikátu:<br><br><code>${esc(r.hostKey.fingerprint)}</code><br><br>Důvěřovat a uložit? (Když se certifikát později změní, Spojka se nepřipojí a upozorní tě.)`
        : `Připojuješ se k <b>${esc(r.hostKey.host)}</b> poprvé. Otisk klíče serveru:<br><br><code>${esc(r.hostKey.fingerprint)}</code><br><br>Důvěřovat a uložit? (Když se klíč serveru později změní, Spojka se nepřipojí a upozorní tě.)`, "Důvěřovat");
      if (!ok) { updateConn(); return; }
      await A().AcceptHost(id, r.hostKey.fingerprint);
      r = await A().Connect(id);
    }
    if (st.cur !== id) return;
    st.caps = r.caps || {};
    st.connected = true;
    updateConn();
    const s = st.servers.find((x) => x.id === id);
    panes.R.dir = "";
    // naposledy otevřená složka; neexistuje-li, nejbližší nadřazená; jinak start ze serveru / domovská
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
    const lbl = `${n.name}${n.desc && n.desc !== n.name ? " – " + n.desc : ""}${n.addrs?.length ? " (" + n.addrs.join(", ") + ")" : " (bez IP)"}`;
    html += `<option value="${esc(n.name)}" data-desc="${esc(n.desc || "")}" ${sel ? "selected" : ""}>${esc(lbl)}</option>`;
  }
  if (!found && cur) html += `<option value="${esc(cur)}" data-desc="${esc(curDesc || "")}" selected>${esc(cur)}${curDesc ? " – " + esc(curDesc) : ""} (teď nepřipojené)</option>`;
  return html;
}
const ifaceVal = (sel) => [sel.value, sel.selectedOptions[0]?.dataset.desc || ""];

// typy serverů: SFTP je výchozí a hlavní
const PROTOS = [["sftp", "SFTP (SSH)"], ["ftps", "FTPS – FTP se šifrováním (AUTH TLS)"], ["ftpsi", "FTPS implicitní (port 990)"], ["ftp", "FTP bez šifrování"],
  ["davs", "WebDAV (HTTPS) – Nextcloud, NAS…"], ["dav", "WebDAV bez šifrování (HTTP)"], ["s3", "S3 – AWS, Backblaze B2, Wasabi, R2, MinIO…"], ["smb", "SMB – sdílená složka Windows / NAS"]];
const PORT = { sftp: 22, ftp: 21, ftps: 21, ftpsi: 990, dav: 80, davs: 443, s3: 0, smb: 445 };
const PROTO_HINT = {
  ftp: "Pozor: heslo i data jdou sítí nešifrovaně. Kontrola souborů jen když server umí HASH, jinak vzorky dat.",
  ftps: "Kontrola souborů hashem, když ho server umí (FileZilla Server, ProFTPD…), jinak vzorky dat. Nahrávání jedním proudem s navázáním.",
  ftpsi: "Kontrola souborů hashem, když ho server umí, jinak vzorky dat. Nahrávání jedním proudem s navázáním.",
  dav: "Pozor: heslo i data jdou sítí nešifrovaně. Kontrola souborů vzorky dat. Nahrávání po výpadku od začátku.",
  davs: "Kontrola souborů vzorky dat (WebDAV hash nedává). Nahrávání po výpadku začne od začátku.",
  s3: "Složky = buckety a prefixy. Kontrola MD5 (ETag), u velkých objektů vzorky dat. Nahrávání po výpadku od začátku.",
  smb: "Kontrola souborů vzorky dat. Přes internet bývá SMB blokované – hodí se v síti doma nebo přes VPN.",
};

async function editServer(s) {
  const isNew = !s;
  s = s || { proto: "", name: "", host: "", port: 22, user: "", auth: "password", keyPath: "", remoteDir: "", localDir: "", interface: "", ifaceDesc: "", path: "", region: "" };
  const pr0 = s.proto || "sftp";
  const protoOpts = PROTOS.map(([v, l]) => `<option value="${v}" ${v === pr0 ? "selected" : ""}>${l}</option>`).join("");
  const ifOpts = await ifaceOptions(s.interface || "", s.ifaceDesc, [["", "Podle nastavení"], ["-", "Automaticky (podle Windows)"]]);
  const res = await modal(`
    <h2>${isNew ? "Nový server" : "Upravit server"}</h2>
    <div class="row"><label>Typ</label><select id="f-proto">${protoOpts}</select>
      <div class="hint" id="h-proto"></div></div>
    <div class="row"><label>Název</label><input type="text" id="f-name" value="${esc(s.name)}" placeholder="např. Seedbox (nepovinné)"></div>
    <div class="row"><label>Server</label><input type="text" id="f-host" value="${esc(s.host)}" placeholder="example.com nebo IP" spellcheck="false" autofocus></div>
    <div class="row"><label>Port</label><input type="number" id="f-port" value="${s.port || ""}" min="1" max="65535" placeholder="výchozí"></div>
    <div class="row" id="r-path"><label>Cesta (kořen)</label><input type="text" id="f-path" value="${esc(s.path || "")}" placeholder="např. /remote.php/dav/files/jmeno" spellcheck="false">
      <div class="hint">Část adresy za serverem, kde WebDAV začíná (Nextcloud: /remote.php/dav/files/&lt;jméno&gt;). Prázdné = kořen.</div></div>
    <div class="row" id="r-region"><label>Region</label><input type="text" id="f-region" value="${esc(s.region || "")}" placeholder="např. eu-central-1 (nepovinné)" spellcheck="false"></div>
    <div class="row"><label id="l-user">Uživatel</label><input type="text" id="f-user" value="${esc(s.user)}" spellcheck="false"></div>
    <div class="row" id="r-auth"><label>Přihlášení</label><select id="f-auth">
      <option value="password" ${s.auth !== "key" ? "selected" : ""}>Heslo</option>
      <option value="key" ${s.auth === "key" ? "selected" : ""}>SSH klíč</option></select></div>
    <div class="row" id="r-key"><label>Soubor s klíčem</label><div class="inline"><input type="text" id="f-key" value="${esc(s.keyPath)}" spellcheck="false"><button class="ghost" id="pickKey">Vybrat…</button></div>
      <div class="hint">OpenSSH formát (id_ed25519, id_rsa). PuTTY .ppk převeď v PuTTYgenu (Conversions → Export OpenSSH key).</div></div>
    <div class="row"><label id="l-secret">Heslo</label><input type="password" id="f-secret" placeholder="${isNew ? "" : "beze změny"}"></div>
    <div class="row"><label></label><div class="hint" style="margin:0">Uloží se zašifrovaně do složky Spojka-data vedle programu (ne do Windows).</div></div>
    <div class="section">Výchozí složky a síť</div>
    <div class="row"><label>Na serveru</label><input type="text" id="f-rdir" value="${esc(s.remoteDir)}" placeholder="domovská složka" spellcheck="false"></div>
    <div class="row"><label>V počítači</label><div class="inline"><input type="text" id="f-ldir" value="${esc(s.localDir)}" placeholder="beze změny" spellcheck="false"><button class="ghost" id="pickL">Vybrat…</button></div></div>
    <div class="row"><label>Síťové rozhraní</label><select id="f-if">${ifOpts}</select></div>
    <div class="foot">${isNew ? "" : `<button class="ghost left" data-x="del" style="color:var(--err)">Smazat server</button>`}
      <button class="ghost" data-x="0">Zrušit</button><button data-x="1">${isNew ? "Přidat a připojit" : "Uložit"}</button></div>`,
    (m, close) => {
      const auth = $("#f-auth", m), proto = $("#f-proto", m), port = $("#f-port", m);
      let prev = proto.value;
      const upd = () => {
        const p = proto.value, sftp = p === "sftp";
        $("#r-auth", m).style.display = sftp ? "" : "none";
        $("#r-key", m).style.display = sftp && auth.value === "key" ? "" : "none";
        $("#r-path", m).style.display = p === "dav" || p === "davs" ? "" : "none";
        $("#r-region", m).style.display = p === "s3" ? "" : "none";
        $("#l-user", m).textContent = p === "s3" ? "Access key" : "Uživatel";
        $("#l-secret", m).textContent = sftp && auth.value === "key" ? "Heslo ke klíči" : p === "s3" ? "Secret key" : "Heslo";
        $("#h-proto", m).textContent = PROTO_HINT[p] || "";
        $("#f-host", m).placeholder = p === "s3" ? "s3.eu-central-1.amazonaws.com (http://… = bez TLS)" : "example.com nebo IP";
        $("#f-user", m).placeholder = p === "smb" ? "uživatel nebo DOMÉNA\\uživatel" : "";
        $("#f-rdir", m).placeholder = p === "s3" ? "/bucket/složka" : p === "smb" ? "/sdílená-složka" : "domovská složka";
        // port: výchozí podle typu (vlastní nechat)
        if (!port.value || +port.value === PORT[prev]) port.value = PORT[p] || "";
        prev = p;
      };
      auth.onchange = upd; proto.onchange = upd; upd();
      $("#pickKey", m).onclick = async () => { const f = await A().PickKeyFile(); if (f) $("#f-key", m).value = f; };
      $("#pickL", m).onclick = async () => { const d = await A().PickFolder("Výchozí složka v počítači"); if (d) $("#f-ldir", m).value = d; };
      $('[data-x="0"]', m).onclick = () => close(null);
      const del = $('[data-x="del"]', m);
      if (del) del.onclick = () => close({ del: true });
      $('[data-x="1"]', m).onclick = () => {
        const host = $("#f-host", m).value.trim(), user = $("#f-user", m).value.trim();
        if (!host || !user) return toast("Vyplň server a uživatele", true);
        const secret = $("#f-secret", m).value;
        const [ifn, ifd] = ifaceVal($("#f-if", m));
        close({
          srv: { ...s, proto: proto.value === "sftp" ? "" : proto.value, name: $("#f-name", m).value.trim(), host,
            port: +$("#f-port", m).value || 0, user, auth: proto.value === "sftp" ? auth.value : "password",
            path: $("#f-path", m).value.trim(), region: $("#f-region", m).value.trim(),
            keyPath: $("#f-key", m).value.trim(), remoteDir: $("#f-rdir", m).value.trim(), localDir: $("#f-ldir", m).value.trim(),
            interface: ifn, ifaceDesc: ifd },
          secret, setSecret: isNew || secret !== "",
        });
      };
    });
  if (!res) return;
  if (res.del) {
    if (!(await confirmBox("Smazat server", `Smazat server <b>${esc(s.name)}</b> i jeho uložené heslo? Přenosy ve frontě zůstanou.`, "Smazat", true))) return;
    try {
      if (st.cur === s.id) disconnect();
      await A().DeleteServer(s.id);
      st.cur = "";
      await loadServers(); panes.R.render();
    } catch (e) { fail(e); }
    return;
  }
  try {
    const saved = await A().SaveServer(res.srv, res.secret, res.setSecret);
    if (st.connected) disconnect();
    st.cur = saved.id;
    localStorage.setItem("spojka.server", st.cur);
    await loadServers();
    connect();
  } catch (e) { fail(e); }
}

/* =========================================================
   Přenosy: záložky, skupiny (složky), výběr, klávesy
   ========================================================= */
const statusLabel = { queued: "čeká", running: "", retrying: "navazuji", verifying: "kontroluji", paused: "zastaveno", done: "hotovo", error: "chyba" };
const ACTIVE = ["running", "retrying", "verifying"];
const STOPPABLE = ["running", "retrying", "verifying", "queued"];
// Hotové a chybné mají svou záložku. Fronta bere hotové jen kvůli součtům složek (průběh, zbývá) – nezobrazí je.
const inTab = (it, tab) => (tab === "done" ? it.status === "done" : tab === "error" ? it.status === "error" : it.status !== "error");

$$(".tab").forEach((t) => (t.onclick = () => {
  st.tab = t.dataset.tab;
  $$(".tab").forEach((x) => x.classList.toggle("active", x === t));
  st.qsel.clear();
  $("#trList").innerHTML = "";
  renderQueue();
}));
$("#transfers").addEventListener("mousedown", (e) => { if (!e.target.closest("input, select")) setFocus("Q"); }, true);

// řádky: skupina (stahovaná složka) nebo jednotlivý soubor; soubory skupiny jen když je rozbalená
function buildRows() {
  let items = st.queue.filter((it) => inTab(it, st.tab));
  if (st.qfilter) { // hledání: plochý seznam odpovídajících souborů (i ze složek)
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
  const hideDone = st.tab === "queue"; // hotové jsou v záložce Hotové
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
  let size = 0, done = 0, speed = 0, avg = 0, nDone = 0, nErr = 0, nRetry = 0, nRun = 0, nPause = 0, nQueue = 0;
  for (const it of g.items) {
    size += it.size; done += it.done; speed += it.speed || 0;
    if (ACTIVE.includes(it.status)) avg += itemAvg(it);
    if (it.status === "done") nDone++; else if (it.status === "error") nErr++; else if (it.status === "retrying") nRetry++;
    else if (ACTIVE.includes(it.status)) nRun++; else if (it.status === "paused") nPause++; else nQueue++;
  }
  const status = nRetry ? "retrying" : nRun ? "running" : nQueue ? "queued" : nPause ? "paused" : nErr ? "error" : "done";
  return { size, done, speed, avg, status, nDone, nErr, nRun, nRetry, n: g.items.length, outages, downMs };
}

const avgSpeed = new Map(); // id → klouzavý průměr rychlosti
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
  $$(".tab").forEach((t) => {
    const k = t.dataset.tab;
    const n = k === "edits" ? st.edits.length : counts[k];
    const s = $(".n", t);
    s.textContent = n ? `(${n})` : "";
    s.classList.toggle("has", k === "error" && n > 0);
  });
  summary();
  if (st.tab === "edits") return renderEdits();
  const out = buildRows();
  if (!out.length) {
    box.innerHTML = `<div class="tr-empty">${st.qfilter ? "Nic neodpovídá hledání." : st.tab === "queue" ? "Fronta je prázdná. Vyber soubory nebo složky a dej Stáhnout / Nahrát, nebo je přetáhni z jednoho panelu do druhého." : st.tab === "done" ? "Zatím nic hotového." : "Žádné chyby."}</div>`;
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
      el.textContent = `… a dalších ${row.n} souborů`;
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
  const nobar = done <= 0 && !ACTIVE.includes(status); // čekající bez staženého kusu: prázdný pruh nemá smysl
  setA(el, "className", `tr ${status}${row.child ? " child" : ""}${selected ? " sel" : ""}${nobar ? " nobar" : ""}`);
  setT($(".tw", el), row.isGroup ? (st.expanded.has(row.gid) ? "▾" : "▸") : "");
  setA($(".tw", el), "title", row.isGroup ? "Rozbalit / sbalit (Enter, šipky ← →)" : "");
  setT($(".dir", el), row.dir === "down" ? "↓" : "↑");
  setA($(".dir", el), "title", row.dir === "down" ? "stahování" : "nahrávání");
  const nm = $(".name", el);
  const nmHtml = row.isGroup
    ? `${esc(row.name)}<small>složka · ${g.nDone}/${g.n} souborů${g.nErr ? ` · ${g.nErr} s chybou` : ""} · ${esc(row.serverName || "")}</small>`
    : `${esc(row.name)}${row.child ? "" : `<small>${esc(row.serverName || "")}</small>`}`;
  if (nm.innerHTML !== nmHtml) nm.innerHTML = nmHtml;
  setA(nm, "title", (!g && row.note ? row.note + "\n" : "") + (row.isGroup ? row.name : row.dir === "down" ? `${row.remote}\n→ ${row.local}` : `${row.local}\n→ ${row.remote}`));
  const pct = size > 0 ? (done / size) * 100 : status === "done" ? 100 : 0;
  const bar = $(".bar > div", el), tf = `scaleX(${(pct / 100).toFixed(3)})`;
  if (bar.style.transform !== tf) bar.style.transform = tf; // jen kompozice, žádný přepočet layoutu
  const b = $(".badge", el);
  setA(b, "className", "badge " + status);
  let lbl = statusLabel[status] ?? status;
  if (!g && status === "retrying" && row.nextTry > now) lbl += ` za ${Math.ceil((row.nextTry - now) / 1000)} s`;
  if (!g && status === "done") lbl = { ok: "hotovo · SHA-256 sedí", md5: "hotovo · MD5 sedí", sample: "hotovo · velikost a vzorky sedí", skipped: "hotovo · bez kontroly" }[row.verified] || "hotovo";
  if (g && status === "retrying") lbl = `navazuji (${g.nRetry})`;
  if (!g && status === "verifying" && row.hashWait) lbl = "čeká na kontrolu";
  setA(b, "title", !g && status === "verifying" ? (row.hashWait ? "Na serveru se právě kontroluje jiný soubor. Kontroluje se vždy jen jeden najednou, aby se server nepřetížil; tenhle přijde na řadu hned po něm." : "Porovnává se kontrolní součet (SHA-256) souboru v počítači a na serveru.") : "");
  setT(b, lbl);
  let s = `${bytes(done)} z ${bytes(size)}`;
  if (size > 0 && status !== "done") s += ` · ${Math.floor(pct)} %`;
  const avg = g ? g.avg : itemAvg(row);
  if (ACTIVE.includes(status) && status !== "verifying" && (speed > 0 || avg > 0)) {
    s += ` · ${bytes(speed)}/s`;
    if (avg > 0) s += ` (průměr ${bytes(avg)}/s) · zbývá ${dur((size - done) / avg)}`;
    if (!g && row.total > 1) s += ` · ${row.active}/${row.total} spojení`;
  }
  const outN = g ? g.outages : row.outages || 0, outMs = g ? g.downMs : row.downMs || 0;
  if (outN) s += ` · výpadky ${outN}× (${dur(outMs / 1000) || "0 s"})`;
  setT($(".stat", el), s);
  const msgEl = $(".msg", el);
  let msg = "", note = false;
  if (!g) {
    if (status === "retrying") msg = row.error ? `${row.error} (pokus ${row.attempts})` : "";
    else if (status === "error") msg = row.error || "";
    else if (row.note) { note = true; }
  } else if (g.nErr && st.tab !== "done") msg = `${g.nErr} soubor(ů) s chybou – detail v záložce Chyby`;
  setT(msgEl, msg);
  msgEl.classList.toggle("note", note);
  const key = `${status}|${row.isGroup ? "g" : ""}|${row.dir}`;
  const btns = $(".btns", el);
  if (btns.dataset.k !== key) {
    btns.dataset.k = key;
    const bs = [];
    if (STOPPABLE.includes(status)) bs.push(`<button class="mini" data-a="stop" title="Zastavit a odpojit (mezerník)">Stop</button>`);
    if (["paused", "error"].includes(status)) bs.push(`<button class="mini" data-a="resume" title="Pokračovat tam, kde přestal (mezerník)">Navázat</button>`);
    if (status === "done" && row.dir === "down" && !row.isGroup) bs.push(`<button class="mini" data-a="show" title="Ukázat ve složce">Složka</button>`);
    bs.push(`<button class="mini x" data-a="remove" title="${status === "done" ? "Odebrat ze seznamu" : "Vyřadit z fronty"} (Delete)">✕</button>`);
    btns.innerHTML = bs.join("");
  }
  el._row = row;
}

// průměr celkové rychlosti za posledních 5 minut přenosu (z grafu) – jako JDownloader
function avgTotal() {
  const p = speedPts.filter((x) => x.act);
  return p.length ? p.reduce((a, x) => a + x.v, 0) / p.length : 0;
}
// Lišta fronty se zalamuje jen podle šířky okna: souhrn a záložky dostanou pevnou šířku
// podle nejdelšího možného textu, takže změna počtů/rychlosti lištu nikdy nepřehodí.
async function fixHeadWidths() {
  try { await document.fonts.ready; } catch {}
  const sum = $("#trSummary"), tabs = $(".tr-head .tabs");
  const keepS = sum.textContent, ns = $$(".tab .n", tabs), keepN = ns.map((n) => n.textContent);
  sum.style.width = tabs.style.width = "";
  sum.textContent = "běží 12, čeká 999 · teď 99,9 MB/s · průměr 99,9 MB/s · zbývá celkem 99 h 59 min";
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
  el.textContent = `běží ${act}${waiting ? `, čeká ${waiting}` : ""} · teď ${bytes(speed)}/s` +
    (avg > 0 ? ` · průměr ${bytes(avg)}/s · zbývá celkem ${dur(left / avg)}` : "");
  el.title = `Zbývá přenést ${bytes(left)} (fronta bez zastavených)\nZbývající čas je podle průměrné rychlosti za posledních 5 minut, včetně výpadků.`;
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
    if (!e.ctrlKey) st.qsel.clear();
    rows.slice(Math.min(a, b), Math.max(a, b) + 1).forEach((r) => qIds(r).forEach((id) => st.qsel.add(id)));
  } else if (e.ctrlKey) {
    const all = ids.every((id) => st.qsel.has(id));
    ids.forEach((id) => (all ? st.qsel.delete(id) : st.qsel.add(id)));
    st.qanchor = row.id;
  } else {
    st.qsel = new Set(ids);
    st.qanchor = row.id;
  }
  renderQueue();
});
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
    anyRun && { label: "Stop", key: "mezerník", run: () => A().Stop(sel.map((x) => x.id)) },
    anyStopped && { label: "Navázat", key: "mezerník", run: () => A().Resume(sel.map((x) => x.id)) },
    sel.some((x) => ["queued", "paused", "error"].includes(x.status)) && { label: "Spustit hned (mimo pořadí)", run: () => A().StartNow(sel.filter((x) => ["queued", "paused", "error"].includes(x.status)).map((x) => x.id)) },
    sel.some((x) => ["done", "error"].includes(x.status)) && { label: "Přenést znovu celé", run: () => A().Redo(sel.filter((x) => ["done", "error"].includes(x.status)).map((x) => x.id)) },
    "-",
    q && { label: "Na začátek fronty", key: "Ctrl+Home", run: () => A().Move([...st.qsel], "top") },
    q && { label: "Posunout nahoru", key: "Ctrl+↑", run: () => A().Move([...st.qsel], "up") },
    q && { label: "Posunout dolů", key: "Ctrl+↓", run: () => A().Move([...st.qsel], "down") },
    q && { label: "Na konec fronty", key: "Ctrl+End", run: () => A().Move([...st.qsel], "bottom") },
    "-",
    one && one.dir === "down" && { label: "Ukázat ve složce", run: () => A().ShowInFolder(one.local) },
    one && { label: "Kopírovat cestu na serveru", run: () => { A().CopyText(one.remote); toast("Zkopírováno"); } },
    "-",
    { label: sel.every((x) => x.status === "done") ? "Odebrat ze seznamu" : "Vyřadit z fronty…", key: "Delete", danger: !sel.every((x) => x.status === "done"), run: () => removeSel() },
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
    const what = items.length === 1 ? `<b>${esc(items[0].name)}</b>` : `${items.length} přenosů`;
    const ok = await confirmBox("Vyřadit z fronty", `Vyřadit ${what}?${partial ? ` Rozpracovaná data (${bytes(partial)}) se smažou.` : ""}<br>Pokud chceš jen přestat a později navázat, dej radši Stop.`, "Vyřadit", true);
    if (!ok) return;
  }
  A().Remove(items.map((x) => x.id));
  items.forEach((x) => st.qsel.delete(x.id));
}

function queueKey(e) {
  if (st.tab === "edits") return;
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
  if (e.ctrlKey && st.tab === "queue" && sel.length) {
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
  if (e.ctrlKey && (e.key === "a" || e.key === "A")) {
    e.preventDefault();
    st.qsel = new Set(st.queue.filter((it) => inTab(it, st.tab) && (st.tab !== "queue" || it.status !== "done")).map((x) => x.id));
    renderQueue();
  }
}

function renderEdits() {
  const box = $("#trList");
  if (!st.edits.length) {
    box.innerHTML = `<div class="tr-empty">Žádné soubory v úpravách. Pravým tlačítkem na soubor na serveru → „Upravit v editoru“. Každé uložení v editoru se samo nahraje zpět.</div>`;
    return;
  }
  box.innerHTML = st.edits.map((e) => `<div class="tr" data-l="${esc(e.local)}"><span class="tw"></span><span class="dir">✎</span>
    <div class="mid"><div class="l1"><span class="name">${esc(e.name)}<small>${esc(e.remote)}</small></span>
    <span class="badge ${e.state === "hlídám" ? "done" : "queued"}">${esc(e.state)}</span>
    <span class="stat">${e.uploads ? `nahráno ${e.uploads}× · naposledy ${date(e.lastUpload)}` : "zatím neuloženo"}</span></div></div>
    <div class="btns"><button class="ghost" data-e="open">Otevřít</button><button class="ghost" data-e="stop" title="Přestat hlídat změny">Ukončit úpravy</button></div></div>`).join("");
  $$("[data-e]", box).forEach((b) => (b.onclick = () => {
    const l = b.closest("[data-l]").dataset.l;
    if (b.dataset.e === "open") A().OpenLocal(l); else A().StopEdit(l);
  }));
}

$("#qSearch").addEventListener("input", (e) => { st.qfilter = e.target.value.trim(); $("#trList").innerHTML = ""; renderQueue(); });
$("#stopAll").onclick = () => A().StopAll();
$("#resumeAll").onclick = () => A().ResumeAll();
$("#clearDone").onclick = () => A().ClearDone();

/* graf rychlosti za posledních 5 minut (červeně = výpadek) */
const speedPts = [];
let graphColors = null;
function sampleSpeed() {
  let v = 0, out = false, act = false;
  for (const it of st.queue) {
    if (ACTIVE.includes(it.status)) { act = true; v += it.speed || 0; if (it.status === "retrying") out = true; }
  }
  if (!act && !speedPts.some((p) => p.act)) return; // v klidu nic nedělat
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
  c.title = `Rychlost za posledních 5 minut\nteď ${bytes(now)}/s · nejvíc ${bytes(maxV)}/s` + (outs ? `\nvýpadky: ${outs} s (červeně)` : "");
}

/* rychlé ovládání v hlavičce přenosů – platí hned */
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

/* po dokončení fronty */
$("#afterDone").onchange = (e) => A().SetAfterDone(e.target.value);
async function afterDoneCountdown(mode) {
  const names = { quit: "Ukončit Spojku", sleep: "Uspat počítač", hibernate: "Hibernovat počítač", shutdown: "Vypnout počítač" };
  $("#afterDone").value = "";
  let left = 60, timer;
  const go = await modal(`<h2>Přenosy jsou hotové</h2><p>${esc(names[mode] || mode)} za</p><div class="countdown" id="cd">60 s</div>
    <div class="foot"><button class="ghost" data-x="0" autofocus>Zrušit</button><button data-x="1">Provést hned</button></div>`,
    (m, close) => {
      m.dataset.sticky = "1";
      timer = setInterval(() => { left--; const c = $("#cd", m); if (c) c.textContent = left + " s"; if (left <= 0) close(true); }, 1000);
      $$("[data-x]", m).forEach((b) => (b.onclick = () => close(b.dataset.x === "1")));
    });
  clearInterval(timer);
  if (go) { try { await A().DoAfterDone(mode); } catch (e) { fail(e); } }
  else toast("Zrušeno");
}

/* ---------- horní lišta: data, plán, záložní síť ---------- */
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
    chip.textContent = `Data: dnes ${bytes(today)} · měsíc ${bytes(month)}`;
    const lim = (cfg.dataLimitMB || 0) * 1048576;
    const used = cfg.dataLimitPeriod === "day" ? today : month;
    chip.classList.toggle("over", lim > 0 && used >= lim);
    chip.title = ((u || []).map((x) => `${x.iface}: dnes ${bytes(x.today)}, měsíc ${bytes(x.month)}`).join("\n") || "Zatím nic nepřeneseno") +
      (lim ? `\nLimit: ${bytes(lim)} za ${cfg.dataLimitPeriod === "day" ? "den" : "měsíc"}` : "") + "\nKlikni pro nastavení limitu";
    const b = [];
    if (s.schedPaused) b.push(`<span class="badge-top" title="${esc(s.schedWhy)}">pozastaveno plánem</span>`);
    if (s.fallback) b.push(`<span class="badge-top" title="Zvolené rozhraní nefunguje – jede se přes záložní">záložní rozhraní</span>`);
    $("#badges").innerHTML = b.join("");
    if (s.afterDone !== undefined && document.activeElement !== $("#afterDone")) $("#afterDone").value = s.afterDone;
  } catch (_) { /* další pokus za chvíli */ }
}

/* =========================================================
   Nastavení
   ========================================================= */
const DAYS = ["Po", "Út", "St", "Čt", "Pá", "So", "Ne"];
function schedRowHtml(r) {
  const days = r.days?.length ? r.days : [1, 2, 3, 4, 5, 6, 7];
  return `<div class="sched-row">
    <div class="days">${DAYS.map((d, i) => `<button type="button" data-d="${i + 1}" class="${days.includes(i + 1) ? "on" : ""}">${d}</button>`).join("")}</div>
    <input type="time" class="sr-from" value="${esc(r.from || "08:00")}" title="od">
    <input type="time" class="sr-to" value="${esc(r.to || "17:00")}" title="do">
    <select class="sr-mode"><option value="limit" ${r.mode !== "pause" ? "selected" : ""}>omezit rychlost</option><option value="pause" ${r.mode === "pause" ? "selected" : ""}>pozastavit</option></select>
    <div class="inline sr-lim">↓<input type="number" class="sr-down" min="0" step="0.1" value="${kbToMB(r.downKB)}" placeholder="∞">↑<input type="number" class="sr-up" min="0" step="0.1" value="${kbToMB(r.upKB)}" placeholder="∞"><span class="muted">MB/s</span></div>
    <button type="button" class="icon sr-del" title="Odebrat pravidlo">✕</button></div>`;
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
    ifaceOptions(s.interface || "", s.interfaceDesc, [["", "Automaticky (podle Windows)"]]),
    ifaceOptions(s.fallbackIface || "", s.fallbackIfaceDesc, [["", "žádné"]]),
    ifaceOptions(s.dataLimitIface || "", "", [["", "všechna rozhraní"]]),
    A().Usage(), A().PowerCaps(), A().SecretsState(), A().Version(),
  ]);
  const num = (id, v, min, max, label, hint) => `<div class="row"><label>${label}</label><input type="number" id="${id}" value="${v}" min="${min}" max="${max}">${hint ? `<div class="hint">${hint}</div>` : ""}</div>`;
  const res = await modal(`<h2>Nastavení</h2>
    <div class="mtabs">
      <button data-t="transfer">Přenosy</button><button data-t="net">Síť a výpadky</button>
      <button data-t="data">Data a plán</button><button data-t="app">Aplikace a hesla</button>
    </div>
    <div class="mtab" data-t="transfer">
      ${num("s-files", s.maxFiles, 1, 32, "Souborů naráz", "Kolik souborů se přenáší současně.")}
      <div class="row"><label>Víc složek ve frontě</label><label class="chk"><input type="checkbox" id="s-pfold" ${s.parallelFolders ? "" : "checked"}> stahovat po jedné – další složka začne, až je předchozí hotová</label></div>
      ${num("s-segs", s.segments, 1, 32, "Segmentů na soubor", "Velký soubor se přenáší po částech přes víc spojení najednou, části se zapisují rovnou na své místo v souboru. Změna platí hned i pro rozjeté přenosy.")}
      ${num("s-minseg", s.minSegmentMB, 1, 4096, "Nedělit soubory pod (MB)", "Menší soubory jdou jedním spojením.")}
      ${num("s-conns", s.maxConnsPerServer, 1, 64, "Max. spojení na server", "Strop celkem; některé servery víc nedovolí.")}
      <div class="row"><label>Limit stahování</label><div class="inline"><input type="number" id="s-ldown" min="0" step="0.1" value="${kbToMB(s.limitDownKB)}" placeholder="neomezeno"><span class="muted">MB/s</span></div></div>
      <div class="row"><label>Limit nahrávání</label><div class="inline"><input type="number" id="s-lup" min="0" step="0.1" value="${kbToMB(s.limitUpKB)}" placeholder="neomezeno"><span class="muted">MB/s</span></div></div>
      <div class="row"><label>Kontrola po dokončení</label><label class="chk"><input type="checkbox" id="s-verify" ${s.verify ? "checked" : ""}> ověřit kontrolní součet SHA-256 (když to server umí)</label></div>
      <div class="row"><label>Soubor už existuje</label><select id="s-conf">
        <option value="resume" ${s.conflict === "resume" ? "selected" : ""}>ověřit a navázat (doplnit jen chybějící / nesedící)</option>
        <option value="rename" ${s.conflict === "rename" ? "selected" : ""}>uložit jako „název (1)“</option>
        <option value="overwrite" ${s.conflict === "overwrite" ? "selected" : ""}>přepsat</option>
        <option value="skip" ${s.conflict === "skip" ? "selected" : ""}>přeskočit</option></select></div>
      <div class="row"><label title="Platí pro „ověřit a navázat“: soubor v počítači se liší od serveru nebo je větší">Když nejde navázat</label><select id="s-mism">
        <option value="overwrite" ${s.mismatch !== "keep" && s.mismatch !== "rename" ? "selected" : ""}>stáhnout znovu a přepsat (až po dokončení)</option>
        <option value="rename" ${s.mismatch === "rename" ? "selected" : ""}>nechat původní, nový uložit jako „název (1)“</option>
        <option value="keep" ${s.mismatch === "keep" ? "selected" : ""}>nechat původní a nahlásit (záložka Chyby)</option></select></div>
    </div>
    <div class="mtab" data-t="net" hidden>
      <div class="row"><label>Síťové rozhraní</label><select id="s-if">${ifMain}</select>
        <div class="hint">Pamatuje se podle názvu adaptéru, ne podle IP – iPhone hotspot má po každém připojení jinou IP.</div></div>
      <div class="row"><label>Záložní rozhraní</label><select id="s-fb">${ifFb}</select>
        <div class="hint">Když zvolené rozhraní nefunguje, nová spojení půjdou přes záložní; jakmile hlavní zase funguje, vrátí se.</div></div>
      ${num("s-fbafter", s.fallbackAfterSec, 10, 86400, "Přepnout na zálohu po (s)", "")}
      <div class="section">Výpadky spojení</div>
      ${num("s-stall", s.stallTimeoutSec, 5, 600, "Data netečou déle než (s)", "Když za tuto dobu neproteče skoro nic, spojení se zahodí a naváže se znovu od místa, kde přestalo.")}
      ${num("s-ka", s.keepaliveSec, 1, 120, "Kontrola serveru každých (s)", "Jak často se ověřuje, že server ještě odpovídá.")}
      ${num("s-kaw", s.keepaliveWaitSec, 3, 600, "Server neodpovídá po (s)", "Žádná odpověď a nepřišel ani bajt → spojení je mrtvé.")}
      ${num("s-conn", s.connectTimeoutSec, 3, 120, "Timeout připojení (s)", "")}
      ${num("s-retries", s.maxRetries, 0, 1000000, "Max. pokusů", "0 = zkoušet donekonečna (doporučeno pro hotspot).")}
      ${num("s-delay", s.retryMaxDelaySec, 1, 600, "Max. prodleva mezi pokusy (s)", "Prodleva roste 1, 2, 4, 8… s až do tohoto stropu.")}
    </div>
    <div class="mtab" data-t="data" hidden>
      <div class="section" style="margin-top:0">Přenesená data</div>
      <table class="usage-tbl"><tr><th>Rozhraní</th><th>Dnes</th><th>Tento měsíc</th></tr>
        ${(usage || []).map((x) => `<tr><td>${esc(x.iface)}</td><td class="n">${bytes(x.today)}</td><td class="n">${bytes(x.month)}</td></tr>`).join("") || `<tr><td colspan="3" class="muted">zatím nic</td></tr>`}</table>
      <div class="row"><label>Limit dat</label><div class="inline"><input type="number" id="s-dlim" min="0" step="0.1" value="${s.dataLimitMB ? Math.round((s.dataLimitMB / 1024) * 10) / 10 : ""}" placeholder="bez limitu"><span class="muted">GB za</span>
        <select id="s-dper" style="width:auto"><option value="day" ${s.dataLimitPeriod === "day" ? "selected" : ""}>den</option><option value="month" ${s.dataLimitPeriod !== "day" ? "selected" : ""}>měsíc</option></select></div></div>
      <div class="row"><label>Počítat</label><select id="s-dif">${ifLim}</select></div>
      <div class="row"><label>Po překročení</label><select id="s-dact"><option value="warn" ${s.dataLimitAction !== "stop" ? "selected" : ""}>jen upozornit</option><option value="stop" ${s.dataLimitAction === "stop" ? "selected" : ""}>zastavit všechny přenosy</option></select></div>
      <div class="row"><label></label><button class="ghost" id="s-dreset" style="justify-self:start">Vynulovat počítadlo</button></div>
      <div class="section">Časový plán</div>
      <div class="row"><label>Plán</label><label class="chk"><input type="checkbox" id="s-son" ${s.scheduleOn ? "checked" : ""}> zapnutý</label>
        <div class="hint">V zadaných časech se rychlost omezí nebo se přenosy pozastaví a po konci okna samy pokračují. Platí první pravidlo, které sedí. Čas „do“ menší než „od“ = přes půlnoc.</div></div>
      <div id="s-sched">${(s.schedule || []).map(schedRowHtml).join("")}</div>
      <button class="ghost" id="s-sadd">Přidat pravidlo</button>
    </div>
    <div class="mtab" data-t="app" hidden>
      <div class="row"><label>Zavření okna</label><label class="chk"><input type="checkbox" id="s-tray" ${s.closeToTray ? "checked" : ""}> schovat k hodinám (přenosy běží dál) – jen tehdy je u hodin ikona</label></div>
      <div class="row"><label>Notifikace</label><label class="chk"><input type="checkbox" id="s-notify" ${s.notify ? "checked" : ""}> hotovo, chyby, limity, přepnutí sítě</label></div>
      <div class="row"><label>Po spuštění</label><label class="chk"><input type="checkbox" id="s-auto" ${s.autoResume ? "checked" : ""}> automaticky navázat rozdělané přenosy</label></div>
      <div class="row"><label>Hibernace</label><span class="muted">${caps.hibernate ? "dostupná" : esc(caps.why || "nedostupná")}</span></div>
      <div class="section">Hesla k serverům</div>
      <p class="muted">Hesla jsou uložená zašifrovaně ve složce <code>Spojka-data</code> vedle programu – jako u FileZilly nebo Cyberducku, ne ve Windows.
        ${sec.master ? "Chrání je <b>hlavní heslo</b>, bez něj je nikdo nepřečte." : "Bez hlavního hesla chrání šifrování jen proti pohledu do souboru – kdo má celou složku i program, hesla přečte. S hlavním heslem ne."}</p>
      <div class="inline"><button class="ghost" id="s-master">${sec.master ? "Změnit hlavní heslo…" : "Nastavit hlavní heslo…"}</button>
        ${sec.master ? `<button class="ghost" id="s-nomaster">Zrušit hlavní heslo…</button>` : ""}</div>
      <div class="section">Diagnostika</div>
      <div class="inline"><button class="ghost" id="s-log">Otevřít log</button><button class="ghost" id="s-dir">Otevřít složku s daty</button></div>
      <p class="muted" style="margin-top:6px">Log má nejvýš 1 MB, nejstarší záznamy se přepisují.</p>
    </div>
    <div class="foot"><span class="left muted">Spojka ${esc(ver)}</span><button class="ghost" data-x="0">Zrušit</button><button data-x="1">Uložit</button></div>`,
    (m, close) => {
      const show = (t) => { $$(".mtabs button", m).forEach((b) => b.classList.toggle("active", b.dataset.t === t)); $$(".mtab", m).forEach((d) => (d.hidden = d.dataset.t !== t)); };
      $$(".mtabs button", m).forEach((b) => (b.onclick = () => show(b.dataset.t)));
      show(tab);
      const sb = $("#s-sched", m);
      bindSched(sb);
      $("#s-sadd", m).onclick = () => { sb.insertAdjacentHTML("beforeend", schedRowHtml({ mode: "limit" })); bindSched(sb); };
      const rb = $("#s-dreset", m);
      rb.onclick = async () => {
        if (rb.dataset.arm) { await A().ResetUsage(""); rb.textContent = "Vynulováno"; rb.disabled = true; return; }
        rb.dataset.arm = "1"; rb.textContent = "Opravdu vynulovat? Klikni znovu";
      };
      $("#s-log", m).onclick = () => A().OpenLog();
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
          maxConnsPerServer: +$("#s-conns", m).value, limitDownKB: mbToKB($("#s-ldown", m).value), limitUpKB: mbToKB($("#s-lup", m).value),
          verify: $("#s-verify", m).checked, conflict: $("#s-conf", m).value, mismatch: $("#s-mism", m).value,
          interface: ifn, interfaceDesc: ifd, fallbackIface: fbn, fallbackIfaceDesc: fbd, fallbackAfterSec: +$("#s-fbafter", m).value,
          stallTimeoutSec: +$("#s-stall", m).value, keepaliveSec: +$("#s-ka", m).value, keepaliveWaitSec: +$("#s-kaw", m).value,
          connectTimeoutSec: +$("#s-conn", m).value, maxRetries: +$("#s-retries", m).value, retryMaxDelaySec: +$("#s-delay", m).value,
          dataLimitMB: dl > 0 ? Math.round(dl * 1024) : 0, dataLimitPeriod: $("#s-dper", m).value, dataLimitIface: $("#s-dif", m).value,
          dataLimitAction: $("#s-dact", m).value, scheduleOn: $("#s-son", m).checked, schedule: readSched(sb),
          closeToTray: $("#s-tray", m).checked, notify: $("#s-notify", m).checked, autoResume: $("#s-auto", m).checked,
        });
      };
    }, true);
  if (!res) return;
  try { fillQuick(await A().SetSettings(res)); toast("Nastavení uloženo"); refreshStatus(); } catch (e) { fail(e); }
}

/* ---------- hlavní heslo ---------- */
async function masterDialog(has, remove = false) {
  const res = await modal(`<h2>${remove ? "Zrušit hlavní heslo" : has ? "Změnit hlavní heslo" : "Nastavit hlavní heslo"}</h2>
    ${remove ? `<p>Hesla k serverům zůstanou uložená, jen bez ochrany hlavním heslem.</p>` : `<p class="muted">Hlavní heslo chrání uložená hesla k serverům; zadáš ho po každém spuštění Spojky. <b>Když ho zapomeneš, hesla k serverům budeš muset zadat znovu.</b></p>`}
    ${has ? `<div class="row"><label>Současné hlavní heslo</label><input type="password" id="mp-old" autofocus></div>` : ""}
    ${remove ? "" : `<div class="row"><label>Nové hlavní heslo</label><input type="password" id="mp-new" ${has ? "" : "autofocus"}></div>
    <div class="row"><label>Znovu</label><input type="password" id="mp-new2"></div>`}
    <div class="foot"><button class="ghost" data-x="0">Zrušit</button><button data-x="1">${remove ? "Zrušit hlavní heslo" : "Uložit"}</button></div>`,
    (m, close) => {
      $('[data-x="0"]', m).onclick = () => close(null);
      $('[data-x="1"]', m).onclick = () => {
        const old = has ? $("#mp-old", m).value : "";
        if (remove) return close({ old, nw: "" });
        const nw = $("#mp-new", m).value, nw2 = $("#mp-new2", m).value;
        if (nw.length < 6) return toast("Hlavní heslo musí mít aspoň 6 znaků", true);
        if (nw !== nw2) return toast("Hesla se neshodují", true);
        close({ old, nw });
      };
    });
  if (!res) return;
  try { await A().SetMasterPassword(res.old, res.nw); toast(res.nw ? "Hlavní heslo nastaveno" : "Hlavní heslo zrušeno"); } catch (e) { fail(e); }
}
async function unlockIfNeeded() {
  const s = await A().SecretsState();
  if (!s.locked) return;
  for (;;) {
    const pw = await modal(`<h2>Hlavní heslo</h2><p>Uložená hesla k serverům jsou chráněná hlavním heslem. Rozdělané přenosy počkají, než ho zadáš.</p>
      <div class="row"><label>Hlavní heslo</label><input type="password" id="ul" autofocus></div>
      <div class="foot"><button class="ghost" data-x="0">Později</button><button data-x="1">Odemknout</button></div>`,
      (m, close) => {
        const ok = () => close($("#ul", m).value);
        $("#ul", m).onkeydown = (e) => { if (e.key === "Enter") ok(); };
        $('[data-x="1"]', m).onclick = ok;
        $('[data-x="0"]', m).onclick = () => close(null);
      });
    if (pw == null) return;
    try { await A().Unlock(pw); toast("Odemčeno"); return; } catch (e) { fail(e); }
  }
}

/* ---------- přetažení z Průzkumníka (Wails OnFileDrop) ---------- */
function onOsDrop(d) {
  $$(".pane").forEach((p) => p.classList.remove("dropping"));
  const el = document.elementFromPoint(d.x, d.y);
  if (el?.closest("#pL")) return toast("Z Průzkumníka přetahuj na pravý panel (server) – tím se soubory nahrají.");
  upload(d.paths || [], panes.R.dir);
}

/* ---------- klávesy ---------- */
document.addEventListener("keydown", (e) => {
  if (modalOpen()) { if (e.key === "Escape" && !$("#modal").dataset.sticky) closeModal(null); return; }
  if (e.key === "Escape" && !$("#menu").hidden) return hideMenu();
  if (e.target.matches("input, select, textarea")) return;
  if (e.target.matches("button") && (e.key === "Enter" || e.key === " ")) return;
  if (st.focus === "Q") return queueKey(e);
  panes[st.focus].key(e);
});

/* ---------- rozdělovače panelů ---------- */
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
  localStorage.setItem("spojka.split", f);
});
dragSplit($("#hsplit"), (ev) => {
  const h = Math.max(140, Math.min(innerHeight - 220, innerHeight - ev.clientY));
  $("#transfers").style.height = h + "px";
  localStorage.setItem("spojka.qh", h);
});

/* ---------- start ---------- */
async function boot() {
  const f = parseFloat(localStorage.getItem("spojka.split"));
  if (f) { $("#pL").style.flex = `0 0 ${f * 100}%`; $("#pR").style.flex = "1 1 0"; }
  const qh = parseFloat(localStorage.getItem("spojka.qh"));
  if (qh) $("#transfers").style.height = Math.min(qh, innerHeight - 220) + "px";

  window.runtime.EventsOn("queue", (q) => { st.queue = q || []; updateAvg(st.queue); if (!document.hidden) renderQueue(); freeTick(); });
  document.addEventListener("visibilitychange", () => { if (!document.hidden) { renderQueue(); drawGraph(); } });
  window.runtime.EventsOn("edits", (l) => { st.edits = l || []; renderQueue(); });
  window.runtime.EventsOn("drop", onOsDrop);
  window.runtime.EventsOn("afterdone", afterDoneCountdown);
  window.runtime.EventsOn("event", (ev) => { toast(ev.msg, ev.kind === "datalimit"); refreshStatus(); });
  setInterval(() => { if (!document.hidden) refreshStatus(); }, 4000);
  setInterval(sampleSpeed, 1000);

  fillQuick(await A().GetSettings());
  const caps = await A().PowerCaps();
  const hib = $('#afterDone option[value="hibernate"]');
  if (!caps.hibernate) { hib.disabled = true; hib.textContent += " (vypnutá ve Windows)"; }
  localPlaces = (await A().LocalPlaces()) || [];
  st.compare = localStorage.getItem("spojka.compare") === "1";
  $("#cmpToggle").checked = st.compare;
  $("#cmpToggle").onchange = (e) => { st.compare = e.target.checked; localStorage.setItem("spojka.compare", st.compare ? "1" : "0"); panes.L.render(); panes.R.render(); };
  const saved = localStorage.getItem("spojka.localDir");
  if (saved) await panes.L.loadNearest(saved);
  if (!panes.L.dir) await panes.L.load(await A().LocalStart());
  setFocus("R");
  await loadServers();
  panes.R.render();
  st.queue = (await A().Queue()) || [];
  st.edits = (await A().Edits()) || [];
  renderQueue();
  refreshStatus();
  fixHeadWidths();
  await unlockIfNeeded();
  if (st.cur) connect();
}
if (window.go && window.runtime) boot();
else window.addEventListener("load", () => { const t = setInterval(() => { if (window.go && window.runtime) { clearInterval(t); boot(); } }, 30); });
