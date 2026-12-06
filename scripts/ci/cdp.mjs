// Drives the real Tenaxfer window in CI through the WebView2 DevTools port
// (the app is started with WEBVIEW2_ADDITIONAL_BROWSER_ARGUMENTS=--remote-debugging-port=<port>).
// usage: node cdp.mjs <port> <timeout s> <JS expression>
// Evaluates the expression in the page until it returns something truthy (survives the app restarting),
// prints that value and exits 0; exits 1 on timeout.
const [port, timeout, expr] = process.argv.slice(2);
const end = Date.now() + Number(timeout) * 1000;

async function evalOnce() {
  const list = await (await fetch(`http://127.0.0.1:${port}/json/list`)).json();
  const page = list.find((t) => t.type === "page");
  if (!page) throw new Error("no page yet");
  const ws = new WebSocket(page.webSocketDebuggerUrl);
  try {
    await new Promise((res, rej) => { ws.onopen = res; ws.onerror = () => rej(new Error("websocket")); });
    const r = await new Promise((res, rej) => {
      ws.onmessage = (m) => { const d = JSON.parse(m.data); if (d.id === 1) res(d); };
      ws.onerror = () => rej(new Error("websocket"));
      ws.onclose = () => rej(new Error("closed"));
      ws.send(JSON.stringify({ id: 1, method: "Runtime.evaluate", params: { expression: expr, awaitPromise: true, returnByValue: true } }));
    });
    if (r.error) throw new Error(r.error.message);
    if (r.result.exceptionDetails) throw new Error(r.result.exceptionDetails.exception?.description || r.result.exceptionDetails.text);
    return r.result.result.value;
  } finally {
    ws.close();
  }
}

let last = "";
for (;;) {
  try {
    const v = await evalOnce();
    if (v) { console.log(typeof v === "string" ? v : JSON.stringify(v)); process.exit(0); }
    last = JSON.stringify(v);
  } catch (e) {
    last = e.message;
  }
  if (Date.now() > end) { console.error(`timeout after ${timeout} s: ${expr}\nlast: ${last}`); process.exit(1); }
  await new Promise((r) => setTimeout(r, 500));
}
