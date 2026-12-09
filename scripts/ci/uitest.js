// Clicks through the real Tenaxfer window (build with -tags uitest). Reports PASS/FAIL lines; ends with DONE.
(async () => {
  const U = window.__ut, B = () => window.go.main.App;
  const R = (l) => B().UITestReport(l);
  const errs = [];
  window.addEventListener("error", (e) => errs.push(e.message));
  window.addEventListener("unhandledrejection", (e) => errs.push(String(e.reason)));
  let fails = 0;
  const ok = async (c, m) => { if (!c) fails++; await R((c ? "PASS " : "FAIL ") + m); };
  const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
  const q = (s, r = document) => r.querySelector(s);
  const qa = (s, r = document) => [...r.querySelectorAll(s)];
  const until = async (f, ms = 20000) => { const t0 = Date.now(); while (Date.now() - t0 < ms) { try { const v = await f(); if (v) return v; } catch (_) {} await sleep(200); } return null; };
  const click = (el) => { el = typeof el === "string" ? q(el) : el; if (!el) throw new Error("no element to click"); for (const ty of ["mousedown", "mouseup"]) el.dispatchEvent(new MouseEvent(ty, { bubbles: true, button: 0, detail: 1 })); el.click(); };
  const type = (sel, v) => { const i = q(sel); i.focus(); i.value = v; i.dispatchEvent(new Event("input", { bubbles: true })); i.dispatchEvent(new Event("change", { bubbles: true })); };
  const choose = (sel, v) => { const s = q(sel); s.value = v; s.dispatchEvent(new Event("change", { bubbles: true })); s.dispatchEvent(new Event("input", { bubbles: true })); };
  const key = (k, o = {}) => document.body.dispatchEvent(new KeyboardEvent("keydown", { key: k, bubbles: true, cancelable: true, ...o }));
  const shot = async (n) => { await sleep(400); const e = await B().UITestShot(n); if (e) await R("NOTE screenshot " + n + ": " + e); };
  const modalShown = () => !q("#modalBack").hidden;
  const rowsOf = (side) => qa(`#p${side} tbody tr[data-p]`).map((tr) => tr.dataset.p.split("/").pop());
  const goLocal = async (dir) => { const i = q("#pL .path"); i.value = dir; i.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true })); await sleep(800); };
  const pick = (side, name) => { const tr = qa(`#p${side} tbody tr[data-p]`).find((x) => x.dataset.p.split("/").pop() === name); click(tr); return tr; };
  const L = U.local, mac = U.os === "darwin";
  try {
    await R("OS " + U.os + " · " + navigator.userAgent);
    // 1) the window: both panels, the local folder with the test files
    await ok(await until(() => q("#pL tbody tr")), "local panel shows files");
    await goLocal(L);
    await ok(await until(() => rowsOf("L").includes("hello.txt")), "local test folder listed: " + rowsOf("L").join(","));
    await ok(q("#pL .pane-title").textContent === (mac ? "Tento Mac" : "Tento počítač"), "panel title: " + q("#pL .pane-title").textContent);
    await shot("01-main");
    // 2) Settings – no Windows-only options
    click("#openSettings");
    await ok(await until(modalShown), "Settings open");
    await sleep(600);
    await ok(!q("#s-tray") || q("#s-tray").closest(".row").style.display === "none", "no tray option (Windows only)");
    const theme = q("#s-theme option")?.textContent || "";
    await ok(!/Windows/.test(theme), "appearance option: " + theme);
    await shot("02-settings");
    for (const tab of qa("#modal .tabs button, #modal [data-tab]").slice(0, 6)) { click(tab); await sleep(300); }
    await shot("02b-settings-tab");
    await ok(!/Windows|Průzkumník|Explorer/.test(q("#modal").innerText.replace(/SMB – [^\n]*/g, "")), "no Windows wording in Settings");
    key("Escape"); await sleep(400);
    // 3) a new SFTP server (the local test server), saved and connected through the dialog
    click("#srvEdit"); await until(modalShown); await sleep(400);
    click("#sm-new"); await until(() => q("#f-host"), 10000); await sleep(400);
    choose("#f-proto", "sftp"); await sleep(300);
    type("#f-host", "127.0.0.1"); type("#f-port", String(U.port)); type("#f-user", "u"); type("#f-secret", "p");
    await shot("03-server");
    click("#sm-testbtn");
    const trust = await until(() => q("#sm-trust"), 20000);
    await ok(!!trust, "Test asks to trust the new server key");
    if (trust) { click(trust); }
    await ok(await until(() => /✓/.test(q("#modal").innerText), 20000), "Test: works");
    await shot("04-server-tested");
    click("#sm-conn");
    await ok(await until(() => /připojeno|connected/.test(q("#connState").textContent) && !/ne/.test(q("#connState").textContent.slice(0, 2)), 25000), "connected: " + q("#connState").textContent);
    await ok(await until(() => rowsOf("R").includes("remote.bin")), "server folder listed: " + rowsOf("R").join(","));
    // 4) upload and download through the panels and the queue
    pick("L", "hello.txt"); await sleep(200);
    click(q('#pL [data-act="upload"]'));
    await ok(await until(async () => (await B().UITestFile(U.remote + "/hello.txt")) === U.helloSize, 30000), "upload arrived on the server");
    pick("R", "remote.bin"); await sleep(200);
    click(q('#pR [data-act="download"]'));
    await ok(await until(async () => (await B().UITestFile(L + "/remote.bin")) === U.remoteSize, 30000), "download arrived in the local folder");
    await sleep(1500);
    await shot("05-transfers");
    // 5) delete a local file → the Trash (Delete key; on a Mac also ⌘⌫)
    pick("L", "del-me.txt"); await sleep(200);
    key(mac ? "Backspace" : "Delete", mac ? { metaKey: true } : {});
    await ok(await until(modalShown, 5000), "delete asks first");
    const dq = q("#modal").innerText;
    await ok(/Koš/.test(dq) && !/natrvalo/.test(dq), "goes to the Trash: " + dq.replace(/\s+/g, " ").slice(0, 120));
    await shot("06-delete");
    click(q('#modal [data-x="1"]'));
    await ok(await until(async () => (await B().UITestFile(L + "/del-me.txt")) === -1, 10000), "file gone from the folder");
    if (!mac) await ok(await B().UITestFind(U.home + "/.local/share/Trash/files", "del-me.txt"), "file is in the Trash");
    // 6) keyboard: select all with the system's key (⌘A on a Mac, Ctrl+A elsewhere)
    click(qa("#pL tbody tr[data-p]")[0]); await sleep(200);
    key("a", mac ? { metaKey: true } : { ctrlKey: true }); await sleep(300);
    await ok(qa("#pL tbody tr.sel").length === qa("#pL tbody tr[data-p]").length, "select all with " + (mac ? "⌘A" : "Ctrl+A"));
    // 7) the Cloud type: grouped services, fields per service
    click("#srvEdit"); await until(modalShown); await sleep(400);
    click("#sm-new"); await until(() => q("#f-host"), 10000); await sleep(400);
    choose("#f-proto", "rclone"); await sleep(300);
    await ok(qa("#f-backend optgroup").length === 3, "cloud services in 3 groups");
    choose("#f-backend", "koofr"); await sleep(300);
    await ok(qa("#r-rfields [data-k]").length === 2, "Koofr asks for 2 fields");
    await shot("07-cloud");
    key("Escape"); await sleep(400);
    if (modalShown()) { click(q('#modal [data-x="0"]') || q("#modal .x")); await sleep(300); }
    // 8) the context menu of a local file
    const tr = pick("L", "hello.txt");
    tr.dispatchEvent(new MouseEvent("contextmenu", { bubbles: true, button: 2, clientX: 200, clientY: 200 }));
    await sleep(400);
    const menu = q("#menu")?.innerText || "";
    await ok(!/Explorer|Průzkumník/.test(menu) && (mac ? /Finder/.test(menu) : /správc/.test(menu)), "context menu names the system's file manager: " + menu.replace(/\s+/g, " ").slice(0, 160));
    await shot("08-menu");
    key("Escape"); await sleep(300);
    // 9a) Settings → Transfers: own files/segments for web links, empty by default
    click("#openSettings"); await until(modalShown); await sleep(600);
    await ok(q("#s-lfiles") && q("#s-lsegs") && q("#s-lfiles").value === "" && q("#s-lsegs").value === "", "Settings: web links files/segments, empty = like other transfers");
    key("Escape"); await sleep(400);
    if (modalShown()) { click(q('#modal [data-x="0"]') || q("#modal .x")); await sleep(300); }
    // 9) Add links…: a plain HTTP link (the test folder over HTTP) – checked, then downloaded into a subfolder
    click("#addLinks");
    await ok(await until(() => q("#lk-text")), "Add links window open");
    type("#lk-text", "see http://127.0.0.1:" + U.http + "/remote.bin, thanks");
    click("#lk-check");
    await ok(await until(() => !q("#lk-add").disabled, 20000), "link checked: " + q("#lk-sum").textContent);
    const lk = q("#lk-table").innerText;
    await ok(/remote\.bin/.test(lk) && /funguje/.test(lk) && !/\?/.test(q("#lk-table td:nth-child(2)").textContent), "list shows the file, its size and that it works: " + lk.replace(/\s+/g, " ").slice(0, 160));
    const det = q("#modal details");
    if (det) { det.open = true; await sleep(300); }
    await ok(det && /filekeeper/.test(det.innerText) && /1fichier/.test(det.innerText), "the window lists the services it can download from");
    type("#lk-sub", "web");
    await shot("09-links");
    click("#lk-add");
    await ok(await until(async () => (await B().UITestFile(L + "/web/remote.bin")) === U.remoteSize, 30000), "web link downloaded into the subfolder");
    await ok(errs.length === 0, "no errors in the window " + errs.join(" | "));
  } catch (e) {
    fails++;
    await R("FAIL exception: " + (e.stack || e));
    await shot("99-exception");
  }
  await R(fails ? "FAILED " + fails : "ALL PASS");
  await R("DONE");
})();
