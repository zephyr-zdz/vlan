"use strict";

const text = navigator.language.startsWith("zh") ? {
  lang: "zh-CN",
  columns: ["设备", "虚拟 IP", "连接方式", "经由", "延迟", "丢包"],
  direct: "直连", relay: "转发", none: "未连通", viaServer: "服务器",
  connected: "已连接服务器", disconnected: "服务器未连接", stopped: "节点未运行",
  unnamed: "等待服务器登记", empty: "还没有其他设备上线。",
  network: "虚拟网段", interface: "虚拟网卡", noInterface: "无（只转发）", observed: "公网地址", key: "本机公钥",
  copy: "点击复制", copied: "已复制",
  noNode: "这台电脑上没有正在运行的节点。请先启动：\nvlan node -config node.json",
  closed: "界面程序已退出，请重新运行 vlan-ui。",
} : {
  lang: "en",
  columns: ["Device", "Virtual IP", "Path", "Through", "Latency", "Loss"],
  direct: "Direct", relay: "Relayed", none: "Unreachable", viaServer: "server",
  connected: "Server connected", disconnected: "Server not connected", stopped: "Node not running",
  unnamed: "Waiting for the server", empty: "No other device has come online yet.",
  network: "Virtual network", interface: "Virtual interface", noInterface: "none (relay only)", observed: "Public address", key: "Public key",
  copy: "Click to copy", copied: "Copied",
  noNode: "No node is running on this computer. Start one first:\nvlan node -config node.json",
  closed: "The front end has exited. Run vlan-ui again.",
};

const $ = (id) => document.getElementById(id);
const pathClass = { direct: "good", relay: "warn", none: "bad" };

// All data goes in as text, never as HTML.
function element(tag, content, className = "") {
  const e = document.createElement(tag);
  e.className = className;
  e.append(content);
  return e;
}

function makeCopyable(button) {
  button.title = text.copy;
  button.addEventListener("click", async () => {
    const value = button.textContent;
    await navigator.clipboard.writeText(value);
    button.textContent = text.copied;
    setTimeout(() => { button.textContent = value; }, 900);
  });
  return button;
}

function setServer(label, className) {
  $("server").textContent = label;
  $("server").className = "state " + className;
}

function peerRow(p) {
  const row = document.createElement("tr");
  const ip = document.createElement("td");
  const button = element("button", p.ip);
  button.type = "button";
  ip.append(makeCopyable(button));
  const reachable = p.path !== "none";
  const via = p.path === "direct" ? p.endpoint : p.via === "server" ? text.viaServer : p.via;
  const ms = p.rtt_ns / 1e6;
  row.append(
    element("td", p.name),
    ip,
    element("td", text[p.path], pathClass[p.path]),
    element("td", via || "–"),
    element("td", reachable ? `${ms.toFixed(ms < 10 ? 1 : 0)} ms` : "–", "number"),
    element("td", reachable ? `${(100 * p.loss).toFixed(0)}%` : "–", "number"),
  );
  return row;
}

let shown = "";
function show(status) {
  $("notice").hidden = true;
  $("content").hidden = false;
  setServer(status.connected ? text.connected : text.disconnected, status.connected ? "good" : "bad");
  const current = JSON.stringify(status);
  if (current === shown) return; // keep focus and selection
  shown = current;
  $("name").textContent = status.name || text.unnamed;
  $("ip").hidden = !status.ip;
  $("ip").textContent = status.ip;
  $("peers").replaceChildren(...status.peers.map(peerRow));
  $("empty").hidden = status.peers.length > 0;
  $("details").replaceChildren(...[
    [text.network, status.network],
    [text.interface, status.interface || text.noInterface],
    [text.observed, status.observed.join(", ")],
    [text.key, status.key],
  ].flatMap(([name, value]) => [element("dt", name), element("dd", value || "–")]));
}

function showNotice(message) {
  shown = "";
  $("name").textContent = "VLAN";
  $("ip").hidden = true;
  $("content").hidden = true;
  $("notice").hidden = false;
  $("notice").textContent = message;
  setServer(text.stopped, "bad");
}

async function refresh() {
  try {
    const response = await fetch("status");
    if (response.ok) show(await response.json());
    else showNotice(text.noNode);
  } catch {
    showNotice(text.closed);
  }
  setTimeout(refresh, 2000);
}

document.documentElement.lang = text.lang;
$("empty").textContent = text.empty;
$("head").append(...text.columns.map((c, i) => element("th", c, i > 3 ? "number" : "")));
makeCopyable($("ip"));
refresh();
