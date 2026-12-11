// browser client: draws the chunked canvas, sends pixels over WebSocket, and
// applies broadcasts with the same ordering rule as the server (Supersedes in conflict.go)

// 10 common colors; the last swatch picks any other. Lowercase like the server's logged colors
const PALETTE = [
  "#000000", "#ffffff", "#888888", "#e50000", "#ff8c00",
  "#ffd800", "#02be01", "#0083c7", "#820080", "#ff69b4",
];

const GRID_MIN_SCALE = 6; // below this many screen px per pixel the grid would be a gray blur

const board = document.getElementById("board");
const ctx = board.getContext("2d");
const statusEl = document.getElementById("status");
const coordsEl = document.getElementById("coords");
const paletteEl = document.getElementById("palette");
const customEl = document.getElementById("custom");
const toastEl = document.getElementById("toast");

let CHUNK = 0;             // pixels per chunk side, ChunkSize in chunk.go, read from /api/config
let chunks = new Map();    // "cx:cy" -> chunk, replaced on every full reload
const stamps = new Map();  // "x,y" -> ordering stamp of the pixel event shown there
const view = { x: 0, y: 0, scale: 8 }; // world point at screen center, screen px per pixel
let color = PALETTE[0];
let ws = null;
let retries = 0;
let hover = null; // pixel under the mouse
let dirty = true; // redraw on the next frame
let preview = null; // History mode (timeline.js): { visible(ch), canvasFor(ch) }; null = show the live canvas

const chunkKey = (cx, cy) => cx + ":" + cy;
const floorDiv = (a, b) => Math.floor(a / b);

// ---- ordering

// same rule as Supersedes in conflict.go: does event a replace stamp b on the same pixel?
function supersedes(a, b) {
  if (!b) return true;
  const as = a.seq || 0, bs = b.seq || 0;
  if (as || bs) return as > bs;                              // sequencer
  if (a.lamport !== b.lamport) return a.lamport > b.lamport; // lww
  return a.server_id > b.server_id;
}

// ---- chunks

function makeChunk(cx, cy) {
  const c = document.createElement("canvas"); // offscreen, one canvas pixel per pixel
  c.width = c.height = CHUNK;
  return { cx, cy, canvas: c, ctx: c.getContext("2d"), loaded: false, baseSeq: 0, pending: [] };
}

async function loadChunk(ch) {
  const res = await fetch(`/api/chunk/${ch.cx}/${ch.cy}`);
  if (!res.ok) throw new Error(`chunk ${ch.cx},${ch.cy}: HTTP ${res.status}`);
  const rgb = new Uint8Array(await res.arrayBuffer());

  const img = ch.ctx.createImageData(CHUNK, CHUNK); // RGBA
  for (let i = 0, j = 0; i < rgb.length; i += 3, j += 4) {
    img.data[j] = rgb[i];
    img.data[j + 1] = rgb[i + 1];
    img.data[j + 2] = rgb[i + 2];
    img.data[j + 3] = 255;
  }
  ch.ctx.putImageData(img, 0, 0);

  // events with seq <= this are already in the bytes
  ch.baseSeq = Number(res.headers.get("X-Canvas-Seq") || 0);
  ch.loaded = true;
  const queued = ch.pending;
  ch.pending = [];
  queued.forEach(applyPixel);
  dirty = true;
}

// reload everything: after (re)connecting we may have missed events, and after a rollback
// the whole canvas changed. Events that arrive meanwhile queue on the new chunks.
async function reloadAll() {
  const res = await fetch("/api/chunks");
  if (!res.ok) throw new Error(`chunk list: HTTP ${res.status}`);
  const list = await res.json();

  const next = new Map();
  for (const { cx, cy } of list) next.set(chunkKey(cx, cy), makeChunk(cx, cy));
  chunks = next;
  stamps.clear(); // the fresh bytes are the new baseline
  dirty = true;
  await Promise.all([...next.values()].map(loadChunk));
}

function reload() {
  reloadAll().catch((err) => toast("Could not load canvas: " + err.message));
}

function addChunk(cx, cy) {
  const k = chunkKey(cx, cy);
  if (chunks.has(k)) return;
  const ch = makeChunk(cx, cy);
  chunks.set(k, ch);
  loadChunk(ch).catch((err) => toast(err.message));
}

function applyPixel(ev) {
  const ch = chunks.get(chunkKey(floorDiv(ev.x, CHUNK), floorDiv(ev.y, CHUNK)));
  if (!ch) return;                                 // unknown chunk: its load will include this pixel
  if (!ch.loaded) { ch.pending.push(ev); return; } // apply once the bytes are in
  if (ev.seq && ev.seq <= ch.baseSeq) return;     // already in the bytes

  const k = ev.x + "," + ev.y;
  if (!supersedes(ev, stamps.get(k))) return;      // an older write arrived late
  stamps.set(k, { seq: ev.seq || 0, lamport: ev.lamport || 0, server_id: ev.server_id || "" });

  ch.ctx.fillStyle = ev.color;
  ch.ctx.fillRect(ev.x - ch.cx * CHUNK, ev.y - ch.cy * CHUNK, 1, 1);
  dirty = true;
}

// what clicking pixel (x, y) does: "draw" in an open chunk, "open" in a closed chunk next to
// one (like AdjacentPolicy in policy.go), otherwise nothing
function areaAt(x, y) {
  const cx = floorDiv(x, CHUNK), cy = floorDiv(y, CHUNK);
  if (chunks.has(chunkKey(cx, cy))) return "draw";
  for (const [dx, dy] of [[1, 0], [-1, 0], [0, 1], [0, -1]]) {
    if (chunks.has(chunkKey(cx + dx, cy + dy))) return "open";
  }
  return null;
}

// ---- server

function connect() {
  setStatus("connecting");
  const proto = location.protocol === "https:" ? "wss" : "ws";
  ws = new WebSocket(`${proto}://${location.host}/ws`);

  ws.onopen = () => {
    retries = 0;
    setStatus("online");
    reload();
  };
  ws.onmessage = (e) => handle(JSON.parse(e.data));
  ws.onclose = () => {
    setStatus("offline");
    const delay = Math.min(1000 * 2 ** retries++, 10000); // 1s, 2s, 4s ... up to 10s
    setTimeout(connect, delay);
  };
}

function handle(msg) {
  switch (msg.type) {
    case "pixel":
      applyPixel(msg);
      if (PixelApp.onLiveChange) PixelApp.onLiveChange();
      break;
    case "batch": // BROADCAST_BATCH_MS > 0: the same messages, in order
      msg.events.forEach(handle);
      break;
    case "chunk_added":
      addChunk(msg.cx, msg.cy);
      if (PixelApp.onLiveChange) PixelApp.onLiveChange();
      break;
    case "rollback":
      if (PixelApp.onRollback) PixelApp.onRollback(); // leave History mode first, the canvas is about to change
      toast("The canvas was rolled back");
      reload();
      break;
    case "error":
      toast(msg.message);
      break;
  }
}

function placePixel(x, y) {
  if (!ws || ws.readyState !== WebSocket.OPEN) {
    toast("Not connected");
    return;
  }
  // shown when the server's broadcast comes back, so every client draws the same order
  ws.send(JSON.stringify({ type: "pixel", x, y, color }));
}

async function openChunk(cx, cy) {
  const res = await fetch("/api/chunks", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ cx, cy }),
  });
  if (res.status === 201 || res.status === 409) return; // the chunk_added broadcast brings it in
  const body = await res.json().catch(() => ({}));
  toast(body.error || `Could not open this area (HTTP ${res.status})`);
}

// ---- drawing

function toWorld(sx, sy) {
  return {
    x: view.x + (sx - innerWidth / 2) / view.scale,
    y: view.y + (sy - innerHeight / 2) / view.scale,
  };
}

function toScreen(wx, wy) {
  return {
    x: (wx - view.x) * view.scale + innerWidth / 2,
    y: (wy - view.y) * view.scale + innerHeight / 2,
  };
}

function draw() {
  requestAnimationFrame(draw);
  if (!dirty || !CHUNK) return;
  dirty = false;

  const w = innerWidth, h = innerHeight;
  const size = CHUNK * view.scale;
  ctx.clearRect(0, 0, w, h);
  ctx.imageSmoothingEnabled = false; // keep pixels sharp when scaled up

  const shown = []; // [chunk, top-left on screen] for chunks on screen
  for (const ch of chunks.values()) {
    if (preview && !preview.visible(ch)) continue; // History mode: this chunk wasn't open yet at the chosen moment
    const p = toScreen(ch.cx * CHUNK, ch.cy * CHUNK);
    if (p.x < w && p.y < h && p.x + size > 0 && p.y + size > 0) shown.push([ch, p]);
  }

  // white paper with a soft shadow first, then the pixels on top,
  // so one chunk's shadow never falls on its neighbor's pixels
  ctx.save();
  ctx.shadowColor = "rgba(0, 0, 0, 0.18)";
  ctx.shadowBlur = 16;
  ctx.shadowOffsetY = 2;
  ctx.fillStyle = "#ffffff";
  for (const [, p] of shown) ctx.fillRect(p.x, p.y, size, size);
  ctx.restore();
  for (const [ch, p] of shown) {
    if (ch.loaded) ctx.drawImage((preview && preview.canvasFor(ch)) || ch.canvas, p.x, p.y, size, size);
  }

  if (view.scale >= GRID_MIN_SCALE) drawGrid(w, h, size, shown);
  if (hover && !preview) drawHover(size);
}

// thin lines between pixels of open chunks, fading in as you zoom so they never hide the drawing
function drawGrid(w, h, size, shown) {
  const alpha = Math.min(1, (view.scale - GRID_MIN_SCALE + 2) / 10) * 0.18;
  ctx.beginPath();
  for (const [, p] of shown) {
    const top = Math.max(0, p.y), bottom = Math.min(h, p.y + size);
    const left = Math.max(0, p.x), right = Math.min(w, p.x + size);
    for (let i = 0; i <= CHUNK; i++) {
      const x = Math.round(p.x + i * view.scale) + 0.5; // +0.5 keeps a 1px line crisp
      if (x >= left && x <= right) { ctx.moveTo(x, top); ctx.lineTo(x, bottom); }
      const y = Math.round(p.y + i * view.scale) + 0.5;
      if (y >= top && y <= bottom) { ctx.moveTo(left, y); ctx.lineTo(right, y); }
    }
  }
  ctx.lineWidth = 1;
  ctx.strokeStyle = `rgba(0, 0, 0, ${alpha})`;
  ctx.stroke();
}

// what is under the mouse: the pixel you would paint, or the area you could open
function drawHover(size) {
  const area = areaAt(hover.x, hover.y);
  if (area === "draw" && view.scale >= 4) {
    const p = toScreen(hover.x, hover.y);
    ctx.lineWidth = 2;
    ctx.strokeStyle = color;
    ctx.strokeRect(p.x, p.y, view.scale, view.scale);
  } else if (area === "open") {
    // only shown on hover, so the edges of the canvas stay clean
    const p = toScreen(floorDiv(hover.x, CHUNK) * CHUNK, floorDiv(hover.y, CHUNK) * CHUNK);
    ctx.fillStyle = "rgba(255, 255, 255, 0.5)";
    ctx.fillRect(p.x, p.y, size, size);
    ctx.setLineDash([6, 6]);
    ctx.lineWidth = 1;
    ctx.strokeStyle = "rgba(0, 0, 0, 0.3)";
    ctx.strokeRect(p.x + 0.5, p.y + 0.5, size - 1, size - 1);
    ctx.setLineDash([]);
    ctx.fillStyle = "rgba(0, 0, 0, 0.35)";
    ctx.font = `${Math.min(40, size / 3)}px system-ui, sans-serif`;
    ctx.textAlign = "center";
    ctx.textBaseline = "middle";
    ctx.fillText("+", p.x + size / 2, p.y + size / 2);
  }
}

function resize() {
  const dpr = window.devicePixelRatio || 1; // sharp on retina screens
  board.width = innerWidth * dpr;
  board.height = innerHeight * dpr;
  ctx.setTransform(dpr, 0, 0, dpr, 0, 0); // draw in CSS pixels
  dirty = true;
}

// ---- input

let drag = null;

board.addEventListener("pointerdown", (e) => {
  drag = { sx: e.clientX, sy: e.clientY, vx: view.x, vy: view.y, moved: false };
  board.setPointerCapture(e.pointerId);
});

board.addEventListener("pointermove", (e) => {
  if (!CHUNK) return;
  const p = toWorld(e.clientX, e.clientY);
  hover = { x: Math.floor(p.x), y: Math.floor(p.y) };
  coordsEl.textContent = `(${hover.x}, ${hover.y})`;
  board.style.cursor = areaAt(hover.x, hover.y) === "open" ? "pointer" : "crosshair";

  if (drag) {
    const dx = e.clientX - drag.sx, dy = e.clientY - drag.sy;
    if (Math.hypot(dx, dy) > 4) drag.moved = true; // a small wobble is still a click
    if (drag.moved) {
      view.x = drag.vx - dx / view.scale;
      view.y = drag.vy - dy / view.scale;
    }
  }
  dirty = true;
});

board.addEventListener("pointerup", (e) => {
  if (drag && !drag.moved) click(e.clientX, e.clientY);
  drag = null;
});

board.addEventListener("pointerleave", () => {
  hover = null;
  coordsEl.textContent = "";
  dirty = true;
});

// zoom around the cursor: the world point under it stays put
board.addEventListener("wheel", (e) => {
  e.preventDefault();
  const before = toWorld(e.clientX, e.clientY);
  view.scale = Math.min(64, Math.max(1, view.scale * Math.exp(-e.deltaY * 0.0015)));
  const after = toWorld(e.clientX, e.clientY);
  view.x += before.x - after.x;
  view.y += before.y - after.y;
  dirty = true;
}, { passive: false });

function click(sx, sy) {
  if (!CHUNK || preview) return; // History mode is view-only
  const p = toWorld(sx, sy);
  const x = Math.floor(p.x), y = Math.floor(p.y);
  const area = areaAt(x, y);
  if (area === "draw") placePixel(x, y);
  else if (area === "open") openChunk(floorDiv(x, CHUNK), floorDiv(y, CHUNK));
}

// ---- UI

function pick(c, fromCustom = false) {
  color = c;
  for (const b of paletteEl.querySelectorAll("button.swatch")) {
    b.classList.toggle("selected", b.dataset.color === c);
  }
  const custom = customEl.parentElement;
  custom.classList.toggle("selected", fromCustom);
  if (fromCustom) custom.style.background = c; // the swatch shows the picked color instead of the rainbow
  dirty = true;
}

for (const c of PALETTE) {
  const b = document.createElement("button");
  b.className = "swatch";
  b.style.background = c;
  b.dataset.color = c;
  b.title = c;
  b.addEventListener("click", () => pick(c));
  paletteEl.insertBefore(b, customEl.parentElement);
}
customEl.addEventListener("input", () => pick(customEl.value, true));

function setStatus(state) {
  statusEl.dataset.state = state;
  statusEl.textContent = state;
}

let toastTimer = 0;
function toast(text) {
  toastEl.textContent = text;
  toastEl.classList.add("show");
  clearTimeout(toastTimer);
  toastTimer = setTimeout(() => toastEl.classList.remove("show"), 3000);
}

// small surface for other scripts (timeline.js) so they don't reach into this file's variables
const PixelApp = {
  get chunks() { return chunks; },
  get chunkSize() { return CHUNK; },
  setPreview(p) { preview = p; dirty = true; },
  redraw() { dirty = true; },
  toast,
  reload,
  onLiveChange: null, // called after a live pixel / chunk_added arrives
  onRollback: null,   // called when any client rolled the canvas back
};

// ---- start

async function start() {
  const res = await fetch("/api/config");
  if (!res.ok) throw new Error(`config: HTTP ${res.status}`);
  CHUNK = (await res.json()).chunk_size;

  view.x = view.y = CHUNK / 2; // chunk 0,0 in the middle, filling most of the screen
  view.scale = Math.min(64, Math.max(2, Math.floor(Math.min(innerWidth, innerHeight) / (CHUNK * 1.5))));
  connect();
}

addEventListener("resize", resize);
resize();
pick(color);
requestAnimationFrame(draw);
start().catch((err) => {
  setStatus("offline");
  toast("Could not start: " + err.message);
});
