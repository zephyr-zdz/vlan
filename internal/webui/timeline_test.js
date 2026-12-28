"use strict";

// Run with node --test internal/webui/timeline_test.js. All inputs are synthetic.
const { test } = require("node:test");
const assert = require("node:assert/strict");
const vm = require("node:vm");
const fs = require("node:fs");
const app = fs.readFileSync(__dirname + "/page/app.js", "utf8");
const timeline = vm.runInNewContext(app.slice(app.indexOf("const timeline ="), app.indexOf("function selection(")) + "timeline");
const now = Date.UTC(2026, 0, 1);
const at = (ms) => new Date(now + ms).toISOString();
const peer = { name: "synthetic-a", key: "fixture-a" };
const status = { key: "fixture-self", peers: [peer] };
const mark = { ...peer, at: now, elapsed: 0 };
const sample = (ms) => ({ time: at(ms), rtt_ns: 32000000, loss: 0.125, extra: "private" });
const row = {
  name: peer.name,
  changes: [{ time: at(-90000), path: "direct" },
    { time: at(-15000), path: "relay", via: "private", reason: "private" }],
  samples: [sample(-30001), sample(-30000), sample(0), sample(1)],
};
const history = { from: at(-600000), to: at(0), peers: [row], rechecks: [{ reason: "private" }] };
const range = timeline.windowFor(mark, 30, 0, history, now);
const expected = {
  version: 1, startUTC: at(-30000), durationMs: 30000, markMs: 30000, initial: "direct",
  changes: [[15000, "relay"]], samples: [[0, 32, 1250], [30000, 32, 1250]],
};

test("one-sided switch and missing measurements survive projection without identifiers", () => {
  const other = { ...row, changes: row.changes.slice(0, 1), samples: [] };
  assert.deepEqual(JSON.parse(JSON.stringify(timeline.clip(row, mark, range))), expected);
  assert.deepEqual(JSON.parse(JSON.stringify(timeline.clip(other, mark, range))),
    { ...expected, changes: [], samples: [] });
  for (const bad of [NaN, Infinity, -1, 1.1, "0", null]) {
    assert.equal(timeline.clip({ ...row, samples: [{ ...sample(0), loss: bad }] }, mark, range), null);
  }
  for (const bad of [{ changes: [{ time: at(0), path: "private" }] }, { samples: [sample(1), sample(0)] },
    { samples: Array(601).fill(sample(0)) }, { samples: [{ ...sample(0), rtt_ns: Infinity }] },
    { samples: [{ ...sample(0), time: "bad" }] }, { changes: [], samples: [] }]) {
    assert.equal(timeline.clip({ ...row, ...bad }, mark, range), null);
  }
});

test("UTC offsets, missing RTT, bounded file and empty intervals", () => {
  const shifted = { time: "2026-01-01T09:00:00.000000000+09:00", rtt_ns: 0, loss: 1 };
  const file = timeline.clip({ changes: [], samples: [shifted] }, mark, range);
  assert.deepEqual(JSON.parse(JSON.stringify(file.samples)), [[30000, null, 10000]]);
  const full = { changes: Array(100).fill(row.changes[1]), samples: Array(600).fill(sample(0)) };
  assert.ok(JSON.stringify(timeline.clip(full, mark, range)).length < 16384);
  full.changes.unshift(row.changes[0]);
  full.samples.unshift({ ...sample(-31000), rtt_ns: 61000000000 });
  assert.equal(timeline.clip(full, mark, range).samples.length, 600);
  full.changes.push(row.changes[1]);
  assert.equal(timeline.clip(full, mark, range), null);
  assert.equal(timeline.clip({ changes: [], samples: [sample(1)] }, mark, range), null);
});

test("inclusive wall and monotonic TTL, clock jumps and explicit bounds", () => {
  assert.ok(timeline.live(mark, peer, now + 600000, 600000));
  for (const [wall, elapsed] of [[600001, 1], [1, 600001], [-1, 1], [1, -1]]) {
    assert.equal(timeline.live(mark, peer, now + wall, elapsed), false);
  }
  // A full selection must still fit after polling and identity confirmation.
  assert.ok(timeline.windowFor(mark, 585, 0, history, now + 15000));
  assert.ok(timeline.windowFor(mark, 0, 585, { ...history, to: at(585000) }, now + 600000));
  assert.equal(timeline.windowFor(mark, 585, 0, history, now + 15001), null);
  for (const [before, after] of [[0, 0], [586, 0], [300, 300], [-1, 2], [10, 1], [NaN, 0], [1.5, 0]]) {
    assert.equal(timeline.windowFor(mark, before, after, history, now), null);
  }
});

test("no matching through expired, missing, ambiguous or replaced history", () => {
  const other = { ...peer, key: "fixture-b" };
  assert.ok(timeline.source(status, history, peer, now));
  assert.ok(!timeline.live(mark, other, now, 0));
  assert.ok(!timeline.live(mark, { ...peer, name: "renamed" }, now, 0));
  assert.ok(!timeline.source({ ...status, peers: [peer, other] }, history, peer, now));
  assert.ok(!timeline.sameRoster(status, { ...status, peers: [other] }));
  assert.ok(!timeline.sameRoster(status, { ...status, peers: [] }));
  assert.ok(!timeline.source({ peers: [peer] }, history, peer, now));
  for (const bad of [null, {}, { ...history, peers: [] }, { ...history, peers: [row, row] },
    { ...history, to: at(1) }, { ...history, to: at(-15001) }]) {
    assert.ok(!timeline.source(status, bad, peer, now));
  }
});

const clients = [["en", "http:"], ["zh-CN", "http:"], ["en", "mygo:"]];
for (const [language, protocol] of clients) test(language + " " + protocol + " local transfer and comparison", async () => {
  const handlers = {}, downloads = [];
  const elements = [];
  const element = (tag) => ({
    tag, dataset: {}, children: [], attrs: {}, addEventListener() {}, focus() {},
    setAttribute(k, v) { this.attrs[k] = v; },
    append(...nodes) { this.children.push(...nodes); elements.push(this); },
    click() { downloads.push(this.download); },
  });
  let blob, focus;
  const context = vm.createContext({
    location: { protocol }, navigator: { language, userAgent: "" }, matchMedia: () => ({}),
    document: { createElementNS: (_, tag) => element(tag), querySelector: (selector) => ({ focus() { focus = selector; } }), createElement: element,
      getElementById: (id) => elements.findLast((e) => e.attrs.id === id) || element(), documentElement: element(),
      addEventListener(type, fn) { (handlers[type] ??= []).push(fn); } },
    window: { addEventListener(type, fn) { handlers[type] = fn; } }, performance: { now: () => 0 }, Date: class extends Date { static now() { return now; } },
    URL: { createObjectURL(b) { blob = b; return "blob:fixture"; }, revokeObjectURL() {} },
    Blob: class { constructor(parts) { this.data = JSON.parse(parts[0]); } },
    setTimeout(fn) { fn(); }, fixture: { status, history, peer },
  });
  // Leave out the normal polling loop. Neither fetch nor storage is available.
  vm.runInContext(app.replace("refresh().then(refreshHistory);", "") +
    `
views.devices = () => clipControls(chosenPeer());
    update = setServer = setNotice = () => {};
    status = fixture.status; history = fixture.history; chosen = fixture.peer.key;`, context);
  const click = (clip) => {
    handlers.click[0]({ target: { dataset: { clip } } });
  };
  const transfer = () => context.document.getElementById("transfer");
  vm.runInContext("show(status, history)", context);
  click("mark");
  assert.equal(vm.runInContext("mark", context), null); // history belongs to an earlier roster
  vm.runInContext("historyRoster = roster; show(status, history)", context);
  click("mark");
  assert.equal(blob, undefined);
  assert.equal(downloads.length, 0);
  assert.equal(focus, "[data-bound=before]");
  assert.ok(!elements.some((e) => e.tag === "textarea"));
  click("reveal");
  assert.ok(transfer().attrs.readonly);
  assert.deepEqual(JSON.parse(transfer().children[0]), expected);
  click("closeText");
  click("paste");
  transfer().value = "<script>bad</script>";
  click("apply");
  assert.ok(vm.runInContext("mark.invalid && !mark.remote", context));
  assert.ok(!elements.some((e) => e.children.includes("<script>bad</script>")));
  click("paste");
  transfer().value = JSON.stringify({ ...expected, changes: [], samples: [[0, 12, 0]], startUTC: at(-28000) });
  click("apply");
  assert.ok(vm.runInContext("mark.remote && !mark.invalid", context));
  handlers.input[0]({ target: { dataset: { bound: "shift" }, valueAsNumber: -2 } });
  const graph = elements.findLast((e) => e.attrs.class === "compare");
  const labels = JSON.stringify(graph);
  assert.match(labels, /RTT 12 ms/);
  assert.match(labels, /RTT 32 ms/);
  assert.match(labels, /12.5%/);
  assert.match(labels, /"class":"relay"/);
  assert.doesNotMatch(labels, /private|synthetic-a|fixture-a/);
  assert.ok(elements.some((e) => e.attrs.class === "peer-tick" && e.attrs.d === "M0 32.5v-4"));
  click("clearRemote");
  assert.ok(vm.runInContext("mark && !mark.remote", context));
  handlers.keydown[0]({ key: "ArrowDown", target: { dataset: { bound: "before" } } });
  if (protocol === "mygo:") {
    click("download");
    assert.ok(!elements.some((e) => e.attrs.type === "file"));
    assert.equal(blob, undefined);
    return;
  }
  const load = (size, text) => handlers.change[0]({ target: { dataset: { import: "timeline" }, files: [{ size, text }] } });
  let read = false;
  await load(32769, () => { read = true; });
  assert.equal(read, false);
  await load(300, async () => JSON.stringify(expected));
  assert.ok(vm.runInContext("mark.remote", context));
  vm.runInContext("choose('')", context);
  assert.equal(vm.runInContext("mark", context), null);
  vm.runInContext("choose(fixture.peer.key)", context);
  click("mark");
  let finish;
  const pending = load(300, () => new Promise((resolve) => { finish = resolve; }));
  await load(300, () => { read = true; });
  assert.equal(read, false);
  click("clearMark");
  click("mark");
  finish(JSON.stringify(expected));
  await pending;
  assert.ok(!vm.runInContext("mark.remote", context));
  const before = (valueAsNumber) => handlers.input[0]({ target: { dataset: { bound: "before" }, valueAsNumber } });
  before(601);
  click("download");
  assert.equal(blob, undefined);
  before(30);
  click("download");
  assert.deepEqual(blob.data, expected);
  click("clearMark");
  assert.equal(focus, "[data-clip=mark]");
  click("mark");
  vm.runInContext("mark.at -= 600001; render()", context);
  assert.equal(vm.runInContext("mark", context), null);
  click("mark");
  vm.runInContext("show({ ...status, peers: [] }, history)", context);
  click("download");
  assert.equal(vm.runInContext("mark === null && confirmedHistory === null && history === fixture.history", context), true);
  // Simulate a failed poll with an active bookmark, then check the retry.
  vm.runInContext("status = fixture.status; chosen = fixture.peer.key; historyRoster = roster; show(status, history)", context);
  click("mark");
  assert.ok(vm.runInContext("mark", context));
  let retry;
  context.fetch = async () => { throw new Error("fixture offline"); };
  context.setTimeout = (fn) => { retry = fn; };
  await vm.runInContext("refreshHistory()", context);
  assert.equal(retry, vm.runInContext("refreshHistory", context));
  assert.equal(vm.runInContext("chart(chosenPeer(), 88, true)", context), "");
  assert.equal(vm.runInContext("selection(chosenPeer())", context), null);
  handlers.pagehide();
  assert.equal(vm.runInContext("history", context), null);
  click("download");
  assert.deepEqual(downloads, ["vlan-timeline.json"]);
});

test("accept only compact v1, bounded before parsing and after decoding", () => {
  const valid = JSON.stringify(expected);
  assert.equal(JSON.stringify(timeline.parse(valid)), valid);
  const invalid = [
    "", "{}", "null", valid.slice(1), valid.replace("{", '{"version":1,'),
    valid.replace("1250", "1e999"), valid.replace("1250", "1250.00000000000001"),
    " ".repeat(timeline.maxBytes) + valid, '{"samples":' + "[".repeat(9000) + "]".repeat(9000) + "}",
    ...[{ version: 2 }, { version: "1" }, { name: "private" }, { metadata: {} }, { initial: "<img>" },
      { startUTC: "2026-02-30T00:00:00.000Z" }, { startUTC: 42 }, { durationMs: -1 },
      { durationMs: 586000 }, { durationMs: 0 }, { durationMs: 1001 }, { markMs: 31000 }, { markMs: -1 },
      { changes: [[0, "relay", "private"]] }, { changes: [[0, "javascript:bad"]] },
      { changes: Array(101).fill([0, "none"]) }, { samples: Array(601).fill([1, 1, 1]) },
      { samples: [[30001, 1, 1]] }, { samples: [[0, -1, 0]] }, { samples: [[0, 60001, 0]] },
      { samples: [[1, 1, 0], [0, 1, 0]] }, { samples: [[0, true, 0]] }, { samples: [[0, 1, 10001]] },
      { samples: [[0, null, -1]] }, { samples: [[0, 0, "0"]] }, { changes: null },
    ].map((bad) => JSON.stringify({ ...expected, ...bad })),
  ];
  for (const value of invalid) assert.equal(timeline.parse(value), null, value.slice(0, 80));
});

// Synthetic one-way loss forces only A onto a relay. B's clock leads by
// two seconds. Neither the missing observations nor a second switch exist.
test("asymmetric outage through both real v1 projections and manual alignment", () => {
  const trace = (side) => {
    const skew = side ? 2000 : 0;
    const start = now - 30000 + skew;
    const changes = [{ time: at(skew - 31000), path: "direct" }];
    const samples = [];
    for (let t = 0; t <= 30000; t += 5000) {
      const time = at(skew + t - 30000);
      if (!side && t === 10000) changes.push({ time, path: "relay", via: "private" });
      if (!side && t === 25000) changes.push({ time, path: "direct" });
      if (side && t >= 10000 && t <= 20000) continue;
      samples.push({ time, rtt_ns: side ? 12000000 : 42000000, loss: !side && t === 10000 ? 0.5 : 0 });
    }
    const file = timeline.clip({ changes, samples }, { at: start + 15000 }, { start, end: start + 30000 });
    return timeline.parse(JSON.stringify(file));
  };
  const a = trace(0), b = trace(1);
  assert.equal(timeline.compare(a, b, 0).sides[1].start, now - 28000);
  const { rows, sides } = timeline.compare(a, b, -2);
  assert.equal(sides[0].start, sides[1].start);
  const events = rows.filter((r) => r.path);
  assert.equal(JSON.stringify(events.map((r) => [r.side, r.time - now, r.path])),
    '[[0,-20000,"relay"],[0,-5000,"direct"]]');
  assert.equal(rows.filter((r) => r.side && r.time === now - 20000).length, 0);
  assert.equal(rows.find((r) => r.loss).loss, 5000);
  assert.equal(rows.find((r) => r.side && r.rtt).rtt, 12);
  assert.equal(timeline.compare(a, b, 300).overlap, false);
  for (const shift of [-301, 301, 0.1, NaN, "0"]) assert.equal(timeline.compare(a, b, shift), null);
});
