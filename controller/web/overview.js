"use strict";

const overviewStorage = "hmengine-dns.overview.window";
let overviewWindow = 21600000;
try {
  const stored = Number(localStorage.getItem(overviewStorage));
  if (Number.isSafeInteger(stored) && stored > 0 && stored <= 8640000000) overviewWindow = stored;
} catch {}

const overviewMessages = {
  collect_error: ["节点状态或指标采集失败", "采集恢复正常"],
  dns_error_rate: ["解析错误率超过阈值", "解析错误率恢复正常"],
  dns_latency_critical: ["P95 延迟严重超限", "严重延迟告警解除"],
  dns_latency: ["P95 延迟超过阈值", "延迟告警解除"],
  backend_unhealthy: ["后端心跳异常", "后端心跳恢复"],
  stale_cache_mode: ["所有后端失联，已进入故障缓存模式", "已退出故障缓存模式"],
  storage_error: ["业务存储异常", "业务存储恢复正常"],
  audit_transfer: ["审计存储或转存异常", "审计转存恢复正常"],
  peer_offline: ["主备节点失联", "主备连接恢复"],
  no_master: ["集群没有可确认的可写主节点", "集群已恢复可写主节点"],
  replication_conflict: ["主备数据冲突，需要管理员确认", "主备冲突已解除"],
  replication_error: ["复制异常", "复制恢复正常"],
  replication_lag: ["数据同步滞后", "已追平同步进度"],
  cluster_sync: ["节点数据正在同步", "节点数据已同步"],
  paused: ["解析服务已暂停", "解析服务已恢复"],
  backup_failed: ["定时备份失败，请查看备份与恢复", "定时备份告警解除"],
  schedule_error: ["无法加载定时备份计划", "备份计划加载恢复正常"],
  backup_ok: ["定时备份执行成功"],
  master_change: ["主节点发生变更"],
};

function pathEvent({source, value}, kind, recovered) {
  const critical = kind.endsWith("_critical");
  const level = recovered ? ["恢复", "good"] : critical ? ["严重", "bad"] : ["提醒", "warn"];
  const protocol = {udp: "UDP", tcp: "TCP", tls: "DoT", https: "DoH"}[source.protocol];
  const tier = {primary: "首选", fallback: "备用", bootstrap: "引导"}[source.tier];
  const target = {
    cache: "网关缓存响应", local: "后端本地解析", forward: "网关转发端到端",
    upstream: (source.tier === "bootstrap" ? "引导 DNS " : "上游 ") + protocol,
  }[source.path];
  const failure = kind === "upstream_failure";
  if (source.path === "forward" && !recovered && value?.samples) {
    const latency = Number.isFinite(value.p95_ms) ? "P95 上界 " + value.p95_ms + "\u00a0ms" : "P95 超过 " + value.over_ms + "\u00a0ms";
    const summary = value.slow_failures
      ? `网关转发 ${value.samples} 次，${value.slow_failures} 次耗时超过 ${value.critical_ms}\u00a0ms 且失败`
      : critical ? "网关转发延迟持续严重超限" : "网关转发延迟持续偏高";
    const samples = value.slow_failures ? "" : ` · 本周期转发 ${value.samples} 次`;
    return {level, message: summary + samples + " · " + latency};
  }
  let message = source.path === "upstream" ? target + " " : target;
  if (failure) {
    message += recovered ? "请求失败率恢复正常" :
      value?.timeouts === value?.failures ? "请求持续超时" : "请求失败率偏高";
  } else {
    message += recovered ? "延迟恢复正常" : critical ? "延迟严重超限" : "延迟偏高";
  }
  if (source.address) message += " · " + source.address;
  if (source.group) message += " · " + source.group + " / " + tier;
  if (!recovered) {
    if (failure && value) {
      message += value.timeouts === value.failures
        ? ` · 超时 ${value.timeouts}/${value.requests} 次`
        : ` · 失败 ${value.failures}/${value.requests} 次，其中超时 ${value.timeouts} 次`;
    } else if (Number.isFinite(value)) message += " · P95 上界 " + value + " ms";
    else if (Number.isFinite(value?.over_ms)) message += " · P95 超过 " + value.over_ms + " ms";
  }
  return {message, level};
}

function overviewEvent(event) {
  const recovered = event.kind.endsWith("_recovered");
  const [kind, peer] = event.kind.replace(/_recovered$/, "").split("/");
  if (event.source?.path) return pathEvent(event, kind, recovered);
  const info = ["master_change", "backup_ok"].includes(kind);
  const warn = ["paused", "replication_lag", "cluster_sync", "backend_unhealthy", "dns_latency", "dns_error_rate"].includes(kind);
  const level = recovered ? ["恢复", "good"] : info ? ["信息", ""] : kind === "dns_latency_critical" ? ["严重", "bad"] : warn ? ["提醒", "warn"] : ["异常", "bad"];
  let message = overviewMessages[kind]?.[recovered ? 1 : 0] || (recovered ? "异常已解除" : "节点状态发生变化");
  if (peer) message += " · " + peer;
  if (!recovered) {
    const value = event.value;
    if (kind === "master_change" && value) message += " · " + value;
    if (kind === "replication_lag" && value > 0) message += " · 待同步 " + value + " 条";
    if (kind === "dns_latency" || kind === "dns_latency_critical") {
      if (Number.isFinite(value)) message += " · 区间上界 " + value + " ms";
      else if (Number.isFinite(value?.over_ms)) message += " · 超过 " + value.over_ms + " ms";
    }
    if (kind === "dns_error_rate" && Number.isFinite(value)) message += " · " + (value * 100).toFixed(2) + "%";
  }
  return {message, level};
}

function overviewSource(event) {
  if (!event.kind.startsWith("backup_")) return event.node;
  const group = managementGroups.find(g => event.node === "控制器 · " + g.key);
  return group ? "控制器 · " + group.label : event.node.slice(0, 14);
}

// 只折叠控制器明确关联的事件。触发和恢复分开，保留各节点的原始时间与指标。
function overviewGroups(events) {
  const groups = [], linked = new Map();
  for (const event of events) {
    const key = event.incident && event.incident + (event.kind.endsWith("_recovered") ? "/end" : "/start");
    let group = key && linked.get(key);
    if (!group) {
      group = {main: event, entries: [], time: event.time, key};
      if (key) linked.set(key, group);
      groups.push(group);
    }
    group.entries.push(event);
    if (event.kind.startsWith("forward_latency")) group.main = event;
  }
  return groups;
}

function overviewMessage(group, message) {
  if (group.entries.length < 2) return el("span", message);
  const details = el("details", undefined, "incident-details");
  details.dataset.incident = group.key;
  const title = el("summary", group.main.value?.slow_failures ? "网关转发失败并伴随严重延迟" : message);
  title.append(el("span", `共 ${group.entries.length} 条`));
  details.append(title);
  for (const entry of group.entries) {
    const time = entry.time ? beijingClock.format(new Date(entry.time)) + " · " : "";
    details.append(el("div", time + overviewSource(entry) + " · " + overviewEvent(entry).message));
  }
  return details;
}

function preserveIncidentExpansion(container, content) {
  const expanded = new Set([...container.querySelectorAll(".incident-details[open]")].map(d => d.dataset.incident));
  container.replaceChildren(content);
  for (const d of container.querySelectorAll(".incident-details")) d.open = expanded.has(d.dataset.incident);
}

function overviewAlerts(container, alerts) {
  const outage = new Set(alerts.filter(a => a.kind === "stale_cache_mode").map(a => a.node));
  const rows = document.createDocumentFragment();
  for (const group of overviewGroups(alerts)) {
    const event = group.main;
    if (event.kind.startsWith("backend_unhealthy/") && outage.has(event.node)) continue;
    const {message, level} = overviewEvent(event);
    const row = el("div", undefined, "overview-notice " + level[1]);
    row.append(el("strong", overviewSource(event)), overviewMessage(group, message));
    rows.append(row);
  }
  container.hidden = !rows.childElementCount;
  preserveIncidentExpansion(container, rows);
}

function overviewCards(members) {
  const healthy = members.filter(m => m.state[1] === "good").length;
  const known = members.some(m => m.state[1] !== "neutral");
  const tone = !known ? "neutral" : healthy === members.length ? "good" : healthy ? "warn" : "bad";
  const gateways = members.filter(m => !m.backend);
  const rates = gateways.map(m => m.sample).filter(s => s && !s.error && !s.rate_missing && Number.isFinite(s.qps));
  const qps = rates.reduce((sum, s) => sum + s.qps, 0);
  const win = summary.cache_window || {};
  const display = cacheWindowPresentation(win);
  const coverage = n => !n ? (gateways.length ? "最近24小时 · 数据不可用" : "未纳管网关")
    : n < gateways.length ? "最近24小时 · 部分网关缺失" : display.subtitle;
  const count = /^\d+$/.test(win.requests) ? BigInt(win.requests) : null;
  const hits = /^\d+$/.test(win.matched_hits) ? BigInt(win.matched_hits) : null;
  const percent = count && hits !== null ? (Number((hits * 10000n + count / 2n) / count) / 100).toFixed(2) + "%" : "—";
  const period = coverage(win.request_reporting);
  const detail = hits === null ? display.details :
    [period, "请求总量 " + count.toLocaleString(), "命中 " + hits.toLocaleString(), "未命中 " + (count - hits).toLocaleString(), display.details].join("\n");
  return [
    ["节点健康", known ? healthy + " / " + members.length : "—", "网关和后端", "", tone],
    ["请求速率", rates.length ? trendRate.format(qps) : "—", !gateways.length ? "未纳管网关" : rates.length < gateways.length ? "网关数据不全 · 次/秒" : "网关合计 · 次/秒"],
    ["请求总量", count?.toLocaleString() ?? "—", period, display.details],
    ["缓存命中率", percent, hits === null ? period : period + " · 命中 " + hits.toLocaleString() + " 次", detail],
    ["过期缓存响应", display.stale, display.subtitle, display.details],
    ["屏蔽请求", display.blocked, coverage(win.blocked_reporting), display.details],
  ];
}

function uptime(seconds) {
  if (!Number.isFinite(seconds) || seconds < 0) return "—";
  const days = Math.floor(seconds / 86400), hours = Math.floor(seconds / 3600) % 24, minutes = Math.floor(seconds / 60) % 60;
  if (days) return days + "天" + hours + "小时";
  if (hours) return hours + "小时" + minutes + "分钟";
  return minutes ? minutes + "分钟" : seconds + "秒";
}

function overviewMember({name, backend}) {
  const info = nodeInfo(name, backend);
  const sample = summary.latest[name];
  let state = info.state;
  if (!sample && !info.error) state = ["暂无数据", "neutral"];
  else if (sample?.error && info.status) state = ["采集异常", "bad"];
  else if (backend && info.sync[1] === "bad" && state[1] !== "bad") state = info.sync;
  else if (state[1] === "good" && info.sync[1] === "warn") state = info.sync;
  return {...info, state, sample};
}

function overviewRow(row, m) {
  const sample = m.sample;
  const valid = sample && !sample.error && !sample.rate_missing;
  const latency = !valid ? "—" : Number.isFinite(sample.p95_ms) ? "≤ " + trendRate.format(sample.p95_ms) + " ms"
    : Number.isFinite(sample.p95_over_ms) ? "> " + sample.p95_over_ms + " ms" : "—";
  const values = [
    m.status?.version || "—", m.backend ? m.role[0] : "网关", m.state[0],
    valid ? trendRate.format(sample.qps) : "—", latency,
    valid && !sample.error_rate_missing && sample.qps > 0 && Number.isFinite(sample.error_rate) ? (sample.error_rate * 100).toFixed(2) + "%" : "—",
    sample?.error ? "—" : uptime(sample?.metrics?.uptime_seconds),
  ];
  values.forEach((value, i) => {
    const cell = row.cells[i + 1];
    if (i === 2) {
      cell.replaceChildren(el("span", value, "badge " + m.state[1]));
      cell.title = m.error || m.reason || "";
    } else if (cell.textContent !== value) cell.textContent = value;
  });
}

function createOverview() {
  const all = [...nodes.backends.map(n => ({...n, backend: true})), ...nodes.gateways.map(n => ({...n, backend: false}))]
    .map((node, colorIndex) => ({...node, colorIndex}));
  const alerts = el("div", undefined, "overview-alerts");
  alerts.setAttribute("aria-live", "polite");
  const cards = el("div", undefined, "cards");
  for (let i = 0; i < 6; i++) {
    const card = el("div", undefined, "card");
    card.append(el("p"), el("strong"), el("small"));
    cards.append(card);
  }
  const selector = el("div", undefined, "trend-selector");
  selector.setAttribute("role", "group");
  selector.setAttribute("aria-label", "三张趋势图的时间范围");
  const charts = [
    createTrendChart(all, "qps", "请求速率趋势", "次/秒", selector),
    createTrendChart(all.filter(n => !n.backend), "hit", "缓存命中率趋势", "%"),
    createTrendChart(all, "latency", "解析延迟趋势", "P95 上界 · ms"),
  ];
  const grid = el("div", undefined, "overview-charts");
  grid.append(charts[1].panel, charts[2].panel);
  const status = panel("节点状态");
  const columns = ["节点", "版本", "角色", "运行状态", "请求速率（次/秒）", "P95 延迟", "错误率", "运行时间"];
  const list = table(columns, all.map(node => [
    button(node.name, () => openNodeDetails(node.name, node.backend), "plain overview-node"),
    ...Array(7).fill(""),
  ]));
  const rows = list.querySelectorAll("tbody tr");
  rows.forEach(row => [...row.cells].forEach((cell, index) => cell.dataset.label = columns[index]));
  status.classList.add("overview-table");
  status.append(list);
  const events = panel("最近事件");
  events.classList.add("overview-events");
  const eventBody = el("div");
  events.append(eventBody);
  $("#content").append(alerts, cards, charts[0].panel, grid, status, events);

  function ranges(data) {
    const max = data.retention_ms;
    if (!selector.childElementCount) {
      const choices = [900000, 3600000, 10800000, 21600000].filter(t => t <= max);
      if (!choices.includes(max)) choices.push(max);
      if (!choices.includes(data.window_ms)) choices.push(data.window_ms);
      for (const ms of choices.sort((a,b) => a - b)) {
        const label = ms % 3600000 === 0 ? ms / 3600000 + "小时" : ms % 60000 === 0 ? ms / 60000 + "分钟" : ms / 1000 + "秒";
        const item = button(label, async () => {
          if (ms === overviewWindow) return;
          overviewWindow = ms;
          try {
            await refresh({background: true, force: true});
            if (selector.isConnected && trend.window_ms === ms) {
              try { localStorage.setItem(overviewStorage, String(ms)); } catch {}
            }
          } finally {
            if (selector.isConnected && overviewWindow === ms) overviewWindow = trend.window_ms;
          }
        });
        item.dataset.ms = ms;
        selector.append(item);
      }
    }
    overviewWindow = data.window_ms;
    for (const item of selector.children) item.setAttribute("aria-pressed", String(Number(item.dataset.ms) === data.window_ms));
  }

  let eventsKey, alertsKey;
  function update(data) {
    ranges(data);
    const members = all.map(overviewMember);
    const current = summary.alerts || [];
    const key = JSON.stringify(current);
    if (alertsKey !== key) {
      overviewAlerts(alerts, current);
      alertsKey = key;
    }
    overviewCards(members).forEach(([name, value, sub, details, tone], i) => {
      const card = cards.children[i];
      card.title = details || "";
      card.className = "card " + (tone || "");
      [name, value, sub].forEach((text, j) => {
        if (card.children[j].textContent !== text) card.children[j].textContent = text;
      });
    });
    members.forEach((m, i) => overviewRow(rows[i], m));
    const recent = summary.events || [];
    const nextKey = JSON.stringify(recent);
    if (eventsKey !== nextKey) {
      eventsKey = nextKey;
      const history = table(["时间", "级别", "节点 / 对象", "事件内容"], overviewGroups(recent.slice(-10).reverse()).map(group => {
        const event = group.main;
        const {message, level} = overviewEvent(event);
        return [beijingTime(new Date(group.time)), el("span", level[0], "badge " + level[1]), overviewSource(event), overviewMessage(group, message)];
      }));
      preserveIncidentExpansion(eventBody, history);
    }
    // 三张图使用同一实际采样范围，刚启动时不预留数小时的空白。
    data.start = Infinity;
    data.end = -Infinity;
    for (const series of Object.values(data.charts)) {
      for (const {points} of Object.values(series)) {
        if (!points.length) continue;
        data.start = Math.min(data.start, points[0].t);
        data.end = Math.max(data.end, points.at(-1).t);
      }
    }
    charts.forEach(chart => chart.update(data));
  }
  return {update, destroy: () => charts.forEach(chart => chart.destroy())};
}
