// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

"use strict";

const overviewStorage = "hmengine-dns.overview.window";
const overviewRanges = [15, 30, 60, 180, 360, 720, 1440].map(minutes => minutes * 60000);
let overviewWindow = 3600000;
try {
  const stored = Number(desk.prefs.getItem(overviewStorage));
  if (overviewRanges.includes(stored)) overviewWindow = stored;
} catch {}

const overviewMessages = {"engine_certificate": ["上游证书即将到期或已到期", "上游证书到期提醒解除"], "engine_down": ["记录集存在异常地址", "记录集地址恢复正常"], "engine_checks": ["记录集检查目标未授权", "记录集检查授权正常"], "engine_index": ["解析索引加载失败", "解析索引已恢复"],"controller_collect":["指标采集长时间未更新","指标采集恢复"],"controller_scheduler":["备份调度器未更新","备份调度器恢复"],"controller_events":["事件数据库读写异常","事件数据库恢复"],"controller_audit":["控制器审计异常","控制器审计恢复"],"controller_disk":["控制器磁盘空间不足或不可用","控制器磁盘恢复"],"controller_backends":["控制器无法采集任何后端","控制器后端连接恢复"],
  collect_error: ["节点状态或指标采集失败", "采集恢复正常"],
  dns_error_rate: ["解析错误率超过阈值", "解析错误率恢复正常"],
  dns_latency_critical: ["P95 延迟严重超限", "严重延迟告警解除"],
  dns_latency: ["P95 延迟超过阈值", "延迟告警解除"],
  backend_unhealthy: ["后端心跳异常", "后端心跳恢复"],
  stale_cache_mode: ["所有后端失联，已进入故障缓存模式", "已退出故障缓存模式"],
  cache_pressure:["缓存接近容量上限且淘汰频繁","缓存淘汰压力恢复正常"],
  cache_hit_drop:["可缓存请求命中率持续下降","可缓存请求命中率恢复正常"],
  cache_prefetch:["缓存预刷新失败率偏高","缓存预刷新失败率恢复正常"],
  cache_full:["缓存频繁整代失效","缓存整代失效频率恢复正常"],
  cache_outage_critical:["故障缓存持续无法满足请求","故障缓存未命中告警解除"],
  cache_overload_critical:["网关回源并发额度持续耗尽","网关回源并发恢复正常"],
  storage_error: ["业务存储异常", "业务存储恢复正常"],
  audit_transfer: ["审计存储或转存异常", "审计转存恢复正常"],
  ha_elections:["Raft 频繁重新选举","Raft 选举频率恢复正常"],
  ha_tolerance:["Raft 已达到故障容忍上限","Raft 冗余恢复"],
  ha_quorum_critical:["Raft 失去多数派","Raft 多数派恢复"],
  ha_raft_lag:["Raft 成员落后或正在恢复","Raft 成员已追平"],
  ha_snapshot_critical:["集群快照生成或恢复失败","集群快照恢复正常"],
  ha_disk_critical:["复制日志或快照可用空间不足","复制日志及快照空间恢复正常"],
  ha_identity_critical:["节点与集群身份不一致","集群身份检查恢复正常"],
  ha_node_identity_critical:["节点身份与纳管配置不一致","纳管节点身份恢复正常"],
  ha_switch_critical:["主备交接超时或发生异常","主备交接异常已解除"],
  ha_protected_critical:["主备复制积压触发写入保护","主备积压保护已解除"],
  ha_stale_health:["业务服务健康检查结果已过期","业务服务健康检查结果已更新"],
  ha_publish_critical:["业务已落库但解析索引未生效","解析索引已生效"],
  peer_offline: ["主备节点失联", "主备连接恢复"],
  no_master: ["集群没有可确认的可写主节点", "集群已恢复可写主节点"],
  replication_conflict: ["主备数据冲突，需要管理员确认", "主备冲突已解除"],
  replication_error: ["复制异常", "复制恢复正常"],
  replication_lag: ["数据同步滞后", "已追平同步进度"],
  cluster_sync: ["节点数据正在同步", "节点数据已同步"],
  maintenance:["计划维护中","计划维护结束"],planned_heartbeat:["后端计划维护","后端维护结束"],maintenance_error:["维护状态异常","维护状态恢复"],
  paused: ["解析服务已暂停", "解析服务已恢复"],
  "backup_exhausted": ["自动备份重试耗尽", "自动备份重试异常解除"], "backup_late": ["自动备份已逾期", "备份逾期解除"], "backup_damaged": ["备份文件缺失、损坏或不兼容", "备份文件异常解除"], "backup_directory": ["备份目录不可用", "备份目录恢复正常"], "backup_index": ["备份清单或索引异常", "备份索引恢复正常"], "backup_space": ["备份磁盘空间提醒", "备份磁盘空间提醒解除"], "backup_full": ["备份磁盘可用空间严重不足", "备份磁盘容量告警解除"], "backup_cleanup": ["备份清理或清单修复需要处理", "备份清理恢复正常"], "backup_uncertain": ["备份恢复结果待核对", "备份恢复结果已核对"], "backup_restored": ["全局备份恢复已提交", ""],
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
  if(event.kind.startsWith("rpc_"))return communicationUI.event(event);
  if(event.kind.startsWith("storage_")&&event.kind.includes("/"))return storageUI.event(event);
  if(event.kind.startsWith("engine_")){
    const k=event.kind.replace(/_recovered$/,""),done=k!==event.kind;
    const hint=!done&&event.value?(k==="engine_certificate"?" · "+nodeTime(event.value):k==="engine_down"?" · "+event.value+" 个":""):"";
    return {message:(overviewMessages[k]?.[done?1:0]||"解析引擎状态变化")+hint,level:done?["恢复","good"]:k==="engine_index"?["严重","bad"]:["提醒","warn"]};
  }
  if(event.kind.startsWith("controller_")){
    const k=event.kind.replace(/_recovered$/,""),done=k!==event.kind;
    return {message:overviewMessages[k]?.[done?1:0]||"控制器状态变化",level:done?["恢复","good"]:["严重","bad"]};
  }
  if(event.kind==="audit_risk")return {level:["信息",""],message:"高风险管理操作 · 查看审计详情"};
  if (["record_expiring","record_expired"].includes(event.kind)) return {
    level:["提醒","warn"], message:(event.kind === "record_expired" ? "域名记录已到期" : "域名记录即将到期") + " · " + event.value,
  };
  const recovered = event.kind.endsWith("_recovered");
  const [kind, peer] = event.kind.replace(/_recovered$/, "").split("/");
  if (event.source?.path) return pathEvent(event, kind, recovered);
  if(kind.startsWith("ha_")||["peer_offline","no_master","replication_error","replication_conflict"].includes(kind)){
    const severe=!kind.startsWith("ha_")||kind.endsWith("_critical");
    const hint=!recovered&&typeof event.value==="string"&&event.value?" · "+event.value:"";
    return {level:recovered?["恢复","good"]:severe?["严重","bad"]:["提醒","warn"],message:(overviewMessages[kind]?.[recovered?1:0]||"集群状态变化")+(peer?" · "+peer:"")+hint};
  }
  if(kind.startsWith("cache_")){
    const hint=!recovered&&typeof event.value==="string"?" · "+event.value:"";
    return {level:recovered?["恢复","good"]:kind.endsWith("_critical")?["严重","bad"]:["提醒","warn"],
      message:(overviewMessages[kind]?.[recovered?1:0]||"缓存状态变化")+hint};
  }
  if(kind.startsWith("backup_")||kind==="schedule_error"){
    const critical=["backup_damaged","backup_directory","backup_index","backup_full","backup_exhausted","schedule_error"].includes(kind);
    return {message:overviewMessages[kind]?.[recovered?1:0]||"备份状态变化",level:recovered?["恢复","good"]:["backup_ok","backup_restored"].includes(kind)?["信息",""]:critical?["严重","bad"]:["提醒","warn"]};
  }
  const info = ["master_change", "backup_ok","maintenance","planned_heartbeat"].includes(kind);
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
  if(group.main.kind==="audit_risk")return nodeLink(message,()=>auditPage.go(group.main.node,group.main.value));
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
  const focused=container.contains(document.activeElement)?document.activeElement.closest(".incident-details")?.dataset.incident:null;
  const expanded = new Set([...container.querySelectorAll(".incident-details[open]")].map(d => d.dataset.incident));
  container.replaceChildren(content);
  for (const d of container.querySelectorAll(".incident-details")) {
    d.open = expanded.has(d.dataset.incident);
    if(focused&&d.dataset.incident===focused)$("summary",d)?.focus({preventScroll:true});
  }
}

// 告警文案、目标、权限和深链接在总览、事件历史和告警处置间保持一致。
function opsAlertLink(event) {
  const name=event.node||"",kind=(event.kind||"").replace(/_recovered$/,"").split("/")[0];
  const backend=nodes.backends.some(n=>n.name===name),gateway=nodes.gateways.some(n=>n.name===name);
  const group=managementGroups.find(g=>name==="控制器 · "+g.key||g.members.includes(name)||g.cluster_id===name);
  const go=(label,page,tab,id,scope)=>({label,run:()=>workspace.jump({page,tab,id,scope})});
  const detail=(label,tab)=>go(label,"nodes",tab,name);
  const local=()=>go("查看控制器状态","nodes","controller");
  if(kind==="audit_risk")return {label:"查看操作审计",run:()=>auditPage.go(name,event.value)};
  if(kind.startsWith("rpc_"))return backend||gateway?detail("查看节点通信","communication"):go("查看组件通信","nodes","connections");
  if(kind.startsWith("backup_")||kind==="schedule_error"){
    if(!editable()||name.startsWith("控制器 · ")&&!group)return local();
    const tab=/directory|index|space|full|cleanup/.test(kind)?"storage":/late|schedule_error/.test(kind)?"schedule":/damaged/.test(kind)?"bad-files":"history";
    return go(({storage:"查看备份存储",schedule:"查看备份计划","bad-files":"查看异常备份",history:"查看执行历史"})[tab],"backup",tab,null,group?.key);
  }
  if(kind.startsWith("controller_"))return local();
  if(event.source?.path==="upstream"||kind.startsWith("upstream_")||kind==="engine_certificate")return {label:"查看上游状态",run:()=>workspace.jump({
    page:"routing",tab:"status",scope:group?.key,focus:{...event.source,node:event.node}
  })};
  if(!backend&&!gateway){
    if(group||kind==="cluster_sync"||kind==="no_master")return {label:"核对同步状态",run:()=>workspace.sync()};
    return go("查看节点列表","nodes");
  }
  if(kind.startsWith("storage_")||kind==="audit_transfer")return backend&&control()?detail(kind==="audit_transfer"||kind.startsWith("storage_audit")?"查看审计转存":"查看数据存储",kind==="audit_transfer"||kind.startsWith("storage_audit")?"queue":"storage"):detail("查看节点状态","basic");
  if(kind.startsWith("engine_")||kind==="ha_publish_critical")return detail("查看解析引擎","engine");
  if(kind.startsWith("cache_")||kind==="stale_cache_mode"||event.source?.path==="cache")return detail("查看缓存状态",gateway?"cache":"engine");
  if(gateway&&(kind==="backend_unhealthy"||event.source?.path==="forward"))return detail("查看后端连接","peers");
  if(backend&&(kind.startsWith("ha_")||kind.startsWith("replication_")||["master_change","peer_offline"].includes(kind)))return detail("查看集群与同步","ha");
  if(["record_expiring","record_expired"].includes(kind))return go("查看域名记录","records","",null,group?.key);
  if(kind==="collect_error")return detail("查看节点通信","communication");
  if(kind.startsWith("dns_")||event.source?.path==="local")return detail("查看解析指标",backend?"dns":"metrics");
  return detail("查看节点状态","basic");
}

function overviewAlerts(container, alerts, initial) {
  const outage = new Set(alerts.filter(a => a.kind === "stale_cache_mode").map(a => a.node));
  const rows = document.createDocumentFragment();
  for (const group of overviewGroups(alerts)) {
    const event = group.main;
    if (event.kind.startsWith("backend_unhealthy/") && outage.has(event.node)) continue;
    const {message, level} = overviewEvent(event);
    const row = el("div", undefined, "overview-notice " + level[1]);
    const link=opsAlertLink(event);
    row.append(el("strong", overviewSource(event)), overviewMessage(group, message));
    if(event.kind!=="audit_risk")row.append(nodeLink(link.label,link.run));
    rows.append(row);
  }
  const visible = !!rows.childElementCount;
  if (initial) container.hidden = !visible;
  if (visible) preserveIncidentExpansion(container, rows);
  interactions.show(container,visible,true);
}

function overviewCoverage(stats, field="seconds", unit="节点") {
  const active=stats.filter(x=>x?.[field]>0);
  const duration=overviewRangeLabel(trend.window_ms);
  if (!active.length) return duration+" · 暂无有效采样";
  if (active.length<stats.length) return duration+" · "+active.length+"/"+stats.length+" "+unit+" 已上报";
  const seconds=Math.min(...active.map(x=>x[field]));
  return seconds*1000+trend.interval_ms<trend.window_ms ? "已采集 "+uptime(Math.floor(seconds)) : duration;
}
function overviewCards(members) {
  const healthy = members.filter(m => m.state[1] === "good").length;
  const known = members.some(m => m.state[1] !== "neutral");
  const tone = !known ? "neutral" : healthy === members.length ? "good" : healthy ? "warn" : "bad";
  const gateways = members.filter(m => !m.backend);
  const rates = gateways.filter(m=>m.rateValid).map(m=>m.sample);
  const qps = rates.reduce((sum, s) => sum + s.qps, 0);
  const t = trend.report.clients;
  const reports = gateways.map(g => trend.report.nodes[g.name]);
  const period = overviewCoverage(reports,"seconds","网关");
  const blockPeriod = overviewCoverage(reports,"blocked_seconds","网关");
  const observed = t.blocked_seconds > 0;
  const blockCount = observed ? t.blocked.toLocaleString() : "—";
  const incomplete = reports.some(v=>!v?.blocked_seconds||v.blocked_seconds<v.seconds);
  const requests = t.partial || incomplete ? 0 : t.completed - t.refused - t.blocked;
  const details = [period,"网关请求 "+(t.samples?t.requests.toLocaleString():"—"),
    "访问拒绝 "+(t.samples?t.refused.toLocaleString():"—"),"屏蔽 "+blockCount,
    "过期缓存响应 "+(t.samples?t.stale.toLocaleString():"—")].join("\n");
  const blockDetails=gateways.map((g,i)=>{
    const v=reports[i];
    return g.name+" · "+(v?.blocked_seconds>0?v.blocked.toLocaleString()+" 次 · 覆盖 "+uptime(Math.floor(v.blocked_seconds)):"暂无有效采样");
  }).join("\n");
  return [
    ["节点健康", known ? healthy + " / " + members.length : "—", healthy === members.length && known ? "全部正常" : "网关和后端", "", tone],
    ["请求速率（实时）", rates.length ? trendRate.format(qps) : "—", !gateways.length ? "未纳管网关" : rates.length < gateways.length ? "网关数据不全 · 次/秒" : "网关合计 · 次/秒"],
    ["解析成功率", overviewPercent(requests - t.failures, requests), incomplete&&t.samples?"屏蔽统计不全，无法计算":period + (t.samples ? " · 失败 " + t.failures.toLocaleString() + " 次" : ""), details],
    ["缓存命中率", overviewPercent(t.hits, t.requests), period + (t.samples ? " · 命中 " + t.hits.toLocaleString() + " 次" : ""), details],
    ["平均响应时间", overviewAverage(t), period+" · P95 " + overviewLatency(t), details],
    ["屏蔽请求",blockCount,blockPeriod,blockDetails],
  ];
}

function overviewPercent(n, total) {
  return total > 0 && n >= 0 && n <= total ? (n * 100 / total).toFixed(2) + "%" : "—";
}

function overviewAverage(t) {
  return Number.isFinite(t?.average_ms) ? trendRate.format(t.average_ms) + " ms" : "—";
}

function overviewLatency(t) {
  if (Number.isFinite(t?.p95_ms)) return "≤ " + trendRate.format(t.p95_ms) + " ms";
  return Number.isFinite(t?.over_ms) ? "> " + t.over_ms + " ms" : "—";
}

function overviewRangeLabel(ms) {
  return "最近 " + (ms < 3600000 ? ms / 60000 + " 分钟" : ms / 3600000 + " 小时");
}

function overviewTable(columns, rows) {
  const wrap = table(columns, rows);
  for (const row of wrap.querySelectorAll("tbody tr")) {
    [...row.cells].forEach((cell, i) => cell.dataset.label = columns[i]);
  }
  return wrap;
}

// 采样刷新只更新变化的单元格。按钮保持在原位，但操作要读取最新的节点或统计快照。
function refreshOverviewTable(box, view) {
  const old=$(".table-wrap",box);
  if(!old)return box.append(view);
  const key=row=>$("button",row)?.textContent;
  const rows=Array.from(old.querySelectorAll("tbody tr")), next=Array.from(view.querySelectorAll("tbody tr"));
  if(rows.length===next.length&&rows.every((row,i)=>key(row)===key(next[i]))){
    rows.forEach((row,i)=>{
      const values=Array.from(next[i].cells);
      for(const [j,cell] of Array.from(row.cells).entries()){
        const value=values[j];
        if(!cell.isEqualNode(value))cell.replaceWith(value);
        else if($("button",cell))$("button",cell).onclick=$("button",value).onclick;
      }
    });
    return;
  }
  const left=old.scrollLeft,active=old.contains(document.activeElement)?document.activeElement:null;
  const row=active?.closest("tr"),index=active?.closest("td")?.cellIndex;
  old.replaceWith(view);
  if(row)next.find(r=>key(r)===key(row))?.cells[index]?.querySelector("button")?.focus({preventScroll:true});
  view.scrollLeft=left;
}

function overviewUpstreamState(item) {
  const states = Object.values(item.states);
  const bad = states.filter(x => x === "bad").length;
  const unavailable = states.filter(x => x === "missing").length;
  if (bad === states.length) return ["异常", "bad"];
  if (unavailable === states.length) return ["数据不足", "neutral"];
  if (bad || unavailable) return ["部分异常", "warn"];
  if (states.includes("warn")) return ["波动", "warn"];
  if (!item.requests && item.tier === "fallback") return ["待命", "neutral"];
  if (!item.requests || item.failures === item.requests || item.partial) return ["数据不足", "neutral"];
  return ["正常", "good"];
}

function overviewUpstreams(report) {
  return overviewTable(["上游服务器", "协议", "优先级", "状态", "请求次数", "成功率", "平均延迟", "P95 延迟"], report.upstreams.map(item => {
    const address = button(item.address, () => routingFromOverview(item), "plain upstream-address overview-node");
    const group = managementGroups.length > 1 && managementGroups.find(g => g.members.some(n => Object.hasOwn(item.states,n)));
    address.append(el("small", [group?.label, item.group].filter(Boolean).join(" · ")));
    const [text, tone] = overviewUpstreamState(item);
    const badge = el("span", text, "badge " + tone);
    const states = {good:"无活动告警", missing:"缺少有效采样", bad:"异常", warn:"波动"};
    badge.title = Object.entries(item.states).map(([node, state]) => node + " · " + states[state]).join("\n");
    const protocol = {https:"DoH", tls:"DoT", udp:"UDP", tcp:"TCP"}[item.protocol];
    return [address, protocol, item.tier === "primary" ? "首选" : "备选", badge,
      !item.requests && text === "数据不足" ? "—" : item.requests.toLocaleString(),
      overviewPercent(item.requests - item.failures, item.requests), overviewAverage(item), overviewLatency(item)];
  }));
}

function overviewCache(members, report) {
  return overviewTable(["网关", "缓存用量 / 预算", "使用率", "条数 / 故障可用", "命中率 / 可缓存命中率", "命中 P95 / P99", "淘汰 / 过期响应","统计"],
    members.filter(m => !m.backend).map(m => {
      const t = report.nodes[m.name];
      const usage = el("div", usagePercent(m.ratio), "cache-percent");
      if (m.ratio !== null) {
        const progress = el("progress");
        progress.value = Math.min(m.ratio, 1);
        usage.append(progress);
      }
      const data=report.cache?.[m.name],scan=m.sample?.metrics?.cache_scan;
      const valid=!m.error&&!m.expired&&scan?.at&&Date.now()/1000-scan.at<Math.max(180,(summary.interval_ms||10000)*0.003);
      const entries=el("span",m.entries+" / "+(valid?scan.usable?.toLocaleString()??"—":"—"));
      entries.title=valid?"最近一次故障可用性估算 · "+nodeTime(scan.at):"没有有效的故障可用性估算";
      const split=(a,b)=>{const box=el("div",a,"cache-cell");box.append(el("small",b));return box};
      const ratios=split(overviewPercent(t.hits,t.requests),overviewPercent(data?.hits,data?.eligible));
      const delays=split(nodeCache.q(data,"p95"),nodeCache.q(data,"p99"));
      const link=button("缓存详情",()=>nodeCache.stats(m.name,data,trend.window_ms),"plain overview-node");
      link.setAttribute("aria-label",m.name+" 缓存运行详情");
      return [button(m.name, () => openNodeDetails(m.name, false), "plain overview-node"), m.memory, usage, entries,
        ratios,delays,t.samples?t.evictions.toLocaleString()+" / "+t.stale.toLocaleString():"—",link];
    }));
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
  const age=summary.now*1000-Date.parse(sample?.time);
  const stale=!!sample && (!Number.isFinite(age)||age>Math.max(6000,3*(summary.interval_ms||10000)));
  if(stale&&state[1]==="good")state=["采样已过期","warn"];
  const rateValid=!stale && !!sample && !sample.error && !sample.rate_missing && Number.isFinite(sample.qps);
  return {...info, state, sample, rateValid, stale};
}

function overviewRow(row, m) {
  const sample = m.sample;
  const valid = m.rateValid;
  const t = trend.report.nodes[m.name];
  const values = [
    m.status?.version || "—", m.backend ? m.role[0] : "网关", m.state[0],
    valid ? trendRate.format(sample.qps) : "—", overviewAverage(t), overviewLatency(t),
    overviewPercent(t.failures, t.requests), sample?.error || m.stale ? "—" : uptime(sample?.metrics?.uptime_seconds),
  ];
  values.forEach((value, i) => {
    const cell = row.cells[i + 1];
    if (i === 2) {
      const label=el("span",value,"badge "+m.state[1]);
      if(!cell.firstElementChild?.isEqualNode(label))cell.replaceChildren(label);
      cell.title = [m.error||m.reason,m.sample?.time?"采样时间 "+beijingTime(new Date(m.sample.time)):""].filter(Boolean).join(" · ");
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
  const selector = $("#overview-window");
  const stamp = $("#updated");
  let displayed, updatedAt;
  selector.replaceChildren(...overviewRanges.map(ms => new Option(overviewRangeLabel(ms), ms)));
  selector.onchange = async () => {
    overviewWindow = Number(selector.value);
    stamp.dataset.overviewState = "pending";
    stamp.textContent = "仍显示" + overviewRangeLabel(displayed).replace("最近 ", "近 ");
    stamp.title = "正在读取" + overviewRangeLabel(overviewWindow) + "，画面保留" + overviewRangeLabel(displayed) + "的数据";
    try {
      await refresh({background: true, force: true});
    } catch (err) {
      notice(err.message);
    }
  };
  function failed(err) {
    selector.value = overviewWindow = displayed;
    stamp.dataset.overviewState = "error";
    stamp.textContent = "刷新失败 " + updatedAt;
    stamp.title = "刷新失败，保留 " + updatedAt + " 读取的" + overviewRangeLabel(displayed) + "数据。点击刷新重试。" + err.message;
  }
  const quality = ["客户端平均", "客户端 P95 上界", "上游平均"].map((name, i) => ({name, colorIndex: [0, 2, 3][i]}));
  const charts = [
    createTrendChart(all, "qps", "请求速率趋势", "次/秒"),
    createTrendChart(quality, "quality", "解析质量趋势", "ms"),
  ];
  const grid = el("div", undefined, "overview-charts");
  grid.append(...charts.map(c => c.panel));
  function section(title, label, run) {
    const box = panel(title, [button(label,run)]);
    box.classList.add("overview-table");
    return box;
  }
  const upstream = section("上游运行概况","查看上游状态",()=>routingFromOverview());
  const cache = section("缓存运行概况","查看网关列表",()=>workspace.jump({page:"nodes",tab:"gateway-list"}));
  const status = section("节点状态","管理节点",()=>navigate("nodes"));
  upstream.classList.add("overview-upstream-list");
  cache.classList.add("overview-cache-list");
  status.classList.add("overview-status-list");
  const columns = ["节点", "版本", "角色", "运行状态", "实时请求（次/秒）", "平均延迟", "P95 延迟", "错误率", "运行时间"];
  const list = table(columns, all.map(node => [
    button(node.name, () => openNodeDetails(node.name, node.backend), "plain overview-node"),
    ...Array(8).fill(""),
  ]));
  const rows = list.querySelectorAll("tbody tr");
  rows.forEach(row => [...row.cells].forEach((cell, index) => cell.dataset.label = columns[index]));
  status.classList.add("overview-table");
  const timing=el("p",undefined,"help overview-period");
  status.append(timing,list);
  const events = panel("最近事件", [button("更多事件", openEventHistory)]);
  events.classList.add("overview-events");
  const backupInfo=button("",()=>workspace.jump({page:"backup",tab:"schedule"}),"plain node-link");
  const eventBody = el("div");
  events.append(eventBody);
  const engine=el("div",undefined,"engine-overview");
  $("#content").append(cards,alerts,grid,upstream,status,cache,engine,events);
  if(editable()){
    const panelEnd=panel("运维检查",[button("检查配置",workspace.inspect),button("导出运维报告",workspace.report)]);
    panelEnd.append(el("p","检查当前管理对象的配置和依赖，或选择时间范围与内容导出脱敏报告。","help"),backupInfo);
    $("#content").append(panelEnd);
  }

  let eventsKey, alertsKey;
  function update(data) {
    if (displayed && displayed !== data.window_ms) {
      try { desk.prefs.setItem(overviewStorage, String(data.window_ms)); } catch {}
    }
    displayed = overviewWindow = data.window_ms;
    updatedAt = beijingClock.format(new Date());
    selector.value = displayed;
    const info=summary.backup||{};
    backupInfo.onclick=()=>workspace.jump({page:"backup",tab:info.issues||info.busy?"history":"schedule"});
    backupInfo.textContent=info.issues?"查看备份历史 · "+info.issues+" 项需核对":info.busy?"查看备份进度":info.enabled?"查看定时备份 · "+info.enabled+" 个计划":"配置定时备份";
    backupInfo.title=info.last?"最近自动成功 · "+nodeTime(info.last):"查看备份与恢复";
    const members = all.map(overviewMember);
    timing.textContent=overviewRangeLabel(data.window_ms)+" · 平均延迟、P95 和错误率按所选时段统计，其余为当前状态";
    engineUI.summary(engine);
    const current = summary.alerts || [];
    const key = JSON.stringify(current);
    if (alertsKey !== key) {
      overviewAlerts(alerts, current, alertsKey === undefined);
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
    refreshOverviewTable(upstream,overviewUpstreams(data.report));
    refreshOverviewTable(cache,overviewCache(members,data.report));
    const cutoff = Date.parse(data.from);
    const recent = (summary.events || []).filter(event => Date.parse(event.time) >= cutoff);
    const nextKey = JSON.stringify(recent);
    if (eventsKey !== nextKey) {
      eventsKey = nextKey;
      const history = table(["时间", "级别", "节点 / 对象", "事件内容"], overviewGroups(recent.slice(-10).reverse()).map(group => {
        const event = group.main;
        const {message, level} = overviewEvent(event);
        return [beijingTime(new Date(group.time)), el("span", level[0], "badge " + level[1]), overviewSource(event), overviewMessage(group, message)];
      }));
      if(!recent.length)ui.empty(history,"所选时段内没有运行事件");
      preserveIncidentExpansion(eventBody, history);
    }
    // 两张图使用同一实际采样范围，刚启动时不预留数小时的空白。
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
  return {update, failed, destroy() {
    selector.onchange = null;
    charts.forEach(chart => chart.destroy());
  }};
}
