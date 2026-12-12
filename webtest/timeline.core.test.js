// History slider logic (web/timeline.js core). Run: node webtest/timeline.core.test.js
const test = require("node:test");
const assert = require("node:assert/strict");
const { firstUsable, createCursor } = require("../web/timeline.js");

const px = (id, x, color, prev) => ({ id, type: "pixel", x, y: 0, color, prev_color: prev });

// records what the preview would show
function preview() {
  const pixels = new Map(), hidden = new Set();
  return {
    pixels, hidden,
    ops: {
      setPixel: (x, y, color) => pixels.set(`${x},${y}`, color),
      setChunkVisible: (cx, cy, visible) => (visible ? hidden.delete(`${cx},${cy}`) : hidden.add(`${cx},${cy}`)),
    },
  };
}

test("firstUsable starts at the latest rollback marker", () => {
  assert.equal(firstUsable([]), 0);
  assert.equal(firstUsable([px("1", 0, "#111111", "#000000")]), 0);
  const events = [px("1", 0, "#a", "#0"), { id: "2", type: "rollback" }, px("3", 0, "#b", "#0"),
    { id: "4", type: "rollback" }, px("5", 0, "#c", "#0")];
  assert.equal(firstUsable(events), 3);
});

test("cursor starts at now and undoes newest first", () => {
  const events = [px("1", 0, "#111111", "#000000"), px("2", 0, "#222222", "#111111"), px("3", 1, "#333333", "#000000")];
  const p = preview();
  const cur = createCursor(events, 0, p.ops);
  assert.equal(cur.position, 2);

  assert.equal(cur.seek(0), 0);
  // after event 1 only: pixel 0 is #111111, pixel 1 is back to its old colour
  assert.equal(p.pixels.get("0,0"), "#111111");
  assert.equal(p.pixels.get("1,0"), "#000000");

  assert.equal(cur.seek(2), 2);
  assert.equal(p.pixels.get("0,0"), "#222222");
  assert.equal(p.pixels.get("1,0"), "#333333");
});

test("seek clamps to [min, latest] and rounds", () => {
  const events = [{ id: "1", type: "rollback" }, px("2", 0, "#a", "#0"), px("3", 0, "#b", "#a")];
  const cur = createCursor(events, firstUsable(events), preview().ops);
  assert.equal(cur.seek(-5), 0);
  assert.equal(cur.seek(99), 2);
  assert.equal(cur.seek(1.4), 1);
});

test("chunk_added hides the chunk when undone and shows it again when redone", () => {
  const events = [px("1", 0, "#a", "#0"), { id: "2", type: "chunk_added", cx: 1, cy: 0 }];
  const p = preview();
  const cur = createCursor(events, 0, p.ops);
  cur.seek(0);
  assert.ok(p.hidden.has("1,0"));
  cur.seek(1);
  assert.ok(!p.hidden.has("1,0"));
});
