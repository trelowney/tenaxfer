// The in-app update through the real window: the old version finds the update (a local test release), the user
// clicks "Update and restart"; the new version reports its version. Results as in uitest.js.
(async () => {
  const U = window.__ut, B = () => window.go.main.App;
  const R = (l) => B().UITestReport(l);
  const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
  const q = (s) => document.querySelector(s);
  const until = async (f, ms) => { const t0 = Date.now(); while (Date.now() - t0 < ms) { try { const v = await f(); if (v) return v; } catch (_) {} await sleep(250); } return null; };
  const v = await B().Version();
  if (v === U.newVersion) {
    await R("PASS the new version " + v + " runs after the update");
    await sleep(3000); // it removes the old one after the previous version quit
    await R("DONE");
    return;
  }
  await R("NOTE old version " + v + " started");
  const go = await until(() => q("#updGo"), 90000);
  if (!go) { await R("FAIL the update was not offered"); await R("DONE"); return; }
  await R("PASS update offered: " + q("#modal h2").textContent);
  await B().UITestShot("upd-1-offered");
  go.click();
  const st = await until(() => { const e = q("#updErr"); return e && !e.hidden ? "error: " + e.textContent : (q(".updprog span")?.textContent || "").match(/Restart|Restartuji/) ? "restarting" : null; }, 120000);
  await R((st === "restarting" ? "PASS " : "FAIL ") + "update applied: " + st);
  if (st !== "restarting") { await B().UITestShot("upd-2-error"); await R("DONE"); }
})();
