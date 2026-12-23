"use strict";
function newID() {
  const bytes = new Uint8Array(16);
  crypto.getRandomValues(bytes);
  return Array.from(bytes, (b) => b.toString(16).padStart(2, "0")).join("");
}
const $ = (s, root = document) => root.querySelector(s);
const el = (tag, text, cls) => {
  const n = document.createElement(tag);
  if (text !== undefined) n.textContent = text;
  if (cls) n.className = cls;
  return n;
};
let user,
  nodes = { backends: [], gateways: [] },
  state,
  page = "overview",
  summary = { latest: {}, events: [] },
  trend = { node: "", points: [] },
  current = "",
  timer,
  editing;
let sessionDeadline = 0,
  sessionTimer,
  activityTimer,
  lastActivityRequest = 0;
const sessionTimeoutMessage = "长时间未操作，请重新登录";
let syncTimer, syncRequest, synchronization = { nodes: [], groups: [] };
const syncTargets = new Map();
let managementGroups = [], managementKey = "", managementReadOnly = true, managementReason = "正在确认主节点";
let refreshSerial = 0, trendNode = "", auditNode = "";
let pageController, refreshPending = false, trendRequest;
let pageReveal;
const managementPages = new Set(["records", "blocks", "zones", "routing", "views", "policies", "backup"]);
const managementPaths = new Set(["/api/state", "/api/preview", "/api/backup", "/api/backup/preview", "/api/backup/restore"]);
const recordPageSizes = [25, 50, 100, 200];
const recordTextOrder = new Intl.Collator("zh-CN", {numeric: true, sensitivity: "base"});
const recordColumns = [
  { key: "name", label: "域名", required: true, value: (r) => r.name },
  { key: "view", label: "视图", initial: true, value: (r) => r.view || "默认" },
  { key: "type", label: "类型", required: true, value: (r) => badge(r.type) },
  { key: "value", label: "记录", required: true, value: (r) => r.value },
  { key: "ttl", label: "TTL", initial: true, value: (r) => r.ttl },
  { key: "owner", label: "负责人", value: (r) => r.owner || "—" },
  { key: "project", label: "项目", value: (r) => r.project || "—" },
  { key: "remark", label: "备注", value: (r) => r.remark || "—" },
  { key: "created_by", label: "操作员", value: (r) => r.created_by || "—" },
  { key: "status", label: "状态", required: true, value: recordStatusCell },
  { key: "created_at", label: "创建时间", value: (r) => recordTime(r.created_at) },
  { key: "updated_at", label: "修改时间", value: (r) => recordTime(r.updated_at) },
];
const blockColumns = ["name", "view", "remark", "created_by", "status", "created_at", "updated_at"].map(key => ({
  ...recordColumns.find(column => column.key === key),
  initial: ["view", "remark", "created_by"].includes(key),
}));
const recordList = createList("records", recordColumns);
const blockList = createList("blocks", blockColumns);
const pages = [
  ["overview", "◫", "运行总览"],
  ["records", "≡", "域名与记录"],
  ["blocks", "⊗", "域名屏蔽"],
  ["routing", "⇄", "上游与转发"],
  ["zones", "◇", "解析区域"],
  ["views", "◉", "解析视图"],
  ["policies", "⊘", "访问策略"],
  ["nodes", "▦", "节点管理"],
  ["diagnose", "⌕", "解析诊断"],
  ["audit", "↺", "操作审计"],
  ["backup", "↓", "备份与恢复"],
];
async function api(path, options = {}) {
  const requestingUser = user;
  const r = await fetch(path, {
    ...options,
    headers: { "Content-Type": "application/json", ...options.headers },
  });
  const text = await r.text();
  let value;
  try {
    value = JSON.parse(text);
  } catch {
    value = { error: text };
  }
  if (r.status === 401 && path !== "/api/login") {
    const expired =
      String(value.error || "").trim() === sessionTimeoutMessage ||
      (requestingUser === user && user && Date.now() >= sessionDeadline);
    const message = expired ? sessionTimeoutMessage : "请重新登录";
    if (requestingUser === user) showLogin(expired || user ? message : "");
    throw Error(message);
  }
  if (!r.ok) throw Error(value.error || `请求失败 ${r.status}`);
  if (path.startsWith("/api/node?")) {
    const query = new URLSearchParams(path.split("?")[1]);
    if (query.get("scope") === "management" && query.get("node") === current && (!query.get("group") || query.get("group") === managementKey)) {
      const readOnly = r.headers.get("X-HM-Read-Only");
      if (readOnly !== null) {
        managementReadOnly = readOnly === "true";
        managementReason = decodeURIComponent((r.headers.get("X-HM-Read-Reason") || "").replace(/\+/g, " "));
        const group = managementGroups.find(group => group.key === managementKey);
        if (group) { group.master = r.headers.get("X-HM-Management-Master") || ""; group.read_node = r.headers.get("X-HM-Sync-Node") || group.read_node; }
        updateManagementHeader();
      }
    }
  }
  if (path.startsWith("/api/node?") && options.method && options.method !== "GET") {
    const route = new URLSearchParams(path.split("?")[1]).get("path");
    if (["/api/state", "/api/backup/restore", "/api/ha/switch"].includes(route)) {
      const command = JSON.parse(options.body || "{}");
      const node = r.headers.get("X-HM-Sync-Node") || current;
      const revision = value.revision || command.revision || command.expected + 1;
      if (Number.isFinite(revision)) syncTargets.set(node, Math.max(syncTargets.get(node) || 0, revision));
      showSyncStatus("syncing");
      updateSynchronization();
    }
  }
  return value;
}

function showSyncStatus(status, details = "") {
  const popup = $("#sync-status");
  if (!popup) return;
  const labels = { syncing: "正在同步", checking: "正在核对数据", offline: "节点失联", conflict: "数据不一致", error: "同步异常", unknown: "同步状态未知" };
  popup.hidden = status === "synced";
  popup.dataset.state = ["syncing", "checking"].includes(status) ? "pending" : "error";
  $("#sync-status-text").textContent = labels[status] || "同步状态未知";
  popup.title = details;
  document.body.classList.toggle("has-sync-status", !popup.hidden);
}

async function updateSynchronization() {
  clearTimeout(syncTimer);
  if (!user) return;
  if (syncRequest) return syncRequest;
  const account = user;
  syncRequest = (async () => {
    let interval = 2000;
    try {
      const data = await api("/api/sync-status");
      if (user !== account) return;
      synchronization = data;
      updateManagement(data.management || []);
      interval = data.interval_ms;
      const states = data.groups.map(group => group.state);
      for (const [node, revision] of syncTargets) {
        const group = data.groups.find(group => group.nodes.includes(node));
        if (group?.state === "synced" && group.revision >= revision) syncTargets.delete(node);
        else states.push("syncing");
      }
      const priority = ["conflict", "offline", "error", "unknown", "checking", "syncing"];
      const status = priority.find(status => states.includes(status)) || "synced";
      showSyncStatus(status, data.groups.filter(group => group.state !== "synced").map(group => `${group.id} · ${group.nodes.join("、")}`).join("\n"));
      if (page === "nodes") updateNodeStatuses();
    } catch {
      if (user === account) showSyncStatus("unknown");
    } finally {
      syncRequest = undefined;
      if (user === account) syncTimer = setTimeout(updateSynchronization, Math.max(1000, interval || 2000));
      else if (user) syncTimer = setTimeout(updateSynchronization, 0);
    }
  })();
  return syncRequest;
}
const messagePopup = $("#message");
const messageText = $("#message-text");
let messageTimer = null,
  messageFadeTimer = null,
  messageRemaining = 0,
  messageStarted = 0;

function clearMessageTimers() {
  clearTimeout(messageTimer);
  clearTimeout(messageFadeTimer);
  messageTimer = messageFadeTimer = null;
}
function closeMessage() {
  clearMessageTimers();
  messageRemaining = 0;
  messagePopup.hidden = true;
  messagePopup.classList.remove("leaving");
  messageText.textContent = "";
}
function fadeMessage() {
  messageTimer = null;
  messageRemaining = 0;
  messagePopup.classList.add("leaving");
  messageFadeTimer = setTimeout(closeMessage, 250);
}
function resumeMessage() {
  if (messagePopup.hidden || messageTimer !== null || messageFadeTimer !== null) return;
  messageStarted = performance.now();
  messageTimer = setTimeout(fadeMessage, messageRemaining);
}
function pauseMessage() {
  if (messagePopup.hidden) return;
  if (messageTimer !== null) {
    messageRemaining = Math.max(0, messageRemaining - (performance.now() - messageStarted));
  }
  clearMessageTimers();
  messagePopup.classList.remove("leaving");
}
function syncMessageSurface() {
  const parent = $("dialog[open]") || document.body;
  if (messagePopup.parentElement !== parent) parent.append(messagePopup);
}
function notice(text, success = false) {
  clearMessageTimers();
  syncMessageSurface();
  messageText.textContent = text;
  messagePopup.className = success ? "success" : "";
  messagePopup.hidden = false;
  messageRemaining = 5000;
  if (!matchMedia("(any-hover: hover)").matches || !messagePopup.matches(":hover")) {
    resumeMessage();
  }
}
function nodeAPI(path, options = {}, node = current) {
  const query = new URLSearchParams({node, path});
  if (managementPaths.has(path)) {
    const group = managementGroups.find(group => group.key === managementKey && group.members.includes(node)) || managementGroups.find(group => group.members.includes(node));
    query.set("scope", "management");
    if (group) query.set("group", group.key);
  }
  return api("/api/node?" + query, options);
}
function businessEditable() { return editable() && !managementReadOnly && !!state; }
function requireBusinessWrite() { if (!businessEditable()) throw Error(managementReason || "当前管理对象只读，请刷新后重试"); }

function updateManagement(groups) {
  managementGroups = groups;
  const previous = managementReadOnly;
  const selected = groups.find(group => group.key === managementKey) || groups.find(group => group.members.includes(current)) || (!managementKey ? groups[0] : null);
  if (selected) {
    managementKey = selected.key;
    if (!selected.members.includes(current)) current = selected.anchor;
    managementReadOnly = selected.read_only;
    managementReason = selected.reason;
  } else { managementReadOnly = true; managementReason = "管理对象不可用，请检查后端连接"; }
  const select = $("#backend");
  select.replaceChildren(...groups.map(group => { const option = new Option(group.label, group.key); return option; }));
  select.value = managementKey;
  updateManagementHeader();
  if (previous !== managementReadOnly && managementPages.has(page) && state && !refreshPending && !$("dialog[open]")) render();
  const submit = $("#editor [type=submit]");
  if (submit && managementPages.has(page) && (managementReadOnly || previous !== managementReadOnly)) submit.disabled = !businessEditable();
}
function updateManagementHeader() {
  const relevant = managementPages.has(page);
  const group = managementGroups.find(group => group.key === managementKey);
  $("#management-picker").hidden = !relevant || managementGroups.length < 2;
  $("#management-status").hidden = !relevant;
  $("#management-status").textContent = group?.master ? `主节点 ${group.master}${managementReadOnly ? " · 只读" : ""}` : "当前无可写主节点";
  const warning = $("#management-warning");
  warning.hidden = !relevant || !managementReadOnly;
  warning.textContent = managementReason + (group?.read_node ? `。当前查看 ${group.read_node} 的数据。` : "");
}
function nodeSelect(value, changed, candidates = nodes.backends) {
  const label = el("label", undefined, "node-picker");
  const select = el("select"); select.name = "node";
  for (const node of candidates) select.add(new Option(node.name, node.name));
  select.value = candidates.some(node => node.name === value) ? value : candidates[0]?.name || "";
  select.onchange = () => changed?.(select.value);
  label.append(el("span", "目标节点"), select);
  return label;
}
function editable() {
  return user?.role === "admin";
}
function control() {
  return user?.role === "admin" || user?.role === "operator";
}
function button(text, fn, cls) {
  const b = el("button", text, cls);
  b.type = "button";
  b.onclick = () =>
    Promise.resolve()
      .then(fn)
      .catch((e) => notice(e.message));
  return b;
}
function panel(title, actions = []) {
  const p = el("section", undefined, "panel"),
    bar = el("div", undefined, "toolbar");
  bar.append(el("h2", title));
  const a = el("div", undefined, "actions");
  a.append(...actions);
  bar.append(a);
  p.append(bar);
  return p;
}
function table(head, rows) {
  const wrap = el("div", undefined, "table-wrap"),
    t = el("table"),
    th = el("thead"),
    tr = el("tr");
  head.forEach((header) => {
    const cell = el("th");
    if (header instanceof Node) cell.append(header);
    else cell.textContent = header;
    tr.append(cell);
  });
  th.append(tr);
  t.append(th);
  const body = el("tbody");
  rows.forEach((row) => {
    const tr = el("tr");
    row.forEach((v) => {
      const td = el("td");
      if (v instanceof Node) td.append(v);
      else td.textContent = v ?? "—";
      tr.append(td);
    });
    body.append(tr);
  });
  t.append(body);
  wrap.append(t);
  if (!rows.length) wrap.append(el("div", "没有匹配的数据", "empty"));
  return wrap;
}
function badge(text, good) {
  return el(
    "span",
    text,
    "badge " + (good === true ? "good" : good === false ? "bad" : ""),
  );
}
function showLogin(message = "") {
  ++refreshSerial;
  pageController?.abort();
  trendRequest?.abort();
  cancelPageReveal();
  summary = { latest: {}, events: [] }; trend = { node: "", points: [] };
  managementGroups = []; managementKey = ""; current = ""; state = null;
  managementReadOnly = true; managementReason = "正在确认主节点";
  clearTimeout(syncTimer);
  syncTargets.clear();
  synchronization = { nodes: [], groups: [] };
  showSyncStatus("synced");
  user = undefined;
  sessionDeadline = 0;
  lastActivityRequest = 0;
  clearTimeout(sessionTimer);
  clearTimeout(activityTimer);
  activityTimer = undefined;
  document.querySelectorAll("dialog[open]").forEach((dialog) => dialog.close());
  resetRecordView();
  if (!$("#app").hidden) loginMemory.reset();
  $("#login").hidden = false;
  $("#app").hidden = true;
  loginMemory.restore();
  clearInterval(timer);
  if (message) notice(message);
}
function scheduleSessionCheck(delay) {
  clearTimeout(sessionTimer);
  sessionTimer = setTimeout(checkSession, Math.min(delay, 2147483647));
}
function updateSessionDeadline(info) {
  sessionDeadline = Math.max(sessionDeadline, Date.now() + info.idle_remaining_ms);
  scheduleSessionCheck(sessionDeadline - Date.now());
}
async function checkSession() {
  const currentUser = user;
  if (!currentUser) return;
  if (Date.now() < sessionDeadline) {
    scheduleSessionCheck(sessionDeadline - Date.now());
    return;
  }
  try {
    const info = await api("/api/me");
    if (user === currentUser) updateSessionDeadline(info);
  } catch {
    if (user === currentUser) scheduleSessionCheck(5000);
  }
}
async function sendActivity() {
  activityTimer = undefined;
  const currentUser = user;
  if (!currentUser) return;
  lastActivityRequest = Date.now();
  try {
    const info = await api("/api/session/activity", { method: "POST" });
    if (user === currentUser) updateSessionDeadline(info);
  } catch {
    // 网络错误时，下次实际操作会重新报告活动。
  }
}
function reportActivity(event) {
  if (!event.isTrusted || !user || $("#app").hidden || event.target.closest?.("#logout")) return;
  if (activityTimer !== undefined) return;
  const now = Date.now();
  const delay = sessionDeadline - now > 1000 ? lastActivityRequest + 1000 - now : 0;
  if (delay > 0) activityTimer = setTimeout(sendActivity, delay);
  else void sendActivity();
}
async function boot() {
  const brand = await api("/api/brand");
  document.title = brand.title;
  const remark = brand.remark || "";
  const subtitle = remark.trim() ? remark : "网络基础设施";
  $("#login-subtitle").textContent = subtitle;
  $("#sidebar-subtitle").textContent = subtitle;
  $("#login-version").textContent = `版本 ${brand.version}`;
  $("#platform-version").textContent = `控制器 ${brand.version}`;
  try {
    user = await api("/api/me");
    await start();
  } catch (err) {
    if (user) showLogin(err.message);
  }
}
async function start() {
  updateSessionDeadline(user);
  nodes = await api("/api/nodes");
  nodes.gateways ||= [];
  await updateSynchronization();
  $("#identity").textContent = user.name;
  $("#nav").replaceChildren(
    ...pages.map(([id, icon, title]) => {
      const b = button("", () => navigate(id));
      b.dataset.page = id;
      b.append(el("span", icon), el("span", title));
      return b;
    }),
  );
  $("#login").hidden = true;
  $("#app").hidden = false;
  await refresh();
  clearInterval(timer);
  timer = setInterval(async () => {
    try {
      if (["overview", "nodes"].includes(page)) await refresh({background: true});
    } catch (e) {
      notice(e.message);
    }
  }, 10000);
}
async function refresh({background = false} = {}) {
  if (background && refreshPending) return;
  pageController?.abort();
  const controller = new AbortController();
  pageController = controller;
  refreshPending = true;
  const serial = ++refreshSerial, activePage = page, target = current, account = user;
  const valid = () => !controller.signal.aborted && serial === refreshSerial && activePage === page && target === current && account === user;
  if (!background && !$("dialog[open]")) showPageLoading();
  try {
    if (managementPages.has(activePage)) {
      try {
        const next = await nodeAPI("/api/state", {signal: controller.signal}, target);
        if (!valid()) return;
        state = next;
      } catch (err) {
        if (!valid()) return;
        managementReadOnly = true; managementReason = err.message;
        state ||= {records: []};
      }
    } else if (["overview", "nodes"].includes(activePage)) {
      const [next] = await Promise.all([
        api("/api/summary", {signal: controller.signal}),
        activePage === "overview" ? loadTrend(controller.signal) : Promise.resolve(),
      ]);
      if (!valid()) return;
      summary = next;
    }
    if (!valid()) return;
    markUpdated();
    if (background && activePage === "nodes") updateNodeStatuses();
    else if (!background || !$("dialog[open]")) await render();
  } catch (err) {
    if (!valid() || err.name === "AbortError") return;
    if (!background && !$("dialog[open]")) showPageLoading("加载失败，请点击刷新重试。");
    throw err;
  } finally {
    if (serial === refreshSerial) {
      refreshPending = false;
      $("#content").removeAttribute("aria-busy");
    }
  }
}
async function loadTrend(signal) {
  trendRequest?.abort();
  const controller = new AbortController(), account = user;
  trendRequest = controller;
  const cancel = () => controller.abort();
  signal?.addEventListener("abort", cancel, {once: true});
  if (signal?.aborted) controller.abort();
  const candidates = [...nodes.backends, ...nodes.gateways];
  const node = candidates.find(node => node.name === trendNode)?.name || candidates[0]?.name || "";
  trendNode = node;
  try {
    if (!node) { trend = {node: "", points: []}; return; }
    const next = await api("/api/trend?" + new URLSearchParams({node, points: "600"}), {signal: controller.signal});
    if (!controller.signal.aborted && trendNode === node && page === "overview" && user === account) trend = next;
  } finally {
    signal?.removeEventListener("abort", cancel);
    if (trendRequest === controller) trendRequest = undefined;
  }
}
function markUpdated() {
  $("#updated").textContent = "更新于 " + new Date().toLocaleTimeString();
}
function navigate(id) {
  page = id;
  refresh().catch(err => notice(err.message));
}
function renderHeader() {
  updateManagementHeader();
  const item = pages.find((p) => p[0] === page);
  $("#page-title").textContent = item[2];
  document
    .querySelectorAll("#nav button")
    .forEach((n) => n.classList.toggle("active", n.dataset.page === page));
}
function showPageLoading(message = "") {
  cancelPageReveal();
  renderHeader();
  if (message) {
    const error = el("p", message, "help"); error.setAttribute("role", "alert");
    $("#content").replaceChildren(error);
    $("#content").removeAttribute("aria-busy");
    return;
  }
  const loading = el("div", undefined, "page-skeleton");
  loading.setAttribute("role", "status");
  loading.setAttribute("aria-label", "内容加载中");
  const placeholder = (kind = "") => {
    const box = el("section", undefined, "panel skeleton-panel" + (kind ? " skeleton-" + kind : ""));
    box.setAttribute("aria-hidden", "true");
    box.append(el("div", undefined, "skeleton-surface"));
    return box;
  };
  if (page === "overview") {
    const cards = el("div", undefined, "cards");
    for (let index = 0; index < 5; index++) cards.append(placeholder("stat"));
    loading.append(cards, placeholder("chart"), placeholder(), placeholder());
  } else if (page === "routing") {
    loading.append(placeholder(), placeholder(), placeholder());
  } else if (page === "backup") {
    const grid = el("div", undefined, "backup-grid");
    grid.append(placeholder());
    if (editable() && !managementReadOnly) grid.append(placeholder());
    loading.append(grid);
  } else {
    const kinds = {records: "records", blocks: "records", nodes: "nodes", diagnose: "form"};
    loading.append(placeholder(kinds[page] || ""));
  }
  $("#content").replaceChildren(loading);
  $("#content").setAttribute("aria-busy", "true");
}
function cancelPageReveal() {
  if (!pageReveal) return;
  const previous = pageReveal;
  pageReveal = undefined;
  clearTimeout(previous.timeout);
  previous.skeleton.removeEventListener("animationend", previous.onEnd);
  previous.skeleton.remove();
  previous.items.forEach(item => item.classList.remove("page-reveal-item"));
  previous.content.classList.remove("page-revealing");
}
function replacePageContent(...children) {
  const content = $("#content");
  const skeleton = Array.from(content.children).find(item => item.classList.contains("page-skeleton") && !item.classList.contains("page-skeleton-outgoing"));
  cancelPageReveal();
  content.replaceChildren(...children);
  content.removeAttribute("aria-busy");
  return skeleton;
}
function revealPageContent(skeleton) {
  if (!skeleton || window.matchMedia("(prefers-reduced-motion: reduce)").matches) return;
  const content = $("#content"), items = Array.from(content.children);
  if (!items.length) return;
  const reveal = {content, skeleton, items};
  const finish = () => { if (pageReveal === reveal) cancelPageReveal(); };
  reveal.onEnd = event => {
    if (event.target === skeleton && event.animationName === "page-skeleton-fade") finish();
  };
  pageReveal = reveal;
  skeleton.removeAttribute("role");
  skeleton.removeAttribute("aria-label");
  skeleton.setAttribute("aria-hidden", "true");
  skeleton.classList.add("page-skeleton-outgoing");
  skeleton.addEventListener("animationend", reveal.onEnd);
  content.classList.add("page-revealing");
  items.forEach(item => item.classList.add("page-reveal-item"));
  content.append(skeleton);
  // 关闭动画或页面在后台时，也回收过渡层。
  reveal.timeout = setTimeout(finish, 350);
}
function render() {
  renderHeader();
  if (page === "audit") return audit();
  const skeleton = replacePageContent();
  switch (page) {
    case "overview":
      overview();
      break;
    case "blocks":
      records(blockList);
      break;
    case "records":
      records();
      break;
    case "zones":
      jsonSection(
        "解析区域",
        "zones",
        "每个区域可关联解析视图。完整管理的区域内，不存在的记录由本系统直接响应。",
      );
      break;
    case "routing":
      routing();
      break;
    case "views":
      jsonSection(
        "解析视图",
        "views",
        "按来源网段依次匹配视图。缓存和查询按原始客户端地址隔离。",
      );
      break;
    case "policies":
      jsonSection(
        "域名访问策略",
        "policies",
        "支持 allow、refuse、nxdomain、address。较长域名后缀优先，同长度按列表顺序匹配。",
      );
      break;
    case "nodes":
      nodePage();
      break;
    case "diagnose":
      diagnose();
      break;
    case "backup":
      backup();
      break;
  }
  revealPageContent(skeleton);
}
function cacheWindowPresentation(window = summary.cache_window) {
  const coverage = seconds => {
    const minutes = Math.floor(seconds / 60);
    if (minutes < 1) return "不足1分钟";
    if (minutes < 60) return `${minutes}分钟`;
    const hours = Math.floor(minutes / 60), rest = minutes % 60;
    return `${hours}小时${rest ? `${rest}分钟` : ""}`;
  };
  const value = key => window?.available && /^\d+$/.test(window[key] || "") ? BigInt(window[key]).toLocaleString() : "—";
  let subtitle = "最近24小时";
  if (!window || !window.available) subtitle += window?.expected === 0 ? " · 未纳管网关" : " · 数据不可用";
  else if (window.reporting < window.expected) subtitle += " · 部分网关缺失";
  else if (!window.complete) subtitle += ` · ${window.expected > 1 ? "最短覆盖" : "已覆盖"}${coverage(window.covered_seconds)}`;
  const details = (window?.nodes || []).map(node => `${node.name}：${!node.available ? node.reason : node.complete ? "最近24小时（10秒粒度）" : `已覆盖${coverage(node.covered_seconds)}`}`).join("\n");
  return {blocked: value("blocked"), hits: value("cache_hits"), stale: value("stale"), subtitle, details};
}
function overview() {
  const latest = Object.entries(summary.latest).map(([name, sample]) => ({
      name,
      ...sample,
    })),
    healthy = latest.filter((x) => !x.error);
  const cacheWindow = cacheWindowPresentation();
  const cards = el("div", undefined, "cards");
  const windowData = summary.cache_window;
  const reporting = windowData?.blocked_reporting || 0;
  const blockSubtitle = !reporting ? "最近24小时 · 数据不可用"
    : reporting < windowData.expected ? "最近24小时 · 部分网关缺失" : cacheWindow.subtitle;
  [
    ["纳管节点", nodes.backends.length + nodes.gateways.length, "网关与后端"],
    [
      "请求速率",
      healthy.reduce((a, x) => a + (x.qps || 0), 0).toFixed(1),
      "各节点处理速率之和 · 次/秒",
    ],
    ["缓存命中", cacheWindow.hits, cacheWindow.subtitle, cacheWindow.details],
    ["过期缓存响应", cacheWindow.stale, cacheWindow.subtitle, cacheWindow.details],
    ["屏蔽请求", cacheWindow.blocked, blockSubtitle],
  ].forEach(([name, value, sub, details]) => {
    const c = el("div", undefined, "card");
    if (details) c.title = details;
    c.append(el("p", name), el("strong", value), el("small", sub));
    cards.append(c);
  });
  $("#content").append(cards);
  const picker = nodeSelect(trendNode, async value => {
    trendNode = value; trend = {node: value, points: []}; chart(canvas, value);
    try { await loadTrend(pageController?.signal); if (canvas.isConnected) chart(canvas, trendNode); }
    catch (err) { if (err.name !== "AbortError" && canvas.isConnected) notice(err.message); }
  }, [...nodes.backends, ...nodes.gateways]);
  trendNode = picker.querySelector("select").value;
  const p = panel("请求速率趋势", [picker]);
  const canvas = el("canvas", undefined, "chart");
  p.append(canvas);
  $("#content").append(p);
  requestAnimationFrame(() => chart(canvas, trendNode));
  const status = panel("节点状态");
  status.append(
    table(
      ["节点", "程序版本", "采集状态", "master", "配置版本", "P95 延迟", "错误率"],
      latest.map((x) => [
        x.name,
        x.status?.version || "—",
        badge(x.error ? "采集异常" : "正常", !x.error),
        x.status?.master,
        x.status?.revision,
        x.metrics?.p95_ms_upper_bound === undefined
          ? "—"
          : x.metrics.p95_ms_upper_bound + " ms",
        (x.error_rate * 100 || 0).toFixed(2) + "%",
      ]),
    ),
  );
  $("#content").append(status);
  const events = panel("最近事件");
  events.append(
    table(
      ["时间", "节点", "类型", "内容"],
      (summary.events || [])
        .slice(-10)
        .reverse()
        .map((e) => [
          new Date(e.time).toLocaleString(),
          e.node,
          e.kind,
          String(e.value),
        ]),
    ),
  );
  $("#content").append(events);
}
function chart(canvas, node) {
  const rect = canvas.getBoundingClientRect(),
    dpr = window.devicePixelRatio || 1;
  canvas.width = Math.max(1, rect.width * dpr);
  canvas.height = rect.height * dpr;
  const ctx = canvas.getContext("2d");
  ctx.scale(dpr, dpr);
  const w = rect.width,
    h = rect.height;
  const list = trend.node === node ? trend.points : [];
  const first = list.length ? new Date(list[0].time).getTime() : 0;
  const last = list.length ? new Date(list.at(-1).time).getTime() : first;
  const max = Math.max(1, ...list.map((s) => s.qps || 0));
  ctx.font = "10px system-ui";
  for (let i = 0; i < 5; i++) {
    const y = 12 + ((h - 40) * i) / 4;
    ctx.strokeStyle = "#edf0f5";
    ctx.beginPath();
    ctx.moveTo(40, y);
    ctx.lineTo(w - 10, y);
    ctx.stroke();
    ctx.fillStyle = "#98a1b4";
    ctx.fillText((max * (1 - i / 4)).toFixed(0), 0, y + 4);
  }
  ctx.strokeStyle = "#5c6bde";
  ctx.lineWidth = 2;
  ctx.beginPath();
  let connected = false;
  list.forEach((s, i) => {
    if (s.error) {
      connected = false;
      return;
    }
    const x = 40 + ((w - 50) * (new Date(s.time).getTime() - first)) / Math.max(1, last - first),
      y = 12 + (h - 40) * (1 - s.qps / max);
    if (connected) ctx.lineTo(x, y);
    else ctx.moveTo(x, y);
    connected = true;
  });
  ctx.stroke();
  ctx.fillStyle = "#98a1b4";
  ctx.fillText(
    node +
      " · " +
      (list.length ? new Date(list[0].time).toLocaleTimeString() : "等待采集"),
    40,
    h - 5,
  );
}
function createList(key, columns) {
  const prefix = "hmengine-dns." + key + ".";
  return {
    key, columns, prefix, selected: new Set(), search: "", page: 1,
    sort: readRecordSort(prefix, columns),
    visible: readRecordColumns(prefix, columns),
    size: readRecordPageSize(prefix),
  };
}
function readRecordPageSize(prefix) {
  try {
    const saved = Number(localStorage.getItem(prefix + "pageSize"));
    if (recordPageSizes.includes(saved)) return saved;
  } catch {
    // 浏览器禁用存储时使用默认条数。
  }
  return recordPageSizes[0];
}
function readRecordSort(prefix, columns) {
  try {
    const saved = JSON.parse(localStorage.getItem(prefix + "sort"));
    if (saved && columns.some(column => column.key === saved.key) && ["asc", "desc"].includes(saved.direction)) {
      return {key: saved.key, direction: saved.direction};
    }
  } catch {
    // 浏览器存储不可用或内容无效时使用默认排序。
  }
  return {key: "created_at", direction: "desc"};
}
function recordStatusOrder(record, now = Date.now() / 1000) {
  return record.disabled ? 1 : record.expires_at && record.expires_at < now ? 2 : 0;
}
function recordSortValue(record, key, now) {
  if (key === "status") return recordStatusOrder(record, now);
  if (key === "view") return record.view || "默认";
  const raw = record[key];
  if (raw === undefined || raw === null || raw === "") return null;
  if (["ttl", "created_at", "updated_at"].includes(key)) {
    const value = Number(raw);
    return Number.isFinite(value) && (key === "ttl" ? value >= 0 : value > 0 && Number.isFinite(new Date(value * 1000).getTime())) ? value : null;
  }
  return String(raw).trim() || null;
}
function sortRecords(records, recordSort = recordList.sort) {
  const now = Date.now() / 1000, direction = recordSort.direction === "asc" ? 1 : -1;
  return records.map((record, index) => ({record, index, value: recordSortValue(record, recordSort.key, now), created: recordSortValue(record, "created_at", now) || 0}))
    .sort((a, b) => {
      if (a.value === null || b.value === null) {
        if (a.value !== b.value) return a.value === null ? 1 : -1;
      } else {
        const compared = typeof a.value === "number" ? a.value - b.value : recordTextOrder.compare(a.value, b.value);
        if (compared) return compared * direction;
      }
      return b.created - a.created || (a.record.id < b.record.id ? -1 : a.record.id > b.record.id ? 1 : 0) || a.index - b.index;
    }).map(item => item.record);
}
function recordSortHeader(column, change, recordSort) {
  const active = recordSort.key === column.key;
  const next = active && recordSort.direction === "asc" ? "降序" : "升序";
  const header = button("", () => change(column.key), "record-sort-button");
  header.dataset.recordSort = column.key;
  header.classList.toggle("active", active);
  header.title = `按${column.label}${next}排列`;
  header.setAttribute("aria-label", header.title);
  const icon = el("span", active ? recordSort.direction === "asc" ? "↑" : "↓" : "", "record-sort-icon");
  icon.setAttribute("aria-hidden", "true");
  header.append(el("span", column.label), icon);
  return header;
}
function resetRecordView() {
  for (const list of [recordList, blockList]) {
    list.selected.clear();
    list.page = 1;
    list.search = "";
  }
}
function recordPager(draw, list) {
  const pager = el("div", undefined, "record-pager");
  pager.setAttribute("role", "navigation");
  pager.setAttribute("aria-label", list.key === "blocks" ? "域名屏蔽分页" : "域名记录分页");

  const selectAll = el("input", undefined, "record-selection");
  selectAll.type = "checkbox";
  const selectLabel = el("label", undefined, "record-select-all");
  selectLabel.append(selectAll, el("span", "全选"));

  const controls = el("div", undefined, "record-page-controls");
  const size = el("select", undefined, "record-page-size");
  size.setAttribute("aria-label", "每页条数");
  for (const count of recordPageSizes) size.add(new Option(`每页 ${count} 条`, count));
  size.value = String(list.size);
  size.onchange = () => {
    list.size = Number(size.value);
    list.page = 1;
    try {
      localStorage.setItem(list.prefix + "pageSize", size.value);
    } catch {
      // 浏览器禁用存储时仍可调整当前的每页条数。
    }
    draw();
  };

  const jump = el("form", undefined, "record-page-jump");
  const jumpLabel = el("label");
  const target = el("input");
  target.type = "text";
  target.inputMode = "numeric";
  target.setAttribute("aria-label", "跳转页码");
  jumpLabel.append("跳转", target, "页");
  jump.append(jumpLabel);
  const pageStatus = el("div", undefined, "record-page-status");
  pageStatus.setAttribute("role", "status");
  const currentPage = el("span", "", "record-current-page");
  const totalPages = el("span", "", "record-total-pages");
  pageStatus.append(currentPage, " ", totalPages);
  const previous = button("上一页", () => {
    list.page--;
    draw();
  });
  const next = button("下一页", () => {
    list.page++;
    draw();
  });
  let lastPage = 1;
  jump.onsubmit = (event) => {
    event.preventDefault();
    const value = target.value.trim();
    const number = Number(value);
    if (!/^\d+$/.test(value) || number < 1 || number > lastPage) {
      notice(`请输入 1 至 ${lastPage} 之间的页码。`);
      return;
    }
    list.page = number;
    draw();
  };
  const pageButtons = el("div", undefined, "record-page-buttons");
  pageButtons.append(previous, next);
  controls.append(size, jump, pageStatus, pageButtons);
  pager.append(selectLabel, controls);
  return {
    element: pager,
    selectAll,
    update(pageCount) {
      lastPage = pageCount;
      target.value = "";
      currentPage.textContent = `当前第 ${list.page} 页`;
      totalPages.textContent = `共 ${pageCount} 页`;
      previous.disabled = list.page <= 1;
      next.disabled = list.page >= lastPage;
    },
  };
}
function records(list = recordList) {
  const blocking = list.key === "blocks";
  const editor = blocking ? blockEditor : recordEditor;
  const input = el("input");
  input.placeholder = blocking ? "搜索域名、视图、备注或操作员" : "搜索域名、记录、负责人、项目或备注";
  input.value = list.search;
  const allRecords = state[list.key] || [];
  const currentIDs = new Set(allRecords.map((r) => r.id));
  for (const id of list.selected) {
    if (!currentIDs.has(id)) list.selected.delete(id);
  }
  const selectionCount = el("small", "", "record-selection-count");
  selectionCount.setAttribute("role", "status");
  const pager = recordPager(draw, list);
  let visibleCheckboxes = [];
  const showSelection = () => {
    selectionCount.textContent = `已选 ${list.selected.size} 条`;
    let checked = 0;
    for (const checkbox of visibleCheckboxes) {
      checkbox.checked = list.selected.has(checkbox.value);
      if (checkbox.checked) checked++;
    }
    pager.selectAll.disabled = !businessEditable() || visibleCheckboxes.length === 0;
    pager.selectAll.checked = checked > 0 && checked === visibleCheckboxes.length;
    pager.selectAll.indeterminate = checked > 0 && checked < visibleCheckboxes.length;
  };
  pager.selectAll.onchange = () => {
    for (const checkbox of visibleCheckboxes) {
      if (pager.selectAll.checked) list.selected.add(checkbox.value);
      else list.selected.delete(checkbox.value);
    }
    showSelection();
  };
  const p = panel(blocking ? "域名屏蔽" : "域名记录", [
    input,
    ...(businessEditable()
      ? [button(blocking ? "添加屏蔽" : "添加记录", () => editor(), "primary")]
      : []),
    button("选择列", () => chooseRecordColumns(draw, list)),
    ...(businessEditable() ? [selectionCount] : []),
  ]);
  p.classList.add("records-panel");
  const rows = el("div", undefined, "record-table");
  p.append(rows, pager.element);
  let matchingRecords;
  function filterRecords() {
    const search = list.search.toLowerCase();
    const ascii = blocking ? asciiBlockName(search) : "";
    const filtered = search
      ? allRecords.filter((r) =>
          (ascii && r.name.includes(ascii)) || [r.name, r.view, r.type, r.value, r.owner, r.project, r.remark, r.created_by]
            .some((value) => value?.toLowerCase().includes(search)),
        )
      : allRecords;
    matchingRecords = sortRecords(filtered, list.sort);
  }
  function changeSort(key) {
    list.sort = {key, direction: list.sort.key === key && list.sort.direction === "asc" ? "desc" : "asc"};
    try {
      localStorage.setItem(list.prefix + "sort", JSON.stringify(list.sort));
    } catch {
      // 浏览器禁用存储时仍可在当前页面排序。
    }
    list.page = 1;
    filterRecords();
    draw();
    rows.querySelector(`[data-record-sort="${key}"]`)?.focus({preventScroll: true});
  }
  function draw() {
    const pageCount = Math.max(1, Math.ceil(matchingRecords.length / list.size));
    list.page = Math.max(1, Math.min(list.page, pageCount));
    const start = (list.page - 1) * list.size;
    const currentRecords = matchingRecords.slice(start, start + list.size);
    const columns = list.columns.filter((column) => list.visible.has(column.key));
    const grid = table(
      [el("span", "选择", "visually-hidden"), ...columns.map(column => recordSortHeader(column, changeSort, list.sort)), "操作"],
      currentRecords.map((r) => {
        const checkbox = el("input", undefined, "record-selection");
        checkbox.type = "checkbox";
        checkbox.value = r.id;
        checkbox.disabled = !businessEditable();
        checkbox.setAttribute("aria-label", blocking ? "选择 " + r.name + " " + (r.view || "默认") : `选择 ${r.name} ${r.type} ${r.value}`);
        checkbox.onchange = () => {
          if (checkbox.checked) list.selected.add(r.id);
          else list.selected.delete(r.id);
          showSelection();
        };
        return [checkbox, ...columns.map((column) => column.value(r)), recordActionsCell(r, list.key, editor)];
      }),
    );
    const headers = grid.querySelectorAll("th");
    columns.forEach((column, index) => {
      const header = headers[index + 1];
      header.classList.add("record-sort-header");
      header.setAttribute("scope", "col");
      header.setAttribute("aria-sort", list.sort.key === column.key ? list.sort.direction === "asc" ? "ascending" : "descending" : "none");
    });
    const scrollLeft = rows.querySelector(".table-wrap")?.scrollLeft || 0;
    rows.replaceChildren(grid);
    grid.scrollLeft = scrollLeft;
    visibleCheckboxes = rows.querySelectorAll(".record-selection");
    pager.update(pageCount);
    showSelection();
  }
  DNSForms.recordsTools(p.querySelector(".actions"), list);
  input.oninput = () => {
    list.search = input.value;
    list.page = 1;
    filterRecords();
    draw();
  };
  filterRecords();
  draw();
  $("#content").append(p);
}
function readRecordColumns(prefix, columns) {
  try {
    const saved = JSON.parse(localStorage.getItem(prefix + "columns"));
    if (Array.isArray(saved)) {
      return new Set(columns
        .filter((column) => column.required || saved.includes(column.key))
        .map((column) => column.key));
    }
  } catch {
    // 浏览器禁用存储或设置无效时使用默认列。
  }
  return new Set(columns
    .filter((column) => column.required || column.initial)
    .map((column) => column.key));
}
function chooseRecordColumns(draw, list) {
  const dialog = $("#record-columns");
  const choices = $("#record-column-list");
  choices.replaceChildren(...list.columns.map((column) => {
    const label = el("label", undefined, "record-column-choice");
    const checkbox = el("input", undefined, "record-selection");
    checkbox.type = "checkbox";
    checkbox.value = column.key;
    checkbox.checked = list.visible.has(column.key);
    checkbox.disabled = !!column.required;
    checkbox.onchange = () => {
      if (checkbox.checked) list.visible.add(column.key);
      else list.visible.delete(column.key);
      try {
        localStorage.setItem(list.prefix + "columns", JSON.stringify([...list.visible]));
      } catch {
        // 浏览器禁用存储时仍可调整当前显示。
      }
      draw();
    };
    label.append(checkbox, el("span", column.label));
    return label;
  }));
  $("#record-columns-close").onclick = () => dialog.close();
  dialog.showModal();
  syncMessageSurface();
}
function recordActionsCell(record, key, editor) {
  if (!businessEditable()) return "";
  const cell = el("div", undefined, "record-row-actions");
  cell.append(
    button("编辑", () => editor(record)),
    button(record.disabled ? "启用" : "停用", async () => {
      const next = structuredClone(state);
      next[key].find((item) => item.id === record.id).disabled = !record.disabled;
      await save(next);
    }),
    button("删除", async () => {
      if (!confirm("删除记录 " + record.name + "？")) return;
      const next = structuredClone(state);
      next[key] = next[key].filter((item) => item.id !== record.id);
      await save(next);
    }, "danger"),
  );
  return cell;
}
function recordStatusCell(record) {
  const cell = el("span", undefined, "record-status");
  const status = recordStatusOrder(record);
  cell.append(
    badge(["启用", "已停用", "已到期"][status], status === 0),
  );
  if (record.force_resolve) cell.append(badge("强制解析"));
  return cell;
}
function recordTime(timestamp) {
  const date = new Date(timestamp * 1000);
  return timestamp && Number.isFinite(date.getTime()) ? date.toLocaleString() : "—";
}
function field(label, name, value = "", type = "text", full = false) {
  const l = el("label", label);
  if (full) l.className = "full";
  const input = el(type === "textarea" ? "textarea" : "input");
  input.name = name;
  if (type !== "textarea") input.type = type;
  input.value = value;
  l.append(input);
  return l;
}
function openEditor(recordLayout = false) {
  const editor = $("#editor");
  editor.querySelector("[type=submit]").disabled = !businessEditable();
  editor.classList.toggle("record-dialog", recordLayout);
  editor.showModal();
  syncMessageSurface();
  if (recordLayout) editor.scrollTop = 0;
}
function fieldHelp(grid, input, id, label, text) {
  const hint = el("span", text, "record-force-hint");
  hint.id = id;
  hint.setAttribute("role", "tooltip");
  hint.hidden = true;
  let hintPinned = false;
  const showHint = (visible) => {
    hint.hidden = !visible;
    help.setAttribute("aria-expanded", String(visible));
  };
  const closeHint = () => {
    hintPinned = false;
    showHint(false);
  };
  const help = button("?", () => {
    hintPinned = !hintPinned;
    showHint(hintPinned);
  }, "record-help-button");
  help.setAttribute("aria-label", label);
  help.setAttribute("aria-describedby", hint.id);
  help.setAttribute("aria-controls", hint.id);
  help.setAttribute("aria-expanded", "false");
  input.setAttribute("aria-describedby", hint.id);
  const helpAnchor = el("span", undefined, "record-help");
  helpAnchor.append(help, hint);
  helpAnchor.onpointerenter = (event) => {
    if (event.pointerType !== "touch") showHint(true);
  };
  helpAnchor.onpointerleave = () => {
    if (!hintPinned && !help.matches(":focus-visible")) showHint(false);
  };
  help.onfocus = () => {
    if (help.matches(":focus-visible")) showHint(true);
  };
  help.onblur = closeHint;
  grid.addEventListener("pointerdown", (event) => {
    if (!hint.hidden && !helpAnchor.contains(event.target)) closeHint();
  });
  grid.addEventListener("keydown", (event) => {
    if (event.key === "Escape" && !hint.hidden) {
      event.preventDefault();
      closeHint();
    }
  });
  return helpAnchor;
}
function asciiBlockName(name) {
  if (!/[^\x00-\x7f]/.test(name) || /[\s*\\/?#:@]/.test(name)) return "";
  try { return new URL("https://" + name).hostname; } catch { return ""; }
}
function blockEditor(rule) {
  const baseline = state, target = current;
  const grid = el("div", undefined, "form-grid");
  const input = el("input");
  input.name = "name";
  input.value = rule?.name || "";
  input.required = true;
  input.placeholder = "例如 **.example.com";
  const help = fieldHelp(grid, input, "block-name-hint", "域名匹配说明",
    "example.com 仅屏蔽该域名\n*.example.com 屏蔽所有层级的子域名\n**.example.com 同时屏蔽该域名及所有子域名");
  const heading = el("div", undefined, "block-name-heading");
  const title = el("label", "域名");
  title.htmlFor = input.id = "block-name";
  heading.append(title, help);
  const nameField = el("div", undefined, "block-name-field");
  nameField.append(heading, input);
  const viewLabel = el("label", "视图");
  const view = el("select");
  view.name = "view";
  view.add(new Option("默认（所有视图）", ""));
  for (const item of baseline.views || []) view.add(new Option(item.name, item.name));
  view.value = rule?.view || "";
  viewLabel.append(view);
  const remark = field("备注", "remark", rule?.remark || "", "textarea", true);
  remark.classList.add("record-metadata-field");
  $("textarea", remark).rows = 1;
  const warning = el("div", "", "full management-warning");
  warning.setAttribute("role", "status");
  // 预览可能受影响的本地记录，最终规范化与去重由后端完成。
  function showConflicts() {
    warning.hidden = true;
    const raw = input.value.trim().toLowerCase();
    const prefix = raw.match(/^\*{1,2}\./)?.[0] || "";
    const suffix = raw.slice(prefix.length);
    if (!suffix || /[\s*\/?#:]/.test(suffix)) return;
    const base = (asciiBlockName(suffix) || suffix).replace(/\.$/, "");
    if (!base) return;
    const matches = name => {
      const value = name.toLowerCase().replace(/\.$/, "");
      if (value.startsWith("*.")) {
        const parent = value.slice(2);
        if (base.endsWith("." + parent) || (prefix && base === parent)) return true;
      }
      return (prefix !== "*." && value === base) || (prefix && value.endsWith("." + base));
    };
    const affected = (baseline.records || []).filter(record =>
      !recordStatusOrder(record) && (!view.value || !record.view || record.view === view.value) &&
      (matches(record.name) || (record.type === "CNAME" && matches(record.value))));
    if (!affected.length) return;
    const sample = affected.slice(0, 3).map(r => r.name).join("、");
    warning.textContent = `启用后可能影响 ${affected.length} 条内网记录（${sample}${affected.length > 3 ? " 等" : ""}）。屏蔽规则优先，原记录保留。`;
    warning.hidden = false;
  }
  input.oninput = view.onchange = showConflicts;
  grid.append(nameField, viewLabel, warning, remark);
  showConflicts();
  $("#edit-title").textContent = rule ? "编辑屏蔽" : "添加屏蔽";
  $("#edit-fields").replaceChildren(grid);
  let saving = false;
  $("#edit-form").onsubmit = async event => {
    event.preventDefault();
    if (saving) return;
    saving = true;
    try {
      if (current !== target || state !== baseline) throw Error("管理对象或配置已变化，请刷新后重新编辑");
      const next = structuredClone(baseline);
      next.blocks ||= [];
      const item = { ...rule, id: rule?.id || newID(), name: input.value.trim(), view: view.value,
        remark: $("textarea", remark).value };
      if (rule) {
        const index = next.blocks.findIndex(b => b.id === rule.id);
        if (index < 0) throw Error("该规则已被移除，请刷新后重试");
        next.blocks[index] = item;
      } else next.blocks.push(item);
      await writeState(next, baseline.revision, target);
      if (grid.isConnected) $("#editor").close();
      notice("屏蔽规则已保存。", true);
      if (current === target) await refresh().catch(err => notice("规则已保存，刷新失败：" + err.message));
    } catch (err) {
      notice(err.message);
    } finally {
      saving = false;
    }
  };
  openEditor(true);
}
function recordEditor(record) {
  editing = record;
  const r = record || { name: "", type: "A", value: "", ttl: 300, view: "" };
  const grid = el("div", undefined, "form-grid");
  const typeLabel = el("label", "记录类型");
  const recordType = el("select");
  recordType.name = "type";
  recordType.required = true;
  const recordTypes = ["A", "AAAA", "CNAME", "TXT", "MX", "SRV", "PTR", "SOA", "NS"];
  for (const type of recordTypes) recordType.add(new Option(type + "记录", type));
  recordType.value = r.type;
  typeLabel.append(recordType);

  const forceResolve = el("input", undefined, "record-force-switch");
  forceResolve.type = "checkbox";
  forceResolve.name = "force_resolve";
  forceResolve.checked = !!r.force_resolve;
  forceResolve.setAttribute("role", "switch");
  const forceLabel = el("label", undefined, "record-force-label");
  forceLabel.append(forceResolve, el("span", "强制解析"));
  const helpAnchor = fieldHelp(grid, forceResolve, "record-force-hint", "强制解析说明", "忽略当前域名在上游的其他类型解析");
  const forceRow = el("div", undefined, "record-force-row");
  forceRow.append(forceLabel, helpAnchor);
  grid.append(
    field("域名", "name", r.name),
    typeLabel,
    field("记录值", "value", r.value, "text", true),
    field("TTL / 秒", "ttl", r.ttl, "number"),
    field("视图名称 / 留空为默认", "view", r.view),
    field(
      "到期时间 / 留空为永久",
      "expires",
      r.expires_at
        ? new Date(
            r.expires_at * 1000 -
              new Date(r.expires_at * 1000).getTimezoneOffset() * 60000,
          )
            .toISOString()
            .slice(0, 16)
        : "",
      "datetime-local",
    ),
    forceRow,
  );
  for (const [name, title] of [["owner", "负责人"], ["project", "项目"], ["remark", "备注"]]) {
    const label = field(title, name, r[name] || "", "textarea", true);
    label.classList.add("record-metadata-field");
    $("textarea", label).rows = 1;
    grid.append(label);
  }
  $("#edit-title").textContent = record ? "编辑记录" : "添加记录";
  $("#edit-fields").replaceChildren(grid);
  let saving = false;
  $("#edit-form").onsubmit = async (e) => {
    e.preventDefault();
    if (saving) return;
    saving = true;
    try {
      const data = Object.fromEntries(new FormData(e.target)),
        next = structuredClone(state),
        name = data.name.toLowerCase().replace(/\.$/, "") + ".";
      const item = {
        ...r,
        id: r.id || newID(),
        name,
        type: data.type.toUpperCase(),
        value: data.value,
        ttl: Number(data.ttl),
        view: data.view,
        owner: data.owner,
        project: data.project,
        remark: data.remark,
        force_resolve: forceResolve.checked,
        expires_at: data.expires
          ? Math.floor(new Date(data.expires).getTime() / 1000)
          : 0,
      };
      next.records = next.records || [];
      const i = next.records.findIndex((x) => x.id === item.id);
      if (i >= 0) next.records[i] = item;
      else next.records.push(item);
      await submitChanges(next, next.revision);
      await refresh().catch((err) => notice("配置已提交，页面刷新失败：" + err.message));
      if (grid.isConnected) $("#editor").close();
    } catch (err) {
      notice(err.message);
    } finally {
      saving = false;
    }
  };
  openEditor(true);
}
async function save(next) {
  const preview = await nodeAPI("/api/preview", {
    method: "POST",
    body: JSON.stringify(next),
  });
  if (!confirm(`本次将修改 ${preview.changes?.length || 0} 项内容。确认保存？`))
    return;
  await submitChanges(next, state.revision);
  await refresh();
}
async function submitChanges(next, expected) {
  await writeState(next, expected);
  notice("配置已提交，后端会同步更新解析数据。", true);
}
async function writeState(next, expected, node) {
  requireBusinessWrite();
  await nodeAPI(
    "/api/state",
    {
      method: "PUT",
      body: JSON.stringify({
        id: newID(),
        expected,
        time: Math.floor(Date.now() / 1000),
        state: next,
      }),
    },
    node,
  );
}
function jsonDialog(title, key) {
  DNSForms.dialog(title, key);
}
function jsonSection(title, key, help) {
  DNSForms.section(title, key, help);
}
function routing() {
  jsonSection(
    "上游服务器组",
    "groups",
    "支持 UDP、TCP、DoT 和 DoH。首选与备用分别轮询，首选失败或阶段超时后使用备用。default 为默认上游组。",
  );
  jsonSection(
    "条件转发",
    "forwards",
    "按较长域名后缀优先选择上游组，可限制解析视图。",
  );
  jsonSection(
    "允许查询的来源网段",
    "allowed_cidrs",
    "请使用 CIDR 格式填写，每行一项，例如 192.168.10.0/24。空列表允许所有来源。保存后由后端执行，网关通过心跳同步。",
  );
}
function nodePage() {
  const p = panel(
    "全部节点",
    control()
      ? [
          button("全部刷新", () => DNSForms.batchNodes("refresh")),
          button("全部恢复", () => DNSForms.batchNodes("resume")),
        ]
      : [],
  );
  $("#content").append(p);
  const rows = [];
  for (const node of [...nodes.backends, ...nodes.gateways]) {
    const actions = el("div");
    if (control() && nodes.backends.includes(node)) {
      for (const [action, title] of [
        ["refresh", "刷新"],
        ["pause", "暂停"],
        ["resume", "恢复"],
      ])
        actions.append(
          button(title, async () => {
            if (!confirm(`${title}节点 ${node.name}？`)) return;
            const result = await nodeAPI(
              "/api/control",
              { method: "POST", body: JSON.stringify({ id: newID(), action }) },
              node.name,
            );
            notice(node.name + "：" + JSON.stringify(result), true);
          }),
        );
    }
    if (editable() && nodes.backends.includes(node)) {
      const switchButton = button("设为主节点", () => previewHASwitch(node.name));
      switchButton.dataset.haSwitch = node.name;
      switchButton.hidden = true;
      actions.append(switchButton);
    }
    if (control() && nodes.gateways.includes(node)) {
      actions.append(
        button("查看缓存", async () => {
          const cache = await nodeAPI("/api/cache", {}, node.name);
          notice(`${node.name} 缓存列表已加载`, true);
          const view = panel(node.name + " · 缓存");
          view.append(el("pre", JSON.stringify(cache, null, 2)));
          $("#content").append(view);
        }),
        button("清理缓存", async () => {
          const zone = prompt("输入要清理的域名区域；留空清理全部缓存");
          if (zone === null) return;
          if (!confirm("确认清理网关 " + node.name + " 的缓存？")) return;
          const result = await nodeAPI(
            "/api/cache/clear",
            { method: "POST", body: JSON.stringify({ zone }) },
            node.name,
          );
          notice(node.name + "：已清理 " + result.cleared + " 条缓存", true);
        }),
      );
    }
    rows.push([node.name, nodes.backends.includes(node) ? "后端" : "网关", "", "", "", "", "", "", "", "", actions]);
  }
  const statusTable = table(["节点", "类型", "程序版本", "运行模式 / 角色", "状态", "数据版本", "缓存用量 / 预算", "同步状态", "数据摘要", "最后同步", "操作"], rows);
  statusTable.id = "node-status-table";
  p.append(statusTable);
  updateNodeStatuses();
}
function updateNodeStatuses() {
  const rows = $("#node-status-table tbody")?.rows;
  if (!rows) return;
  const cacheSize = (bytes) =>
    bytes >= 1024 ** 3
      ? `${(bytes / 1024 ** 3).toLocaleString(undefined, { maximumFractionDigits: 3 })} GB`
      : `${(bytes / 1024 ** 2).toLocaleString(undefined, { maximumFractionDigits: 3 })} MB`;
  for (const row of rows) {
    const sample = summary.latest[row.cells[0].textContent];
    const fresh = synchronization.nodes.find(node => node.name === row.cells[0].textContent);
    const status = fresh ? fresh.status : sample?.status;
    const ha = status?.ha;
    const modes = {standalone: "单节点", pair: "主备", raft: "Raft"};
    const states = {synced: "已同步", syncing: "正在同步", checking: "正在核对", switching: "正在切换", offline: "节点失联", conflict: "数据不一致", error: "同步异常"};
    const group = synchronization.groups.find(group => group.nodes.includes(row.cells[0].textContent));
    const switchButton = row.querySelector("[data-ha-switch]");
    if (switchButton) switchButton.hidden = status?.mode !== "pair";
    let role = status?.master === row.cells[0].textContent ? "主" : "备";
    if (ha && ha.primary !== status.master) role += `（原${ha.primary === row.cells[0].textContent ? "主" : "备"}）`;
    const cache = row.cells[1].textContent === "网关" && Number.isFinite(status?.cache_budget_bytes)
      ? `${cacheSize(status.cache_used_bytes)} / ${cacheSize(status.cache_budget_bytes)} · ${status.cache_entries.toLocaleString()} 条 · 淘汰 ${status.cache_evictions.toLocaleString()} 次`
      : "—";
    const fields = [
      status?.version || "—",
      status?.mode ? `${modes[status.mode] || status.mode} · ${role}` : "—",
      fresh?.error || (status?.paused ? "已暂停" : ha?.read_only ? `只读 · ${ha.reason}` : sample?.error || "正常"),
      row.cells[1].textContent === "后端" && status
        ? `业务 ${status.revision ?? "—"} · 解析 ${status.dns_version || "—"}`
        : "—",
      cache,
      ha ? `${states[ha.sync] || ha.sync} · 对端 ${ha.peer_revision} · 待同步 ${ha.pending}` : states[group?.state] || "—",
      status?.data_hash || "—",
      ha?.last_sync > 0 ? new Date(ha.last_sync * 1000).toLocaleString() : "—",
    ];
    fields.forEach((value, index) => {
      const cell = row.cells[index + 2];
      if (cell.textContent !== value) cell.textContent = value;
    });
  }
}

async function previewHASwitch(node) {
  const preview = await nodeAPI("/api/ha/preview", {method: "POST", body: JSON.stringify({target: node})}, node);
  const {changes, nodes: previewNodes, ...command} = preview;
  const dialog = $("#ha-switch");
  const contents = $("#ha-switch-preview");
  contents.replaceChildren(
    el("p", `将 ${node} 设为主节点，另一节点作为备节点。`),
    el("p", preview.force ? "双方数据不一致。确认后将以此节点的业务数据完整覆盖另一节点，覆盖前保存恢复快照。" : "双方数据一致，确认后交接主备角色。"),
    table(["节点", "业务版本", "摘要"], previewNodes.map(value => [value.name, value.revision, value.hash])),
    el("h3", "覆盖变更"),
    el("pre", JSON.stringify(changes, null, 2)),
  );
  const apply = $("#ha-switch-apply"), cancel = $("#ha-switch-cancel");
  const operationID = newID();
  apply.textContent = preview.force ? "确认强制覆盖并设为主节点" : "确认切换";
  cancel.onclick = () => dialog.close();
  dialog.oncancel = event => { if (apply.disabled) event.preventDefault(); };
  apply.onclick = async () => {
    apply.disabled = cancel.disabled = true;
    try {
      await nodeAPI("/api/ha/switch", {method: "POST", body: JSON.stringify({...command, id: operationID})}, node);
      dialog.close();
      notice("主备交接已完成，正在确认同步状态。", true);
      await updateSynchronization();
    } catch (err) {
      notice(err.message);
    } finally { apply.disabled = cancel.disabled = false; }
  };
  dialog.showModal();
  syncMessageSurface();
}
function diagnose() {
  const p = panel("解析诊断"),
    f = el("form", undefined, "inline-form");
  f.append(
    nodeSelect(""),
    field("域名", "name", ""),
    field("记录类型", "type", "A"),
    field("模拟客户端 IP / 可选", "source", ""),
  );
  const submit = el("button", "执行查询", "primary");
  submit.type = "submit";
  f.append(submit);
  const out = el("pre", "输入查询条件，检查目标后端的解析结果。");
  f.onsubmit = async (e) => {
    e.preventDefault();
    try {
      const values = Object.fromEntries(new FormData(f));
      const result = await api("/api/diagnose", {
        method: "POST",
        body: JSON.stringify(values),
      });
      const match = result.block
        ? "命中域名屏蔽规则 " + result.block.name + " · 规则视图 " + (result.block.view || "默认")
        : result.block_supported ? "未命中域名屏蔽规则" : "后端未提供屏蔽诊断信息";
      const view = result.block_supported ? " · 查询视图 " + (result.view || "默认") : "";
      out.textContent = match + view + "\n" + `耗时 ${result.elapsed_ms.toFixed(2)} ms · ${result.rcode}\n\n${result.response}`;
    } catch (err) {
      notice(err.message);
    }
  };
  p.append(f, out);
  $("#content").append(p);
}
async function audit() {
  const signal = pageController?.signal, account = user, pageSerial = refreshSerial;
  const picker = nodeSelect(auditNode, value => { auditNode = value; load(); });
  auditNode = picker.querySelector("select").value;
  const p = panel("节点操作审计", [picker]);
  const contents = el("div"); p.append(contents);
  showPageLoading();
  let sequence = 0, shown = false;
  async function load() {
    const serial = ++sequence, target = auditNode;
    const active = () => !signal?.aborted && user === account && page === "audit" && pageSerial === refreshSerial && serial === sequence && (!shown || p.isConnected);
    try {
      const events = await nodeAPI("/api/audit", {signal}, target);
      if (!active()) return;
      contents.replaceChildren(
        table(
          ["时间", "操作人", "动作", "配置版本", "结果"],
          events.map((e) => [
            new Date(e.time * 1000).toLocaleString(),
            e.actor, e.action, e.revision, e.result,
          ]),
        ),
      );
      const detail = el("details"), summary = el("summary", "查看变更详情");
      detail.append(summary, el("pre", JSON.stringify(events, null, 2)));
      contents.append(detail);
      if (!shown) { revealPageContent(replacePageContent(p)); shown = true; }
    } catch (err) {
      if (err.name !== "AbortError" && active()) {
        if (!shown) { contents.append(el("p", "读取失败，请刷新重试。", "help")); revealPageContent(replacePageContent(p)); shown = true; }
        notice(err.message);
      }
    }
  }
  await load();
}
function backup() {
  const grid = el("div", undefined, "backup-grid");
  const download = el("section", undefined, "panel backup-card");
  download.append(
    el("h2", "导出备份"),
    el("p", "下载公共配置、域名记录、域名屏蔽及记录管理字段。节点专属配置需另行备份。", "backup-help"),
    button(
      "下载 JSON 备份",
      async () => {
        const data = await nodeAPI("/api/backup");
        const blob = new Blob([JSON.stringify(data, null, 2)], {
            type: "application/json",
          }),
          a = el("a");
        a.href = URL.createObjectURL(blob);
        a.download = "hmengine-dns-backup.json";
        a.click();
        setTimeout(() => URL.revokeObjectURL(a.href), 1000);
      },
      "primary",
    ),
  );
  grid.append(download);
  if (businessEditable()) {
    grid.append(backupRestoreCard(current));
  }
  $("#content").append(grid);
}
function backupRestoreCard(target) {
  const card = el("section", undefined, "panel backup-card");
  const input = el("input");
  input.type = "file";
  input.accept = ".json,application/json";
  input.hidden = true;
  const picker = button("选择 JSON 文件", () => input.click());
  const filename = el("p", "未选择文件", "backup-filename");
  filename.setAttribute("aria-live", "polite");
  const fileRow = el("div", undefined, "backup-file");
  fileRow.append(input, picker, filename);

  const summary = el("div", undefined, "backup-summary");
  const apply = button("确认恢复", restore, "danger");
  const result = el("div", undefined, "backup-preview");
  result.hidden = true;
  result.append(summary, apply);
  const check = button("校验并预览", preview, "primary");
  check.disabled = true;
  card.append(
    el("h2", "恢复备份"),
    el("p", "选择备份文件，校验通过后查看变更，再确认恢复。", "backup-help"),
    fileRow, check, result,
  );

  let draft = null;
  const active = () => card.isConnected && current === target;
  function clearPreview() {
    draft = null;
    result.hidden = true;
  }
  function setBusy(busy) {
    input.disabled = picker.disabled = busy;
    check.disabled = busy || !input.files.length;
    apply.disabled = busy || !draft || !businessEditable();
  }
  input.onchange = () => {
    clearPreview();
    filename.textContent = input.files[0]?.name || "未选择文件";
    setBusy(false);
  };

  async function preview() {
    const file = input.files[0];
    if (!file || !active() || check.disabled) return;
    clearPreview();
    setBusy(true);
    check.textContent = "正在校验…";
    try {
      let data;
      try {
        data = JSON.parse(await file.text());
      } catch {
        throw Error("无法读取备份。请选择有效的 JSON 文件。");
      }
      if (data?.format !== "hmengine-dns/1" || !data.state || !data.sha256)
        throw Error("备份格式无效。请选择从 HMengine-DNS 导出的备份。");

      const baseline = await nodeAPI("/api/state", {}, target);
      const verified = await nodeAPI("/api/backup/preview", {
        method: "POST",
        body: JSON.stringify(data),
      }, target);
      if (!active()) return;
      const changes = verified.changes || [];
      if (changes.length) draft = { backup: data, expected: baseline.revision };
      summary.replaceChildren(backupChanges(changes, target));
      apply.hidden = !draft;
      result.hidden = false;
    } catch (err) {
      if (active()) notice("校验失败：" + err.message);
    } finally {
      check.textContent = "校验并预览";
      setBusy(false);
    }
  }

  async function restore() {
    if (!draft || !active() || apply.disabled) return;
    setBusy(true);
    apply.textContent = "正在恢复…";
    try {
      await nodeAPI("/api/backup/restore", {
        method: "POST",
        body: JSON.stringify({ id: newID(), expected: draft.expected, backup: draft.backup }),
      }, target);
    } catch (err) {
      clearPreview();
      if (active())
        notice("恢复失败：" + err.message + "。请重新校验并预览。");
      return;
    } finally {
      apply.textContent = "确认恢复";
      setBusy(false);
    }
    clearPreview();
    if (!active()) return;
    notice("备份已恢复，后端会同步更新解析数据。", true);
    try {
      await refresh();
    } catch (err) {
      notice("备份已恢复，页面刷新失败：" + err.message);
    }
  }
  return card;
}
function backupChanges(changes, target) {
  const contents = el("div");
  if (!changes.length) {
    contents.append(el("strong", "备份和当前配置一致"), el("p", "没有需要恢复的变更。", "backup-help"));
    return contents;
  }
  const stats = { 新增: 0, 修改: 0, 删除: 0 };
  for (const { before, after } of changes) {
    if (!before && after) stats.新增++;
    else if (before && !after) stats.删除++;
    else stats.修改++;
  }
  const list = el("dl", undefined, "backup-counts");
  for (const [label, count] of Object.entries(stats)) {
    const item = el("div");
    item.append(el("dt", label), el("dd", String(count)));
    list.append(item);
  }
  contents.append(
    el("strong", `变更预览 · ${changes.length} 项`),
    list,
    el("p", `确认后将用备份恢复管理对象 ${managementGroups.find(group => group.members.includes(target))?.label || target} 的公共配置。`, "backup-help"),
  );
  return contents;
}
$("#login-form").onsubmit = async (e) => {
  e.preventDefault();
  const form = e.currentTarget;
  const submit = form.querySelector('button[type="submit"]');
  if (submit.disabled) return;
  submit.disabled = true;
  const credentials = Object.fromEntries(new FormData(form));
  const remember = loginMemory.begin();
  try {
    user = await api("/api/login", {
      method: "POST",
      body: JSON.stringify(credentials),
    });
    closeMessage();
    await loginMemory.save(credentials, remember);
    loginMemory.reset();
    await start();
  } catch (err) {
    notice(err.message);
  } finally {
    submit.disabled = false;
    loginMemory.end();
  }
};
$("#logout").onclick = async () => {
  clearTimeout(activityTimer);
  activityTimer = undefined;
  try {
    await api("/api/logout", { method: "POST", body: "{}" });
    showLogin();
  } catch (err) {
    notice(err.message);
  }
};
$("#reload").onclick = () => refresh().catch((e) => notice(e.message));
$("#backend").onchange = () => {
  if ($("dialog[open]")) { $("#backend").value = managementKey; notice("请先关闭当前窗口再切换管理对象。"); return; }
  const group = managementGroups.find(group => group.key === $("#backend").value);
  if (!group) return;
  resetRecordView();
  managementKey = group.key; current = group.anchor; state = null;
  managementReadOnly = group.read_only; managementReason = group.reason;
  refresh().catch((e) => notice(e.message));
};
$("#close-dialog").onclick = $("#cancel-dialog").onclick = () =>
  $("#editor").close();
document.querySelectorAll("dialog").forEach((dialog) => {
  dialog.addEventListener("close", syncMessageSurface);
});
$("#message-close").onclick = closeMessage;
messagePopup.addEventListener("pointerenter", (event) => {
  if (event.pointerType !== "touch") pauseMessage();
});
messagePopup.addEventListener("pointerleave", resumeMessage);
let invalidField;
document.addEventListener("invalid", (event) => {
  event.preventDefault();
  if (invalidField) return;
  invalidField = event.target;
  setTimeout(() => {
    const field = invalidField;
    invalidField = undefined;
    if (!field.isConnected || field.validity.valid) return;
    field.focus();
    notice(field.validationMessage);
  }, 0);
}, true);
for (const event of ["pointerdown", "keydown", "input", "wheel"]) {
  document.addEventListener(event, reportActivity, { capture: true, passive: true });
}
document.addEventListener("visibilitychange", () => {
  if (!document.hidden && user && Date.now() >= sessionDeadline) scheduleSessionCheck(0);
});
boot().catch((e) => notice(e.message));
