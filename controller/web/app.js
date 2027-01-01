/*
  HMengine-DNS original portions: Copyright (c) 2026-2027 Hazx, AGPL-3.0-only.
  For the floating message component, see ../WEB-NOTICES.md.
*/
"use strict";
const beijingDate = new Intl.DateTimeFormat("zh-CN", {timeZone: "Asia/Shanghai"});
const beijingClock = new Intl.DateTimeFormat("zh-CN", {
  timeZone: "Asia/Shanghai", hourCycle: "h23", hour: "2-digit", minute: "2-digit", second: "2-digit",
});
function beijingTime(date) {
  return Number.isFinite(date.getTime()) ? beijingDate.format(date) + " " + beijingClock.format(date) : "—";
}
// datetime-local 只保存日历字段，输入和提交都显式使用 UTC+8。
function expiryInput(timestamp) {
  return timestamp ? new Date((timestamp + 8 * 3600) * 1000).toISOString().slice(0, 16) : "";
}
function expirySeconds(value, previous) {
  if (!value) return 0;
  if (value === expiryInput(previous)) return previous;
  return Math.floor(Date.parse(value + "+08:00") / 1000);
}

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
  trend, trendChart,
  current = "";
let sessionDeadline = 0,
  sessionTimer,
  activityTimer,
  lastActivityRequest = 0;
const sessionTimeoutMessage = "长时间未操作，请重新登录";
let syncTimer, syncRequest, synchronization = { nodes: [], groups: [] };
const syncTargets = new Map();
let managementGroups = [], managementKey = "", managementReadOnly = true, managementReason = "正在确认主节点";
let refreshSerial = 0, auditNode = "";
let pageController, refreshPending = false;
let pageReveal;
const managementPages = new Set(["records", "common_records", "blocks", "zones", "routing", "views", "policies", "backup"]);
const managementPaths = new Set(["/api/policies/query","/api/policies/match","/api/policies/compare","/api/policies/check","/api/policies/preview","/api/policies/apply","/api/policies/stats","/api/views/query","/api/views/preview","/api/views/apply","/api/views/match","/api/views/compare","/api/views/check","/api/zones/query","/api/zones/preview","/api/zones/apply","/api/zones/match","/api/zones/check","/api/routing/query","/api/routing/preview","/api/routing/apply","/api/blocks/query","/api/blocks/match","/api/blocks/preview","/api/blocks/apply","/api/common_records/query","/api/common_records/preview","/api/common_records/apply","/api/records/query","/api/records/preview","/api/records/apply","/api/state", "/api/preview", "/api/backup", "/api/backup/preview", "/api/backup/restore"]);
const recordPageSizes = [25, 50, 100, 200];
const recordTypes = ["A", "AAAA", "CNAME", "TXT", "MX", "SRV", "PTR", "SOA", "NS"];
const recordColumns = [
  { key: "name", label: "域名", required: true, value: (r) => r.name },
  { key: "view", label: "视图", initial: true, value: (r) => r.view || "默认" },
  { key: "type", label: "类型", required: true, value: (r) => badge(r.type) },
  { key: "value", label: "记录", required: true, value: (r, links) => r.common_record_id ? linkedRecordValue(r, links) : r.value },
  { key: "ttl", label: "TTL", initial: true, value: (r) => r.ttl },
  { key: "owner", label: "负责人", value: (r) => r.owner || "—" },
  { key: "project", label: "项目", value: (r) => r.project || "—" },
  { key: "remark", label: "备注", value: (r) => r.remark || "—" },
  { key: "created_by", label: "操作员", value: (r) => r.created_by || "—" },
  { key: "status", label: "状态", required: true, value: recordStatusCell },
  { key: "expires_at", label: "到期时间", value: (r) => r.expires_at ? recordTime(r.expires_at) : "永久" },
  { key: "created_at", label: "创建时间", value: (r) => recordTime(r.created_at) },
  { key: "updated_at", label: "修改时间", value: (r) => recordTime(r.updated_at) },
];
function libraryColumns() {
  return [
    ["name", "名称"], ["type", "类型"], ["value", "记录"], ["owner", "负责人"],
    ["project", "项目"], ["remark", "备注"], ["references", "关联数量"],
    ["created_by", "操作员"], ["status", "状态"], ["created_at", "创建时间"], ["updated_at", "修改时间"],
  ].map(([key, label]) => ({
    key, label,
    required: ["type", "value", "references", "status"].includes(key),
    initial: ["name", "owner", "project"].includes(key),
  }));
}
function blockColumns() {
  return [
    ["name","域名"],["match","匹配方式"],["action","动作"],["view","视图"],["category","分类"],
    ["source","来源"],["source_id","来源编号"],["owner","负责人"],["remark","备注"],["hits","24h 命中"],
    ["last_hit","最近命中"],["coverage","覆盖关系"],["batch","导入批次"],["created_by","操作员"],
    ["status","状态"],["expires_at","到期时间"],["created_at","创建时间"],["updated_at","修改时间"],
  ].map(([key,label])=>({
    key,label,required:["name","action","status"].includes(key),
    initial:["match","view","category","remark","hits"].includes(key),
  }));
}
const recordList = createList("records", recordColumns);
const commonList = createList("common_records", libraryColumns());
commonList.filters = {};
const blockList = createList("blocks", blockColumns());
blockList.filters = {};
const pages = [
  ["overview", "◫", "运行总览"],
  ["records", "≡", "域名与记录"],
  ["common_records", "☆", "常用记录"],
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
async function api(path, options = {}, asFile = false) {
  return workspace.request(path,options,asFile,apiFetch);
}
async function apiFetch(path, options = {}, asFile = false) {
  const requestingUser = user;
  const r = await fetch(path, {
    ...options,
    headers: { "Content-Type": "application/json", ...options.headers, ...(user&&path!=="/api/login"?{"X-HM-Session":user.diagnostic_session}:{}) },
  });
  if(requestingUser!==user)throw new DOMException("登录身份已改变","AbortError");
  if (asFile && r.ok) {
    const blob=await r.blob();
    if(requestingUser!==user)throw new DOMException("登录身份已改变","AbortError");
    if(r.headers.get("X-HM-Partial")==="true"){
      blob.partial=true;
      notice("部分报告内容不可用，请查看归档中的 notice.json");
    }
    return blob;
  }
  const text = await r.text();
  if(requestingUser!==user)throw new DOMException("登录身份已改变","AbortError");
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
  if (!r.ok) {
    const partial=r.status===503&&value.result==="partial"&&value.committed===true&&typeof value.id==="string"&&Number.isSafeInteger(value.revision);
    if(partial&&path.startsWith("/api/node?")){
      const node=r.headers.get("X-HM-Sync-Node")||current;
      syncTargets.set(node,Math.max(syncTargets.get(node)||0,value.revision));
      showSyncStatus("syncing");updateSynchronization();
    }
    const failure={400:"请检查输入和操作范围",403:"当前账号没有权限",409:"内容已变化，请重新核对",429:"操作过于频繁，请稍后重试",502:"节点连接异常，请检查节点状态",503:"服务暂时不可用，请核对操作结果",504:"操作超时，请先核对结果"};
    throw Object.assign(Error(value.error || failure[r.status]||"无法完成操作，请稍后重试"), {status:r.status,errorCode:value.error_code,committed:partial,revision:value.revision,id:value.id});
  }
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
    if (["/api/policies/apply","/api/views/apply","/api/zones/apply","/api/routing/apply", "/api/blocks/apply", "/api/state", "/api/common_records/apply", "/api/records/apply", "/api/backup/restore", "/api/ha/switch", "/api/ha/resume", "/api/ha/cancel", "/api/cluster/apply"].includes(route)&&!["failed","unknown","cancelled"].includes(value.result)) {
      const command = JSON.parse(options.body || "{}");
      const node = r.headers.get("X-HM-Sync-Node") || current;
      const revision = value.revision || command.revision || command.expected + 1;
      if (Number.isFinite(revision)&&!route.startsWith("/api/ha/")) syncTargets.set(node, Math.max(syncTargets.get(node) || 0, revision));
      showSyncStatus("syncing");
      updateSynchronization();
    }
  }
  return value;
}

function showSyncStatus(status, details = "") {
  const popup = $("#sync-status");
  if (!popup) return;
  const labels = { syncing:"正在同步",checking:"正在核对数据",offline:"节点失联",conflict:"数据冲突，需人工处理",error:"同步失败",unknown:"同步状态未知" };
  const affected = (synchronization.groups || []).filter(g=>g.state!=="synced"||g.nodes.some(n=>syncTargets.has(n)));
  const group = affected.find(v=>v.state===status)||affected[0];
  const entry = group&&managementGroups.find(g=>g.members.some(name=>group.nodes.includes(name)));
  const context = affected.length>1 ? affected.length+" 组 · " : entry&&managementGroups.length>1 ? entry.label+" · " : "";
  let title = labels[status] || "同步状态未知";
  const pending = status==="syncing";
  if(pending && group) {
    const rows=(synchronization.nodes||[]).filter(x=>group.nodes.includes(x.name));
    const latest=Math.max(group.revision||0,...rows.map(x=>Math.max(x.status?.revision||0,syncTargets.get(x.name)||0)));
    const ready=rows.filter(v=>!v.error&&v.status?.revision===latest).length;
    if(ready<group.nodes.length)title+=" "+ready+"/"+group.nodes.length;
    const delayed=rows.filter(v=>v.status?.ha?.warning||v.status?.ha?.protected);
    if(delayed.length)title="节点同步延迟 · "+delayed.length;
  }
  const shown=status!=="synced";
  motion.visible(popup,shown,"status");
  workspace.syncing(shown);
  document.body.classList.toggle("has-sync-status",shown);
  if(!shown)return;
  popup.dataset.state=["syncing","checking"].includes(status)&&!title.includes("延迟")?"pending":["error","conflict"].includes(status)?"critical":"error";
  popup.dataset.group=entry?.key||"";
  const text=context+title;
  if($("#sync-status-text").textContent!==text)$("#sync-status-text").textContent=text;
  popup.setAttribute("aria-label",text+"，查看同步状态");
  popup.title = details;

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
        if(group?.state==="synced"&&group.revision>=revision||data.nodes.some(n=>n.name===node&&n.status?.retired))syncTargets.delete(node);
        else states.push("syncing");
      }
      const priority = ["conflict", "offline", "error", "unknown", "checking", "syncing"];
      const status = priority.find(status => states.includes(status)) || "synced";
      showSyncStatus(status, data.groups.filter(group => group.state !== "synced").map(group => `${group.id} · ${group.nodes.join("、")}`).join("\n"));
      desk.revisions(data);
      if (page === "nodes"&&!document.hidden) updateNodeStatuses();
    } catch {
      if (user === account) {showSyncStatus("unknown");if(page==="nodes"&&!document.hidden)updateNodeStatuses();}
    } finally {
      syncRequest = undefined;
      if (user === account) syncTimer = setTimeout(updateSynchronization, Math.max(1000, (document.hidden&&!syncTargets.size?Math.max(10000,interval):interval) || 2000));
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
// 消息随最上层窗口切换，按实际标题和页签高度避开关闭入口。
let messageOwner;
const messageBounds=new ResizeObserver(placeMessage);
function placeMessage() {
  if(messagePopup.hidden||!messageOwner?.open)return;
  const title=messageOwner.querySelector(".related-head")||messageOwner.querySelector(".dialog-heading");
  const tabs=messageOwner.querySelector(":scope > .record-tabs,:scope > .ui-segments,:scope > .ui-tabs,:scope > .help-tools,:scope > #about-tabs");
  const edge=title?.getBoundingClientRect().bottom||0;
  const below=tabs?.getBoundingClientRect().bottom||0;
  const drawer=messageOwner.classList.contains("ui-drawer");
  const top=drawer?Math.max(edge,Math.min(innerHeight*.45,below)):edge;
  let offset=drawer||top>0&&top<innerHeight*.55 ? top+10 : 24;
  // 标题下一行有指标选择器时，也不要让提示压住正在切换的选项。
  if(drawer){
    for(const bar of messageOwner.querySelectorAll(".nm-toolbar,.rpc-controls")){
      const rect=bar.getBoundingClientRect();
      if(rect.height&&rect.top<=offset+24&&rect.bottom>offset&&rect.bottom<innerHeight*.55)
        offset=rect.bottom+8;
    }
  }
  messagePopup.style.setProperty("--message-offset",Math.round(offset)+"px");
}
function syncMessageSurface() {
  const dialog=motion.top(),parent=dialog||document.body;
  if(messagePopup.parentElement!==parent)parent.append(messagePopup);
  if(messageOwner!==dialog){
    messageBounds.disconnect();
    messageOwner=dialog;
    messagePopup.style.removeProperty("--message-offset");
    if(dialog){
      for(const el of dialog.querySelectorAll(":scope > .dialog-heading,:scope > .record-tabs,:scope > .ui-segments,:scope > .ui-tabs,:scope > .help-tools,:scope > #about-tabs"))
        messageBounds.observe(el);
      placeMessage();
    }
  }
}
function notice(text, success = false) {
  if(!success&&/^(?:signal is aborted without reason|the operation was aborted[.]?|this operation was aborted)$/i.test(text||""))return;
  clearMessageTimers();
  syncMessageSurface();
  messageText.textContent = text;
  messagePopup.className = success ? "success" : "";
  messagePopup.hidden = false;
  placeMessage();
  messageRemaining = 5000;
  if (!matchMedia("(any-hover: hover)").matches || !messagePopup.matches(":hover")) {
    resumeMessage();
  }
}
function nodeAPI(path, options = {}, node = current) {
  const query = new URLSearchParams({node, path});
  if (managementPaths.has(path)) {
    const group = managementGroups.find(group => group.key === managementKey && group.members.includes(node));
    if (!group) throw Error("当前管理对象不可用，请核对节点归属");
    query.set("scope", "management");
    if (group) query.set("group", group.key);
  }
  return api("/api/node?" + query, options);
}
function businessEditable() { return editable() && !managementReadOnly && !!state; }
function requireBusinessWrite() { if (!businessEditable()) throw Error(managementReason || "当前管理对象只读，请刷新后重试"); }

function updateManagement(groups) {
  const prior=managementGroups.find(x=>x.key===managementKey);
  managementGroups = groups;
  if(prior?.mode==="unknown"&&!groups.some(x=>x.key===managementKey)){
    const candidates=groups.filter(x=>x.members.includes(prior.anchor));
    if(candidates.length===1&&!desk.dirty()&&!desk.pending()&&!$("dialog[open]")){
      desk.select(candidates[0]);
      if(managementPages.has(page))queueMicrotask(()=>refresh().catch(e=>notice(e.message)));
    }
  }
  const previous = managementReadOnly;
  const selected = groups.find(group => group.key === managementKey) || (!managementKey ? groups[0] : null);
  if (selected) {
    managementKey = selected.key;
    if (!selected.members.includes(current)) current = selected.anchor;
    managementReadOnly = selected.read_only;
    managementReason = selected.reason;
  } else { managementReadOnly = true; managementReason = "管理对象不可用，请检查后端连接"; }
  const select = $("#backend");
  const options=JSON.stringify(groups.map(g=>[g.key,g.label]));
  if(select.dataset.options!==options||!selected){
    select.replaceChildren(...groups.map(g=>new Option(g.label,g.key)));
    select.dataset.options=selected?options:"";
  }
  if (!selected && managementKey)select.add(new Option("原管理对象不可用",managementKey));
  select.value = managementKey;
  updateManagementHeader();
  if (previous !== managementReadOnly && managementPages.has(page) && state && !refreshPending && !$("dialog[open]")) {
    if (page === "backup" && $(".backup-panel")) updateBackupAccess();
    else if (desk.dirty()||desk.pending())return;
    else render();
  }
  const submit = $("#editor [type=submit]");
  if (submit && managementPages.has(page) && (managementReadOnly || previous !== managementReadOnly)) submit.disabled = !businessEditable();
}
function updateManagementHeader() {
  const relevant = managementPages.has(page);
  const group = managementGroups.find(group => group.key === managementKey);
  $("#management-picker").hidden = !relevant || managementGroups.length < 2 && !!group;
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
      .catch((e) => {if(e.name!=="AbortError")notice(e.message)});
  return b;
}
function dialogCloseButton(dialog) {
  const close = button("×", () => dialog.close(), "plain dialog-close");
  close.setAttribute("aria-label", "关闭");
  return close;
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
    cell.scope = "col";
    if (header instanceof HTMLElement && header.dataset.recordSort) {
      cell.classList.add("record-sort-header");
      cell.setAttribute("aria-sort", header.dataset.sortDirection || "none");
    }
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
      else {
        td.textContent = v ?? "—";
        if (typeof v === "string" && v.length > 12) td.title = v;
      }
      tr.append(td);
    });
    body.append(tr);
  });
  t.append(body);
  wrap.append(t);
  if (!rows.length) wrap.append(el("div", "暂无可显示的条目", "empty"));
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
  activeColumns?.close();
  if(typeof dnsDiagnostic!=="undefined")dnsDiagnostic.clear();
  if(typeof auditPage!=="undefined")auditPage.clear();auditNode="";
  ++refreshSerial;
  pageRequest?.abort();
  pageController?.abort();
  disposeTrend();
  cancelPageReveal();
  releasePage();displayedGroup=displayedPage=undefined;
  summary = { latest: {}, events: [] }; trend = undefined;
  ui.closeMenu();ui.showNav(false);webUpdate.signedOut();desk.logout();
  managementGroups = []; managementKey = ""; current = ""; state = null;
  managementReadOnly = true; managementReason = "正在确认主节点";
  clearTimeout(syncTimer);
  syncTargets.clear();
  synchronization = { nodes: [], groups: [] };
  if(typeof nodeReport!=="undefined"){nodeReport=null;nodeAccount=null;nodeLists={};}
  showSyncStatus("synced");
  user = undefined;
  sessionDeadline = 0;
  lastActivityRequest = 0;
  clearTimeout(sessionTimer);
  clearTimeout(activityTimer);
  activityTimer = undefined;
  motion.clear();
  resetRecordView();
  if (!$("#app").hidden) loginMemory.reset();
  $("#login").hidden = false;
  $("#app").hidden = true;
  loginMemory.restore();
  $("#content").replaceChildren();
  $("#edit-fields").replaceChildren();
  $("#identity").textContent="";$("#nav").replaceChildren();
  nodes={backends:[],gateways:[]};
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
    if(user===currentUser){if(!desk.matches(info))return showLogin("登录身份已改变，请重新登录");updateSessionDeadline(info);}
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
    if(user===currentUser){if(!desk.matches(info))return showLogin("登录身份已改变，请重新登录");updateSessionDeadline(info);}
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
  if (webUpdate.signedIn(user.name)) return;
  const signed=user;
  await desk.load("base");
  if(user!==signed)return;
  nodes = await api("/api/nodes");
  nodes.gateways ||= [];
  await updateSynchronization();
  if(user!==signed)return;
  desk.start();workspace.bind();
  $("#identity").replaceChildren(el("span",user.name));
  $("#nav").replaceChildren(
    ...pages.filter(p=>p[0]!=="backup"||editable()).flatMap(([id,,title]) => {
      const b = el("a");b.href="#/"+id;
      b.onclick=e=>{if(e.ctrlKey||e.metaKey||e.shiftKey||e.altKey)return;e.preventDefault();navigate(id)};
      b.dataset.page = id;
      b.append(ui.icon(id),el("span",title));
      const section={records:"解析管理",nodes:"系统运维"}[id];
      return section?[el("div",section,"nav-heading"),b]:[b];
    }),
  );
  $("#login").hidden = true;
  $("#app").hidden = false;
  await refresh();
}
// 请求和当前页面分别持有取消信号。后台取数被用户输入打断时，原列表仍能继续查询。
let pageRequest,displayedPage;
function keepListPosition(content) {
  const offsets=Array.from(content.querySelectorAll(".table-wrap"),box=>box.scrollLeft);
  const open=new Set(Array.from(content.querySelectorAll("details[open] > summary"),s=>s.textContent));
  const y=window.scrollY;
  return ()=>{
    for(const summary of content.querySelectorAll("details > summary")){
      if(open.has(summary.textContent))summary.parentElement.open=true;
    }
    content.querySelectorAll(".table-wrap").forEach((box,i)=>{if(offsets[i])box.scrollLeft=offsets[i];});
    if(window.scrollY!==y)window.scrollTo({top:y,behavior:"instant"});
  };
}
async function reloadCurrent() {
  if(refreshPending)return;
  const content=$("#content"), local=content.querySelector("[data-list-refresh]");
  if(displayedPage===page&&displayedGroup===managementKey&&local?.listRefresh){
    if(local.dataset.refreshing)return;
    local.dataset.refreshing="true";
    try{await local.listRefresh();}finally{delete local.dataset.refreshing;}
    return;
  }
  const dashboard=page==="nodes"||page==="overview";
  return refresh({background:dashboard,force:dashboard,manual:true});
}
async function refresh({background = false, force = false, afterWrite = false, manual = false} = {}) {
  if (background && refreshPending && !force) return;
  const content=$("#content");
  const retain=(manual||background)&&displayedPage===page&&displayedGroup===managementKey&&
    content.childElementCount&&!content.querySelector(":scope > .page-skeleton,:scope > [role=alert]");
  pageRequest?.abort();
  const controller=pageRequest=new AbortController();
  function adopt(){
    if(pageController===controller)return;
    pageController?.abort();
    pageController=controller;
  }
  if(!retain)adopt();
  // 同页刷新期间如果操作了当前列表，丢弃原条件的回包，即使响应前输入框已经失焦。
  const supersede=()=>controller.abort();
  const watch=retain&&managementPages.has(page);
  const priorAccess=managementReadOnly;
  if(watch)for(const type of ["input","change","click"])content.addEventListener(type,supersede,true);
  refreshPending = true;
  const serial = ++refreshSerial, activePage = page, target = current, account = user,groupID=managementKey;
  const valid = () => !controller.signal.aborted && serial === refreshSerial && activePage === page && target === current && groupID===managementKey && account === user;
  if (!background) activeColumns?.close();
  if(manual&&retain)content.setAttribute("aria-busy","true");
  if (!retain && !afterWrite && !background && !$("dialog[open]")) beginPage(valid);
  try {
    await desk.load(activePage);
    if(!valid())return;
    if (managementPages.has(activePage)) {
      try {
        const next = activePage === "backup" ? {} : activePage === "policies" ? await policyPage.call("query",{},controller.signal) : activePage === "views" ? await viewPage.call("query",{},controller.signal) : activePage === "zones" ? await zonePage.call("query",{},controller.signal)
          : activePage === "routing" ? await nodeAPI("/api/routing/query", {method:"POST", body:"{}", signal:controller.signal}, target)
          : activePage === "records" ? await requestRecordPage(controller.signal)
          : activePage === "blocks" ? await requestBlockPage(controller.signal)
          : activePage === "common_records" ? await requestLibraryPage(controller.signal)
          : await nodeAPI("/api/state", {signal: controller.signal}, target);
        if (!valid()) return;
        if (retain && (background&&desk.busyReading()||$("dialog[open]")||desk.dirty()||ui.reading(content))) return;
        state = next;desk.clearChange(background);
      } catch (err) {
        if (!valid()) return;
        if(err.status===403)throw err;
        if (retain) {
          if(!background)notice("刷新失败，保留原列表。"+err.message);
          return;
        }
        if (["records","common_records","blocks","routing","zones","views","policies"].includes(activePage)) {
          $("#updated").textContent = "";
          state = {queryError:err.message};
          return render();
        }
        managementReadOnly = true;
        managementReason = err.message;
        state = {records: []};
      }
    } else if (["overview", "nodes"].includes(activePage)) {
      const [next, history] = await Promise.all([
        api(activePage==="nodes"?"/api/node-status"+(force||!background?"?fresh=1":""):"/api/summary", {signal: controller.signal}),
        activePage === "overview" ? api("/api/trend?all=1&overview=1&points=600&window=" + overviewWindow + "ms", {signal: controller.signal}) : undefined,
      ]);
      if (!valid()) return;
      summary = next;
      trend = history;
    }
    if (!valid()) return;
    if(!["backup","audit","diagnose"].includes(activePage))markUpdated();
    if(background&&managementPages.has(activePage)&&($("dialog[open]")||desk.dirty()))return;
    if (background && activePage === "nodes" && $(".nm-summary")) {updateNodeStatuses();if(force&&$(".rpc-host"))communicationUI.refresh()}
    // 总览只原位更新图表和摘要，打开帮助或详情不应丢弃已经返回的时段。
    else if (background && activePage === "overview" && trendChart) overview();
    else if (!background || !$("dialog[open]")) {
      const restore=retain?keepListPosition(content):null;
      adopt();
      await render();
      if(valid()){
        if(restore)restore();
        else workspace.entered(activePage,background);
      }
    }
  } catch (err) {
    if (!valid() || err.name === "AbortError") return;
    if(activePage==="nodes"&&background)updateNodeStatuses();
    if(err.status===403){
      pageController?.abort();state=null;displayedPage=undefined;
      showPageLoading("当前账号没有查看权限，请在账号与会话中核对权限。");
      return;
    }
    if(activePage==="overview" && background && trendChart) trendChart.failed(err);
    if(!retain&&!background&&!$("dialog[open]"))showPageLoading(err.message||"无法读取数据，请检查节点连接。");
    throw err;
  } finally {
    if(watch)for(const type of ["input","change","click"])content.removeEventListener(type,supersede,true);
    if(pageRequest===controller)pageRequest=undefined;
    if (serial === refreshSerial) {
      refreshPending = false;
      releasePage();
      $("#content").removeAttribute("aria-busy");
      if(watch&&priorAccess!==managementReadOnly&&state&&activePage===page&&!desk.dirty()&&!desk.pending()&&!$("dialog[open]")){
        render();
      }
    }
  }
}
function disposeTrend() {
  trendChart?.destroy();
  trendChart = undefined;
}
function markUpdated() {
  const stamp = $("#updated");
  delete stamp.dataset.overviewState;
  stamp.textContent = "更新于 " + beijingClock.format(new Date());
  stamp.title = "当前页面最近一次成功获取数据的时间（北京时间）";
}
function navigate(id) {
  return desk.guard(()=>{
    ui.closeMenu();ui.showNav(false);
    dnsDiagnostic.navigating(id);
    libraryNavigation(id);
    desk.route(id);renderHeader();
    $("#page-title").focus({preventScroll:true});
    refresh().catch(err => notice(err.message));
  });
}
function renderHeader() {
  $("#overview-window").hidden = page !== "overview";
  if (page !== "overview") delete $("#updated").dataset.overviewState;
  updateManagementHeader();
  const item = pages.find((p) => p[0] === page);
  $("#page-title").textContent = item[2];
  pageHelp.update(page, item[2]);
  document
    .querySelectorAll("#nav [data-page]")
    .forEach(n=>{
      const selected=n.dataset.page===page;
      n.classList.toggle("active",selected);
      if(selected)n.setAttribute("aria-current","page");else n.removeAttribute("aria-current");
    });
}
// 快请求直接换页。等待期间只保留同一管理对象的旧画面，操作立即失效。
let pendingPage, displayedGroup;
function releasePage() {
  const pending = pendingPage;
  if (!pending) return;
  pendingPage = null;
  clearTimeout(pending.timer);
  pending.content.inert = false;
  pending.content.classList.remove("page-retiring");
}
function beginPage(valid) {
  const content = $("#content");
  cancelPageReveal();
  releasePage();
  renderHeader();
  $("#updated").textContent = "";
  if (!motion.enabled() || !content.childElementCount || displayedGroup!==managementKey ||
      content.querySelector(":scope > .page-skeleton")) {
    showPageLoading();
    return;
  }
  content.inert = true;
  content.setAttribute("aria-busy","true");
  content.classList.add("page-retiring");
  pendingPage = {content, timer:setTimeout(()=>{
    if (valid()) showPageLoading();
  },110)};
}
function showPageLoading(message = "") {
  releasePage();
  disposeTrend();
  cancelPageReveal();
  renderHeader();
  $("#updated").textContent="";
  if (message) {
    const error = el("p", message, "help"); error.setAttribute("role", "alert");
    $("#content").replaceChildren(error,message.includes("权限")?button("查看我的权限",()=>workspace.account()):button("重新读取",()=>refresh()));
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
    for (let index = 0; index < 6; index++) cards.append(placeholder("stat"));
    const charts = el("div", undefined, "overview-charts");
    charts.append(placeholder("chart"), placeholder("chart"));
    loading.append(cards, charts, placeholder(), placeholder(), placeholder(), placeholder());
  } else if (page === "nodes") {
    loading.append(placeholder("nodes"), placeholder("nodes"));
  } else if (page === "routing" || page === "policies") {
    loading.append(placeholder("stat"), placeholder("records"));
  } else if (page === "backup") {
    if(editable())loading.append(placeholder("stat"));
    loading.append(placeholder(editable() && !managementReadOnly ? "backup" : "export"));
    if(editable())loading.append(placeholder("records"));
  } else {
    const kinds = {records: "records", common_records: "records", blocks: "records", diagnose: "form"};
    loading.append(placeholder(kinds[page] || ""));
  }
  $("#content").replaceChildren(loading);
  if(motion.enabled())loading.animate([{opacity:.35},{opacity:1}],{duration:120,easing:"ease-out"});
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
  disposeTrend();
  const content = $("#content");
  const skeleton = Array.from(content.children).find(item => item.classList.contains("page-skeleton") && !item.classList.contains("page-skeleton-outgoing"));
  cancelPageReveal();
  content.replaceChildren(...children);
  content.removeAttribute("aria-busy");
  return skeleton;
}
function revealPageContent(skeleton) {
  if (!skeleton || !motion.enabled()) return;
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

  const fast = !!pendingPage;
  releasePage();
  displayedGroup=managementKey;displayedPage=page;
  const skeleton = replacePageContent();
  switch (page) {
    case "overview":
      overview();
      break;
    case "blocks":
      blockPage();
      break;
    case "records":
      domainRecords();
      break;
    case "common_records":
      libraryPage();
      break;
    case "zones":
      zonePage.show();
      break;
    case "routing":
      routing();
      break;
    case "views":
      viewPage.show();
      break;
    case "policies":
      policyPage.show();
      break;
    case "nodes":
      nodePage();
      break;
    case "audit":
      auditPage.show();
      break;
    case "diagnose":
      dnsDiagnostic.show();
      break;
    case "backup":
      backupCenter.show();
      break;
  }
  dnsDiagnostic.after();
  revealPageContent(skeleton);
  if(fast && motion.enabled()) $("#content").animate({opacity:[.67,1]},{duration:140,easing:"ease-out"});
}
function overview() {
  if (!trendChart) trendChart = createOverview();
  trendChart.update(trend);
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
    const saved = Number(desk.prefs.getItem(prefix + "pageSize"));
    if (recordPageSizes.includes(saved)) return saved;
  } catch {
    // 浏览器禁用存储时使用默认条数。
  }
  return recordPageSizes[0];
}
function readRecordSort(prefix, columns) {
  try {
    const saved = JSON.parse(desk.prefs.getItem(prefix + "sort"));
    if (saved && columns.some(column => column.key === saved.key) && ["asc", "desc"].includes(saved.direction)) {
      return {key: saved.key, direction: saved.direction};
    }
  } catch {
    // 浏览器存储不可用或内容无效时使用默认排序。
  }
  return {key: "created_at", direction: "desc"};
}
function recordStatusOrder(record, now = Date.now() / 1000) {
  return record.disabled ? 1 : record.expires_at && record.expires_at <= now ? 2 : 0;
}
// 切换字段从升序开始。同一规则同时决定按钮提示、键盘操作与实际排序方向。
function nextRecordSort(current, key) {
  return {key, direction: current.key === key && current.direction === "asc" ? "desc" : "asc"};
}
function recordSortHeader(column, change, recordSort) {
  const active = recordSort.key === column.key;
  const next = nextRecordSort(recordSort, column.key).direction === "asc" ? "升序" : "降序";
  const header = button("", () => change(column.key), "record-sort-button");
  header.dataset.recordSort = column.key;
  if (active) header.dataset.sortDirection = recordSort.direction === "asc" ? "ascending" : "descending";
  header.classList.toggle("active", active);
  header.title = `按${column.label}${next}排列`;
  header.setAttribute("aria-label", header.title);
  const icon = el("span", active ? recordSort.direction === "asc" ? "↑" : "↓" : "", "record-sort-icon");
  icon.setAttribute("aria-hidden", "true");
  header.append(el("span", column.label), icon);
  return header;
}
function resetRecordView() {
  if(typeof libraryNavigation!=="undefined")libraryNavigation("reset");
  commonList.filters = {};
  commonList.revision = undefined;
  blockList.filters = {};
  blockList.revision = undefined;
  recordList.filters = {};
  recordList.revision = undefined;
  for (const list of [recordList, commonList, blockList]) {
    list.selected.clear();
    list.page = 1;
    list.search = "";
  }
}
// 历史接口只提供是否有下一页；有准确总数的列表可额外显示总页数。
function simplePager(title, region, go) {
  const element=el("div",undefined,"simple-pager");
  element.setAttribute("role","navigation");
  element.setAttribute("aria-label",title+"分页");
  const label=el("span");
  label.setAttribute("role","status");
  const previous=button("上一页",()=>turn(-1)),next=button("下一页",()=>turn(1));
  element.append(previous,label,next);
  element.hidden=true;
  let page=0,more=false,waiting=false;
  function busy(value){
    waiting=value;
    element.setAttribute("aria-busy",String(value));
    previous.disabled=value||page<=1;
    next.disabled=value||!more;
  }
  function update(number,hasNext,caption){
    page=number;more=hasNext;
    label.textContent=caption||"第 "+number+" 页";
    element.hidden=false;
    busy(false);
  }
  async function turn(step){
    if(waiting||!element.isConnected||(step<0?page<=1:!more))return;
    const before=page;
    busy(true);
    try{
      await go(page+step);
    }finally{
      busy(false);
      // 重新绘制的控件和复用的控件都只在成功翻页后定位，失败时留在原页。
      if(document.activeElement===document.body){
        if(before!==page||!element.isConnected)listMotion.pageStart(region);
        else (step<0?previous:next).focus({preventScroll:true});
      }
    }
  }
  return {element,update,busy};
}

function recordPager(draw, list, region, title) {
  const pager = el("div", undefined, "record-pager");
  pager.setAttribute("role", "navigation");
  pager.setAttribute("aria-label",title+"分页");
  region.tabIndex=-1;
  region.classList.add("page-results");
  region.setAttribute("role","group");
  region.setAttribute("aria-label",title);

  const selectAll = el("input", undefined, "record-selection");
  selectAll.type = "checkbox";
  const selectLabel = el("label", undefined, "record-select-all");
  selectLabel.append(selectAll, el("span", "全选本页"));

  const controls = el("div", undefined, "record-page-controls");
  const size = el("select", undefined, "record-page-size");
  size.setAttribute("aria-label", "每页条数");
  for (const count of recordPageSizes) size.add(new Option(`每页 ${count} 条`, count));
  size.value = String(list.size);
  const jump = el("form", undefined, "record-page-jump");
  const jumpLabel = el("label");
  const target = el("input");
  target.type = "text";
  target.inputMode = "numeric";
  target.setAttribute("aria-label", "跳转页码");
  jumpLabel.append("跳转", target, "页");
  jump.append(jumpLabel);
  const pageStatus = el("div", undefined, "record-page-status");
  pageStatus.setAttribute("role","status");
  pageStatus.setAttribute("aria-atomic","true");
  const currentPage = el("span", "", "record-current-page");
  const totalPages = el("span", "", "record-total-pages");
  pageStatus.append(currentPage, " ", totalPages);
  const previous = button("上一页", () => move(list.page-1,previous));
  const next = button("下一页", () => move(list.page+1,next));
  let lastPage=1, waiting=false, navigation, renderID=0, edit=0;
  target.oninput=()=>{edit++;};
  const locked=()=>waiting||pager.inert||!pager.isConnected;
  function busy(value) {
    waiting=!!value;
    pager.setAttribute("aria-busy",String(waiting));
    previous.disabled=waiting||list.page<=1;
    next.disabled=waiting||list.page>=lastPage;
    size.disabled=waiting;
    // 输入框保持可编辑，自动刷新不能丢掉待跳转的数字或焦点。
    target.setAttribute("aria-busy",String(waiting));
    if(!waiting && navigation) {
      list.page=navigation.page;
      list.size=navigation.size;
      size.value=String(list.size);
      navigation=null;
      previous.disabled=list.page<=1;
      next.disabled=list.page>=lastPage;
    }
  }
  function move(number,control,newSize=list.size) {
    if(locked()||number<1||number>lastPage)return;
    if(number===list.page&&newSize===list.size){
      if(control===target)target.value="";
      return;
    }
    const op=navigation={page:list.page,size:list.size,control,edit};
    list.page=number;list.size=newSize;
    busy(true);
    // 同步列表在 draw 内调用 update，远程列表在请求完成后调用。
    const fail=err=>{
      if(navigation===op)busy(false);
      if(err?.name!=="AbortError")notice(err.message);
    };
    try{Promise.resolve(draw()).catch(fail);}catch(err){fail(err);}
  }
  size.onchange=()=>move(1,size,Number(size.value));
  jump.onsubmit=event=>{
    event.preventDefault();
    if(locked()){
      if(waiting)notice("列表更新中，已保留输入，请稍后按回车跳转。");
      return;
    }
    const value=target.value.trim(), number=Number(value);
    if(!/^\d+$/.test(value)||number<1||number>lastPage){
      notice(`请输入 1 至 ${lastPage} 之间的页码。`);return;
    }
    move(number,target);
  };
  const pageButtons = el("div", undefined, "record-page-buttons");
  pageButtons.append(previous, next);
  const options=el("div",undefined,"record-page-options");
  const position=el("div",undefined,"record-page-position");
  options.append(size,jump);
  position.append(pageStatus,pageButtons);
  controls.append(options,position);
  if (["records","blocks","common_records","links","zones","views","policy-source","policy-domain","audit","backups","forwards"].includes(list.key)||(["node-backend","node-gateway"].includes(list.key)&&control())) pager.append(selectLabel);
  pager.append(controls);
  function update(pageCount) {
    const op=navigation;
    navigation=null;
    lastPage=Math.max(1,Number(pageCount)||1);
    list.page=Math.min(lastPage,Math.max(1,list.page||1));
    busy(false);
    const id=++renderID;
    if(op?.control===size){
      try{desk.prefs.setItem(list.prefix+"pageSize",size.value);}catch{}
    }
    if(op?.control===target&&op.edit===edit)target.value="";
    ui.hint(currentPage,`当前第 ${list.page} 页`);
    ui.hint(totalPages,`共 ${lastPage} 页`);
    if(!op)return;
    requestAnimationFrame(()=>{
      if(!pager.isConnected||id!==renderID||waiting||pager.hidden||op.edit!==edit)return;
      const focus=document.activeElement;
      if(focus!==document.body&&focus!==op.control)return;
      listMotion.pageStart(region);
    });
  }
  return {element:pager,selectAll,update,busy};
}
function searchBox(placeholder, value, onSearch) {
  const box = el("div", undefined, "search-box");
  const input = el("input");
  input.placeholder = placeholder;
  input.setAttribute("aria-label", placeholder);
  input.value = value;
  // 输入法组词期间保留当前结果。不同浏览器可能在 compositionend 前或后补发 input。
  let composing=false,original="",finishing=false,timer;
  function publish(){
    clearTimeout(timer);
    const unchanged=finishing&&input.value===original;
    finishing=false;
    if(!unchanged)onSearch(input.value);
  }
  input.addEventListener("compositionstart",()=>{
    clearTimeout(timer);original=input.value;composing=true;finishing=false;
  });
  input.addEventListener("compositionend",()=>{
    if(!composing)return;
    composing=false;finishing=true;
    timer=setTimeout(()=>{if(input.isConnected)publish();},0);
  });
  input.oninput=e=>{if(!composing&&!e.isComposing)publish();};
  const clear = button("×", () => {
    clearTimeout(timer);composing=finishing=false;
    input.value = "";
    input.focus({preventScroll:true});
    onSearch("");
  }, "search-clear");
  clear.setAttribute("aria-label", "清空搜索");
  box.append(input, clear);
  return box;
}
function readRecordColumns(prefix, columns) {
  try {
    const saved = JSON.parse(desk.prefs.getItem(prefix + "columns"));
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
// 各栏目共享同一个非模态浮层。重绘表格时保持锚点、键盘焦点与滚动位置。
let activeColumns;
// 排序偏好可能跨页面保存，不能让列表状态一直持有上个页面的按钮和绘制回调。
const columnTriggers = new WeakMap();
function updateColumnSort(list) {
  const trigger = columnTriggers.get(list)?.deref();
  if (!trigger) return;
  const hidden = !list.visible.has(list.sort.key) && list.columns.find(c => c.key === list.sort.key);
  trigger.classList.toggle("column-sort-hidden", !!hidden);
  if (hidden) {
    trigger.title = "当前按隐藏列「" + hidden.label + "」" + (list.sort.direction === "asc" ? "升序" : "降序") + "排列";
    trigger.setAttribute("aria-description", trigger.title);
  } else {
    trigger.removeAttribute("title");
    trigger.removeAttribute("aria-description");
  }
}
function columnButton(draw, list) {
  const trigger = button("选择列", () => chooseRecordColumns(trigger, draw, list));
  columnTriggers.set(list, new WeakRef(trigger));
  updateColumnSort(list);
  trigger.setAttribute("aria-haspopup", "dialog");
  trigger.setAttribute("aria-controls", "record-columns");
  trigger.setAttribute("aria-expanded", "false");
  return trigger;
}
function chooseRecordColumns(trigger, draw, list) {
  const same = activeColumns?.trigger === trigger;
  activeColumns?.close();
  if (same || !trigger.isConnected) return;
  ui.closeMenu();
  const popup = $("#record-columns");
  const choices = $("#record-column-list");
  const ctrl = new AbortController();
  const {signal} = ctrl;
  const observer = new ResizeObserver(place);
  let side;
  function close(focus = false) {
    if (signal.aborted) return;
    ctrl.abort();
    observer.disconnect();
    trigger.setAttribute("aria-expanded", "false");
    activeColumns = null;
    motion.floatOut(popup,()=>choices.replaceChildren());
    if (focus && trigger.isConnected) trigger.focus({preventScroll:true});
  }
  function place() {
    if (signal.aborted) return;
    const ideal = choices.scrollHeight + popup.firstElementChild.offsetHeight + 2;
    side = ui.placePopup(trigger,popup,ideal,side,110);
    if (!side) return close();
    const focused = choices.querySelector(":focus");
    if (focused) {
      const r = focused.getBoundingClientRect(), frame = choices.getBoundingClientRect();
      if (r.top < frame.top) choices.scrollTop -= frame.top-r.top;
      else if (r.bottom > frame.bottom) choices.scrollTop += r.bottom-frame.bottom;
    }
  }
  choices.replaceChildren(...list.columns.map(column => {
    const label = el("label", undefined, "record-column-choice");
    const checkbox = el("input");
    checkbox.type = "checkbox";
    checkbox.value = column.key;
    checkbox.checked = !!column.required || list.visible.has(column.key);
    checkbox.disabled = !!column.required;
    if (checkbox.disabled) label.title = "此列始终显示";
    checkbox.onchange = () => {
      if (checkbox.checked) list.visible.add(column.key);
      else list.visible.delete(column.key);
      try { desk.prefs.setItem(list.prefix + "columns", JSON.stringify([...list.visible])); }
      catch { notice("浏览器未能保存列设置，本次显示已更新"); }
      updateColumnSort(list);
      draw();
      place();
    };
    label.append(checkbox, el("span", column.label));
    if (column.key === list.sort.key) {
      const arrow = el("span", list.sort.direction === "asc" ? "↑" : "↓", "column-sort-arrow");
      arrow.setAttribute("aria-hidden", "true");
      checkbox.setAttribute("aria-description", "当前按此列" + (list.sort.direction === "asc" ? "升序" : "降序") + "排列");
      label.append(arrow);
    }
    return label;
  }));
  activeColumns = {trigger, close};
  trigger.setAttribute("aria-expanded", "true");
  popup.hidden = false;
  if(popup.showPopover && !popup.matches(":popover-open"))popup.showPopover();
  choices.scrollTop = 0;
  place();
  if (signal.aborted) return;
  motion.floatIn(popup,trigger);
  observer.observe(trigger);
  observer.observe(popup);
  const exit = $("#record-columns-close");
  exit.addEventListener("click", () => close(true), {signal});
  for (const type of ["pointerdown", "focusin"]) {
    document.addEventListener(type, e => {
      if (!popup.contains(e.target) && !trigger.contains(e.target)) close();
    }, {capture:true,signal});
  }
  document.addEventListener("keydown", e => {
    if (e.key === "Escape") {
      e.preventDefault();
      close(true);
    }
    if (e.key === "Tab" && e.shiftKey && e.target === exit) {
      e.preventDefault();
      close(true);
    } else if (e.key === "Tab" && !e.shiftKey && e.target === [...choices.querySelectorAll("input:enabled")].at(-1)) close(true);
  }, {signal});
  document.addEventListener("scroll", e => { if (!popup.contains(e.target)) place(); }, {capture:true,signal});
  window.addEventListener("resize", place, {signal});
  (choices.querySelector("input:enabled") || exit).focus({preventScroll:true});
  place();
}
// 关联说明由后端拼接。仅替换系统提供的状态，保留名称和记录值原文。
function relatedConfigDetail({kind, detail, id}) {
  if (kind === "域名屏蔽" && (detail === "屏蔽 · 已停用" || detail === "例外 · 已停用")) {
    return detail.replace("已停用", "停用");
  }
  if (kind === "条件转发" && id && detail === id + " · 已停用") return id + " · 停用";
  return detail;
}
function recordStatusCell(record) {
  const cell = el("span", undefined, "record-status");
  const now = page === "records" ? recordServerNow() : page === "blocks" ? blockNow() : Date.now()/1000;
  const status = recordStatusOrder(record, now);
  const soon = !status && record.expires_at && record.expires_at <= now + 7*86400;
  const label = soon ? ["即将到期","warn"] : [["启用","good"],["停用","neutral"],["已到期","bad"]][status];
  cell.append(el("span",label[0],"badge "+label[1]));
  if (record.expires_at) cell.title = "到期时间 " + recordTime(record.expires_at);
  if (record.force_resolve) cell.append(badge("强制解析"));
  return cell;
}
function recordTime(timestamp) {
  return timestamp ? beijingTime(new Date(timestamp * 1000)) : "—";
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
function openEditor(recordLayout = false, identity="", submitLabel="保存变更") {
  const editor = $("#editor");
  editor.querySelector("[type=submit]").textContent=submitLabel;
  webUpdate.beginEdit();desk.begin(identity);
  editor.querySelector("[type=submit]").disabled = !businessEditable();
  editor.classList.toggle("record-dialog", recordLayout);
  ui.drawer(editor,recordLayout ? "drawer" : "center");
  if (recordLayout) {
    ui.drawerDraft(editor,()=>ui.drawerValues($("#edit-fields")));
    ui.drawerBusy(editor,()=>desk.pending() || !!$("#edit-fields > [inert]"));
  }
  motion.open(editor);
  syncMessageSurface();
  if (recordLayout) $("#edit-fields").scrollTop = 0;
}
// 同一时间仅允许一个字段提示；文字仍在表单内，供 aria-describedby 和动作切换共用。
let activeFieldHelp;
function fieldHelp(grid, input, id, label, text) {
  const hint = el("span", text, "record-force-hint");
  const anchor = el("span", undefined, "record-help");
  const help = button("?", () => {
    if (pinned) return close();
    pinned = true;
    show();
  }, "record-help-button");
  hint.id = id;
  hint.setAttribute("role", "tooltip");
  if (hint.showPopover) hint.setAttribute("popover", "manual");
  hint.hidden = true;
  help.setAttribute("aria-label", label);
  help.setAttribute("aria-controls", id);
  help.setAttribute("aria-expanded", "false");
  for (const node of [input,help]) node.setAttribute("aria-describedby", id);
  anchor.append(help, hint);

  let pinned = false, timer, session;
  function position() {
    if (!session) return;
    const r = help.getBoundingClientRect();
    const viewport = help.closest("#edit-fields,dialog")?.getBoundingClientRect();
    const left = Math.max(0, viewport?.left ?? 0) + 10;
    const right = Math.min(document.documentElement.clientWidth, viewport?.right ?? innerWidth) - 10;
    const top = Math.max(0, viewport?.top ?? 0);
    const bottom = Math.min(innerHeight, viewport?.bottom ?? innerHeight);
    const x = r.left + r.width / 2;
    if (!r.width || r.bottom <= top || r.top >= bottom || x < left || x > right) return close();
    hint.style.setProperty("--help-space", Math.max(0,right - left) + "px");
    const above = r.top - top - 16, below = bottom - r.bottom - 16;
    const up = above >= hint.scrollHeight || above >= below;
    const room = Math.max(0,Math.floor(up ? above : below));
    hint.style.maxHeight = room + "px";
    hint.classList.toggle("limited", hint.scrollHeight > room);
    const start = Math.max(left, Math.min(x - hint.offsetWidth / 2, right - hint.offsetWidth));
    hint.dataset.side = up ? "above" : "below";
    hint.style.left = start + "px";
    hint.style.top = (up ? r.top - 8 - hint.offsetHeight : r.bottom + 8) + "px";
    hint.style.setProperty("--help-x", x - start + "px");
  }
  function close(immediate = false) {
    clearTimeout(timer);
    pinned = false;
    if (!session) return;
    session.abort();
    session = null;
    activeFieldHelp = null;
    help.setAttribute("aria-expanded", "false");
    function dismiss() {
      if (hint.hidePopover && hint.matches(":popover-open")) hint.hidePopover();
    }
    if (immediate) { motion.hide(hint); dismiss(); }
    else motion.visible(hint,false,"hint",dismiss);
  }
  function show() {
    clearTimeout(timer);
    if (session || !anchor.isConnected) return;
    activeFieldHelp?.(true);
    activeFieldHelp = close;
    session = new AbortController();
    const {signal} = session;
    help.setAttribute("aria-expanded", "true");
    motion.visible(hint,true,"hint");
    if (hint.showPopover && !hint.matches(":popover-open")) hint.showPopover();
    hint.scrollTop=0;
    position();
    if (signal.aborted) return;
    const observer = new ResizeObserver(position);
    observer.observe(help);
    observer.observe(hint);
    signal.addEventListener("abort",()=>observer.disconnect(),{once:true});
    window.addEventListener("resize",position,{signal});
    document.addEventListener("scroll",position,{capture:true,signal});
    document.addEventListener("pointerdown",event=>{
      if (!anchor.contains(event.target)) close();
    },{capture:true,signal});
    document.addEventListener("focusin",event=>{
      if (!anchor.contains(event.target)) close();
    },{capture:true,signal});
    window.addEventListener("keydown",event=>{
      if (event.key !== "Escape" || event.isComposing) return;
      // 保留原生选择框和日历对 Esc 的处理。
      if (CSS.supports("selector(:open)") && event.target.matches?.("select:open,input:open")) return;
      event.preventDefault();
      event.stopImmediatePropagation();
      close();
    },{capture:true,signal});
    help.closest("dialog")?.addEventListener("close",()=>close(true),{signal,once:true});
  }
  anchor.onpointerenter = event => { if (event.pointerType !== "touch") show(); };
  anchor.onpointerleave = () => {
    if (!pinned && !help.matches(":focus-visible")) timer = setTimeout(close,120);
  };
  help.onfocus = () => { if (help.matches(":focus-visible")) show(); };
  help.onblur = () => close();
  return anchor;
}
function appendRecordMetadata(grid, record) {
  for (const [name, title] of [["owner", "负责人"], ["project", "项目"], ["remark", "备注"]]) {
    const label = field(title, name, record[name] || "", "textarea", true);
    label.classList.add("record-metadata-field");
    $("textarea", label).rows = 1;
    grid.append(label);
  }
}
async function previewHASwitch(node){return nodeCommands.switchPreview(node);}
function backupRow(title, help, actions) {
  const row = el("section", undefined, "backup-row");
  const description = el("div");
  description.append(el("h2", title), el("p", help, "backup-help"));
  row.append(description, actions);
  return row;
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
    desk.signal();closeMessage();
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
$("#logout").onclick = () => desk.guard(async () => {
  clearTimeout(activityTimer);
  activityTimer = undefined;
  try {
    await api("/api/logout", { method: "POST", body: "{}" });
    desk.saved();desk.forget();desk.signal();showLogin();
  } catch (err) {
    notice(err.message);
  }
});
$("#reload").onclick=()=>{
  // 明确放弃草稿时重新初始化编辑计划，普通刷新才复用列表。
  const discard=desk.dirty();
  desk.guard(()=>(discard?refresh():reloadCurrent()).catch(e=>notice(e.message)));
};
$("#backend").onchange=()=>{
  const g=managementGroups.find(group=>group.key===$("#backend").value);
  $("#backend").value=managementKey;
  if(!g||$("dialog[open]"))return;
  desk.guard(()=>{desk.select(g);refresh().catch(e=>notice(e.message))});
};
$("#close-dialog").onclick=$("#cancel-dialog").onclick=()=>desk.guard(()=>$("#editor").close());
$("#editor").addEventListener("cancel",e=>{e.preventDefault();desk.guard(()=>$("#editor").close())});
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
    ui.invalid(field,field.validationMessage);notice(field.validationMessage);
  }, 0);
}, true);
for (const event of ["pointerdown", "keydown", "input", "wheel"]) {
  document.addEventListener(event, reportActivity, { capture: true, passive: true });
}
document.addEventListener("visibilitychange", () => {
  if (!document.hidden && user) {
    if (Date.now() >= sessionDeadline) scheduleSessionCheck(0);
    else if (page === "overview"||page==="nodes") refresh({background: true,force:true}).catch(err => notice(err.message));
  }
});
boot().catch((e) => notice(e.message));
