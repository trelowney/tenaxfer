/* Demo backend for README screenshots: invented servers, folders and transfers – never real user data.
   Loaded before app.js instead of the Wails runtime. URL: index.html?lang=en&theme=dark&scene=main|settings|server */
(() => {
  const P = new URLSearchParams(location.search);
  const scene = P.get("scene") || "main";
  const GB = 1024 ** 3, MB = 1024 ** 2;
  const now = Math.floor(Date.now() / 1000);
  const day = 86400;

  localStorage.clear();
  const newsScene = scene === "news" || scene === "newsserver";
  localStorage.setItem("tenaxfer.server", newsScene ? "news" : "nas");
  localStorage.setItem("tenaxfer.compare", "1");
  localStorage.setItem("tenaxfer.split", "0.5");

  const servers = [
    { id: "nas", name: "Home NAS", host: "nas.home.arpa", port: 22, user: "alex", auth: "key", keyPath: "C:\\Users\\alex\\.ssh\\id_ed25519", remoteDir: "/volume1/media/Drone footage", localDir: "C:\\Users\\alex\\Videos\\Drone footage" },
    { id: "web", proto: "ftps", name: "Web hosting", host: "ftp.example.com", port: 21, user: "deploy", auth: "password" },
    { id: "b2", proto: "s3", name: "Offsite backup", host: "s3.eu-central-003.backblazeb2.com", port: 443, user: "0031a2b4c5d6e7f", auth: "password", region: "eu-central-003" },
    { id: "cloud", proto: "davs", name: "Nextcloud", host: "cloud.example.org", port: 443, user: "alex", auth: "password", path: "/remote.php/dav/files/alex" },
    { id: "news", proto: "nntps", name: "Usenet", host: "news.example.net", port: 563, user: "alex", auth: "password", conns: 20 },
  ];

  const f = (name, size, ago, dir) => ({ name, path: "", size, mtime: now - ago, isDir: !!dir, isLink: false, mode: dir ? "drwxr-xr-x" : "-rw-r--r--", perm: dir ? 0o755 : 0o644 });
  const remoteFiles = [
    f("Raw", 0, 3 * day, true),
    f("Edits", 0, 9 * day, true),
    f("2026-05-14 Lake flight.mp4", 4.21 * GB, 30 * day),
    f("2026-05-21 Old quarry.mp4", 3.07 * GB, 23 * day),
    f("2026-05-28 Forest canopy.mp4", 5.52 * GB, 16 * day),
    f("2026-06-02 Ridge sunrise.mp4", 6.83 * GB, 11 * day),
    f("2026-06-09 Coastline.mp4", 5.14 * GB, 4 * day),
    f("2026-06-11 Harbour at dusk.mp4", 2.96 * GB, 2 * day),
    f("2026-06-12 Wind farm.mp4", 3.48 * GB, 1 * day),
    f("flight-log.csv", 184 * 1024, 1 * day),
    f("README.txt", 2.1 * 1024, 40 * day),
  ];
  const localFiles = [
    f("2026-05-14 Lake flight.mp4", 4.21 * GB, 30 * day),
    f("2026-05-21 Old quarry.mp4", 3.07 * GB, 23 * day),
    f("2026-05-28 Forest canopy.mp4", 5.52 * GB, 16 * day),
    f("flight-log.csv", 151 * 1024, 6 * day),
    f("README.txt", 2.1 * 1024, 40 * day),
    f("Thumbnails", 0, 5 * day, true),
  ];
  const withPath = (dir, list, sep) => list.map((e) => ({ ...e, path: dir + (dir.endsWith(sep) ? "" : sep) + e.name }));

  const grp = "g-drone";
  const item = (o) => ({
    id: o.id, serverId: "nas", serverName: "Home NAS", dir: o.dir || "down", group: o.group === undefined ? "Drone footage" : o.group, groupId: o.group === undefined ? grp : "",
    remote: "/volume1/media/Drone footage/" + o.name, local: "C:\\Users\\alex\\Videos\\Drone footage\\" + o.name, name: o.name,
    size: o.size, mtime: now - day, segments: [], status: o.status, error: o.error || "", note: o.note || "", attempts: o.attempts || 0, restarts: 0,
    verified: o.verified || "", outages: o.outages || 0, downMs: o.downMs || 0, created: new Date().toISOString(), finished: o.finished || "0001-01-01T00:00:00Z",
    done: o.done || 0, speed: o.speed || 0, active: o.active || 0, total: o.total || 0, nextTry: o.nextTry || 0,
  });
  const base = [
    item({ id: "1", name: "2026-06-02 Ridge sunrise.mp4", size: 6.83 * GB, status: "running", done: 3.94 * GB, speed: 9.4 * MB, active: 4, total: 4, outages: 3, downMs: 41000 }),
    item({ id: "2", name: "2026-06-09 Coastline.mp4", size: 5.14 * GB, status: "running", done: 1.22 * GB, speed: 7.1 * MB, active: 4, total: 4 }),
    item({ id: "3", name: "2026-06-11 Harbour at dusk.mp4", size: 2.96 * GB, status: "verifying", done: 2.96 * GB }),
    item({ id: "4", name: "2026-06-12 Wind farm.mp4", size: 3.48 * GB, status: "queued" }),
    item({ id: "5", name: "flight-log.csv", size: 184 * 1024, status: "queued" }),
    item({ id: "6", name: "2026-05-14 Lake flight.mp4", size: 4.21 * GB, status: "done", done: 4.21 * GB, verified: "ok", note: "already complete – nothing was transferred", finished: new Date().toISOString() }),
    item({ id: "7", name: "2026-05-21 Old quarry.mp4", size: 3.07 * GB, status: "done", done: 3.07 * GB, verified: "ok", finished: new Date().toISOString() }),
    item({ id: "8", name: "2026-05-28 Forest canopy.mp4", size: 5.52 * GB, status: "done", done: 5.52 * GB, verified: "ok", finished: new Date().toISOString() }),
    item({ id: "9", dir: "up", group: "", name: "site-backup-2026-12.zip", size: 1.38 * GB, status: "running", done: 0.61 * GB, speed: 1.2 * MB, active: 1, total: 1, outages: 2, downMs: 9000 }),
  ];
  base[8].serverId = "web"; base[8].serverName = "Web hosting";
  base[8].remote = "/backups/site-backup-2026-12.zip"; base[8].local = "C:\\Users\\alex\\Documents\\Backups\\site-backup-2026-12.zip";
  if (newsScene) {
    // an .nzb being downloaded: index .par2 done, data parts, recovery volumes last
    const nz = (o) => ({ ...item({ ...o, group: undefined }), serverId: "news", serverName: "Usenet", group: "Holiday.Video.2026", groupId: "g-nzb",
      remote: "Holiday.Video.2026/" + o.name, local: "C:\\Users\\alex\\Downloads\\Holiday.Video.2026\\" + o.name, nzb: "nzb/x.nzb" });
    base.length = 0;
    base.push(
      nz({ id: "n1", name: "Holiday.Video.2026.par2", size: 42 * 1024, status: "done", done: 42 * 1024, verified: "crc", finished: new Date().toISOString() }),
      nz({ id: "n2", name: "Holiday.Video.2026.part01.rar", size: 500 * MB, status: "done", done: 500 * MB, verified: "crc", finished: new Date().toISOString() }),
      nz({ id: "n3", name: "Holiday.Video.2026.part02.rar", size: 500 * MB, status: "running", done: 312 * MB, speed: 38 * MB, active: 20, total: 20, outages: 1, downMs: 6000 }),
      nz({ id: "n4", name: "Holiday.Video.2026.part03.rar", size: 500 * MB, status: "queued" }),
      nz({ id: "n5", name: "Holiday.Video.2026.part04.rar", size: 263 * MB, status: "queued" }),
      nz({ id: "n6", name: "Holiday.Video.2026.vol00+16.par2", size: 88 * MB, status: "queued" }),
    );
  }

  let tick = 0;
  const snapshot = () => {
    tick++;
    return base.map((x) => {
      if (x.status !== "running") return { ...x };
      const wob = 1 + 0.18 * Math.sin(tick / 3 + Number(x.id)) + (tick % 17 === 5 && x.id === "1" ? -0.9 : 0);
      return { ...x, speed: Math.max(0, x.speed * wob), done: Math.min(x.size, x.done + x.speed * tick) };
    });
  };

  const settings = {
    maxFiles: 3, parallelFolders: false, segments: 4, minSegmentMB: 16, maxConnsPerServer: 12, stallTimeoutSec: 30, keepaliveSec: 5, keepaliveWaitSec: 15,
    connectTimeoutSec: 15, retryMaxDelaySec: 10, verify: true, autoResume: true, conflict: "resume", mismatch: "overwrite", maxRetries: 0, downloadDir: "",
    limitDownKB: 0, limitUpKB: 0, dataLimitMB: 0, dataLimitPeriod: "month", dataLimitAction: "warn", dataLimitIface: "",
    lang: P.get("lang") || "en", theme: P.get("theme") || "", closeToTray: true, notify: true, scheduleOn: false, schedule: [],
    fallbackIface: "", fallbackAfterSec: 120, localBookmarks: ["C:\\Users\\alex\\Videos\\Drone footage", "D:\\Archive"], interface: "Wi-Fi", interfaceDesc: "Intel(R) Wi-Fi 6E AX211 160MHz",
  };

  const handlers = {};
  const ret = {
    GetSettings: settings, Servers: servers, Version: "v0.5.0", PowerCaps: { hibernate: true, why: "" },
    LocalPlaces: [{ path: "C:\\", name: "C:", kind: "drive" }, { path: "D:\\", name: "D:", kind: "drive" }, { path: "C:\\Users\\alex\\Videos", name: "Videos", kind: "folder" }, { path: "C:\\Users\\alex\\Downloads", name: "Downloads", kind: "folder" }],
    LocalStart: "C:\\Users\\alex\\Videos\\Drone footage", LocalHome: "C:\\Users\\alex",
    Edits: [], SecretsState: { master: false, locked: false },
    Usage: [{ iface: "Wi-Fi", today: 21.7 * GB, month: 318 * GB }], Status: { schedPaused: false, schedWhy: "", fallback: false, afterDone: "" },
    Interfaces: [{ name: "Wi-Fi", desc: "Intel(R) Wi-Fi 6E AX211 160MHz", addrs: ["192.168.1.42"] }, { name: "Ethernet 3", desc: "Apple Mobile Device Ethernet", addrs: ["172.20.10.3"] }],
    LocalFree: 412 * GB, FreeSpace: 7.4 * 1024 * GB,
    Connect: newsScene ? { home: "/", caps: { proto: "nntps", news: true } } : { home: "/volume1", caps: { proto: "sftp", parallelUpload: true, resumeUpload: true, serverExec: true, chmod: true, truncate: true, mtime: true } },
  };
  const calls = {
    Queue: () => snapshot(),
    ListLocal: (dir) => withPath(dir, dir.endsWith("Drone footage") ? localFiles : [f("Drone footage", 0, 2 * day, true), f("Screen recordings", 0, 9 * day, true)], "\\"),
    ListDir: (_id, dir) => withPath(dir, dir.endsWith("Drone footage") ? remoteFiles : [f("Drone footage", 0, 1 * day, true), f("Family", 0, 20 * day, true), f("Music", 0, 60 * day, true)], "/"),
    LocalParent: (d) => d.replace(/\\[^\\]+$/, "") || "",
  };
  // fastup: slow listings, a later one faster than an earlier one (out of order on purpose)
  let lists = 0;
  const slow = (k) => scene === "fastup" && (k === "ListLocal" || k === "ListDir") ? 600 / ++lists : 0;
  window.go = { main: { App: new Proxy({}, { get: (_t, k) => (...a) => new Promise((r) => setTimeout(() => r(k in calls ? calls[k](...a) : k in ret ? ret[k] : null), slow(k))) }) } };
  window.runtime = new Proxy({}, {
    get: (_t, k) => k === "EventsOn" ? (name, fn) => { handlers[name] = fn; } : () => {},
  });
  // live queue updates like the real engine (the speed graph fills from these)
  setInterval(() => handlers.queue && handlers.queue(snapshot()), 1000);

  window.__demoScene = async () => {
    const wait = (ms) => new Promise((r) => setTimeout(r, ms));
    await wait(1500);
    if (scene === "main") {
      // expand the folder in the queue and give the speed graph 5 minutes of history with two short outages
      st.expanded.add(grp);
      speedPts.length = 0;
      for (let i = 0; i < 300; i++) {
        const out = (i > 70 && i < 82) || (i > 205 && i < 211);
        speedPts.push({ v: out ? 0 : (16 + 3 * Math.sin(i / 9) + 2 * Math.sin(i / 3.7)) * MB, out, act: true });
      }
      renderQueue();
      drawGraph();
    }
    if (scene === "settings") { openSettings("transfer"); }
    if (scene === "network") { openSettings("net"); }
    if (scene === "server") { editServer(servers[0]); }
    if (scene === "news") { st.expanded.add("g-nzb"); renderQueue(); }
    if (scene === "newsserver") { editServer(servers[4]); }
    if (scene === "fastup") {
      // 4 fast clicks on ".." (the browser numbers them 1,2,3,4) must go 2 folders up – in both panels
      const res = [];
      for (const [side, deep, want] of [["L", "C:\\Users\\alex\\Videos\\Drone footage\\Thumbnails\\2026", "C:\\Users\\alex\\Videos\\Drone footage"],
        ["R", "/volume1/media/Drone footage/Thumbnails/2026", "/volume1/media/Drone footage"]]) {
        const pn = panes[side];
        await pn.load(deep);
        lists = 0;
        for (let d = 1; d <= 4; d++) {
          const tr = $("tr.updir", pn.el);
          tr.dispatchEvent(new MouseEvent("mousedown", { bubbles: true, button: 0, detail: d }));
          await wait(40);
        }
        await wait(2500);
        res.push(`${side}: ${pn.dir === want ? "PASS" : "FAIL"} ${pn.dir}`);
      }
      const b = document.createElement("div");
      b.id = "fastup-result";
      b.style.cssText = "position:fixed;left:20px;top:200px;z-index:99999;font:bold 28px sans-serif;background:#ff0;color:#000;padding:12px";
      b.innerText = res.join("\n");
      document.body.append(b);
    }
  };
  window.addEventListener("load", () => window.__demoScene());
})();
