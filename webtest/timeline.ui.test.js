// History button gating (web/timeline.js UI) against a fake DOM. Run: node webtest/timeline.ui.test.js
const test = require("node:test");
const assert = require("node:assert/strict");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");

const source = fs.readFileSync(path.join(__dirname, "../web/timeline.js"), "utf8");

function element() {
  const listeners = {};
  return {
    hidden: false, disabled: false, value: "", textContent: "", attrs: {},
    setAttribute(k, v) { this.attrs[k] = v; },
    addEventListener(type, fn) { listeners[type] = fn; },
    click() { return listeners.click && listeners.click(); },
  };
}

// loads timeline.js with /api/me answering `me` (or failing when me is an Error)
async function load(me, routes = {}) {
  const els = {};
  const toasts = [];
  const fetchCalls = [];
  const respond = (status, body) => ({ ok: status < 400, status, json: async () => body });
  const context = {
    document: { getElementById: (id) => (els[id] ||= element()), createElement: () => element() },
    PixelApp: { toast: (m) => toasts.push(m), chunks: new Map(), setPreview() {}, redraw() {}, reload() {} },
    addEventListener() {},
    fetch: async (url, opts) => {
      fetchCalls.push(url);
      if (url === "/api/me") {
        if (me instanceof Error) throw me;
        return respond(200, me);
      }
      if (routes[url]) return routes[url]();
      return respond(404, {});
    },
  };
  vm.runInNewContext(source, context);
  await new Promise((r) => setImmediate(r)); // let refreshAdmin finish
  return { els, toasts, fetchCalls, respond };
}

test("admin sees History and Log out, not the login link", async () => {
  const { els } = await load({ configured: true, admin: true });
  assert.equal(els["history-toggle"].hidden, false);
  assert.equal(els["admin-logout"].hidden, false);
  assert.equal(els["admin-link"].hidden, true);
});

test("visitor sees only the login link when admin is configured", async () => {
  const { els } = await load({ configured: true, admin: false });
  assert.equal(els["history-toggle"].hidden, true);
  assert.equal(els["admin-logout"].hidden, true);
  assert.equal(els["admin-link"].hidden, false);
});

test("nothing admin-related shows when admin is off or /api/me fails", async () => {
  for (const me of [{ configured: false, admin: false }, new Error("offline")]) {
    const { els } = await load(me);
    assert.equal(els["history-toggle"].hidden, true);
    assert.equal(els["admin-logout"].hidden, true);
    assert.equal(els["admin-link"].hidden, true);
  }
});

test("an expired session says to log in again and rechecks /api/me", async () => {
  const routes = { "/api/events?limit=2000": () => ({ ok: false, status: 401, json: async () => ({}) }) };
  const { els, toasts, fetchCalls } = await load({ configured: true, admin: true }, routes);
  els["history-toggle"].click();
  await new Promise((r) => setImmediate(r));
  assert.ok(toasts.some((t) => t.includes("session expired")), toasts.join("; "));
  assert.equal(fetchCalls.filter((u) => u === "/api/me").length, 2);
  assert.equal(els["history-toggle"].disabled, false);
});
