"use strict";

const windows = navigator.userAgent.includes("Windows");
const mac = navigator.userAgent.includes("Mac OS");
const text = navigator.language.startsWith("zh") ? {
  lang: "zh-CN",
  reveal: "显示可复制文本", paste: "粘贴对端文本", apply: "导入文本", closeText: "关闭文本框",
  importFile: "选择对端 JSON 文件", clearRemote: "清除对端", invalid: "无法导入。请使用未修改的 v1 JSON（最多 32 KiB）。",
  transfer: "仅在本页处理。手动选择、复制或粘贴。时间和网络质量仍可能暴露活动规律。清除标记也会清除对端数据。",
  sides: ["本地", "对端"], offset: "对端偏移（秒，−300 至 +300）", badOffset: "请输入范围内的整数。",
  uncertainty: "时钟可能有偏差。正值将对端移到更晚，原始 UTC 区间不变。明细秒数相对本地标记。", disjoint: "调整后区间不重叠。",
  guide: "两条路径从上至下为本地、对端。实线直连，虚线转发，点线断开，竖线标记。测量点为本地横线、对端竖线，空白表示缺测。",
  initialPath: "起始路径", switchPath: "路径变化", bookmark: "标记", earlier: "上一页", later: "下一页",
  clip: "标记与比较", mark: "立即标记", clearMark: "清除标记", download: "下载匿名 JSON",
  before: "标记前（秒）", after: "标记后（秒）", marked: "标记时间", unavailable: "暂无可用的近期历史。",
  limits: "前后合计 1 至 585 秒。请缩短范围或等待历史更新。",
  privacy: "只保留本页当前设备的一个标记，最多 10 分钟。设备列表变化或切换设备会清除。仅手动分享所选时段的 UTC 起点、标记、路径类型、往返延迟和丢包，无设备名。时钟可能有偏差，缺测不补值。",
  rechecks: "路径复查",
  recheckReasons: { route: "默认路由变更", link: "网络连接变更", wake: "设备唤醒或长时间暂停" },
  unknownRecheck: "原因未知",
  views: { devices: "设备", lines: "线路", table: "表格" }, viewsLabel: "视图", find: "搜索设备或 IP", noMatch: "没有匹配的设备。", back: "‹ 所有设备",
  columns: { name: "设备", ip: "虚拟 IP", path: "连接", latency: "延迟", loss: "丢包", recent: "最近 10 分钟", endpoint: "对端地址", version: "版本" },
  thisDevice: "这台设备", attention: "需要留意", reachable: "可以访问", offline: "未连通",
  route: "流量路径", systemRoute: "系统路由", physical: (s) => `经 ${s.bypass}，绕过 ${s.proxy}（公网 IP 可见）`,
  networking: "网络", relayed: "经过转发", devices: "所有设备", details: "详细信息", changes: "变化", hostname: "主机名", public: "公网地址",
  legend: "实心是直连，空心是转发，点线是断开，缺口是丢包。",
  open: (name) => `打开 ${name}`, files: "打开文件", copyShare: "复制共享路径", screen: "共享屏幕", copySSH: "复制 SSH 命令", copyAddress: "复制地址", copyService: (name) => `复制 ${name} 的地址`, copyIP: "复制虚拟 IP",
  direct: "直连", lan: "局域网", nat: "在 NAT 后面", opened: (port) => `路由器已开放端口 ${port}`, region: "地区", version: "版本", old: "早于 v0.7.0", via: (name) => `经 ${name} 转发`, viaServer: "经服务器转发", none: "未连通",
  ago: (m) => m < 1 ? "不到 1 分钟前" : `${m} 分钟前`, now: "现在",
  steady: "最近 10 分钟没有变化。", gone: "10 分钟前就已经断开。", met: (ago) => `${ago}发现这台设备，还没有连上。`, found: (ago) => `${ago}连上。`,
  lost: (ago, reason) => `${ago}断开：${reason}。`, moved: (ago, reason) => `${ago}改道：${reason}。`,
  connected: "已连接服务器", disconnected: "服务器未连接", stopped: "节点未运行", unreadable: "读不到状态", exited: "界面已退出",
  serverOffline: "连不上服务器。已有的连接不受影响，新的连接在它恢复之前可能连不上。",
  remembered: (time) => `设备的名字和地址是 ${time} 的。`,
  waiting: "等待加入",
  join: "这台设备还没有加入虚拟局域网。如果是新设备，请在 VPS 上运行（名字可以改）：",
  joinElse: "如果早就加入了，说明服务器没有运行，或者它的 UDP 端口被挡住了。",
  empty: "本机启动后还没有其他设备上线。",
  network: "虚拟网段", interface: "虚拟网卡", noInterface: "无（只转发）", userspace: "无（用 vlan nc 连接）", observed: "公网地址", key: "本机公钥",
  copy: "复制", copied: (value) => `已复制 ${value}`, copyFailed: "复制失败", copyTitle: (value) => `点击复制 ${value}`,
  problems: {
    "no-access": "正在运行的节点属于另一个用户。请用安装它的用户打开这个界面。",
    "stopped": "节点已经安装，但没有运行。先看日志找原因，再重新启动：",
    "server-only": "这台机器运行的是服务器，没有节点。",
    "not-installed": "这台电脑上没有节点。设置方法见：",
    "unknown": "读不到节点的状态：",
  },
  update: (service, frontEnd) => `后台服务是 ${service}，比这个界面（${frontEnd}）旧。在${windows ? "管理员" : ""}终端运行这条命令来更新，连接会中断片刻：`,
  closed: "界面程序已退出，请重新运行 vlan-ui。",
  services: "服务", self: (name) => `${name}（本机）`, exportHistory: "导出连接记录（隐去设备名）",
  names: {
    "disabled": (p) => `本机未启用主机名管理，请用 ${p.ip}。`,
    "pending": (p) => `主机名尚未确认，请用 ${p.ip}。`,
    "failed": (p) => `hosts 文件更新失败，请用 ${p.ip}。`,
    "invalid": (p) => `“${p.name}”不能当作主机名使用，请用 ${p.ip}。`,
    "duplicate": (p) => `有另一台设备的名字和“${p.name}”只差大小写，请用 ${p.ip} 访问这台。`,
    "in-use": (p) => `hosts 文件里已经有 ${p.name.toLowerCase()}.vlan 的其他记录，请用 ${p.ip} 访问“${p.name}”。`,
    "short-used": (p) => `短名 ${p.name.toLowerCase()} 在本机另有含义，请用 ${p.name.toLowerCase()}.vlan 或 ${p.ip}。`,
  },
  reasons: {
    "new": () => "发现设备", "found": () => "已连上", "silent": () => "原来的路径没有响应",
    "loss": (c) => `直连丢包 ${percent(c.loss_before)}`, "latency": (c) => `直连延迟 ${milliseconds(c.rtt_before_ns)}`,
    "direct": () => "直连已恢复", "better": () => "换到更好的中继", "relay-gone": () => "中继已离开网络",
  },
} : {
  lang: "en",
  reveal: "Show text to copy", paste: "Paste peer text", apply: "Import text", closeText: "Close text",
  importFile: "Choose peer JSON file", clearRemote: "Clear peer data", invalid: "Cannot import. Use unmodified v1 JSON up to 32 KiB.",
  transfer: "Local only. Select, copy or paste manually. Times and quality may reveal activity. Clearing the mark also clears peer data.",
  sides: ["Local", "Peer"], offset: "Peer shift (seconds, −300 to +300)", badOffset: "Enter a whole number within the limits.",
  uncertainty: "Clocks may differ. Positive shifts move the peer later. Original UTC windows stay unchanged. Seconds below are relative to the local mark.",
  disjoint: "Adjusted windows do not overlap.",
  guide: "Paths from top to bottom: local, peer. Solid direct, dashed relay, dotted unreachable, vertical mark. Measurements: horizontal local ticks, vertical peer ticks. Blanks mean no data.",
  initialPath: "Initial path", switchPath: "Path change", bookmark: "Mark", earlier: "Previous", later: "Next",
  clip: "Mark and compare", mark: "Mark now", clearMark: "Clear mark", download: "Download anonymous JSON",
  before: "Seconds before", after: "Seconds after", marked: "Marked at", unavailable: "No recent history available.",
  limits: "Choose 1–585 seconds total. Shorten the range or wait for history to update.",
  privacy: "One mark stays in this page for up to 10 minutes. Switching peers or a membership change clears it. Share only the selected UTC window, mark, path types, RTT and loss without names. Clocks may differ. Missing measurements stay missing.",
  rechecks: "Path rechecks",
  recheckReasons: { route: "Default route changed", link: "Network link changed", wake: "Wake or long pause" },
  unknownRecheck: "Unknown reason",
  views: { devices: "Devices", lines: "Lines", table: "Table" }, viewsLabel: "View", find: "Find a device or IP", noMatch: "No device matches.", back: "‹ All devices",
  columns: { name: "Device", ip: "Virtual IP", path: "Connection", latency: "Latency", loss: "Loss", recent: "Last 10 minutes", endpoint: "Address", version: "Version" },
  thisDevice: "This device", attention: "Needs attention", reachable: "Reachable", offline: "Unreachable",
  route: "Route", systemRoute: "System route", physical: (s) => `Via ${s.bypass} outside ${s.proxy} (public IP visible)`,
  networking: "Network", relayed: "via a relay", devices: "All devices", details: "Details", changes: "Changes", hostname: "Host name", public: "Public address",
  legend: "Solid is direct, hollow is relayed, dotted is unreachable, notches are loss.",
  open: (name) => `Open ${name}`, files: "Open files", copyShare: "Copy share path", screen: "Share screen", copySSH: "Copy SSH command", copyAddress: "Copy address", copyService: (name) => `Copy address of ${name}`, copyIP: "Copy virtual IP",
  direct: "Direct", lan: "LAN", nat: "behind NAT", opened: (port) => `the router opened port ${port}`, region: "Region", version: "Version", old: "before v0.7.0", via: (name) => `Via ${name}`, viaServer: "Via the server", none: "Unreachable",
  ago: (m) => m < 1 ? "less than 1 min ago" : `${m} min ago`, now: "now",
  steady: "No change in the last 10 minutes.", gone: "Lost more than 10 minutes ago.", met: (ago) => `Appeared ${ago}, not connected yet.`, found: (ago) => `Connected ${ago}.`,
  lost: (ago, reason) => `Lost ${ago}: ${reason}.`, moved: (ago, reason) => `Changed ${ago}: ${reason}.`,
  connected: "Server connected", disconnected: "Server not connected", stopped: "Node not running", unreadable: "State unknown", exited: "Front end not running",
  serverOffline: "The server cannot be reached. Existing connections go on, new ones may fail until it is back.",
  remembered: (time) => `Names and addresses are from ${time}.`,
  waiting: "Waiting to be let in",
  join: "This device has not been let into the virtual LAN yet. If it is new, run this on the VPS. You can choose another name:",
  joinElse: "Otherwise the server is down or its UDP port is blocked.",
  empty: "No other device has been online since this one started.",
  network: "Virtual network", interface: "Virtual interface", noInterface: "none (relay only)", userspace: "none (connect with vlan nc)", observed: "Public address", key: "Public key",
  copy: "Copy", copied: (value) => `Copied ${value}`, copyFailed: "Not copied", copyTitle: (value) => `Click to copy ${value}`,
  problems: {
    "no-access": "The running node belongs to another user. Open this front end as the user who installed it.",
    "stopped": "The node is installed but does not run. See the log for the reason, then start it again:",
    "server-only": "This machine runs the server and no node.",
    "not-installed": "No node runs on this computer. To set one up, see:",
    "unknown": "Cannot read the state of the node:",
  },
  update: (service, frontEnd) => `The service runs ${service}, which is older than this front end, ${frontEnd}. To update it, run this in a terminal${windows ? " as administrator" : ""}. Connections stop for a moment:`,
  closed: "The front end has exited. Run vlan-ui again.",
  services: "Services", self: (name) => `${name} (this device)`, exportHistory: "Export the history without names",
  names: {
    "disabled": (p) => `Hosts management is disabled. Use ${p.ip}.`,
    "pending": (p) => `The host name is pending confirmation. Use ${p.ip}.`,
    "failed": (p) => `The hosts update failed. Use ${p.ip}.`,
    "invalid": (p) => `The name ${p.name} cannot be used in place of the IP. Use ${p.ip}.`,
    "duplicate": (p) => `The name of another device differs from ${p.name} only in case. To reach this one, use ${p.ip}.`,
    "in-use": (p) => `The hosts file has an entry of its own for ${p.name.toLowerCase()}.vlan. To reach the device ${p.name}, use ${p.ip}.`,
    "short-used": (p) => `The short name ${p.name.toLowerCase()} has another meaning on this machine. Use ${p.name.toLowerCase()}.vlan or ${p.ip}.`,
  },
  reasons: {
    "new": () => "device appeared", "found": () => "connected", "silent": () => "the path before stopped answering",
    "loss": (c) => `direct path lost ${percent(c.loss_before)}`, "latency": (c) => `direct path took ${milliseconds(c.rtt_before_ns)}`,
    "direct": () => "direct path is good again", "better": () => "another relay is better", "relay-gone": () => "the relay left the network",
  },
};

const sudo = windows ? "" : "sudo ";
const problemCommands = {
  "stopped": ["vlan logs", sudo + "vlan service restart node"],
  "server-only": [sudo + "vlan logs server"],
  "not-installed": ["vlan help init"],
};

const $ = (id) => document.getElementById(id);

const svgTags = new Set(["svg", "path", "line", "rect", "title"]);

// h creates an element. All data goes in as text, never as HTML.
function h(tag, attributes, ...children) {
  const e = svgTags.has(tag) ? document.createElementNS("http://www.w3.org/2000/svg", tag) : document.createElement(tag);
  for (const [name, value] of Object.entries(attributes || {})) {
    if (value !== undefined && value !== null && value !== false) e.setAttribute(name, value);
  }
  e.append(...children.flat(Infinity).filter((c) => c !== undefined && c !== null && c !== false && c !== ""));
  return e;
}

// update gives parent these children. It changes the present ones where it can, which
// keeps the focus and the selection. Those with a data-key are told apart by it.
function update(parent, nodes) {
  const key = (node) => node.dataset?.key;
  const wanted = new Set(nodes.map(key));
  const present = new Map();
  for (const node of [...parent.childNodes]) {
    if (key(node) && !wanted.has(key(node))) node.remove(); else if (key(node)) present.set(key(node), node);
  }
  let next = parent.firstChild;
  for (const node of nodes) {
    const old = key(node) ? present.get(key(node)) : next;
    if (!old || old.nodeName !== node.nodeName || key(old) !== key(node)) {
      parent.insertBefore(node, next);
      continue;
    }
    if (old === next) next = next.nextSibling; else parent.insertBefore(old, next);
    updateNode(old, node);
  }
  while (next) {
    const rest = next;
    next = next.nextSibling;
    rest.remove();
  }
}

function updateNode(old, node) {
  if (old.nodeType === Node.TEXT_NODE) {
    if (old.data !== node.data) old.data = node.data;
    return;
  }
  for (const { name } of [...old.attributes]) if (!node.hasAttribute(name)) old.removeAttribute(name);
  for (const { name, value } of node.attributes) if (old.getAttribute(name) !== value) old.setAttribute(name, value);
  update(old, [...node.childNodes]);
}

function setText(e, value) {
  if (e.textContent !== value) e.textContent = value;
}

function milliseconds(ns) {
  const ms = ns / 1e6;
  return `${ms.toFixed(ms < 10 ? 1 : 0)} ms`;
}

function percent(share) {
  return `${(100 * share).toFixed(0)}%`;
}

const clock = new Intl.DateTimeFormat(text.lang, { hour: "2-digit", minute: "2-digit", second: "2-digit", hour12: false });
const dateTime = new Intl.DateTimeFormat(text.lang, { dateStyle: "medium", timeStyle: "short" });

// regionName turns the two letters of a country into its name.
function regionName(code) {
  if (!/^[A-Z]{2}$/.test(code || "")) return "";
  return new Intl.DisplayNames([text.lang], { type: "region" }).of(code);
}

// What is shown. Without a status there is only a notice.
let status = null;
let history = null; // also null if the node is too old to have one
let view = "devices";
let roster = 0;
let historyRoster = -1;
const browserDownload = ["http:", "https:"].includes(location.protocol);
let confirmedHistory = null; // bracket each export snapshot with matching status polls
let mark = null;
let readingTimeline = false;
let chosen = ""; // the key of a device, or nothing for this one
let detail = false; // whether a narrow window shows the chosen device in place of the list
let pointed = null; // the time under the pointer in the chart of the chosen device
const troubled = new Set(); // keys of the devices that were listed as needing attention

const historyMinutes = 10;
const span = historyMinutes * 60000;
const narrow = matchMedia("(max-width: 700px)");

const colors = { direct: "good", relay: "warn", none: "bad" };
const lossColor = (loss) => loss >= 0.1 ? "bad" : loss >= 0.02 ? "warn" : "";

function pathName({ path, via, relay_kind }) {
  if (path === "direct") return text.direct;
  if (path === "none") return text.none;
  return (relay_kind || via) === "server" ? text.viaServer : text.via(via);
}

function connection(p) {
  if (p.path !== "direct") return pathName(p);
  const family = p.endpoint.startsWith("[") ? "IPv6" : "IPv4";
  return [text.direct, family, ...(p.local ? [text.lan] : [])].join(" · ");
}

// hostname returns the name that leads to a device, if there is one.
function hostname(p) {
  return p.name_state === "confirmed" ? p.name + ".vlan" : "";
}

const past = (p) => history?.peers?.find((h) => h.name === p.name);
const changedInWindow = (c) => Date.parse(history.to) - Date.parse(c.time) < span;
const reason = (c) => (text.reasons[c.reason] || (() => c.reason))(c);

// explain says since when a device has its path, and why.
function explain(p) {
  const c = past(p)?.changes.at(-1);
  // The history is asked for less often than the status.
  if (!c || c.path !== p.path || (c.via || "") !== p.via || c.relay_kind !== p.relay_kind) return "";
  if (!changedInWindow(c)) return p.path === "none" ? text.gone : text.steady;
  const ago = text.ago(Math.floor((Date.parse(history.to) - Date.parse(c.time)) / 60000));
  if (c.reason === "new") return text.met(ago);
  if (c.reason === "found") return text.found(ago);
  if (p.path === "none") return text.lost(ago, reason(c));
  return text.moved(ago, reason(c));
}

// needsAttention tells what broke just now or works badly from a device that is off.
function needsAttention(p) {
  const changes = past(p)?.changes || [];
  const bad = p.path === "none"
    ? changes.length > 1 && changedInWindow(changes.at(-1))
    : p.loss >= (troubled.has(p.key) ? 0.05 : 0.1); // so that it does not jump to and fro
  if (bad) troubled.add(p.key); else troubled.delete(p.key);
  return bad;
}

const lamp = (color) => color && h("i", { class: "lamp " + color });

// glyph shows a path as two devices with a solid, a hollow or no line between them.
function glyph(path) {
  const own = !path;
  return h("svg", { class: "glyph " + (own ? "" : colors[path]), viewBox: "0 0 26 10", "aria-hidden": "true" },
    own && h("rect", { x: 8, width: 10, height: 10, fill: "currentColor" }),
    path && h("rect", { width: 8, height: 10, fill: "currentColor" }),
    path && path !== "none" && h("rect", { x: 18, width: 8, height: 10, fill: "currentColor" }),
    path === "none" && h("rect", { x: 19, y: 1, width: 6, height: 8, fill: "none", stroke: "currentColor", "stroke-width": 2 }),
    path === "direct" && h("path", { d: "M8 5H18", stroke: "currentColor", "stroke-width": 5 }),
    path === "relay" && h("path", { d: "M8 2.5H18M8 7.5H18", stroke: "currentColor", "stroke-width": 1.6 }));
}

const start = () => Date.parse(history.to) - span;
const x = (time) => Math.max(0, (1000 * (Date.parse(time) - start())) / span);
// Show node-wide events once per time axis, even when no path changed.
// The list also explains overlapping marks without requiring a pointer.
function scale() {
  const events = (history.rechecks || []).filter((r) => x(r.time) <= 1000 && Date.parse(r.time) >= start());
  const label = ({ time, reason }) => {
    const why = Object.hasOwn(text.recheckReasons, reason) ? text.recheckReasons[reason] : text.unknownRecheck;
    return `${clock.format(new Date(time))} · ${why}`;
  };
  return h("div", { class: "scale" },
    h("div", { class: "ticks" }, [historyMinutes, historyMinutes / 2].map((m) => h("span", null, text.ago(m))), h("span", null, text.now)),
    events.length > 0 && h("svg", { class: "marks", viewBox: "0 0 1000 12", preserveAspectRatio: "none", "aria-hidden": "true" },
      events.map((r) => h("line", { x1: x(r.time), x2: x(r.time), y1: 1, y2: 11 }, h("title", null, label(r))))),
    events.length > 0 && h("div", { class: "rechecks", role: "region", "aria-label": text.rechecks, tabindex: 0 },
      h("b", null, text.rechecks), events.reverse().map((r) => h("div", null, label(r)))));
}

// track draws the paths to a device over time. It always covers the same time, so that
// those of all devices can be compared.
function track(p) {
  const { changes, samples } = past(p) || { changes: [], samples: [] };
  const parts = changes.map((c, i) => {
    const from = x(c.time);
    const next = changes[i + 1];
    // A short interruption is what people look for, so it is never thinner than this.
    const at = { x1: from, x2: Math.max(next ? x(next.time) : 1000, from + 3), y1: 10, y2: 10 };
    const title = h("title", null, `${clock.format(new Date(c.time))} ${pathName(c)}`);
    return [h("line", { ...at, class: colors[c.path] }, title), c.path === "relay" && h("line", { ...at, class: "hollow" })];
  });
  const loss = samples.filter((s) => s.loss >= 0.02).map((s) =>
    h("line", { class: "loss", x1: x(s.time), x2: x(s.time), y1: 14, y2: 14 - Math.min(8, 2 + 40 * s.loss) }));
  const label = changes.map((c) => pathName(c)).join(", ");
  return h("svg", { class: "track", viewBox: "0 0 1000 20", preserveAspectRatio: "none", role: "img", "aria-label": label }, parts, loss);
}

// latencyTop is the end of the scale for the latency of a device.
function latencyTop(samples) {
  const most = Math.max(1, ...samples.map((s) => s.rtt_ns / 1e6));
  const unit = 10 ** Math.floor(Math.log10(most));
  return [1, 2, 5, 10].map((n) => n * unit).find((n) => n >= most);
}

// chart draws the latency to a device over time, in the style of the path at that time.
function chart(p, height, full) {
  if (!history) return "";
  const { changes, samples } = past(p) || { changes: [], samples: [] };
  const top = latencyTop(samples);
  const runs = [];
  let next = 0, last = 0;
  for (const s of samples) {
    const time = Date.parse(s.time);
    const before = next;
    while (next < changes.length && Date.parse(changes[next].time) <= time) next++;
    if (!runs.length || next !== before || time - last > 15000) runs.push({ color: colors[changes[next - 1]?.path] || "", points: [] });
    runs.at(-1).points.push(`${x(s.time).toFixed(1)} ${(height - 1 - (s.rtt_ns / 1e6 / top) * (height - 2)).toFixed(1)}`);
    last = time;
  }
  const marked = full && mark && mark.key === p.key && mark.at >= start() && mark.at <= Date.parse(history.to)
    ? (mark.at - start()) * 1000 / span : null;
  const at = full && pointed !== null && ((pointed - start()) / span) * 1000;
  return h("svg", { class: "chart", viewBox: `0 0 1000 ${height}`, height, preserveAspectRatio: "none", role: "img", "aria-label": text.columns.latency },
    full && h("path", { class: "base", d: `M0 ${height - 0.5}H1000` }),
    runs.map((r) => h("path", { class: r.color, d: "M" + r.points.join("L") + (r.points.length === 1 ? "h2" : "") })),
    full && samples.filter((s) => s.loss >= 0.02).map((s) => h("path", { class: "loss", d: `M${x(s.time).toFixed(1)} ${height}v-${Math.min(height / 3, 4 + height * s.loss).toFixed(1)}` })),
    marked !== null && h("line", { class: "bookmark", x1: marked, x2: marked, y1: 0, y2: height }),
    at !== false && h("path", { class: "at", d: `M${at.toFixed(1)} 0V${height}` }));
}

function plot(p) {
  const samples = past(p)?.samples || [];
  if (!samples.length) return "";
  return h("div", { class: "plot" }, h("div", null, `${latencyTop(samples)} ms`), chart(p, 88, true), scale());
}

const copyButton = (value, ...content) => h("button", { type: "button", "data-copy": value, title: text.copyTitle(value) }, content);

// facts lists names and values. Those with a third item can be copied.
function facts(list) {
  return h("dl", null, list.filter(([, value]) => value).map(([name, value, copy]) => {
    const button = copy && copyButton(value, value, h("span", null, text.copy));
    button?.classList.add("copy");
    return h("div", null, h("dt", null, name), h("dd", null, button || value));
  }));
}

const peerFacts = (p) => facts([
  [text.hostname, hostname(p), true], [text.columns.ip, p.ip, true],
  [text.columns.endpoint, p.path === "direct" && p.endpoint, true], [text.public, (p.public || []).join(", "), true],
  [text.region, regionName(p.country)], [text.version, p.version || (p.path !== "none" && text.old)],
]);

const ownFacts = () => facts([
  [text.route, status.bypass ? text.physical(status) : [text.systemRoute, status.proxy].filter(Boolean).join(" · ")],
  [text.columns.ip, status.ip, true], [text.network, status.network],
  [text.interface, status.interface || (status.userspace ? text.userspace : text.noInterface)],
  [text.observed, status.observed.map((a) => (a.startsWith("[") || !status.behind_nat ? a : `${a} (${text.nat})`)).join(", ") || "–"],
  ["UPnP", status.mapped && text.opened(status.mapped.split(":").pop())],
  [text.region, regionName(status.country)], [text.version, status.version || text.old], [text.key, status.key, true],
]);

// offerURL is the link to a service that the owner of a device lists. Only these two
// protocols become links, whatever the other device says. Without a virtual interface the
// browser cannot reach the address.
function offerURL(offer, ip) {
  if (!status.interface || !["http", "https"].includes(offer.protocol)) return "";
  return `${offer.protocol}://${ip}:${offer.port}/`;
}

const webLink = (url, label) => h("a", { href: url, target: "_blank", rel: "noopener noreferrer" }, label);

// actions are what one can do with a device. It only tells of its services while it can be reached.
function actions(p) {
  const all = (p.offers || []).map((o) => {
    const url = offerURL(o, p.ip);
    return url ? webLink(url, text.open(o.name)) : copyButton(`${p.ip}:${o.port}`, text.copyService(o.name));
  });
  // The node still names the services of a device that is gone.
  const has = (port) => status.interface && p.path !== "none" && (p.services || []).includes(port);
  if (has(445)) all.push(windows ? copyButton(`\\\\${p.ip}`, text.copyShare) : h("a", { href: `smb://${p.ip}` }, text.files));
  if (has(5900) && mac) all.push(h("a", { href: `vnc://${p.ip}` }, text.screen));
  if (has(22)) all.push(copyButton(`ssh ${hostname(p) || p.ip}`, text.copySSH));
  const address = hostname(p) || p.ip;
  all.push(copyButton(address, `${text.copyAddress} · ${address}`));
  return h("div", { class: "actions" }, all);
}

const exportLink = () => history && h("a", { href: "export" }, text.exportHistory);

function state(p) {
  const reason = explain(p);
  const name = text.names[p.name_problem] || text.names[p.name_state];
  return [
    h("p", { class: "state" }, lamp(colors[p.path]), h("span", null, h("b", null, connection(p)), reason && ` · ${reason}`)),
    name && h("p", { class: "state" }, lamp("warn"), h("span", null, name(p))),
  ];
}

function changeList(p) {
  const changes = past(p)?.changes || [];
  if (!changes.some(changedInWindow)) return "";
  return h("ol", { class: "changes" }, changes.toReversed().map((c) =>
    h("li", null, h("time", null, clock.format(new Date(c.time))), h("span", null, `${pathName(c)} · ${reason(c)}`))));
}

const section = (title, ...content) => h("section", { class: "section" }, h("h2", null, title), h("div", null, content));

function serviceSection() {
  const all = [
    ...(status.offers || []).map((offer) => ({ offer, device: text.self(status.name), ip: status.ip })),
    ...status.peers.flatMap((p) => (p.offers || []).map((offer) => ({ offer, device: p.name, ip: p.ip }))),
  ];
  if (!all.length) return "";
  all.sort((a, b) => a.offer.name.localeCompare(b.offer.name) || a.device.localeCompare(b.device));
  return section(text.services, h("dl", null, all.map(({ offer, device, ip }) => {
    const url = offerURL(offer, ip);
    const address = url || `${ip}:${offer.port}` + (offer.protocol === "tcp" ? "" : ` (${offer.protocol})`);
    const button = copyButton(url || `${ip}:${offer.port}`, address, h("span", null, text.copy));
    button.classList.add("copy");
    return h("div", null, h("dt", null, url ? webLink(url, offer.name) : offer.name, ` · ${device}`), h("dd", null, button));
  })));
}

const matches = (name, ip) => [name, ip].some((s) => s.toLowerCase().includes($("find").value.trim().toLowerCase()));
const shownPeers = () => status.peers.filter((p) => matches(p.name, p.ip));
const chosenPeer = () => status.peers.find((p) => p.key === chosen);

function figures(...list) {
  return h("div", { class: "figures" }, list.map(([value, name]) => h("div", null, h("b", { class: "mono" }, value), h("span", null, name))));
}

// quality is the latency and the loss, now or at the time under the pointer.
function quality(p) {
  const samples = past(p)?.samples || [];
  if (pointed !== null && samples.length) {
    const distance = (s) => Math.abs(Date.parse(s.time) - pointed);
    const s = samples.reduce((a, b) => (distance(b) < distance(a) ? b : a));
    const time = clock.format(new Date(s.time));
    return figures([milliseconds(s.rtt_ns), `${text.columns.latency} · ${time}`], [percent(s.loss), `${text.columns.loss} · ${time}`]);
  }
  if (p.path === "none") return figures(["–", text.columns.latency], ["–", text.columns.loss]);
  return figures([milliseconds(p.rtt_ns), text.columns.latency], [percent(p.loss), text.columns.loss]);
}

const views = {
  devices() {
    const item = (key, name, below, path, value) => h("button", { type: "button", "data-key": "peer-" + key, "data-select": key, "aria-current": String(chosen === key) },
      glyph(path), h("span", null, h("b", null, name), h("small", null, below)), h("span", { class: "mono" }, value));
    const groups = { attention: [], reachable: [], offline: [] };
    for (const p of shownPeers()) groups[needsAttention(p) ? "attention" : p.path === "none" ? "offline" : "reachable"].push(p);
    const lists = Object.entries(groups).filter(([, peers]) => peers.length).map(([group, peers]) => [
      h("h2", { "data-key": group }, text[group]),
      peers.map((p) => item(p.key, p.name, connection(p), p.path, p.path === "none" ? "–" : milliseconds(p.rtt_ns))),
    ]);
    const own = matches(status.name, status.ip);
    const p = chosenPeer();
    const back = h("button", { type: "button", class: "back" }, text.back);
    return h("div", { class: "view devices" + (detail ? " chosen" : ""), "data-key": "devices" },
      h("nav", null,
        own && [h("h2", { "data-key": "own" }, text.thisDevice), item("", status.name, status.ip)],
        lists, !own && !lists.length && h("h2", { "data-key": "no-match" }, text.noMatch)),
      p ? h("article", { "data-key": "article-" + p.key }, back,
        h("h1", { tabindex: -1 }, p.name), state(p), actions(p),
        section(text.columns.recent, quality(p), plot(p)),
        section(text.clip, clipControls(p)),
        changeList(p) && section(text.changes, changeList(p)),
        section(text.details, peerFacts(p)),
      ) : h("article", { "data-key": "article-own" }, back,
        h("h1", { tabindex: -1 }, status.name),
        h("p", { class: "state muted" }, text.thisDevice),
        section(text.devices, overview()), serviceSection(), section(text.networking, ownFacts()),
        exportLink() && section(text.columns.recent, exportLink())));
  },

  lines() {
    const lines = shownPeers().map((p) => {
      const open = p.key === chosen;
      return h("div", { "data-key": "line-" + p.key },
        h("button", { type: "button", class: "line", "data-select": p.key, "aria-expanded": String(open) },
          h("span", { class: "bed" }, history ? track(p) : h("span", { class: "track" }), lamp(colors[p.path])),
          h("span", { class: "what" }, h("b", null, p.name), h("span", { class: "ms mono" }, p.path === "none" ? "–" : milliseconds(p.rtt_ns)),
            h("small", null, connection(p) + (p.loss >= 0.02 ? ` · ${text.columns.loss} ${percent(p.loss)}` : "")))),
        open && h("div", { class: "more" }, h("div", null, state(p), actions(p), changeList(p)), peerFacts(p)));
    });
    return h("div", { class: "view lines", "data-key": "lines" },
      h("div", { class: "head" }, history ? scale() : h("span"), h("span", { class: "narrow-off" }, summary())),
      h("div", null, lines),
      !lines.length && h("p", { class: "empty" }, status.peers.length ? text.noMatch : text.empty),
      history && lines.length > 0 && h("p", { class: "legend" }, text.legend),
      serviceSection(), section(text.networking, ownFacts()),
      exportLink() && section(text.columns.recent, exportLink()));
  },

  table() {
    const c = text.columns;
    const row = (key, path, name, cells) => h("tr", { "data-key": "row-" + key, "data-select": key, class: key === chosen ? "chosen" : null },
      h("td", null, glyph(path)), h("td", null, h("button", { type: "button", "aria-current": String(key === chosen) }, name)), cells);
    const rows = shownPeers().map((p) => {
      const up = p.path !== "none";
      return row(p.key, p.path, p.name, [
        h("td", { class: "muted wide mono" }, p.ip), h("td", null, connection(p)),
        h("td", { class: "number mono" }, up ? milliseconds(p.rtt_ns) : "–"),
        h("td", { class: "number mono" }, up ? [lamp(lossColor(p.loss)), percent(p.loss)] : "–"),
        history && h("td", { class: "spark wide" }, chart(p, 20, false)),
        h("td", { class: "muted far mono" }, p.path === "direct" ? p.endpoint : "–"),
        h("td", { class: "muted far mono" }, p.version || (up ? text.old : "–")),
      ]);
    });
    const own = matches(status.name, status.ip) && row("", "", text.self(status.name), [
      h("td", { class: "muted wide mono" }, status.ip), h("td", null, "–"), h("td", { class: "number mono" }, "–"), h("td", { class: "number mono" }, "–"),
      history && h("td", { class: "wide" }), h("td", { class: "muted far mono" }, "–"), h("td", { class: "muted far mono" }, status.version || text.old),
    ]);
    const p = chosenPeer();
    return h("div", { class: "view table", "data-key": "table" },
      h("div", { class: "scroll" }, h("table", null,
        h("thead", null, h("tr", null, h("th"), h("th", null, c.name), h("th", { class: "wide" }, c.ip), h("th", null, c.path),
          h("th", { class: "number" }, c.latency), h("th", { class: "number" }, c.loss), history && h("th", { class: "wide" }, c.recent),
          h("th", { class: "far" }, c.endpoint), h("th", { class: "far" }, c.version))),
        h("tbody", null, own, rows))),
      p ? h("div", { class: "panel", "data-key": "panel-" + p.key },
        h("div", null, h("h2", null, p.name), state(p), plot(p), changeList(p)), h("div", null, actions(p), peerFacts(p)),
      ) : h("div", { class: "panel", "data-key": "panel-own" },
        h("div", null, h("h2", null, status.name), h("p", { class: "muted" }, summary()), exportLink() && h("p", null, exportLink())), ownFacts()));
  },
};

const countUp = () => status.peers.filter((p) => p.path !== "none").length;
const countRelayed = () => status.peers.filter((p) => p.path === "relay").length;
const summary = () => `${countUp()} / ${status.peers.length} ${text.reachable} · ${countRelayed()} ${text.relayed}`;

function overview() {
  if (!status.peers.length) return h("p", { class: "muted" }, text.empty);
  return [
    figures([`${countUp()} / ${status.peers.length}`, text.reachable], [String(countRelayed()), text.relayed]),
    history && h("div", { class: "plot" },
      h("div", { class: "rows" }, status.peers.map((p) => h("button", { type: "button", class: "row", "data-key": "overview-" + p.key, "data-select": p.key }, h("span", null, p.name), track(p)))),
      scale()),
    history && h("p", { class: "legend" }, text.legend),
  ];
}

// Local to one page. Never serialize the history, the selection or the DOM.
const timeline = (() => {
  const ttl = 600000;
  const path = (value) => ["direct", "relay", "none"].includes(value);
  const maxAge = 15000;
  const maxSeconds = (ttl - maxAge) / 1000; // leave time to poll and confirm the end
  const bounded = (n, max) => Number.isFinite(n) && n >= 0 && n <= max;
  const stamp = (s) => typeof s === "string" && s.length <= 35 &&
    /^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(\.\d{1,9})?(Z|[+-]\d\d:\d\d)$/.test(s) ? Date.parse(s) : NaN;

  // Status and history arrive independently. History has names but no keys.
  function sameRoster(a, b) {
    return !!a && !!b && a.key === b.key && a.name === b.name && a.network === b.network &&
      a.peers.length === b.peers.length && a.peers.every((p, i) =>
        p.key === b.peers[i].key && p.name === b.peers[i].name);
  }

  function source(status, history, peer, now) {
    if (!status?.key || !peer?.key || !peer.name || !Array.isArray(history?.peers) ||
        !bounded(now - stamp(history.to), maxAge) || !(stamp(history.from) <= stamp(history.to))) return null;
    const matches = status.peers.filter((p) => p.name === peer.name || p.key === peer.key);
    const rows = history.peers.filter((p) => p?.name === peer.name);
    return matches.length === 1 && matches[0] === peer && rows.length === 1 ? rows[0] : null;
  }

  function live(mark, peer, now, elapsed) {
    return !!mark && !!peer && peer.key === mark.key && peer.name === mark.name &&
      bounded(now - mark.at, ttl) && bounded(elapsed - mark.elapsed, ttl);
  }

  // Exact, inclusive millisecond bounds. Never silently shorten a selection.
  function windowFor(mark, before, after, history, now) {
    if (![before, after].every((n) => Number.isInteger(n) && bounded(n, maxSeconds)) ||
        before + after < 1 || before + after > maxSeconds) return null;
    const start = mark.at - before * 1000;
    const end = mark.at + after * 1000;
    if (!(start >= stamp(history.from) && start >= now - ttl && end <= stamp(history.to))) return null;
    return { start, end };
  }

  // Build v1 from primitives only. Relative times preserve missing spans and
  // equal-time changes. A carried path is state, not a switch at offset zero.
  function clip(row, mark, range) {
    if (!range || !Array.isArray(row?.changes) || !Array.isArray(row.samples) ||
        row.changes.length > 1000 || row.samples.length > 6000) return null;
    const { start, end } = range;
    const changes = [], samples = [];
    let initial = null;
    let previous = -Infinity;
    for (const c of row.changes) {
      const time = stamp(c?.time);
      if (!(time >= previous) || !path(c.path)) return null;
      previous = time;
      if (time < start) initial = c.path;
      else if (time <= end) {
        if (changes.length >= 100) return null;
        changes.push([time - start, c.path]);
      }
    }
    previous = -Infinity;
    for (const s of row.samples) {
      const time = stamp(s?.time);
      if (!(time >= previous)) return null;
      previous = time;
      if (time >= start && time <= end) {
        if (samples.length >= 600 || !bounded(s.rtt_ns, 60000000000) || !bounded(s.loss, 1)) return null;
        samples.push([time - start, s.rtt_ns ? Math.round(s.rtt_ns / 1e6) : null, Math.round(s.loss * 10000)]);
      }
    }
    if (!initial && !changes.length && !samples.length) return null;
    return { version: 1, startUTC: new Date(start).toISOString(), durationMs: end - start,
      markMs: mark.at - start, initial, changes, samples };
  }

  // Only accept the compact, ASCII v1 emitted above. Its strings never
  // contain brackets, braces or escapes. Bound nesting before JSON.parse.
  const maxBytes = 32768;
  const integer = (value, max) => Number.isInteger(value) && bounded(value, max);

  function parse(raw) {
    if (typeof raw !== "string" || raw.length > maxBytes || /[^\x09\x0a\x0d\x20-\x7e]/.test(raw)) return null;
    const input = raw.trim();
    if (!input.startsWith("{") || !input.endsWith("}") || /[{}]/.test(input.slice(1, -1))) return null;
    if (input.replace(/"[A-Za-z0-9.:-]+"/g, "").includes('"')) return null;
    let depth = 0;
    for (const c of input) {
      if (c === "[" && ++depth > 2) return null;
      if (c === "]" && --depth < 0) return null;
    }
    let file;
    try { file = JSON.parse(input); } catch { return null; }
    const { version, startUTC, durationMs, markMs, initial, changes, samples } = file;
    const start = stamp(startUTC);
    if (version !== 1 || !Number.isFinite(start) || new Date(start).toISOString() !== startUTC ||
        !integer(durationMs, maxSeconds * 1000) || !durationMs || durationMs % 1000 ||
        !integer(markMs, durationMs) || markMs % 1000 || !(initial === null || path(initial))) return null;
    const series = (rows, max, width, valid) => Array.isArray(rows) && rows.length <= max &&
      rows.every((r, i) => Array.isArray(r) && r.length === width && integer(r[0], durationMs) &&
        (!i || rows[i - 1][0] <= r[0]) && valid(r));
    if (!series(changes, 100, 2, (r) => path(r[1])) ||
        !series(samples, 600, 3, (r) => (r[1] === null || integer(r[1], 60000)) && integer(r[2], 10000)) ||
        (!initial && !changes.length && !samples.length)) return null;
    // Compare with a new allowlisted object to reject duplicate or extra
    // keys and alternate numeric encodings (including rounded fractions).
    const clean = { version, startUTC, durationMs, markMs, initial, changes, samples };
    return JSON.stringify(clean) === input ? clean : null;
  }

  // Shift only the imported observations. Never pair nearest samples or
  // infer a transition on the other side. Equal-time events keep their order.
  function compare(local, remote, seconds) {
    if (!Number.isInteger(seconds) || Math.abs(seconds) > 300) return null;
    const rows = [];
    const sides = [local, remote].map((file, side) => {
      const start = stamp(file.startUTC) + (side ? seconds * 1000 : 0);
      const end = start + file.durationMs;
      const add = (ms, values) => rows.push({ time: start + ms, side, ...values });
      if (file.initial) add(0, { initial: file.initial });
      add(file.markMs, { mark: true });
      for (const [ms, path] of file.changes) add(ms, { path });
      for (const [ms, rtt, loss] of file.samples) add(ms, { rtt, loss });
      return { start, end, file };
    });
    const [a, b] = sides;
    rows.sort((a, b) => a.time - b.time);
    return { sides, rows, start: Math.min(a.start, b.start), end: Math.max(a.end, b.end),
      overlap: Math.max(a.start, b.start) < Math.min(a.end, b.end) };
  }

  return { maxSeconds, maxBytes, sameRoster, source, live, windowFor, clip, parse, compare };
})();

function selection(p) {
  const now = Date.now();
  const row = timeline.source(status, confirmedHistory, p, now);
  if (!row || !timeline.live(mark, p, now, performance.now())) return null;
  return timeline.clip(row, mark, timeline.windowFor(mark, mark.before, mark.after, confirmedHistory, now));
}

const clipButton = (action, disabled = false) =>
  h("button", { type: "button", "data-clip": action, disabled }, text[action]);

function comparison(local) {
  const remote = mark.remote;
  const pair = timeline.compare(local, remote, mark.shift);
  const interval = (file) => file.startUTC + " – " + new Date(Date.parse(file.startUTC) + file.durationMs).toISOString();
  return h("div", { class: "compare", "data-key": "compare-" + mark.revision },
    [local, remote].map((file, i) => h("p", null, h("b", null, text.sides[i]), " · ", interval(file))),
    h("p", null, text.uncertainty),
    h("label", null, text.offset, h("input", { type: "number", min: -300, max: 300, step: 1,
      autocomplete: "off", "data-bound": "shift", value: Number.isFinite(mark.shift) ? mark.shift : "" })),
    pair ? observations(pair) : h("p", { role: "status" }, text.badOffset));
}

// Use one adjusted UTC axis. Isolated ticks never bridge missing measurements.
function observations({ sides, rows, start, end, overlap }) {
  const x = (time) => Math.round(1000 * (time - start) / (end - start));
  const svg = (height, parts) => h("svg", { viewBox: `0 0 1000 ${height}`, height, width: "100%",
    preserveAspectRatio: "none", "aria-hidden": "true" }, parts);
  const paths = sides.map(({ start, file }, i) => {
    const y = 9 + i * 18;
    const segments = [[0, file.initial], ...file.changes];
    const at = x(start + file.markMs);
    return [segments.map(([ms, path], j) => path && h("line", {
      class: path, x1: x(start + ms), x2: x(start + (segments[j + 1]?.[0] ?? file.durationMs)), y1: y, y2: y })),
      h("line", { class: "pin", x1: at, x2: at, y1: y - 8, y2: y + 8 })];
  });
  const metric = (key, top, label) => [h("b", null, label), svg(54, sides.map((_, i) => {
    const d = rows.filter((r) => r.side === i && r[key] != null).map((r) => {
      const y = 49 - 44 * r[key] / top;
      return `M${x(r.time)} ${y.toFixed(1)}` + (i ? "v-4" : "h5");
    }).join("");
    return h("path", { class: i ? "peer-tick" : "local-tick", d });
  }))];
  const top = Math.max(1, ...rows.map((r) => r.rtt ?? 0));
  const pathName = (p) => p === "relay" ? text.relayed : text[p];
  const describe = (r) => {
    if (r.initial) return text.initialPath + " · " + pathName(r.initial);
    if (r.path) return text.switchPath + " · " + pathName(r.path);
    if (r.mark) return text.bookmark;
    return `RTT ${r.rtt === null ? "–" : r.rtt + " ms"} · ${text.columns.loss} ${r.loss / 100}%`;
  };
  const origin = sides[0].start + sides[0].file.markMs;
  const first = Math.min(mark.page, Math.floor((rows.length - 1) / 10)) * 10;
  return [
    !overlap && h("p", { role: "status" }, text.disjoint),
    overlap && [h("p", null, text.guide), h("p", null, new Date(start).toISOString(), " – ", new Date(end).toISOString()),
      svg(36, paths), metric("rtt", top, `RTT 0–${top} ms`), metric("loss", 10000, text.columns.loss + " 0–100%")],
    h("div", { class: "actions" }, clipButton("earlier", !first), clipButton("later", first + 10 >= rows.length)),
    h("div", { "aria-live": "polite" }, rows.slice(first, first + 10).map((r) =>
      h("p", null, new Date(r.time).toISOString(), ` (${(r.time - origin) / 1000} s) · `, text.sides[r.side], " · ", describe(r))))];
}

function clipControls(p) {
  if (narrow.matches && !detail) return "";
  const ready = timeline.source(status, confirmedHistory, p, Date.now());
  const file = selection(p);
  if (mark && !file) mark.mode = "";
  const field = (key) => h("label", null, text[key], h("input", { type: "number", min: 0, max: timeline.maxSeconds,
    step: 1, required: true, autocomplete: "off", "data-bound": key, value: Number.isFinite(mark[key]) ? mark[key] : "" }));
  return h("div", { class: "clip" },
    h("p", { class: "muted" }, text.privacy),
    mark && h("p", null, text.marked + " " + new Date(mark.at).toISOString()),
    mark && h("div", { class: "bounds" }, field("before"), field("after")),
    h("p", { role: "status" }, !ready ? text.unavailable : !mark ? "" : file ?
      file.startUTC + " – " + new Date(mark.at + mark.after * 1000).toISOString() : text.limits),
    h("div", { class: "actions" }, !mark ? clipButton("mark", !ready) :
      [browserDownload && clipButton("download", !file), clipButton("reveal", !file),
        clipButton("paste", !file), clipButton("clearMark"), mark.remote && clipButton("clearRemote")]),
    mark && h("p", { class: "muted" }, text.transfer),
    file && browserDownload && h("label", null, text.importFile, h("input", { type: "file",
      accept: ".json,application/json", "data-import": "timeline", disabled: readingTimeline, autocomplete: "off" })),
    file && mark.mode && h("div", { "data-key": mark.mode },
      h("label", null, text[mark.mode], h("textarea", { id: "transfer", rows: 4, spellcheck: "false",
        autocomplete: "off", maxlength: timeline.maxBytes + 1, readonly: mark.mode === "reveal" },
        mark.mode === "reveal" && JSON.stringify(file))),
      h("div", { class: "actions" }, mark.mode === "paste" && clipButton("apply"), clipButton("closeText"))),
    mark?.invalid && h("p", { role: "alert" }, text.invalid),
    file && mark.remote && comparison(file));
}

function acceptTimeline(raw) {
  if (!selection(chosenPeer())) return;
  // A new key recreates the edited offset input as well as resetting its value.
  mark.revision = (mark.revision || 0) + 1;
  mark.remote = timeline.parse(raw);
  mark.invalid = !mark.remote;
  mark.mode = "";
  mark.shift = mark.page = 0;
}

document.addEventListener("change", async (e) => {
  if (!browserDownload || e.target.dataset.import !== "timeline") return;
  const file = e.target.files[0];
  e.target.value = "";
  if (!file || readingTimeline || !selection(chosenPeer())) return;
  const request = mark.request = {};
  readingTimeline = true;
  render();
  let raw = "";
  try {
    if (file.size <= timeline.maxBytes) raw = await file.text();
  } catch { /* Show only the generic error, never a file name. */ }
  readingTimeline = false;
  if (mark?.request === request) acceptTimeline(raw);
  render();
});

document.addEventListener("input", (e) => {
  const key = e.target.dataset.bound;
  if (!mark || !["before", "after", "shift"].includes(key)) return;
  mark[key] = e.target.valueAsNumber;
  mark.mode = "";
  mark.request = null;
  mark.page = 0;
  render();
});

document.addEventListener("click", (e) => {
  const action = e.target.dataset.clip;
  if (!action || !status) return;
  const p = chosenPeer();
  const now = Date.now();
  if (action === "mark" && timeline.source(status, confirmedHistory, p, now)) {
    mark = { key: p.key, name: p.name, at: now, elapsed: performance.now(), before: 30, after: 0 };
  } else if (action === "clearMark") {
    mark = null;
  } else if (mark) {
    mark.request = null;
    if (action === "clearRemote") {
      mark.remote = null;
      mark.invalid = false;
    } else if (action === "paste" || action === "reveal") mark.mode = action;
    else if (action === "closeText") mark.mode = "";
    else if (action === "apply" && mark.mode === "paste") acceptTimeline($("transfer").value);
    else if (action === "earlier") mark.page = Math.max(0, mark.page - 1);
    else if (action === "later") mark.page++;
    else if (action === "download" && browserDownload) {
      const file = selection(p);
      if (file) {
        const link = document.createElement("a");
        link.download = "vlan-timeline.json";
        link.href = URL.createObjectURL(new Blob([JSON.stringify(file)], { type: "application/json" }));
        try { link.click(); } finally { setTimeout(() => URL.revokeObjectURL(link.href), 1000); }
      }
    }
  }
  render();
  if (action === "paste" || action === "reveal") $("transfer")?.focus();
  if (action === "apply" || action === "closeText") document.querySelector("[data-clip=paste]")?.focus();
  if (action === "mark") document.querySelector("[data-bound=before]")?.focus();
  if (action === "clearMark") document.querySelector("[data-clip=mark]")?.focus();
});

function render() {
  if (!status) return;
  if (chosen && !chosenPeer()) [chosen, detail] = ["", false]; // it has left the network
  if (!timeline.live(mark, chosenPeer(), Date.now(), performance.now())) mark = null;
  if (mark && (view !== "devices" || (narrow.matches && !detail) || !confirmedHistory)) {
    mark.mode = "";
    mark.request = null;
  }
  update($("content"), [views[view]()]);
  for (const b of $("views").children) b.setAttribute("aria-pressed", String(b.dataset.view === view));
}

function setView(name) {
  if (!views[name]) return;
  view = name;
  pointed = null;
  try { localStorage.setItem("view", name); } catch { /* it only is a preference */ }
  render();
}

function choose(key) {
  chosen = view === "lines" && chosen === key ? "" : key;
  detail = true;
  pointed = null;
  render();
}

function setServer(label, color) {
  update($("server"), [lamp(color), h("span", null, label)]);
}

function setNotice(message, commands = [], after = "") {
  $("notice").hidden = !message;
  $("notice").classList.toggle("alone", !status);
  setText($("message"), message);
  update($("commands"), [
    ...commands.map((c) => h("div", { class: "command" }, h("code", null, c), copyButton(c, text.copy))),
    ...(after ? [h("p", null, after)] : []),
  ]);
  for (const id of ["content", "views", "find"]) $(id).hidden = !status;
}

function show(s, snapshot) {
  const member = s.name !== "";
  if (!member || !timeline.sameRoster(status, s)) invalidateSelection();
  else if (historyRoster === roster && snapshot === history) confirmedHistory = snapshot;
  status = member ? s : null;
  setServer(s.connected ? text.connected : text.disconnected, s.connected ? "good" : "bad");
  setText($("name"), member ? s.name : text.waiting);
  $("ip").hidden = !s.ip;
  setText($("ip"), s.ip);
  $("ip").dataset.copy = s.ip;
  $("ip").title = text.copyTitle(s.ip);
  if (!member) {
    history = null;
    $("content").replaceChildren();
    setNotice(text.join, [`sudo vlan member add ${s.suggested_name} ${s.key}`], text.joinElse);
    return;
  }
  const lines = s.connected ? [] : [text.serverOffline];
  if (!s.connected && s.remembered) lines.push(text.remembered(dateTime.format(new Date(s.remembered))));
  if (s.update) lines.push(text.update(s.version || text.old, s.front_end));
  setNotice(lines.join("\n"), s.update ? [s.update] : []);
  render();
}

function showProblem(message, commands, label = text.stopped, color = "bad") {
  invalidateSelection();
  status = history = null;
  $("content").replaceChildren();
  setText($("name"), "VLAN");
  $("ip").hidden = true;
  setNotice(message, commands);
  setServer(label, color);
}

async function refresh() {
  const snapshot = history;
  let answer;
  try {
    const response = await fetch("status");
    answer = { ok: response.ok, status: await response.json() };
  } catch {
    showProblem(text.closed, [], text.exited);
  }
  if (answer?.ok) {
    show(answer.status, snapshot);
  } else if (answer) {
    const { problem, error, by_user: byUser } = answer.status;
    const message = text.problems[problem];
    let commands = problemCommands[problem];
    if (byUser && problem === "stopped") commands = commands.map((c) => c.replace(/^sudo /, ""));
    // The node may well be running if it only cannot be read.
    if (problem === "unknown") showProblem(`${message}\n${error}`, commands, text.unreadable, "warn");
    else if (problem === "no-access") showProblem(message, commands, text.unreadable, "warn");
    else showProblem(message, commands);
  }
  setTimeout(refresh, 2000);
}

function invalidateSelection() {
  roster++;
  confirmedHistory = mark = null;
}

window.addEventListener("pagehide", () => {
  invalidateSelection();
  history = null;
  render();
});

async function refreshHistory() {
  if (status) {
    try {
      const generation = roster;
      const response = await fetch("history");
      const next = response.ok ? await response.json() : null; // an older node has none
      if (generation === roster) {
        history = next;
        historyRoster = generation;
      }
    } catch {
      history = null;
    }
    if (!history) confirmedHistory = null;
    render();
  }
  setTimeout(refreshHistory, 5000);
}

let toastTimer;
async function copy(value) {
  let result = text.copied(value);
  try {
    await navigator.clipboard.writeText(value);
  } catch {
    result = text.copyFailed; // the browser does not allow it
  }
  $("toast").textContent = result;
  $("toast").classList.add("on");
  clearTimeout(toastTimer);
  toastTimer = setTimeout(() => $("toast").classList.remove("on"), 1500);
}

// The elements come and go, so the document listens for all of them.
document.addEventListener("click", (e) => {
  const button = e.target.closest("[data-copy], [data-view], [data-select], .back");
  if (!button) return;
  if (button.dataset.copy) {
    copy(button.dataset.copy);
  } else if (button.dataset.view) {
    setView(button.dataset.view);
  } else if (button.dataset.select !== undefined) {
    choose(button.dataset.select);
    if (view === "devices" && (narrow.matches || button.matches(".row"))) document.querySelector("article h1").focus();
  } else {
    detail = false;
    render();
    document.querySelector("nav [aria-current=true]")?.focus();
  }
});

$("find").addEventListener("input", () => {
  detail = false;
  render();
});

document.addEventListener("keydown", (e) => {
  if (e.target.dataset.bound || e.target.dataset.import || e.target.id === "transfer") return;
  const typing = e.target === $("find");
  if (!status || e.metaKey || e.ctrlKey || e.altKey) return;
  if (e.key === "/" && !typing) {
    e.preventDefault();
    $("find").focus();
  } else if (e.key === "ArrowDown" || e.key === "ArrowUp") {
    const list = [...$("content").querySelectorAll("nav button, .line, tbody button")];
    const focused = list.indexOf(document.activeElement);
    if (focused < 0 && !typing) return; // the keys scroll then
    const next = list[typing ? 0 : focused + (e.key === "ArrowDown" ? 1 : -1)];
    if (!next) return;
    e.preventDefault();
    next.focus();
    if (view !== "lines" && !(view === "devices" && narrow.matches)) choose(next.closest("[data-select]").dataset.select);
  }
});

// point shows the values at the time under the pointer.
function point(e) {
  const at = view === "devices" && e.type === "pointermove" && e.target.closest(".plot")?.querySelector(".chart")?.getBoundingClientRect();
  const time = at && history ? start() + Math.min(1, Math.max(0, (e.clientX - at.left) / at.width)) * span : null;
  if (time === pointed) return;
  pointed = time;
  render();
}
document.addEventListener("pointermove", point);
document.documentElement.addEventListener("pointerleave", point);

document.documentElement.lang = text.lang;
$("views").setAttribute("aria-label", text.viewsLabel);
$("views").append(...Object.entries(text.views).map(([name, label]) => h("button", { type: "button", "data-view": name }, label)));
$("find").placeholder = text.find;
$("find").setAttribute("aria-label", text.find);
try { if (views[localStorage.getItem("view")]) view = localStorage.getItem("view"); } catch { /* as above */ }
refresh().then(refreshHistory);
