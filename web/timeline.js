// History mode: scrub back through recent changes, preview the canvas at that moment, and roll back to it.
//
// GET /api/events returns the recent changes oldest first. Each one stores the colour before and after,
// so the preview moves in both directions by repainting only the pixels that changed; nothing is
// fetched while scrubbing. Restoring posts the chosen event's id to POST /api/rollback.
//
// Two parts: `core` (pure, no DOM, tested with node) and the UI below it.

(() => {
  // ---- core

  // The server can't roll back to a point before an earlier rollback (the "rollback" marker in the log is
  // an unsupported event for it), so only events from the latest marker on are usable targets.
  function firstUsable(events) {
    for (let i = events.length - 1; i >= 0; i--) if (events[i].type === "rollback") return i;
    return 0;
  }

  // A cursor over `events`: position p means "the canvas right after events[p]" (that is exactly what
  // POST /api/rollback with events[p].id restores). It starts at the latest event, i.e. now.
  // ops.setPixel(x, y, color) and ops.setChunkVisible(cx, cy, visible) apply each step to the preview.
  function createCursor(events, min, ops) {
    let pos = events.length - 1;
    const step = (e, forward) => {
      if (e.type === "pixel") ops.setPixel(e.x, e.y, forward ? e.color : e.prev_color);
      else if (e.type === "chunk_added") ops.setChunkVisible(e.cx, e.cy, forward);
      // "rollback" markers only sit at index <= min, which seek never crosses
    };
    return {
      get position() { return pos; },
      seek(target) {
        target = Math.max(min, Math.min(events.length - 1, Math.round(target)));
        while (pos > target) step(events[pos--], false); // undo, newest first
        while (pos < target) step(events[++pos], true);  // redo, oldest first
        return pos;
      },
    };
  }

  const core = { firstUsable, createCursor };
  if (typeof module !== "undefined") module.exports = core;
  if (typeof document === "undefined") return; // under node: tests only need the core

  // ---- UI

  const app = PixelApp;
  const toggle = document.getElementById("history-toggle");
  const adminLink = document.getElementById("admin-link");
  const adminLogout = document.getElementById("admin-logout");
  const bar = document.getElementById("history-bar");
  const els = {
    slider: document.getElementById("history-slider"),
    when: document.getElementById("history-when"),
    note: document.getElementById("history-note"),
    back: document.getElementById("history-back"),
    fwd: document.getElementById("history-fwd"),
    restore: document.getElementById("history-restore"),
    close: document.getElementById("history-close"),
    confirm: document.getElementById("history-confirm"),
    confirmText: document.getElementById("history-confirm-text"),
    yes: document.getElementById("history-yes"),
    no: document.getElementById("history-no"),
  };

  let state = null; // null when History mode is closed
  // { events, min, cursor, canvases: Map "cx:cy" -> canvas, hidden: Set "cx:cy", late, busy }

  const key = (cx, cy) => cx + ":" + cy;
  const floorDiv = (a, b) => Math.floor(a / b);

  async function open() {
    toggle.disabled = true;
    try {
      const res = await fetch("/api/events?limit=2000", { cache: "no-store" });
      if (res.status === 401) return sessionExpired();
      if (!res.ok) throw new Error(`HTTP ${res.status}`);
      const body = await res.json();
      const events = body.events || [];
      const min = firstUsable(events);
      if (events.length - min < 2) {
        app.toast(events.length ? "Nothing to go back to yet" : "No history yet");
        return;
      }
      start(events, min, body.more);
    } catch (err) {
      app.toast("Could not load history: " + err.message);
    } finally {
      toggle.disabled = false;
    }
  }

  function start(events, min, more) {
    // frozen copy of every loaded chunk; scrubbing repaints these, the live canvases stay untouched
    const size = app.chunkSize;
    const canvases = new Map();
    for (const ch of app.chunks.values()) {
      if (!ch.loaded) continue;
      const c = document.createElement("canvas");
      c.width = c.height = size;
      c.getContext("2d").drawImage(ch.canvas, 0, 0);
      canvases.set(key(ch.cx, ch.cy), c);
    }
    const hidden = new Set();
    const ops = {
      setPixel(x, y, color) {
        const cx = floorDiv(x, size), cy = floorDiv(y, size);
        const c = canvases.get(key(cx, cy));
        if (!c) return;
        const g = c.getContext("2d");
        g.fillStyle = color;
        g.fillRect(x - cx * size, y - cy * size, 1, 1);
      },
      setChunkVisible(cx, cy, visible) {
        if (visible) hidden.delete(key(cx, cy)); else hidden.add(key(cx, cy));
      },
    };

    state = { events, min, more, cursor: createCursor(events, min, ops), canvases, hidden, late: 0, busy: false };
    app.setPreview({
      visible: (ch) => !hidden.has(key(ch.cx, ch.cy)),
      canvasFor: (ch) => canvases.get(key(ch.cx, ch.cy)),
    });

    els.slider.min = String(min);
    els.slider.max = String(events.length - 1);
    els.slider.value = els.slider.max;
    toggle.setAttribute("aria-expanded", "true");
    bar.hidden = false;
    showConfirm(false);
    update();
  }

  function close() {
    if (!state) return;
    state = null;
    app.setPreview(null);
    bar.hidden = true;
    toggle.setAttribute("aria-expanded", "false");
  }

  function seek(target) {
    if (!state || state.busy) return;
    state.cursor.seek(target);
    showConfirm(false);
    update();
    app.redraw();
  }

  function timeOf(e) {
    const ms = Number(String(e.id).split("-")[0]); // stream ids start with Redis' clock in ms
    return isFinite(ms) ? new Date(ms).toLocaleTimeString() : "";
  }

  function undoneCount() {
    return state.events.length - 1 - state.cursor.position;
  }

  function update() {
    const pos = state.cursor.position, n = undoneCount();
    els.slider.value = String(pos);
    els.when.textContent = n === 0
      ? "Now (latest)"
      : `${timeOf(state.events[pos])} · ${n} change${n === 1 ? "" : "s"} undone`;
    els.back.disabled = pos <= state.min;
    els.fwd.disabled = n === 0;
    els.restore.disabled = n === 0 || state.busy;

    const notes = [];
    if (state.min > 0) notes.push("History before the last rollback can't be restored.");
    else if (state.more) notes.push("Showing the most recent 2000 changes; older ones aren't loaded.");
    if (state.late > 0) notes.push(`${state.late} new change${state.late === 1 ? "" : "s"} since you opened this (not shown).`);
    els.note.textContent = notes.join(" ");
  }

  function showConfirm(on) {
    els.confirm.hidden = !on;
    els.restore.hidden = on;
    if (on) {
      const n = undoneCount();
      els.confirmText.textContent = `Undo ${n} change${n === 1 ? "" : "s"} for everyone? This can't be undone.`;
    }
  }

  async function restore() {
    const target = state.events[state.cursor.position];
    state.busy = true;
    els.yes.disabled = els.no.disabled = true;
    try {
      const res = await fetch("/api/rollback", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ target_id: target.id }),
      });
      if (res.status === 401) return sessionExpired();
      if (!res.ok) {
        const body = await res.json().catch(() => ({}));
        app.toast(body.error || `Rollback failed (HTTP ${res.status})`);
        return;
      }
      close();
      app.toast("Canvas restored");
      app.reload(); // the server also broadcasts a rollback message; reloading twice is harmless
    } catch (err) {
      app.toast("Rollback failed: " + err.message);
    } finally {
      els.yes.disabled = els.no.disabled = false; // also after a successful restore, when History has closed
      if (state) { state.busy = false; showConfirm(false); update(); }
    }
  }

  // Only the admin gets the History button. This just decides what to show; the server enforces it.
  async function refreshAdmin() {
    let me = { configured: false, admin: false };
    try {
      const res = await fetch("/api/me", { cache: "no-store" });
      if (res.ok) me = await res.json();
    } catch (err) { /* offline: keep everything hidden */ }
    toggle.hidden = !me.admin;
    adminLogout.hidden = !me.admin;
    adminLink.hidden = me.admin || !me.configured;
    if (!me.admin) close();
  }

  function sessionExpired() {
    close();
    refreshAdmin();
    app.toast("Admin session expired. Log in again at /admin");
  }

  adminLogout.addEventListener("click", async () => {
    await fetch("/api/logout", { method: "POST" }).catch(() => {});
    refreshAdmin();
  });

  toggle.addEventListener("click", () => (state ? close() : open()));
  els.close.addEventListener("click", close);
  els.slider.addEventListener("input", () => seek(Number(els.slider.value)));
  els.back.addEventListener("click", () => seek(state.cursor.position - 1));
  els.fwd.addEventListener("click", () => seek(state.cursor.position + 1));
  els.restore.addEventListener("click", () => showConfirm(true));
  els.no.addEventListener("click", () => showConfirm(false));
  els.yes.addEventListener("click", restore);

  addEventListener("keydown", (e) => {
    if (!state) return;
    if (e.key === "Escape") close();
    // a focused slider already handles the arrow keys itself
    else if (e.target !== els.slider && e.key === "ArrowLeft") seek(state.cursor.position - 1);
    else if (e.target !== els.slider && e.key === "ArrowRight") seek(state.cursor.position + 1);
  });

  // live changes keep arriving while you look at the past; they aren't drawn, but we count them
  app.onLiveChange = () => { if (state) { state.late++; update(); } };
  // somebody (maybe you) rolled the canvas back: the history you were looking at is out of date
  app.onRollback = close;

  refreshAdmin();
})();
