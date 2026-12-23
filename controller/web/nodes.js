"use strict";

const backendColumns = [
  ["name", "节点"], ["version", "版本"], ["mode", "运行模式"], ["role", "角色"],
  ["state", "状态"], ["revision", "数据版本"], ["sync", "同步状态"], ["last", "最后同步"], ["actions", "操作"],
];
const gatewayColumns = [
  ["name", "节点"], ["version", "版本"], ["state", "状态"], ["links", "后端连接"],
  ["memory", "缓存用量"], ["entries", "缓存条数"], ["evictions", "淘汰次数"], ["actions", "操作"],
];

function nodeTime(value, short = false) {
  if (!value) return "—";
  const date = new Date(typeof value === "number" ? value * 1000 : value);
  if (!Number.isFinite(date.getTime()) || date.getTime() <= 0) return "—";
  return short && date.toDateString() === new Date().toDateString()
    ? date.toLocaleTimeString("zh-CN", {hour12: false})
    : date.toLocaleString("zh-CN", {hour12: false});
}

function nodeCapacity(bytes) {
  if (!Number.isFinite(bytes)) return "—";
  const gb = bytes >= 1024 ** 3;
  return (bytes / 1024 ** (gb ? 3 : 2)).toLocaleString(undefined, {maximumFractionDigits: 3}) + (gb ? " GB" : " MB");
}

function nodeSync(status, group) {
  const ha = status?.ha;
  if (!status || status.mode === "standalone") return ["—", ""];
  const labels = {offline: "节点失联", conflict: "数据不一致", error: "同步异常",
    checking: "正在核对", switching: "正在切换", syncing: "同步中", unknown: "未知"};
  const codes = [ha?.sync, group?.state];
  if (ha?.connected === false) codes.push("offline");
  const error = ["conflict", "offline", "error"].find(code => codes.includes(code));
  if (error) return [labels[error], "bad"];
  if (ha?.pending > 0) return [`待同步 ${ha.pending} 条`, "warn"];
  const pending = ["switching", "checking", "syncing", "unknown"].find(code => codes.includes(code));
  if (pending) return [labels[pending], "warn"];
  return codes.includes("synced") ? ["已同步", "good"] : ["未知", "neutral"];
}

function nodeInfo(name, backend) {
  const sample = summary.latest[name];
  const fresh = backend && synchronization.nodes.find(item => item.name === name);
  const status = fresh ? fresh.status : sample?.status;
  const error = fresh?.error || sample?.error;
  const ha = status?.ha;
  const group = backend && synchronization.groups.find(item => item.nodes.includes(name));
  const sync = nodeSync(status, group);
  const primary = status?.master;
  const standby = status?.mode === "pair" && primary && primary !== name;
  const normalStandby = standby && ha?.connected && ha.primary === primary && ha.reason === "备节点只读";
  const peers = status?.backends || [];
  const healthy = peers.filter(peer => peer.healthy).length;
  const used = status?.cache_used_bytes, budget = status?.cache_budget_bytes;
  const ratio = Number.isFinite(used) && budget > 0 ? used / budget : null;
  let state = ["正常", "good"];
  if (!status) state = error ? ["离线", "bad"] : ["暂无数据", "neutral"];
  else if (fresh?.error || status.storage_healthy === false) state = [fresh?.error ? "采集异常" : "存储异常", "bad"];
  else if (status.paused) state = ["已暂停", "warn"];
  else if (ha?.read_only && !normalStandby) state = ["只读", "warn"];
  else if (status.mode === "raft" && !primary) state = ["只读", "warn"];
  else if (error || status.audit_error) state = [error ? "采集异常" : "审计异常", "bad"];
  else if (!backend && peers.length && healthy < peers.length) state = healthy ? ["部分失联", "warn"] : ["全部失联", "bad"];
  else if (!backend && peers.some(peer => peer.block_pending)) state = ["规则待同步", "warn"];
  let role = ["—", ""];
  if (status?.mode === "standalone") role = ["独立", "neutral"];
  else if (primary) {
    if (ha && ha.primary !== primary) role = ["临时接管", "warn"];
    else if (primary === name) role = ["主节点", "primary"];
    else role = [standby ? "备节点" : "跟随节点", "neutral"];
  }
  const reason = ha?.reason || (status?.mode === "raft" && !primary ? "未选出主节点" : "");
  const dnsRevision = String(status?.dns_version ?? "").split(":")[0];
  return {
    name, backend, status, error, state, role, sync, reason, peers, healthy, ratio,
    mode: {standalone: "单节点", pair: "主备", raft: "Raft"}[status?.mode] || status?.mode || "—",
    revision: status ? `业务 ${status.revision ?? "—"} · 解析 ${/^\d+$/.test(dnsRevision) ? dnsRevision : "—"}` : "—",
    memory: ratio === null ? "—" : nodeCapacity(used) + " / " + nodeCapacity(budget),
    entries: status?.cache_entries?.toLocaleString() ?? "—",
    evictions: status?.cache_evictions?.toLocaleString() ?? "—",
    links: peers.length ? healthy + "/" + peers.length : "—",
  };
}

function nodeActions(name, backend) {
  const actions = el("div", undefined, "node-buttons");
  if (control() && backend) {
    const run = async (action, title) => {
      if (!confirm(`${title}节点 ${name}？`)) return;
      const result = await nodeAPI("/api/control", {method: "POST", body: JSON.stringify({id: newID(), action})}, name);
      notice(name + "：" + JSON.stringify(result), true);
      await updateSynchronization();
    };
    const toggle = button("暂停", () => run(toggle.dataset.action, toggle.textContent), "node-pause");
    actions.append(button("刷新", () => run("refresh", "刷新")), toggle);
  }
  if (control() && !backend) {
    actions.append(
      button("查看缓存", async () => {
        const cache = await nodeAPI("/api/cache", {}, name);
        if (page !== "nodes" || !actions.isConnected) return;
        notice(`${name} 缓存列表已加载`, true);
        const view = panel(name + " · 缓存");
        view.append(el("pre", JSON.stringify(cache, null, 2)));
        $("#content").append(view);
      }),
      button("清理缓存", async () => {
        const zone = prompt("输入要清理的域名区域；留空清理全部缓存");
        if (zone === null || !confirm("确认清理网关 " + name + " 的缓存？")) return;
        const result = await nodeAPI("/api/cache/clear", {
          method: "POST", body: JSON.stringify({zone}),
        }, name);
        notice(name + "：已清理 " + result.cleared + " 条缓存", true);
      }),
    );
  }
  actions.append(button("详情", () => openNodeDetails(name, backend)));
  if (editable() && backend) {
    const menu = el("details", undefined, "node-more");
    const trigger = el("summary", "更多");
    trigger.setAttribute("aria-label", name + " 更多操作");
    const change = button("设为主节点", () => {
      menu.open = false;
      return previewHASwitch(name);
    });
    change.dataset.haSwitch = name;
    menu.append(trigger, change);
    menu.onkeydown = event => {
      if (event.key === "Escape") { menu.open = false; trigger.focus(); }
    };
    menu.onfocusout = event => {
      if (!menu.contains(event.relatedTarget)) menu.open = false;
    };
    actions.append(menu);
  }
  return actions;
}

function nodePage() {
  for (const backend of [true, false]) {
    const members = backend ? nodes.backends : nodes.gateways;
    const columns = backend ? backendColumns : gatewayColumns;
    const section = panel(backend ? "后端节点" : "网关节点", backend && control() && members.length ? [
      button("全部刷新", () => DNSForms.batchNodes("refresh")),
      button("全部恢复", () => DNSForms.batchNodes("resume")),
    ] : []);
    section.classList.add("node-panel");
    const grid = table(columns.map(([, label]) => label), members.map(({name}) =>
      columns.map(([key]) => key === "actions" ? nodeActions(name, backend) : key === "name" ? name : "")));
    grid.id = backend ? "backend-status-table" : "gateway-status-table";
    grid.classList.add("node-table");
    const rows = $("table", grid).rows;
    for (const row of rows) {
      if (row.rowIndex) row.dataset.node = members[row.rowIndex - 1].name;
      columns.forEach(([key, label], index) => {
        const cell = row.cells[index];
        cell.className = "node-" + key;
        cell.dataset.label = label;
        if (row.rowIndex && key === "name") cell.title = row.dataset.node;
      });
    }
    section.append(grid);
    $("#content").append(section);
  }
  updateNodeStatuses();
}

// 保留操作控件和展开状态，仅在采集值发生变化时更新对应字段。
function updateNodeRow(row, info) {
  const {status, backend} = info;
  const set = (key, value, tone, tooltip = "") => {
    const cell = $(".node-" + key, row);
    let span = cell.firstElementChild;
    if (!span) { span = el("span"); cell.append(span); }
    if (span.textContent !== value) span.textContent = value;
    const cls = tone ? "badge node-" + tone : "";
    if (span.className !== cls) span.className = cls;
    if (cell.title !== tooltip) cell.title = tooltip;
  };
  set("version", status?.version || "—");
  set("state", ...info.state, info.error || info.reason || status?.audit_error || "");
  if (backend) {
    const stateCell = $(".node-state", row);
    let reason = $("small", stateCell);
    if (info.state[0] === "只读" && info.reason) {
      if (!reason) { reason = el("small"); stateCell.append(reason); }
      const short = info.reason.split("，")[0];
      if (reason.textContent !== short) reason.textContent = short;
    } else reason?.remove();
    set("mode", info.mode);
    set("role", ...info.role);
    set("revision", info.revision);
    set("sync", ...info.sync);
    set("last", nodeTime(status?.ha?.last_sync, true), "", nodeTime(status?.ha?.last_sync));
    const toggle = $(".node-pause", row);
    if (toggle) {
      toggle.disabled = !status;
      toggle.dataset.action = status?.paused ? "resume" : "pause";
      const label = status?.paused ? "恢复" : "暂停";
      if (toggle.textContent !== label) toggle.textContent = label;
    }
    const menu = $(".node-more", row);
    if (menu) {
      const available = status?.mode === "pair" && (status.master !== info.name || status.ha?.read_only);
      menu.hidden = !available;
      if (!available) menu.open = false;
    }
  } else {
    set("links", info.links, !info.peers.length ? "" : info.healthy === info.peers.length ? "good" : info.healthy ? "warn" : "bad");
    set("entries", info.entries);
    set("evictions", info.evictions);
    set("memory", info.memory);
    const memory = $(".node-memory", row);
    let bar = $("progress", memory);
    if (info.ratio !== null) {
      if (!bar) {
        bar = el("progress");
        bar.setAttribute("aria-label", "缓存使用率");
        memory.append(bar);
      }
      bar.value = Math.min(1, info.ratio);
      bar.title = usagePercent(info.ratio);
    } else bar?.remove();
  }
}

function updateNodeStatuses() {
  for (const backend of [true, false]) {
    const grid = $(backend ? "#backend-status-table" : "#gateway-status-table");
    if (!grid) continue;
    for (const row of grid.querySelectorAll("tbody tr")) {
      const info = nodeInfo(row.dataset.node, backend);
      updateNodeRow(row, info);
      const dialog = $("#node-details");
      if (dialog.open && dialog.dataset.name === info.name) updateNodeDetails(info);
    }
  }
}

function usagePercent(ratio) {
  return ratio === null ? "—" : ratio.toLocaleString(undefined, {style: "percent", maximumFractionDigits: 3});
}

async function copyNodeField(value) {
  const text = value.textContent;
  try {
    await navigator.clipboard.writeText(text);
  } catch {
    const selection = window.getSelection();
    selection.selectAllChildren(value);
    if (!document.execCommand("copy")) {
      notice("已选中完整内容，请手动复制");
      return;
    }
    selection.removeAllRanges();
  }
  notice("已复制到剪贴板", true);
}

function openNodeDetails(name, backend) {
  const dialog = $("#node-details");
  dialog.dataset.name = name;
  $("#node-details-title").textContent = name + (backend ? " · 后端详情" : " · 网关详情");
  $("#node-details-body").replaceChildren();
  updateNodeDetails(nodeInfo(name, backend));
  dialog.showModal();
  syncMessageSurface();
}

function updateNodeDetails(info) {
  const body = $("#node-details-body");
  const {backend, status, peers} = info;
  const ha = status?.ha;
  const fields = [
    ["节点名称", info.name], ["程序版本", status?.version], ["运行状态", info.state[0]],
  ];
  if (backend) {
    fields.push(["运行模式", info.mode], ["角色", info.role[0]], ["当前主节点", status?.master],
      ["业务版本", status?.revision], ["完整解析版本", status?.dns_version, true],
      ["数据摘要", status?.data_hash, true]);
    if (ha) {
      if (ha.primary !== status.master) fields.push(["原主节点", ha.primary]);
      fields.push(["对端节点", ha.peer], ["对端连接", ha.connected ? "已连接" : "已失联"],
        ["对端数据版本", ha.peer_revision], ["待同步数量", ha.pending], ["最后同步", nodeTime(ha.last_sync)]);
    }
    if (status?.mode !== "standalone") fields.push(["同步状态", info.sync[0]]);
    if (info.reason) fields.push(["只读原因", info.reason]);
  } else {
    fields.push(["后端连接", info.links], ["缓存用量", nodeCapacity(status?.cache_used_bytes)],
      ["缓存预算", nodeCapacity(status?.cache_budget_bytes)], ["缓存使用率", usagePercent(info.ratio)],
      ["缓存条数", info.entries], ["淘汰次数", info.evictions]);
  }
  const errors = [info.error, status?.audit_error].filter(Boolean);
  if (errors.length) fields.push(["异常信息", errors.join(" · ")]);
  const groups = [["", fields]];
  for (const peer of peers) {
    const reported = summary.latest[info.name]?.metrics?.cache_window?.blocked !== undefined;
    const policy = peer.block_pending ? "待同步" : !peer.healthy ? "心跳失联，无法确认" : reported ? "无待同步规则" : "未报告";
    groups.push([peer.name, [
      ["心跳状态", peer.healthy ? "正常" : "失联"], ["最后心跳", nodeTime(peer.checked)],
      ["域名屏蔽规则", policy], ...(peer.error ? [["异常信息", peer.error]] : []),
    ]]);
  }
  // 刷新时保留当前滚动位置、文本选择和复制按钮焦点。
  const signature = JSON.stringify(groups.map(([name, entries]) => [name, entries.map(([key]) => key)]));
  if (body.dataset.layout !== signature || !body.childElementCount) {
    body.dataset.layout = signature;
    body.replaceChildren();
    for (const [name, entries] of groups) {
      if (name) body.append(el("h3", name));
      const list = el("dl", undefined, "node-facts");
      for (const [key, , copy] of entries) {
        const cell = el("dd"), value = el(copy ? "code" : "span");
        cell.append(value);
        if (copy) {
          const copyButton = button("复制", () => copyNodeField(value));
          copyButton.setAttribute("aria-label", "复制" + key);
          cell.append(copyButton);
        }
        list.append(el("dt", key), cell);
      }
      body.append(list);
    }
  }
  const cells = body.querySelectorAll("dd");
  let i = 0;
  for (const [, entries] of groups) {
    for (const [, raw, copy] of entries) {
      const cell = cells[i++], value = cell.firstElementChild;
      const text = String(raw ?? "—");
      if (value.textContent !== text) value.textContent = text;
      if (copy) cell.lastElementChild.hidden = !raw;
    }
  }
}
