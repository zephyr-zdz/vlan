"use strict";

const windows = navigator.userAgent.includes("Windows");
const text = navigator.language.startsWith("zh") ? {
  lang: "zh-CN",
  columns: ["设备", "虚拟 IP", "连接", "延迟", "丢包", "地址", "版本"],
  direct: "直连", lan: "局域网", nat: "在 NAT 后面", opened: (port) => `路由器已开放端口 ${port}`, region: "地区", version: "版本", old: "早于 v0.7.0", via: (name) => `经 ${name} 转发`, viaServer: "经服务器转发", none: "未连通",
  connected: "已连接服务器", disconnected: "服务器未连接", stopped: "节点未运行", unreadable: "读不到状态", exited: "界面已退出",
  offline: "连不上服务器。已有的连接不受影响，新的连接在它恢复之前可能连不上。",
  remembered: (time) => `设备的名字和地址是 ${time} 的。`,
  waiting: "等待加入",
  join: "这台设备还没有加入虚拟局域网。如果是新设备，请在 VPS 上运行（名字可以改）：",
  joinElse: "如果早就加入了，说明服务器没有运行，或者它的 UDP 端口被挡住了。",
  empty: "本机启动后还没有其他设备上线。",
  network: "虚拟网段", interface: "虚拟网卡", noInterface: "无（只转发）", userspace: "无（用 vlan nc 连接）", observed: "公网地址", key: "本机公钥",
  copy: "复制", copied: "已复制", copyFailed: "复制失败", copyTitle: (value) => `点击复制 ${value}`,
  problems: {
    "no-access": "正在运行的节点属于另一个用户。请用安装它的用户打开这个界面。",
    "stopped": "节点已经安装，但没有运行。先看日志找原因，再重新启动：",
    "server-only": "这台机器运行的是服务器，没有节点。",
    "not-installed": "这台电脑上没有节点。设置方法见：",
    "unknown": "读不到节点的状态：",
  },
  update: (service, frontEnd) => `后台服务是 ${service}，比这个界面（${frontEnd}）旧。在${windows ? "管理员" : ""}终端运行这条命令来更新，连接会中断片刻：`,
  closed: "界面程序已退出，请重新运行 vlan-ui。",
  services: "服务", serviceColumns: ["名称", "设备", "地址", "协议"], self: (name) => `${name}（本机）`,
  history: "最近 10 分钟的连接变化", exportHistory: "导出（隐去设备名）", ago: (m) => `${m} 分钟前`, now: "现在",
  names: {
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
  columns: ["Device", "Virtual IP", "Connection", "Latency", "Loss", "Address", "Version"],
  direct: "Direct", lan: "LAN", nat: "behind NAT", opened: (port) => `the router opened port ${port}`, region: "Region", version: "Version", old: "before v0.7.0", via: (name) => `Via ${name}`, viaServer: "Via the server", none: "Unreachable",
  connected: "Server connected", disconnected: "Server not connected", stopped: "Node not running", unreadable: "State unknown", exited: "Front end not running",
  offline: "The server cannot be reached. Existing connections go on, new ones may fail until it is back.",
  remembered: (time) => `Names and addresses are from ${time}.`,
  waiting: "Waiting to be let in",
  join: "This device has not been let into the virtual LAN yet. If it is new, run this on the VPS. You can choose another name:",
  joinElse: "Otherwise the server is down or its UDP port is blocked.",
  empty: "No other device has been online since this one started.",
  network: "Virtual network", interface: "Virtual interface", noInterface: "none (relay only)", userspace: "none (connect with vlan nc)", observed: "Public address", key: "Public key",
  copy: "Copy", copied: "Copied", copyFailed: "Not copied", copyTitle: (value) => `Click to copy ${value}`,
  problems: {
    "no-access": "The running node belongs to another user. Open this front end as the user who installed it.",
    "stopped": "The node is installed but does not run. See the log for the reason, then start it again:",
    "server-only": "This machine runs the server and no node.",
    "not-installed": "No node runs on this computer. To set one up, see:",
    "unknown": "Cannot read the state of the node:",
  },
  update: (service, frontEnd) => `The service runs ${service}, which is older than this front end, ${frontEnd}. To update it, run this in a terminal${windows ? " as administrator" : ""}. Connections stop for a moment:`,
  closed: "The front end has exited. Run vlan-ui again.",
  services: "Services", serviceColumns: ["Name", "Device", "Address", "Protocol"], self: (name) => `${name} (this device)`,
  history: "Connections in the last 10 minutes", exportHistory: "Export without names", ago: (m) => `${m} min ago`, now: "now",
  names: {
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

// All data goes in as text, never as HTML.
function element(tag, content, className = "") {
  const e = document.createElement(tag);
  e.className = className;
  e.append(content);
  return e;
}

const copying = new Map(); // buttons that show the result of a click, with their own text

// makeCopyable lets a button copy a value, which is its own text by default.
function makeCopyable(button, value) {
  button.type = "button";
  button.title = value ? text.copyTitle(value) : text.copy;
  if (value) button.dataset.copy = value; // not only in here, as update may change it
  button.addEventListener("click", async () => {
    if (copying.has(button)) return;
    copying.set(button, button.textContent);
    let result = text.copied;
    try {
      await navigator.clipboard.writeText(button.dataset.copy || copying.get(button));
    } catch {
      result = text.copyFailed; // the browser does not allow it
    }
    button.textContent = result;
    setTimeout(() => {
      button.textContent = copying.get(button);
      copying.delete(button);
    }, 900);
  });
  return button;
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
  if (copying.has(old)) copying.set(old, node.textContent); else update(old, [...node.childNodes]);
}

function setText(e, value) {
  if (copying.has(e)) copying.set(e, value); else if (e.textContent !== value) e.textContent = value;
}

function commandLine(command) {
  const line = element("div", element("code", command), "command");
  line.append(makeCopyable(element("button", text.copy), command));
  return line;
}

function milliseconds(ns) {
  const ms = ns / 1e6;
  return `${ms.toFixed(ms < 10 ? 1 : 0)} ms`;
}

function percent(share) {
  return `${(100 * share).toFixed(0)}%`;
}

// connection returns the label and the color of a path.
function connection(path, via) {
  return {
    direct: [text.direct, "good"],
    relay: [via === "server" ? text.viaServer : text.via(via), "warn"],
    none: [text.none, "bad"],
  }[path];
}

function cell(content, className) {
  return element("td", content, className);
}

// regionName turns the two letters of a country into its name.
function regionName(code) {
  if (!/^[A-Z]{2}$/.test(code || "")) return "";
  return new Intl.DisplayNames([text.lang], { type: "region" }).of(code);
}

function directText(p) {
  const family = p.endpoint.startsWith("[") ? "IPv6" : "IPv4";
  return [text.direct, family, ...(p.local ? [text.lan] : [])].join(" · ");
}

function peerRow(p) {
  const row = document.createElement("tr");
  row.dataset.key = p.key;
  const reachable = p.path !== "none";
  const lossClass = p.loss >= 0.1 ? " bad" : p.loss >= 0.02 ? " warn" : "";
  row.append(
    // The name does not always lead to the device.
    cell(makeCopyable(element("button", p.name), !p.name_problem || p.name_problem === "short-used" ? p.name + ".vlan" : p.ip)),
    cell(makeCopyable(element("button", p.ip), p.ip)),
    cell(...(p.path === "direct" ? [directText(p), "good"] : connection(p.path, p.via))),
    cell(reachable ? milliseconds(p.rtt_ns) : "–", "number"),
    cell(reachable ? percent(p.loss) : "–", "number" + (reachable ? lossClass : "")),
    cell(p.path === "direct" ? p.endpoint : "–", "address endpoint"),
    cell(p.version || (reachable ? text.old : "–")),
  );
  row.title = [...(p.public || []), regionName(p.country)].filter(Boolean).join(", ");
  return row;
}

// offerRow shows a service that the owner of a device lists. Only these two protocols
// become links, whatever the other device says.
function offerRow({ offer, device, ip }) {
  const row = document.createElement("tr");
  const address = `${ip}:${offer.port}`;
  let name = offer.name;
  let value = address;
  if (offer.protocol === "http" || offer.protocol === "https") {
    value = `${offer.protocol}://${address}/`;
    name = element("a", offer.name);
    name.href = value;
    name.target = "_blank";
    name.rel = "noopener noreferrer";
  }
  row.append(cell(name), cell(device), cell(makeCopyable(element("button", value), value)), cell(offer.protocol, "address"));
  return row;
}

function showOffers(status) {
  const all = [
    ...(status.offers || []).map((offer) => ({ offer, device: text.self(status.name), ip: status.ip })),
    ...status.peers.flatMap((p) => (p.offers || []).map((offer) => ({ offer, device: p.name, ip: p.ip }))),
  ];
  all.sort((a, b) => a.offer.name.localeCompare(b.offer.name) || a.device.localeCompare(b.device));
  $("services").hidden = all.length === 0;
  update($("offers"), all.map(offerRow));
}

function svg(tag, attributes) {
  const e = document.createElementNS("http://www.w3.org/2000/svg", tag);
  for (const [name, value] of Object.entries(attributes)) e.setAttribute(name, value);
  return e;
}

const clock = new Intl.DateTimeFormat(text.lang, { hour: "2-digit", minute: "2-digit", second: "2-digit", hour12: false });
const dateTime = new Intl.DateTimeFormat(text.lang, { dateStyle: "medium", timeStyle: "short" });
const opened = new Set(); // devices whose changes are unfolded

// timeline draws the paths to a device over time and lists the changes below. The scale
// always covers the same time, so that the bars of all devices can be compared.
function timeline(peer, from, to) {
  const x = (time) => Math.max(0, (1000 * (Date.parse(time) - from)) / (to - from));
  const bar = svg("svg", { viewBox: "0 0 1000 18", preserveAspectRatio: "none", role: "img" });
  const labels = [];
  peer.changes.forEach((c, i) => {
    const start = x(c.time);
    const end = i + 1 < peer.changes.length ? x(peer.changes[i + 1].time) : 1000;
    const [label, color] = connection(c.path, c.via);
    // A short interruption is what people look for, so it is never thinner than this.
    const part = svg("rect", { x: start, y: 0, width: Math.max(end - start, 3), height: 18, class: color });
    const title = svg("title", {});
    title.textContent = `${clock.format(new Date(c.time))} ${label}`;
    part.append(title);
    bar.append(part);
    labels.push(label);
  });
  // Loss shows as a mark at the bottom of the bar, in the color of the background.
  for (const s of peer.samples) {
    if (s.loss < 0.02) continue;
    const height = Math.min(14, 3 + 40 * s.loss);
    bar.append(svg("rect", { x: x(s.time), y: 18 - height, width: 1.5, height, class: "loss" }));
  }
  bar.setAttribute("aria-label", labels.join(", "));

  const details = element("details", "", "timeline");
  const summary = element("summary", element("span", peer.name));
  summary.append(bar);
  const list = document.createElement("ol");
  for (const c of peer.changes.toReversed()) {
    const [label, color] = connection(c.path, c.via);
    const item = element("li", element("time", clock.format(new Date(c.time))));
    item.append(element("span", label, color), ` · ${(text.reasons[c.reason] || (() => c.reason))(c)}`);
    list.append(item);
  }
  details.append(summary, list);
  details.open = opened.has(peer.name);
  details.addEventListener("toggle", () => {
    if (details.open) opened.add(peer.name); else opened.delete(peer.name);
  });
  return details;
}

const historyMinutes = 10;

function showHistory(history) {
  const to = Date.parse(history.to);
  const from = to - historyMinutes * 60000;
  $("history").hidden = history.peers.length === 0;
  const scale = element("p", element("span", text.ago(historyMinutes)), "scale");
  scale.append(element("span", text.ago(historyMinutes / 2)), element("span", text.now));
  $("timelines").replaceChildren(...history.peers.map((p) => timeline(p, from, to)), scale);
}

// refreshHistory leaves the section alone while someone uses it.
async function refreshHistory() {
  const section = $("history");
  if (!$("content").hidden && !section.matches(":hover") && !section.querySelector(":focus-visible")) {
    try {
      const response = await fetch("history");
      if (response.ok) showHistory(await response.json()); else section.hidden = true; // an older node
    } catch {
      section.hidden = true;
    }
  }
  setTimeout(refreshHistory, 5000);
}

function setServer(label, className) {
  setText($("server"), label);
  $("server").className = "state " + className;
}

function setNotice(message, commands = []) {
  $("notice").hidden = !message;
  setText($("message"), message);
  update($("commands"), commands.map(commandLine));
}

let shown = "";
// changed reports whether there is something new to show.
function changed(content) {
  const current = JSON.stringify(content);
  if (current === shown) return false;
  shown = current;
  return true;
}

function show(status) {
  if (!changed(status)) return;
  const member = status.name !== "";
  setServer(status.connected ? text.connected : text.disconnected, status.connected ? "good" : "bad");
  setText($("name"), member ? status.name : text.waiting);
  $("ip").hidden = !status.ip;
  setText($("ip"), status.ip);
  if (!member) {
    setNotice(text.join, [`sudo vlan member add ${status.suggested_name} ${status.key}`]);
    $("commands").append(element("p", text.joinElse));
  } else {
    const names = status.peers.filter((p) => text.names[p.name_problem]).map((p) => text.names[p.name_problem](p));
    const offline = status.connected ? [] : [text.offline];
    if (offline.length && status.remembered) offline.push(text.remembered(dateTime.format(new Date(status.remembered))));
    const old = status.update ? [text.update(status.version || text.old, status.front_end)] : [];
    setNotice([...offline, ...names, ...old].join("\n"), status.update ? [status.update] : []);
  }
  $("content").hidden = !member;
  update($("peers"), status.peers.map(peerRow));
  $("empty").hidden = status.peers.length > 0;
  if (member) showOffers(status); else $("services").hidden = $("history").hidden = true;
  update($("details"), [
    [text.network, status.network],
    [text.interface, status.interface || (status.userspace ? text.userspace : text.noInterface)],
    [text.observed, status.observed.map((a) => (a.startsWith("[") || !status.behind_nat ? a : `${a} (${text.nat})`)).join(", ")],
    ...(status.mapped ? [["UPnP", text.opened(status.mapped.split(":").pop())]] : []),
    ...(regionName(status.country) ? [[text.region, regionName(status.country)]] : []),
    [text.version, status.version || text.old],
    [text.key, status.key],
  ].flatMap(([name, value]) => [element("dt", name), element("dd", value || "–")]));
}

function showProblem(message, commands, label = text.stopped, className = "bad") {
  if (!changed([message, commands])) return;
  setText($("name"), "VLAN");
  $("ip").hidden = true;
  for (const id of ["content", "services", "history"]) $(id).hidden = true;
  setNotice(message, commands);
  setServer(label, className);
}

async function refresh() {
  try {
    const response = await fetch("status");
    const status = await response.json();
    if (response.ok) {
      show(status);
    } else {
      const message = text.problems[status.problem];
      let commands = problemCommands[status.problem];
      if (status.by_user && status.problem === "stopped") commands = commands.map((c) => c.replace(/^sudo /, ""));
      // The node may well be running if it only cannot be read.
      if (status.problem === "unknown") showProblem(`${message}\n${status.error}`, commands, text.unreadable, "warn");
      else if (status.problem === "no-access") showProblem(message, commands, text.unreadable, "warn");
      else showProblem(message, commands);
    }
  } catch {
    showProblem(text.closed, [], text.exited);
  }
  setTimeout(refresh, 2000);
}

document.documentElement.lang = text.lang;
$("empty").textContent = text.empty;
$("head").append(...text.columns.map((c, i) => element("th", c, i === 3 || i === 4 ? "number" : "")));
$("services-title").textContent = text.services;
$("services-head").append(...text.serviceColumns.map((c) => element("th", c)));
$("history-title").textContent = text.history;
$("export").textContent = text.exportHistory;
makeCopyable($("ip"));
refresh().then(refreshHistory);
