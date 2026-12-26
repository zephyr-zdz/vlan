"use strict";

const text = navigator.language.startsWith("zh") ? {
  lang: "zh-CN",
  columns: ["设备", "虚拟 IP", "连接", "延迟", "丢包", "地址", "版本"],
  direct: "直连", lan: "局域网", nat: "在 NAT 后面", opened: (port) => `路由器已开放端口 ${port}`, region: "地区", version: "版本", old: "早于 v0.7.0", via: (name) => `经 ${name} 转发`, viaServer: "经服务器转发", none: "未连通",
  connected: "已连接服务器", disconnected: "服务器未连接", stopped: "节点未运行",
  offline: "连不上服务器。已有的连接不受影响，新的连接在它恢复之前可能连不上。",
  waiting: "等待加入",
  join: "这台设备还没有加入虚拟局域网。如果是新设备，请在 VPS 上运行（名字可以改）：",
  joinElse: "如果早就加入了，说明服务器没有运行，或者它的 UDP 端口被挡住了。",
  empty: "本机启动后还没有其他设备上线。",
  network: "虚拟网段", interface: "虚拟网卡", noInterface: "无（只转发）", observed: "公网地址", key: "本机公钥",
  copy: "复制", copied: "已复制", copyTitle: (value) => `点击复制 ${value}`,
  problems: {
    "no-access": "正在运行的节点属于另一个用户。请用安装它的用户运行 vlan-ui。",
    "stopped": "节点已经安装，但没有运行。先看日志找原因，再重新启动：",
    "server-only": "这台机器运行的是服务器，没有节点。",
    "not-installed": "这台电脑上没有节点。设置方法见：",
    "unknown": "读不到节点的状态：",
  },
  closed: "界面程序已退出，请重新运行 vlan-ui。",
} : {
  lang: "en",
  columns: ["Device", "Virtual IP", "Connection", "Latency", "Loss", "Address", "Version"],
  direct: "Direct", lan: "LAN", nat: "behind NAT", opened: (port) => `the router opened port ${port}`, region: "Region", version: "Version", old: "before v0.7.0", via: (name) => `Via ${name}`, viaServer: "Via the server", none: "Unreachable",
  connected: "Server connected", disconnected: "Server not connected", stopped: "Node not running",
  offline: "The server cannot be reached. Existing connections go on, new ones may fail until it is back.",
  waiting: "Waiting to be let in",
  join: "This device has not been let into the virtual LAN yet. If it is new, run this on the VPS. You can choose another name:",
  joinElse: "Otherwise the server is down or its UDP port is blocked.",
  empty: "No other device has been online since this one started.",
  network: "Virtual network", interface: "Virtual interface", noInterface: "none (relay only)", observed: "Public address", key: "Public key",
  copy: "Copy", copied: "Copied", copyTitle: (value) => `Click to copy ${value}`,
  problems: {
    "no-access": "The running node belongs to another user. Run vlan-ui as the user who installed it.",
    "stopped": "The node is installed but does not run. See the log for the reason, then start it again:",
    "server-only": "This machine runs the server and no node.",
    "not-installed": "No node runs on this computer. To set one up, see:",
    "unknown": "Cannot read the state of the node:",
  },
  closed: "The front end has exited. Run vlan-ui again.",
};

const sudo = navigator.userAgent.includes("Windows") ? "" : "sudo ";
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

// makeCopyable lets a button copy a value, which is its own text by default.
function makeCopyable(button, value) {
  button.type = "button";
  button.title = value ? text.copyTitle(value) : text.copy;
  let label = null;
  button.addEventListener("click", async () => {
    if (label !== null) return; // still shows that it was copied
    label = button.textContent;
    await navigator.clipboard.writeText(value || label);
    button.textContent = text.copied;
    setTimeout(() => { button.textContent = label; label = null; }, 900);
  });
  return button;
}

function commandLine(command) {
  const line = element("div", element("code", command), "command");
  line.append(makeCopyable(element("button", text.copy), command));
  return line;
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
  const reachable = p.path !== "none";
  const ms = p.rtt_ns / 1e6;
  const connection = {
    direct: [p.path === "direct" ? directText(p) : "", "good"],
    relay: [p.via === "server" ? text.viaServer : text.via(p.via), "warn"],
    none: [text.none, "bad"],
  }[p.path];
  const lossClass = p.loss >= 0.1 ? " bad" : p.loss >= 0.02 ? " warn" : "";
  row.append(
    cell(makeCopyable(element("button", p.name), p.name + ".vlan")),
    cell(makeCopyable(element("button", p.ip), p.ip)),
    cell(...connection),
    cell(reachable ? `${ms.toFixed(ms < 10 ? 1 : 0)} ms` : "–", "number"),
    cell(reachable ? `${(100 * p.loss).toFixed(0)}%` : "–", "number" + (reachable ? lossClass : "")),
    cell(p.path === "direct" ? p.endpoint : "–", "address"),
    cell(p.version || (reachable ? text.old : "–")),
  );
  row.title = [...(p.public || []), regionName(p.country)].filter(Boolean).join(", ");
  return row;
}

function setServer(label, className) {
  $("server").textContent = label;
  $("server").className = "state " + className;
}

function setNotice(message, commands = []) {
  $("notice").hidden = !message;
  $("message").textContent = message;
  $("commands").replaceChildren(...commands.map(commandLine));
}

let shown = "";
// changed reports whether there is something new to show. Otherwise the page stays as
// it is, which keeps the focus and the selection.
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
  $("name").textContent = member ? status.name : text.waiting;
  $("ip").hidden = !status.ip;
  $("ip").textContent = status.ip;
  if (!member) {
    setNotice(text.join, [`sudo vlan member add ${status.suggested_name} ${status.key}`]);
    $("commands").append(element("p", text.joinElse));
  } else {
    setNotice(status.connected ? "" : text.offline);
  }
  $("content").hidden = !member;
  $("peers").replaceChildren(...status.peers.map(peerRow));
  $("empty").hidden = status.peers.length > 0;
  $("details").replaceChildren(...[
    [text.network, status.network],
    [text.interface, status.interface || text.noInterface],
    [text.observed, status.observed.map((a) => (a.startsWith("[") || !status.behind_nat ? a : `${a} (${text.nat})`)).join(", ")],
    ...(status.mapped ? [["UPnP", text.opened(status.mapped.split(":").pop())]] : []),
    ...(regionName(status.country) ? [[text.region, regionName(status.country)]] : []),
    [text.version, status.version || text.old],
    [text.key, status.key],
  ].flatMap(([name, value]) => [element("dt", name), element("dd", value || "–")]));
}

function showProblem(message, commands) {
  if (!changed([message, commands])) return;
  $("name").textContent = "VLAN";
  $("ip").hidden = true;
  $("content").hidden = true;
  setNotice(message, commands);
  setServer(text.stopped, "bad");
}

async function refresh() {
  try {
    const response = await fetch("status");
    const status = await response.json();
    if (response.ok) {
      show(status);
    } else {
      const message = text.problems[status.problem];
      showProblem(status.problem === "unknown" ? `${message}\n${status.error}` : message, problemCommands[status.problem]);
    }
  } catch {
    showProblem(text.closed);
  }
  setTimeout(refresh, 2000);
}

document.documentElement.lang = text.lang;
$("empty").textContent = text.empty;
$("head").append(...text.columns.map((c, i) => element("th", c, i === 3 || i === 4 ? "number" : "")));
makeCopyable($("ip"));
refresh();
