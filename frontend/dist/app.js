"use strict";
/* Spojka – UI. Backend: window.go.main.App (Wails), události: "queue", "drop". */

const A = () => window.go.main.App;
const $ = (s, el = document) => el.querySelector(s);
const esc = (s) => String(s ?? "").replace(/[&<>"']/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" }[c]));

const st = {
  servers: [], cur: null, connected: new Set(), dir: "", entries: [], sel: new Set(), anchor: null,
  sort: { key: "name", rev: false }, filter: "", hidden: false, queue: [],
};

/* ---------- formátování ---------- */
const nf1 = new Intl.NumberFormat("cs-CZ", { maximumFractionDigits: 1 });
function bytes(n) {
  if (n == null) return "";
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
const joinPath = (d, n) => (d.endsWith("/") ? d : d + "/") + n;
const parent = (p) => { if (p === "/" || !p.includes("/")) return p; const x = p.replace(/\/+$/, "").split("/"); x.pop(); return x.join("/") || "/"; };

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
function modal(html, onReady) {
  return new Promise((res) => {
    modalResolve = res;
    $("#modal").innerHTML = html;
    $("#modalBack").hidden = false;
    const first = $("#modal [autofocus]") || $("#modal input, #modal select, #modal button");
    first && first.focus();
    onReady && onReady($("#modal"), closeModal);
  });
}
function closeModal(v) {
  $("#modalBack").hidden = true;
  $("#modal").innerHTML = "";
  const r = modalResolve;
  modalResolve = null;
  r && r(v);
}
$("#modalBack").addEventListener("mousedown", (e) => { if (e.target.id === "modalBack") closeModal(null); });

async function confirmBox(title, text, okLabel = "OK", danger = false) {
  return modal(`<h2>${esc(title)}</h2><p>${text}</p><div class="foot">
    <button class="ghost" data-x="0">Zrušit</button><button class="${danger ? "danger" : ""}" data-x="1" autofocus>${esc(okLabel)}</button></div>`,
    (m, close) => m.querySelectorAll("[data-x]").forEach((b) => (b.onclick = () => close(b.dataset.x === "1"))));
}
async function promptBox(title, label, value = "") {
  return modal(`<h2>${esc(title)}</h2><div class="row"><label>${esc(label)}</label><input type="text" id="pv" value="${esc(value)}" autofocus spellcheck="false"></div>
    <div class="foot"><button class="ghost" data-x="0">Zrušit</button><button data-x="1">OK</button></div>`,
    (m, close) => {
      const i = $("#pv", m);
      const dot = value.lastIndexOf(".");
      i.setSelectionRange(0, dot > 0 ? dot : value.length);
      const ok = () => close(i.value.trim() || null);
      i.onkeydown = (e) => { if (e.key === "Enter") ok(); };
      m.querySelector('[data-x="1"]').onclick = ok;
      m.querySelector('[data-x="0"]').onclick = () => close(null);
    });
}

function showMenu(x, y, items) {
  const m = $("#menu");
  m.innerHTML = "";
  for (const it of items) {
    if (it === "-") { m.appendChild(document.createElement("hr")); continue; }
    const d = document.createElement("div");
    d.innerHTML = `<span>${esc(it.label)}</span>${it.key ? `<kbd>${esc(it.key)}</kbd>` : ""}`;
    if (it.danger) d.className = "danger";
    d.onclick = () => { hideMenu(); it.run(); };
    m.appendChild(d);
  }
  m.hidden = false;
  const r = m.getBoundingClientRect();
  m.style.left = Math.min(x, innerWidth - r.width - 6) + "px";
  m.style.top = Math.min(y, innerHeight - r.height - 6) + "px";
}
const hideMenu = () => ($("#menu").hidden = true);
document.addEventListener("mousedown", (e) => { if (!e.target.closest("#menu")) hideMenu(); });

/* ---------- síťová rozhraní ---------- */
// value = jméno rozhraní; popis adaptéru se ukládá zvlášť (záloha, kdyby ho Windows přejmenovalo)
async function ifaceOptions(cur, curDesc, extra) {
  const list = (await A().Interfaces()) || [];
  let html = extra.map(([v, l]) => `<option value="${esc(v)}" data-desc="" ${cur === v ? "selected" : ""}>${esc(l)}</option>`).join("");
  let found = extra.some(([v]) => v === cur);
  for (const n of list) {
    const sel = !found && (n.name === cur || (curDesc && n.desc === curDesc));
    if (sel) found = true;
    const lbl = `${n.name}${n.desc ? " – " + n.desc : ""}${n.addrs?.length ? " (" + n.addrs.join(", ") + ")" : " (bez IP)"}`;
    html += `<option value="${esc(n.name)}" data-desc="${esc(n.desc || "")}" ${sel ? "selected" : ""}>${esc(lbl)}</option>`;
  }
  if (!found && cur) html += `<option value="${esc(cur)}" data-desc="${esc(curDesc || "")}" selected>${esc(cur)}${curDesc ? " – " + esc(curDesc) : ""} (teď odpojené)</option>`;
  return html;
}
const ifaceVal = (sel) => [sel.value, sel.selectedOptions[0]?.dataset.desc || ""];

/* ---------- servery ---------- */
async function loadServers() {
  st.servers = (await A().Servers()) || [];
  renderServers();
}
function renderServers() {
  const ul = $("#servers");
  if (!st.servers.length) {
    ul.innerHTML = `<li class="side-empty">Zatím žádný server. Přidej ho tlačítkem ＋.</li>`;
    return;
  }
  ul.innerHTML = st.servers.map((s) => `
    <li data-id="${esc(s.id)}" class="${st.cur === s.id ? "active" : ""} ${st.connected.has(s.id) ? "on" : ""}" title="${esc(s.user)}@${esc(s.host)}:${s.port}">
      <span class="dot"></span>
      <span class="s-name">${esc(s.name)}<span class="s-host">${esc(s.user)}@${esc(s.host)}</span></span>
      <button class="icon edit" title="Upravit">✎</button>
    </li>`).join("");
  ul.querySelectorAll("li[data-id]").forEach((li) => {
    li.onclick = (e) => {
      if (e.target.closest(".edit")) return editServer(st.servers.find((s) => s.id === li.dataset.id));
      connect(li.dataset.id);
    };
    li.oncontextmenu = (e) => {
      e.preventDefault();
      const s = st.servers.find((x) => x.id === li.dataset.id);
      showMenu(e.clientX, e.clientY, [
        { label: "Připojit", run: () => connect(s.id) },
        { label: "Odpojit", run: () => { A().Disconnect(s.id); st.connected.delete(s.id); renderServers(); } },
        { label: "Upravit…", run: () => editServer(s) },
        "-",
        { label: "Smazat server", danger: true, run: () => deleteServer(s) },
      ]);
    };
  });
}

async function editServer(s) {
  const isNew = !s;
  s = s || { name: "", host: "", port: 22, user: "", auth: "password", keyPath: "", remoteDir: "", localDir: "", interface: "", ifaceDesc: "" };
  const ifOpts = await ifaceOptions(s.interface || "", s.ifaceDesc, [["", "Podle nastavení"], ["-", "Automaticky (podle Windows)"]]);
  const res = await modal(`
    <h2>${isNew ? "Nový server" : "Upravit server"}</h2>
    <div class="row"><label>Název</label><input type="text" id="f-name" value="${esc(s.name)}" placeholder="nepovinné"></div>
    <div class="row"><label>Server</label><input type="text" id="f-host" value="${esc(s.host)}" placeholder="example.com nebo IP" spellcheck="false" autofocus></div>
    <div class="row"><label>Port</label><input type="number" id="f-port" value="${s.port || 22}" min="1" max="65535"></div>
    <div class="row"><label>Uživatel</label><input type="text" id="f-user" value="${esc(s.user)}" spellcheck="false"></div>
    <div class="row"><label>Přihlášení</label><select id="f-auth">
      <option value="password" ${s.auth !== "key" ? "selected" : ""}>Heslo</option>
      <option value="key" ${s.auth === "key" ? "selected" : ""}>SSH klíč</option></select></div>
    <div class="row" id="r-key"><label>Soubor s klíčem</label><div class="inline"><input type="text" id="f-key" value="${esc(s.keyPath)}" spellcheck="false"><button class="ghost" id="pickKey">…</button></div>
      <div class="hint">OpenSSH formát (id_ed25519, id_rsa). PuTTY .ppk převeď v PuTTYgenu.</div></div>
    <div class="row"><label id="l-secret">Heslo</label><input type="password" id="f-secret" placeholder="${isNew ? "" : "beze změny"}"></div>
    <div class="row"><label></label><div class="hint" style="margin:0">Uloží se do Správce pověření Windows, ne do souboru.</div></div>
    <div class="section">Výchozí složky</div>
    <div class="row"><label>Na serveru</label><input type="text" id="f-rdir" value="${esc(s.remoteDir)}" placeholder="domovská složka" spellcheck="false"></div>
    <div class="row"><label>Stahovat do</label><div class="inline"><input type="text" id="f-ldir" value="${esc(s.localDir)}" placeholder="podle nastavení" spellcheck="false"><button class="ghost" id="pickL">…</button></div></div>
    <div class="row"><label>Síťové rozhraní</label><select id="f-if">${ifOpts}</select></div>
    <div class="foot"><button class="ghost" data-x="0">Zrušit</button><button data-x="1">${isNew ? "Přidat a připojit" : "Uložit"}</button></div>`,
    (m, close) => {
      const auth = $("#f-auth", m);
      const upd = () => {
        $("#r-key", m).style.display = auth.value === "key" ? "" : "none";
        $("#l-secret", m).textContent = auth.value === "key" ? "Heslo ke klíči" : "Heslo";
      };
      auth.onchange = upd; upd();
      $("#pickKey", m).onclick = async () => { const f = await A().PickKeyFile(); if (f) $("#f-key", m).value = f; };
      $("#pickL", m).onclick = async () => { const d = await A().PickFolder("Stahovat do"); if (d) $("#f-ldir", m).value = d; };
      m.querySelector('[data-x="0"]').onclick = () => close(null);
      m.querySelector('[data-x="1"]').onclick = () => {
        const secret = $("#f-secret", m).value;
        const [ifn, ifd] = ifaceVal($("#f-if", m));
        close({
          srv: { ...s, name: $("#f-name", m).value.trim(), host: $("#f-host", m).value.trim(), port: +$("#f-port", m).value || 22,
            user: $("#f-user", m).value.trim(), auth: auth.value, keyPath: $("#f-key", m).value.trim(),
            remoteDir: $("#f-rdir", m).value.trim(), localDir: $("#f-ldir", m).value.trim(), interface: ifn, ifaceDesc: ifd },
          secret, setSecret: isNew || secret !== "",
        });
      };
    });
  if (!res) return;
  try {
    const saved = await A().SaveServer(res.srv, res.secret, res.setSecret);
    st.connected.delete(saved.id);
    await loadServers();
    if (isNew || st.cur === saved.id) connect(saved.id);
  } catch (e) { fail(e); }
}

async function deleteServer(s) {
  if (!(await confirmBox("Smazat server", `Smazat záložku <b>${esc(s.name)}</b> i uložené heslo?`, "Smazat", true))) return;
  try {
    await A().DeleteServer(s.id);
    if (st.cur === s.id) { st.cur = null; st.entries = []; renderList(); }
    await loadServers();
  } catch (e) { fail(e); }
}

async function connect(id) {
  st.cur = id;
  st.sel.clear();
  renderServers();
  setBusy("Připojuji…");
  try {
    let r = await A().Connect(id);
    if (r.hostKey) {
      const ok = await confirmBox("Neznámý server",
        `Připojuješ se k <b>${esc(r.hostKey.host)}</b> poprvé. Otisk klíče serveru:<br><br><code>${esc(r.hostKey.fingerprint)}</code><br><br>Důvěřovat a uložit?`, "Důvěřovat");
      if (!ok) { setBusy(""); st.cur = null; renderServers(); return; }
      await A().AcceptHost(id, r.hostKey.fingerprint);
      r = await A().Connect(id);
    }
    st.connected.add(id);
    renderServers();
    const s = st.servers.find((x) => x.id === id);
    await openDir(s?.remoteDir || r.home || "/");
  } catch (e) {
    setBusy("");
    st.connected.delete(id);
    renderServers();
    fail(e);
  }
  updateActions();
}

/* ---------- prohlížeč ---------- */
function setBusy(t) {
  const e = $("#empty");
  e.textContent = t;
  e.classList.toggle("show", !!t);
}

async function openDir(dir) {
  if (!st.cur) return;
  const id = st.cur;
  try {
    const list = await A().ListDir(id, dir);
    if (st.cur !== id) return;
    const sameDir = st.dir === dir;
    st.dir = dir;
    st.entries = list || [];
    if (!sameDir) { st.sel.clear(); st.anchor = null; $("#filter").value = ""; st.filter = ""; }
    else { const names = new Set(st.entries.map((e) => e.path)); st.sel = new Set([...st.sel].filter((p) => names.has(p))); }
    renderCrumbs();
    renderList();
    $("#listWrap").scrollTop = sameDir ? $("#listWrap").scrollTop : 0;
  } catch (e) {
    fail(e);
    if (!st.entries.length) setBusy("Složku nejde otevřít.");
  }
  updateActions();
}

function renderCrumbs() {
  const c = $("#crumbs");
  const parts = st.dir.split("/").filter(Boolean);
  let acc = "";
  let html = `<span class="c" data-p="/">/</span>`;
  parts.forEach((p, i) => {
    acc += "/" + p;
    html += (i ? `<i>›</i>` : "") + `<span class="c" data-p="${esc(acc)}">${esc(p)}</span>`;
  });
  c.innerHTML = html;
  c.querySelectorAll("[data-p]").forEach((s) => (s.onclick = () => openDir(s.dataset.p)));
  c.title = st.dir;
  c.scrollLeft = c.scrollWidth;
}

function visible() {
  let l = st.entries;
  if (!st.hidden) l = l.filter((e) => !e.name.startsWith("."));
  if (st.filter) { const f = st.filter.toLowerCase(); l = l.filter((e) => e.name.toLowerCase().includes(f)); }
  const { key, rev } = st.sort;
  const coll = new Intl.Collator("cs", { numeric: true, sensitivity: "base" });
  l = [...l].sort((a, b) => {
    if (a.isDir !== b.isDir) return a.isDir ? -1 : 1;
    let r = key === "name" ? coll.compare(a.name, b.name) : key === "mode" ? coll.compare(a.mode, b.mode) : (a[key] - b[key]);
    if (r === 0) r = coll.compare(a.name, b.name);
    return rev ? -r : r;
  });
  return l;
}

function renderList() {
  const rows = visible();
  const tb = $("#list tbody");
  tb.innerHTML = rows.map((e) => `
    <tr data-p="${esc(e.path)}" class="${st.sel.has(e.path) ? "sel" : ""}">
      <td class="c-name"><span class="ico ${e.isDir ? "dir" : ""}">${e.isDir ? "▸" : "·"}</span>${esc(e.name)}${e.isLink ? ` <span class="muted">↪</span>` : ""}</td>
      <td class="c-size">${e.isDir ? "" : bytes(e.size)}</td>
      <td class="c-date">${date(e.mtime)}</td>
      <td class="c-mode">${esc(e.mode)}</td>
    </tr>`).join("");
  document.querySelectorAll("#list th").forEach((th) => {
    th.classList.toggle("sorted", th.dataset.sort === st.sort.key);
    th.classList.toggle("rev", th.dataset.sort === st.sort.key && st.sort.rev);
  });
  if (!st.cur) setBusy("Vyber server vlevo, nebo přidej nový.");
  else if (!rows.length) setBusy(st.filter ? "Nic neodpovídá filtru." : "Prázdná složka. Soubory sem můžeš přetáhnout.");
  else setBusy("");
  updateActions();
}

const entryOf = (p) => st.entries.find((e) => e.path === p);
const selected = () => [...st.sel].map(entryOf).filter(Boolean);

$("#list tbody").addEventListener("mousedown", (e) => {
  const tr = e.target.closest("tr");
  if (!tr) return;
  const p = tr.dataset.p;
  if (e.button === 2 && st.sel.has(p)) return;
  const rows = visible().map((x) => x.path);
  if (e.shiftKey && st.anchor) {
    const a = rows.indexOf(st.anchor), b = rows.indexOf(p);
    if (!e.ctrlKey) st.sel.clear();
    rows.slice(Math.min(a, b), Math.max(a, b) + 1).forEach((x) => st.sel.add(x));
  } else if (e.ctrlKey) {
    st.sel.has(p) ? st.sel.delete(p) : st.sel.add(p);
    st.anchor = p;
  } else {
    st.sel = new Set([p]);
    st.anchor = p;
  }
  renderList();
});
$("#list tbody").addEventListener("dblclick", (e) => {
  const tr = e.target.closest("tr");
  if (!tr) return;
  const en = entryOf(tr.dataset.p);
  if (en?.isDir) openDir(en.path);
  else if (en) openRemote(en);
});
$("#list tbody").addEventListener("contextmenu", (e) => {
  e.preventDefault();
  const tr = e.target.closest("tr");
  if (!tr) return;
  const sel = selected();
  const one = sel.length === 1 ? sel[0] : null;
  const items = [];
  if (one?.isDir) items.push({ label: "Otevřít", key: "Enter", run: () => openDir(one.path) });
  if (one && !one.isDir) items.push({ label: "Otevřít", key: "Enter", run: () => openRemote(one) });
  items.push({ label: "Stáhnout", run: download }, { label: "Stáhnout do…", run: downloadTo }, "-");
  if (one) items.push({ label: "Přejmenovat…", key: "F2", run: () => rename(one) });
  items.push({ label: "Práva…", run: () => chmod(sel) });
  items.push({ label: one ? "Kopírovat cestu" : "Kopírovat cesty", run: () => { A().CopyText(sel.map((x) => x.path).join("\n")); toast("Zkopírováno"); } });
  if (one) items.push({ label: "Informace", run: () => info(one) });
  items.push("-", { label: "Smazat…", key: "Del", danger: true, run: () => del(sel) });
  showMenu(e.clientX, e.clientY, items);
});
$("#listWrap").addEventListener("contextmenu", (e) => {
  if (e.target.closest("tr") || !st.cur) return;
  e.preventDefault();
  showMenu(e.clientX, e.clientY, [
    { label: "Nahrát soubory…", run: upFiles }, { label: "Nahrát složku…", run: upDir },
    { label: "Nová složka…", run: mkdir }, "-", { label: "Obnovit", key: "F5", run: () => openDir(st.dir) },
    { label: "Kopírovat cestu složky", run: () => { A().CopyText(st.dir); toast("Zkopírováno"); } },
  ]);
});
document.querySelectorAll("#list th").forEach((th) => (th.onclick = () => {
  const k = th.dataset.sort;
  st.sort = { key: k, rev: st.sort.key === k ? !st.sort.rev : false };
  renderList();
}));

function updateActions() {
  const on = !!st.cur && st.connected.has(st.cur);
  const sel = st.sel.size;
  $("#btnDownload").disabled = !on || !sel;
  $("#btnDownloadTo").disabled = !on || !sel;
  ["#btnUpload", "#btnUploadDir", "#btnMkdir"].forEach((s) => ($(s).disabled = !on));
  const tot = selected().reduce((a, e) => a + (e.isDir ? 0 : e.size), 0);
  $("#selInfo").textContent = sel ? `vybráno ${sel}${tot ? " · " + bytes(tot) : ""}` : "";
}

function enqMsg(r, verb) {
  if (!r) return;
  const parts = [];
  if (r.added) parts.push(`${verb} ${r.added}`);
  if (r.skipped) parts.push(`přeskočeno ${r.skipped} (už existují)`);
  if (r.dupes) parts.push(`${r.dupes} už ve frontě`);
  if (parts.length) toast(parts.join(", "));
}

async function download() { try { enqMsg(await A().Download(st.cur, [...st.sel]), "Ve frontě ke stažení:"); } catch (e) { fail(e); } }
async function downloadTo() { try { enqMsg(await A().DownloadTo(st.cur, [...st.sel]), "Ve frontě ke stažení:"); } catch (e) { fail(e); } }
async function openRemote(en) { try { await A().OpenRemote(st.cur, en.path); toast(`Stahuji ${en.name} – po dokončení se otevře`); } catch (e) { fail(e); } }
async function upFiles() { try { enqMsg(await A().UploadFiles(st.cur, st.dir), "Ve frontě k nahrání:"); } catch (e) { fail(e); } }
async function upDir() { try { enqMsg(await A().UploadFolder(st.cur, st.dir), "Ve frontě k nahrání:"); } catch (e) { fail(e); } }

async function mkdir() {
  const n = await promptBox("Nová složka", "Název");
  if (!n) return;
  try { await A().Mkdir(st.cur, st.dir, n); await openDir(st.dir); st.sel = new Set([joinPath(st.dir, n)]); renderList(); } catch (e) { fail(e); }
}
async function rename(en) {
  const n = await promptBox("Přejmenovat", "Nový název", en.name);
  if (!n || n === en.name) return;
  try { await A().Rename(st.cur, en.path, n); await openDir(st.dir); } catch (e) { fail(e); }
}
async function del(sel) {
  if (!sel.length) return;
  const dirs = sel.filter((x) => x.isDir).length;
  const what = sel.length === 1 ? `<b>${esc(sel[0].name)}</b>` : `${sel.length} položek`;
  if (!(await confirmBox("Smazat ze serveru", `Opravdu smazat ${what}?${dirs ? " Složky se smažou i s obsahem." : ""} Nejde to vrátit.`, "Smazat", true))) return;
  try { await A().Delete(st.cur, sel.map((x) => x.path)); await openDir(st.dir); } catch (e) { fail(e); }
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
      const boxes = m.querySelectorAll("[data-b]");
      const calc = () => [...boxes].reduce((a, b) => a | (b.checked ? +b.dataset.b : 0), 0);
      boxes.forEach((b) => (b.onchange = () => ($("#oct", m).value = calc().toString(8).padStart(3, "0"))));
      $("#oct", m).oninput = () => { const v = parseInt($("#oct", m).value, 8); if (!isNaN(v)) boxes.forEach((b) => (b.checked = !!(v & +b.dataset.b))); };
      m.querySelector('[data-x="0"]').onclick = () => close(null);
      m.querySelector('[data-x="1"]').onclick = () => close(parseInt($("#oct", m).value, 8));
    });
  if (res == null || isNaN(res)) return;
  try { await A().Chmod(st.cur, sel.map((x) => x.path), res); await openDir(st.dir); } catch (e) { fail(e); }
}
function info(en) {
  modal(`<h2>${esc(en.name)}</h2>
    <div class="row"><label>Cesta</label><code>${esc(en.path)}</code></div>
    <div class="row"><label>Typ</label><span>${en.isDir ? "složka" : "soubor"}${en.isLink ? " (odkaz)" : ""}</span></div>
    ${en.isDir ? "" : `<div class="row"><label>Velikost</label><span>${bytes(en.size)} (${en.size.toLocaleString("cs-CZ")} B)</span></div>`}
    <div class="row"><label>Změněno</label><span>${date(en.mtime)}</span></div>
    <div class="row"><label>Práva</label><code>${esc(en.mode)} (${(en.perm & 0o7777).toString(8)})</code></div>
    <div class="foot"><button data-x="1" autofocus>Zavřít</button></div>`,
    (m, close) => (m.querySelector("[data-x]").onclick = () => close()));
}

/* toolbar */
$("#goUp").onclick = () => st.cur && openDir(parent(st.dir));
$("#refresh").onclick = () => st.cur && openDir(st.dir);
$("#filter").oninput = (e) => { st.filter = e.target.value; renderList(); };
$("#hidden").onchange = (e) => { st.hidden = e.target.checked; renderList(); };
$("#btnDownload").onclick = download;
$("#btnDownloadTo").onclick = downloadTo;
$("#btnUpload").onclick = upFiles;
$("#btnUploadDir").onclick = upDir;
$("#btnMkdir").onclick = mkdir;
$("#addServer").onclick = () => editServer(null);

document.addEventListener("keydown", (e) => {
  if (!$("#modalBack").hidden) { if (e.key === "Escape") closeModal(null); return; }
  if (e.key === "Escape") { hideMenu(); return; }
  if (e.target.matches("input, select, textarea")) return;
  if (!st.cur) return;
  const sel = selected();
  if (e.key === "F5") { e.preventDefault(); openDir(st.dir); }
  else if (e.key === "Backspace") { e.preventDefault(); openDir(parent(st.dir)); }
  else if (e.key === "Delete" && sel.length) del(sel);
  else if (e.key === "F2" && sel.length === 1) rename(sel[0]);
  else if (e.key === "Enter" && sel.length === 1) sel[0].isDir ? openDir(sel[0].path) : openRemote(sel[0]);
  else if (e.key === "a" && e.ctrlKey) { e.preventDefault(); st.sel = new Set(visible().map((x) => x.path)); renderList(); }
  else if ((e.key === "ArrowDown" || e.key === "ArrowUp") && !e.ctrlKey) {
    e.preventDefault();
    const rows = visible().map((x) => x.path);
    let i = rows.indexOf(st.anchor);
    i = e.key === "ArrowDown" ? Math.min(rows.length - 1, i + 1) : Math.max(0, i - 1);
    if (rows[i]) {
      if (e.shiftKey) st.sel.add(rows[i]); else st.sel = new Set([rows[i]]);
      st.anchor = rows[i];
      renderList();
      document.querySelector(`#list tr[data-p="${CSS.escape(rows[i])}"]`)?.scrollIntoView({ block: "nearest" });
    }
  }
});

/* drag & drop z Průzkumníka (Wails OnFileDrop) */
let dragDepth = 0;
const hint = $("#dropHint");
window.addEventListener("dragenter", (e) => { if (st.cur && st.connected.has(st.cur)) { dragDepth++; hint.classList.add("show"); } e.preventDefault(); });
window.addEventListener("dragleave", () => { dragDepth = Math.max(0, dragDepth - 1); if (!dragDepth) hint.classList.remove("show"); });
window.addEventListener("dragover", (e) => e.preventDefault());
window.addEventListener("drop", (e) => { e.preventDefault(); dragDepth = 0; hint.classList.remove("show"); });

/* ---------- přenosy ---------- */
const statusLabel = { queued: "čeká", running: "", retrying: "navazuji", verifying: "kontroluji", paused: "zastaveno", done: "hotovo", error: "chyba" };

function renderQueue() {
  const q = st.queue;
  const box = $("#trList");
  if (!q.length) {
    box.innerHTML = `<div class="tr-empty">Žádné přenosy. Vyber soubory a dej Stáhnout, nebo je přetáhni z Průzkumníka.</div>`;
    $("#trSummary").textContent = "";
    return;
  }
  const now = Date.now();
  let speed = 0, active = 0, left = 0;
  // stabilní DOM: aktualizovat existující řádky (hladký progress, nepřeskakují tlačítka)
  const seen = new Set();
  for (const it of q) {
    seen.add(it.id);
    let row = box.querySelector(`[data-id="${it.id}"]`);
    if (!row) {
      row = document.createElement("div");
      row.dataset.id = it.id;
      row.innerHTML = `<span class="dir"></span><div class="name"></div><div class="btns"></div>
        <div class="line2"><div class="bar"><div></div></div><span class="badge"></span><span class="stat"></span></div><div class="msg"></div>`;
      row.querySelector(".btns").addEventListener("click", onRowBtn);
      row.addEventListener("dblclick", () => it.dir === "down" && st.queue.find((x) => x.id === it.id)?.status === "done" && A().OpenLocal(it.local));
      box.appendChild(row);
    }
    const pct = it.size > 0 ? (it.done / it.size) * 100 : it.status === "done" ? 100 : 0;
    row.className = "tr " + it.status;
    row.querySelector(".dir").textContent = it.dir === "down" ? "↓" : "↑";
    row.querySelector(".dir").title = it.dir === "down" ? "stahování" : "nahrávání";
    const nm = row.querySelector(".name");
    const nmHtml = `${esc(it.name)}<small>${esc(it.serverName || "")}${it.group ? " · " + esc(it.group) : ""}</small>`;
    if (nm.innerHTML !== nmHtml) nm.innerHTML = nmHtml;
    nm.title = it.dir === "down" ? `${it.remote}\n→ ${it.local}` : `${it.local}\n→ ${it.remote}`;
    row.querySelector(".bar > div").style.width = pct.toFixed(1) + "%";
    const b = row.querySelector(".badge");
    b.className = "badge " + it.status;
    let lbl = statusLabel[it.status] ?? it.status;
    if (it.status === "retrying" && it.nextTry > now) lbl += ` za ${Math.ceil((it.nextTry - now) / 1000)} s`;
    if (it.status === "done" && it.verified === "ok") lbl = "hotovo · ověřeno";
    b.textContent = lbl;
    let s = `${bytes(it.done)} z ${bytes(it.size)}`;
    if (it.size > 0 && it.status !== "done") s += ` · ${Math.floor(pct)} %`;
    if (it.status === "running" && it.speed > 0) {
      s += ` · ${bytes(it.speed)}/s · zbývá ${dur((it.size - it.done) / it.speed)}`;
      if (it.total > 1) s += ` · ${it.active}/${it.total} spojení`;
    }
    row.querySelector(".stat").textContent = s;
    const msg = it.status === "retrying" || it.status === "error" ? it.error : it.note || "";
    row.querySelector(".msg").textContent = msg ? (it.status === "retrying" ? `${msg} (pokus ${it.attempts})` : msg) : "";
    const btnKey = it.status;
    const btns = row.querySelector(".btns");
    if (btns.dataset.k !== btnKey) {
      btns.dataset.k = btnKey;
      const bs = [];
      if (["running", "retrying", "verifying", "queued"].includes(it.status)) bs.push(`<button class="ghost" data-a="stop" title="Zastavit a odpojit">Stop</button>`);
      if (["paused", "error"].includes(it.status)) bs.push(`<button data-a="resume" title="Pokračovat tam, kde přestal">Navázat</button>`);
      if (it.status === "done" && it.dir === "down") bs.push(`<button class="ghost" data-a="show" title="Ukázat ve složce">Složka</button>`);
      bs.push(`<button class="icon" data-a="remove" title="${it.status === "done" ? "Odebrat ze seznamu" : "Zrušit přenos"}">✕</button>`);
      btns.innerHTML = bs.join("");
    }
    if (["running", "retrying", "verifying"].includes(it.status)) { active++; speed += it.speed || 0; }
    if (it.status !== "done") left += Math.max(0, it.size - it.done);
  }
  box.querySelectorAll("[data-id]").forEach((r) => { if (!seen.has(r.dataset.id)) r.remove(); });
  // pořadí jako ve frontě
  q.forEach((it, i) => { const r = box.querySelector(`[data-id="${it.id}"]`); if (box.children[i] !== r) box.insertBefore(r, box.children[i]); });
  const waiting = q.filter((x) => x.status === "queued").length;
  $("#trSummary").textContent = active || waiting
    ? `běží ${active}${waiting ? `, čeká ${waiting}` : ""} · ${bytes(speed)}/s${speed > 0 ? " · zbývá " + dur(left / speed) : ""}`
    : q.every((x) => x.status === "done") ? "vše hotovo" : "";
}

async function onRowBtn(e) {
  const b = e.target.closest("button");
  if (!b) return;
  const id = b.closest("[data-id]").dataset.id;
  const it = st.queue.find((x) => x.id === id);
  if (!it) return;
  switch (b.dataset.a) {
    case "stop": A().Stop([id]); break;
    case "resume": A().Resume([id]); break;
    case "show": A().ShowInFolder(it.local); break;
    case "remove":
      if (it.status !== "done" && it.done > 0 &&
        !(await confirmBox("Zrušit přenos", `Zrušit <b>${esc(it.name)}</b>? Rozpracovaná data (${bytes(it.done)}) se smažou. Pokud chceš jen přestat a později navázat, dej Stop.`, "Zrušit přenos", true))) return;
      A().Remove([id]);
      break;
  }
}

/* rychlé ovládání v hlavičce přenosů – mění se hned */
const kbToMB = (kb) => (kb > 0 ? Math.round((kb / 1024) * 10) / 10 : "");
function fillQuick(s) {
  const set = (id, v) => { const el = $(id); if (document.activeElement !== el) el.value = v; };
  set("#q-files", s.maxFiles); set("#q-segs", s.segments);
  set("#q-down", kbToMB(s.limitDownKB)); set("#q-up", kbToMB(s.limitUpKB));
}
let quickT;
function quickChanged() {
  clearTimeout(quickT);
  quickT = setTimeout(async () => {
    const mb = (id) => { const v = parseFloat($(id).value.replace(",", ".")); return v > 0 ? Math.max(10, Math.round(v * 1024)) : 0; };
    const cur = await A().GetSettings();
    const next = { ...cur, maxFiles: +$("#q-files").value || cur.maxFiles, segments: +$("#q-segs").value || cur.segments,
      limitDownKB: mb("#q-down"), limitUpKB: mb("#q-up") };
    try { fillQuick(await A().SetSettings(next)); } catch (e) { fail(e); }
  }, 350);
}
["#q-files", "#q-segs", "#q-down", "#q-up"].forEach((id) => $(id).addEventListener("input", quickChanged));

$("#stopAll").onclick = () => A().StopAll();
$("#resumeAll").onclick = () => A().ResumeAll();
$("#clearDone").onclick = () => A().ClearDone();

/* ---------- nastavení ---------- */
$("#openSettings").onclick = async () => {
  const s = await A().GetSettings();
  const defDir = await A().DefaultDownloadDir();
  const ifOpts = await ifaceOptions(s.interface || "", s.interfaceDesc, [["", "Automaticky (podle Windows)"]]);
  const num = (id, v, min, max, label, hint) => `<div class="row"><label>${label}</label><input type="number" id="${id}" value="${v}" min="${min}" max="${max}">${hint ? `<div class="hint">${hint}</div>` : ""}</div>`;
  const res = await modal(`<h2>Nastavení</h2>
    <div class="section">Rychlost</div>
    ${num("s-files", s.maxFiles, 1, 32, "Souborů naráz", "Kolik souborů se přenáší současně.")}
    ${num("s-segs", s.segments, 1, 32, "Segmentů na soubor", "Velký soubor se přenáší po částech přes víc spojení najednou (rychlejší na vzdálený server). Platí pro nově zařazené soubory.")}
    ${num("s-minseg", s.minSegmentMB, 1, 4096, "Nedělit pod (MB)", "Menší soubory se přenáší jedním spojením.")}
    ${num("s-conns", s.maxConnsPerServer, 1, 64, "Max. spojení na server", "Strop celkem; některé servery víc spojení nedovolí.")}
    <div class="row"><label>Limit stahování</label><div class="inline"><input type="number" id="s-ldown" min="0" step="0.1" value="${kbToMB(s.limitDownKB)}" placeholder="neomezeno"><span class="muted">MB/s</span></div></div>
    <div class="row"><label>Limit nahrávání</label><div class="inline"><input type="number" id="s-lup" min="0" step="0.1" value="${kbToMB(s.limitUpKB)}" placeholder="neomezeno"><span class="muted">MB/s</span></div></div>
    <div class="section">Síť</div>
    <div class="row"><label>Síťové rozhraní</label><select id="s-if">${ifOpts}</select>
      <div class="hint">Pamatuje se podle jména adaptéru, ne podle IP – hotspot může mít po připojení jinou IP. U serveru jde nastavit jinak.</div></div>
    <div class="section">Výpadky spojení</div>
    ${num("s-stall", s.stallTimeoutSec, 5, 600, "Data netečou po (s)", "Když za tuto dobu neproteče skoro nic, spojení se zahodí a naváže znovu.")}
    ${num("s-ka", s.keepaliveSec, 1, 120, "Keepalive každých (s)", "Jak často se ověřuje, že server žije.")}
    ${num("s-kaw", s.keepaliveWaitSec, 3, 600, "Bez odpovědi po (s)", "Server neodpověděl a nepřišel žádný bajt → spojení je mrtvé.")}
    ${num("s-conn", s.connectTimeoutSec, 3, 120, "Timeout připojení (s)", "Připojení a přihlášení k serveru.")}
    ${num("s-retries", s.maxRetries, 0, 100000, "Max. pokusů", "0 = zkoušet donekonečna (doporučeno pro hotspot).")}
    ${num("s-delay", s.retryMaxDelaySec, 1, 600, "Max. prodleva pokusů (s)", "Prodleva mezi pokusy roste 1, 2, 4, 8… s až do tohoto stropu.")}
    <div class="section">Ostatní</div>
    <div class="row"><label>Kontrola po dokončení</label><label class="chk"><input type="checkbox" id="s-verify" ${s.verify ? "checked" : ""}> ověřit SHA-256 (když to server umí)</label></div>
    <div class="row"><label>Po spuštění</label><label class="chk"><input type="checkbox" id="s-auto" ${s.autoResume ? "checked" : ""}> automaticky navázat rozdělané přenosy</label></div>
    <div class="row"><label>Soubor už existuje</label><select id="s-conf">
      <option value="rename" ${s.conflict === "rename" ? "selected" : ""}>přejmenovat nový – „název (1)“</option>
      <option value="overwrite" ${s.conflict === "overwrite" ? "selected" : ""}>přepsat</option>
      <option value="skip" ${s.conflict === "skip" ? "selected" : ""}>přeskočit</option></select></div>
    <div class="row"><label>Stahovat do</label><div class="inline"><input type="text" id="s-dir" value="${esc(s.downloadDir)}" placeholder="${esc(defDir)}" spellcheck="false"><button class="ghost" id="s-pick">…</button></div></div>
    <div class="foot"><span class="left muted" id="s-ver"></span><button class="ghost" data-x="0">Zrušit</button><button data-x="1">Uložit</button></div>`,
    async (m, close) => {
      $("#s-pick", m).onclick = async () => { const d = await A().PickFolder("Stahovat do"); if (d) $("#s-dir", m).value = d; };
      $("#s-ver", m).textContent = "Spojka " + (await A().Version());
      m.querySelector('[data-x="0"]').onclick = () => close(null);
      m.querySelector('[data-x="1"]').onclick = () => close({
        ...s, interface: ifaceVal($("#s-if", m))[0], interfaceDesc: ifaceVal($("#s-if", m))[1], maxFiles: +$("#s-files", m).value, segments: +$("#s-segs", m).value, minSegmentMB: +$("#s-minseg", m).value,
        maxConnsPerServer: +$("#s-conns", m).value, stallTimeoutSec: +$("#s-stall", m).value, keepaliveSec: +$("#s-ka", m).value,
        keepaliveWaitSec: +$("#s-kaw", m).value, connectTimeoutSec: +$("#s-conn", m).value, maxRetries: +$("#s-retries", m).value,
        retryMaxDelaySec: +$("#s-delay", m).value, verify: $("#s-verify", m).checked, autoResume: $("#s-auto", m).checked,
        conflict: $("#s-conf", m).value, downloadDir: $("#s-dir", m).value.trim(),
        limitDownKB: (() => { const v = parseFloat($("#s-ldown", m).value); return v > 0 ? Math.max(10, Math.round(v * 1024)) : 0; })(),
        limitUpKB: (() => { const v = parseFloat($("#s-lup", m).value); return v > 0 ? Math.max(10, Math.round(v * 1024)) : 0; })(),
      });
    });
  if (!res) return;
  try { fillQuick(await A().SetSettings(res)); toast("Nastavení uloženo"); } catch (e) { fail(e); }
};

/* ---------- start ---------- */
function boot() {
  window.runtime.EventsOn("queue", (q) => { st.queue = q || []; renderQueue(); });
  window.runtime.EventsOn("drop", async (paths) => {
    hint.classList.remove("show");
    if (!st.cur || !st.connected.has(st.cur)) return toast("Nejdřív se připoj k serveru", true);
    try { enqMsg(await A().UploadPaths(st.cur, st.dir, paths), "Ve frontě k nahrání:"); } catch (e) { fail(e); }
  });
  setInterval(() => st.queue.some((x) => x.status === "retrying") && renderQueue(), 1000); // odpočet "za N s"
  loadServers().then(renderList);
  A().GetSettings().then(fillQuick);
  A().Queue().then((q) => { st.queue = q || []; renderQueue(); });
}
if (window.go && window.runtime) boot();
else window.addEventListener("load", () => { const t = setInterval(() => { if (window.go && window.runtime) { clearInterval(t); boot(); } }, 30); });
