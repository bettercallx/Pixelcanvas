// live stats panel: polls GET /api/stats (the server's summary of what Prometheus scraped)
// only while the panel is open and the tab is visible, and keeps a short history for sparklines.

(() => {
  const POLL_MS = 2000;   // Prometheus scrapes every 2s, so faster polling shows nothing new
  const HISTORY = 60;     // samples per sparkline, ~2 minutes

  const panel = document.getElementById("stats");
  const toggle = document.getElementById("stats-toggle");
  const history = { writes: [], conns: [] };
  let timer = 0;
  let inflight = false;

  const num = (v) => typeof v === "number" && isFinite(v);
  const fmt = (v, digits = 0) => (num(v) ? v.toLocaleString(undefined, { maximumFractionDigits: digits, minimumFractionDigits: digits }) : "–");
  // latency arrives in ms; show µs below 1ms
  const ms = (v) => (!num(v) ? "–" : v < 1 ? Math.round(v * 1000) + " µs" : v < 100 ? v.toFixed(1) + " ms" : Math.round(v) + " ms");
  const esc = (s) => String(s).replace(/[&<>"']/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" }[c]));

  function push(arr, v) {
    arr.push(num(v) ? v : null);
    if (arr.length > HISTORY) arr.shift();
  }

  // sparkline path over the fixed HISTORY width, so the line grows in from the right
  function spark(values) {
    const pts = values.map((v, i) => [HISTORY - values.length + i, v]).filter(([, v]) => v !== null);
    if (pts.length < 2) return "";
    const max = Math.max(...pts.map(([, v]) => v), 1e-9);
    const d = pts.map(([x, v], i) => `${i ? "L" : "M"}${x} ${(26 - (v / max) * 24).toFixed(1)}`).join(" ");
    return `<svg viewBox="0 0 ${HISTORY - 1} 28" preserveAspectRatio="none" aria-hidden="true"><path d="${d}"/></svg>`;
  }

  function tile(label, value, extra = "", cls = "") {
    return `<div class="tile ${cls}"><div class="label">${label}</div><div class="value">${value}</div>${extra}</div>`;
  }

  function render(s) {
    const t = s.totals, w = t.writes_per_sec || {};
    const applied = w.applied || 0;
    const bad = (w.rejected || 0) + (w.error || 0);
    const dropped = t.slow_dropped_1m;

    const latRows = [["Broadcast delay", "broadcast"], ["Redis write", "redis_apply"], ["Redis publish", "redis_publish"]]
      .map(([name, k]) => {
        const q = (s.latency_ms || {})[k] || {};
        return `<tr><td>${name}</td><td>${ms(q.p50)}</td><td>${ms(q.p95)}</td><td>${ms(q.p99)}</td></tr>`;
      }).join("");

    const serverRows = (s.servers || []).map((sv) =>
      `<tr><td>${esc(sv.id)}</td><td>${fmt(sv.connections)}</td><td>${fmt(sv.writes_per_sec, 1)}</td><td>${fmt(sv.messages_per_sec, 1)}</td></tr>`
    ).join("") || `<tr><td colspan="4" class="msg">no servers reporting</td></tr>`;

    panel.innerHTML = `
      <h3>Now</h3>
      <div class="tiles">
        ${tile("Players online", fmt(t.connections), spark(history.conns))}
        ${tile("Pixels / sec", fmt(applied, 1), spark(history.writes))}
        ${tile("Servers up", fmt(t.servers_up))}
        ${tile("Frames sent / sec", fmt(t.messages_per_sec, 1))}
      </div>
      <h3>Latency</h3>
      <table><tr><th></th><th>p50</th><th>p95</th><th>p99</th></tr>${latRows}</table>
      <h3>Writes / sec by result</h3>
      <table><tr><td>applied</td><td>${fmt(w.applied, 1)}</td></tr>
      <tr><td>stale (lww lost)</td><td>${fmt(w.stale, 1)}</td></tr>
      <tr><td>rejected / error</td><td>${fmt(bad, 1)}</td></tr></table>
      <h3>Per server</h3>
      <table><tr><th>id</th><th>conns</th><th>writes/s</th><th>frames/s</th></tr>${serverRows}</table>
      <div class="stats-foot">${num(dropped) && dropped > 0 ? `${fmt(dropped)} slow client(s) dropped in the last minute · ` : ""}rates over 10 s · updated ${new Date(s.time).toLocaleTimeString()}</div>`;
  }

  function message(text) {
    panel.innerHTML = `<div class="msg">${esc(text)}</div>`;
  }

  async function poll() {
    if (inflight) return;
    inflight = true;
    try {
      const res = await fetch("/api/stats", { cache: "no-store" });
      const body = await res.json().catch(() => ({}));
      if (!res.ok) {
        history.writes.length = history.conns.length = 0; // a gap, not a flat line
        message(body.disabled
          ? "Stats need Prometheus. Start the stack with: docker compose --profile monitoring up"
          : (body.error || `Stats unavailable (HTTP ${res.status})`));
        return;
      }
      push(history.conns, body.totals.connections);
      push(history.writes, (body.totals.writes_per_sec || {}).applied);
      render(body);
    } catch (err) {
      message("Could not reach the server: " + err.message);
    } finally {
      inflight = false;
    }
  }

  function start() {
    stop();
    poll();
    timer = setInterval(() => { if (!document.hidden) poll(); }, POLL_MS);
  }
  function stop() { clearInterval(timer); timer = 0; }

  function setOpen(open) {
    panel.hidden = !open;
    toggle.setAttribute("aria-expanded", String(open));
    if (open) { message("Loading…"); start(); } else stop();
  }

  toggle.addEventListener("click", () => setOpen(panel.hidden));
  addEventListener("keydown", (e) => {
    if (e.key === "Escape" && !panel.hidden) setOpen(false);
  });
})();
