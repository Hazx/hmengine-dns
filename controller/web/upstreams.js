// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

"use strict";

const upstreamLabels = {primary: "首选", fallback: "备用", bootstrap: "引导", group: "整组"};
const upstreamProtocols = {udp: "UDP", tcp: "TCP", https: "DoH", tls: "DoT"};
const upstreamStates = {
  bad: ["异常", "bad"], partial: ["部分异常", "warn"], warn: ["波动", "warn"],
  noneSucceeded: ["时段内无成功", "warn"], missing: ["数据不足", "neutral"], good: ["正常", "good"], idle: ["暂无流量", "neutral"],
  standby: ["待命", "neutral"], disabled: ["停用", "neutral"],
};

function upstreamNumber(n) {
  return Number.isFinite(n) ? n.toLocaleString("zh-CN") : "—";
}
function upstreamMS(us) {
  return Number.isFinite(us) ? trendRate.format(us / 1000) + " ms" : "—";
}
function upstreamPercent(r) {
  return r?.requests > 0 ? ((r.requests - r.failures) * 100 / r.requests).toFixed(2) + "%" : "—";
}
function upstreamSelect(title, entries, selected) {
  const input = el("select");
  input.setAttribute("aria-label", title);
  for (const [value, label] of entries) input.add(new Option(label, value));
  if (selected != null) input.value = selected;
  return input;
}
function upstreamFactList(items) {
  const dl = el("dl", undefined, "upstream-facts");
  for (const [label, value] of items) {
    const item = el("div");
    item.append(el("dt", label), el("dd", value || "—"));
    dl.append(item);
  }
  return dl;
}
function upstreamTable(columns, rows, emptyText) {
  const grid = table(columns, rows);
  grid.classList.add("us-grid");
  if (!rows.length && emptyText) $(".empty", grid).textContent = emptyText;
  for (const row of grid.querySelectorAll("tbody tr")) {
    [...row.cells].forEach((cell, i) => { cell.dataset.label = columns[i]; });
  }
  return grid;
}

// 结构没变时复用表格和操作按钮。焦点留在原目标上，不因其他节点更新而跳走。
function updateUpstreamTable(host, columns, rows, emptyText, identities) {
  const grid = $("table",host);
  const structure = JSON.stringify([columns,identities]);
  if (!grid || !rows.length || host.usStructure !== structure) {
    host.usStructure = structure;
    host.replaceChildren(upstreamTable(columns,rows,emptyText));
    return;
  }
  rows.forEach((items,i) => items.forEach((item,j) => {
    const cell = grid.tBodies[0].rows[i].cells[j];
    const previous = cell.firstChild;
    if (item instanceof Node) {
      if (item.tagName === "BUTTON" && previous?.tagName === "BUTTON") {
        previous.disabled = item.disabled;
        previous.textContent = item.textContent;
      } else if (!previous?.isEqualNode(item)) cell.replaceChildren(item);
    } else if (cell.textContent !== item) {
      cell.textContent = item;
      cell.title = typeof item === "string" && item.length > 12 ? item : "";
    }
  }));
}

// 按同一地址的实际尝试次数汇总桶，避免求各个节点平均延迟或分位数的平均值。
function upstreamQuantile(buckets, count, ratio) {
  if (!count) return;
  let sum = 0, prev = 0;
  for (const [upper, n] of buckets) {
    sum += n;
    if (sum >= count * ratio) {
      return {value: upper, label: (Number.isFinite(upper) ? "≤ " + upper : "> " + prev) + " ms"};
    }
    prev = upper;
  }
}
function upstreamSourceSample(report, row, health, alerts) {
  if (row.disabled) return "disabled";
  const latest = health?.latest?.[report.node];
  if (!latest || latest.error || latest.rate_missing ||
      health.interval_ms > 0 && health.now * 1000 - Date.parse(latest.time) > 2 * health.interval_ms) return "missing";
  const alert = alerts.get(report.node)?.get(row.id);
  if (alert) return alert;
  if (!row.requests) return row.tier === "fallback" ? "standby" : "idle";
  return row.requests === row.failures ? "noneSucceeded" : "good";
}

function mergeUpstreams(reports, members = reports.map(r => r.node), health) {
  const rows = new Map(), groups = new Map();
  const alerts = new Map();
  for (const {node,source,kind} of health?.alerts || []) {
    if (source?.path !== "upstream" || !source.id) continue;
    if (!alerts.has(node)) alerts.set(node,new Map());
    const reasons = alerts.get(node);
    if (kind === "upstream_latency_critical" || kind === "upstream_failure") reasons.set(source.id,"bad");
    if (kind === "upstream_latency" && !reasons.has(source.id)) reasons.set(source.id,"warn");
  }
  const emptyGroup = {requests: 0, failures: 0, attempts: 0, retries: 0, fallback_uses: 0, recovered: 0, duration_us: 0};
  const total = {...emptyGroup};
  let fallback = 0;
  for (const report of reports) {
    for (const group of report.groups || []) {
      if (!groups.has(group.group)) groups.set(group.group, {...emptyGroup,group:group.group,since:0});
      const g = groups.get(group.group);
      for (const key of Object.keys(total)) {
        total[key] += group[key];
        g[key] += group[key];
      }
      g.since = Math.max(g.since, group.since);
    }
    for (const sample of report.rows || []) {
      const {group = "", tier, address} = sample;
      const id = JSON.stringify([group, tier, address]);
      if (!rows.has(id)) rows.set(id, {
        id, group, tier, address, protocol: address.split(":")[0].toLowerCase(), samples: new Map(),
        requests: 0, failures: 0, timeouts: 0, duration_us: 0, fallback_uses: 0,
        last_failure: 0, since: 0, counts: new Map(), successes: new Map(),
      });
      const row = rows.get(id);
      row.samples.set(report.node, {...sample, status: upstreamSourceSample(report, sample, health, alerts), report});
      for (const key of ["requests", "failures", "timeouts", "duration_us", "fallback_uses"]) row[key] += sample[key];
      fallback += sample.fallback_uses;
      row.last_failure = Math.max(row.last_failure, sample.last_failure || 0);
      row.since = Math.max(row.since, sample.since || 0);
      (sample.buckets || []).forEach((count, i) => {
        const upper = report.bounds_ms[i] ?? Infinity;
        row.counts.set(upper, (row.counts.get(upper) || 0) + count);
        row.successes.set(upper, (row.successes.get(upper) || 0) + (sample.success_buckets?.[i] || 0));
      });
    }
  }
  for (const row of rows.values()) {
    const samples = members.map(name => row.samples.get(name)?.status || "missing");
    if (samples.every(s => s === samples[0])) row.status = samples[0];
    else if (samples.some(s => ["missing", "bad", "disabled", "noneSucceeded"].includes(s))) row.status = "partial";
    else row.status = samples.includes("warn") ? "warn" : "good";
    row.rate = row.requests ? (row.requests - row.failures) / row.requests : null;
    row.average = row.requests ? row.duration_us / row.requests : null;
    const buckets = [...row.counts].sort(([a], [b]) => a - b);
    row.p95 = upstreamQuantile(buckets, row.requests, .95);
    row.p99 = upstreamQuantile(buckets, row.requests, .99);
    row.successP95 = upstreamQuantile([...row.successes].sort(([a], [b]) => a - b), row.requests - row.failures, .95);
  }
  return {fallback, rows: [...rows.values()], groups: [...groups.values()], total};
}

function upstreamSummaryCards(cards, data, valid) {
  const servers = data.rows.filter(row => row.tier !== "bootstrap" && row.status !== "disabled");
  const primary = servers.filter(row=>row.tier==="primary").length;
  const fallback = servers.filter(row=>row.tier==="fallback").length;
  const errors = servers.filter(row => ["warn","bad","partial","noneSucceeded"].includes(row.status)).length;
  const total = valid ? data.total : null;
  const values = [
    ["已启用上游", valid||servers.length ? String(servers.length) : "—", valid||servers.length ? "首选 "+primary+" · 备用 "+fallback+(errors?" · 需核对 "+errors:""):"暂无有效数据", errors ? "warn" : ""],
    ["转发请求", upstreamNumber(total?.requests), "上游尝试 " + upstreamNumber(total?.attempts) + " 次"],
    ["最终成功率", upstreamPercent(total), "按转发最终结果计算"],
    ["平均耗时", upstreamMS(total?.duration_us / total?.requests), "含重试与备用切换"],
    ["备用挽回", upstreamNumber(total?.recovered), "备用启用 " + upstreamNumber(total?.fallback_uses) + " 次"],
    ["最终失败", upstreamNumber(total?.failures), "重试 " + upstreamNumber(total?.retries) + " 次", total?.failures ? "bad" : ""],
  ];
  values.forEach(([label, value, note, tone], i) => {
    let card = cards.children[i];
    if (!card) {
      card = el("div");
      card.append(el("p", label), el("strong"), el("small"));
      cards.append(card);
    }
    card.className = "card " + (tone || "");
    if (card.children[1].textContent !== value) card.children[1].textContent = value;
    if (card.children[2].textContent !== note) card.children[2].textContent = note;
  });
}

function upstreamEndpointList(box, focus, open, test) {
  const columns = [
    ["address","上游服务器",true], ["protocol","协议"], ["tier","层级",true], ["status","状态",true],
    ["requests","尝试次数"], ["rate","成功率"], ["average","平均延迟"], ["p95","P95 延迟"],
    ["timeouts","超时"], ["failures","失败"], ["last_failure","最近失败时间",false,false],
    ["p99","P99 延迟",false,false], ["successP95","成功 P95",false,false], ["fallback_uses","备用启用",false,false],
  ].map(([key,label,required = false,initial = true]) => ({key,label,required,initial}));
  const list = desk.scopedList("upstreams",()=>createList("upstreams",columns));
  if(focus){
    list.search=focus.address||"";
    list.filters={group:focus.group,tier:focus.tier,endpoint:focus.id};
    list.page=1;
  }
  const saved=list.filters??={};
  if (!columns.some(c => c.key === list.sort.key)) list.sort = {key: "status", direction: "asc"};
  const priorities = Object.keys(upstreamStates), tiers = Object.keys(upstreamLabels);
  const collator = new Intl.Collator("zh-CN", {numeric: true});
  let all = [], keys, grid, selections, delay, selectedEndpoint = saved.endpoint;
  const body = el("div", undefined, "us-rows");
  const count = el("small", "", "us-count");
  const pager = recordPager(draw, list);
  pager.element.setAttribute("aria-label","上游运行状态分页");
  pager.element.prepend(count);
  const filters = el("div", undefined, "us-filters");
  const search = searchBox("搜索上游地址或组名", list.search, value => {
    list.search=value;list.page=1;selectedEndpoint=null;list.filters.endpoint=null;
    body.inert=true;pager.busy(true);
    clearTimeout(delay);
    delay = setTimeout(resetPage, value ? 300 : 0);
  });
  const group = upstreamSelect("上游组", [["","全部上游组"]]);
  const tier = upstreamSelect("层级", [["","全部层级"], ...Object.entries(upstreamLabels).slice(0,3)], saved.tier || "");
  const protocol = upstreamSelect("协议", [["","全部协议"], ...Object.entries(upstreamProtocols)], saved.protocol || "");
  const status = upstreamSelect("运行状态", [["","全部状态"], ...priorities.map(s => [s,upstreamStates[s][0]])],saved.status||"");
  for (const element of [group, tier, protocol, status]) element.onchange = resetPage;
  const sortBy = upstreamSelect("排序列", columns.map(c => [c.key, "按" + c.label]), list.sort.key);
  sortBy.onchange = () => sort(sortBy.value);
  const direction = button("", () => sort(list.sort.key));
  const sortBar = el("div", undefined, "us-narrow-sort");
  sortBar.append(sortBy, direction);
  function clearFilters(){
    clearTimeout(delay);
    $("input", search).value = list.search = "";
    group.value = tier.value = protocol.value = status.value = "";
    resetPage();
  }
  const actions = el("div", undefined, "us-filter-actions");
  const tags=el("div");
  const clear=button("清空筛选",clearFilters,"plain");
  actions.append(clear,columnButton(draw,list));
  filters.append(search, group, protocol, tier, status, actions);
  const hint = el("p","延迟按全部尝试统计，分位数显示区间上界。超时计入失败，延迟告警仅统计成功尝试。","help us-caption");
  box.append(filters, tags, sortBar, body, pager.element, hint);
  function resetPage() { clearTimeout(delay);selectedEndpoint = null; list.page = 1; draw(); }
  function sort(key) {
    list.sort = {key, direction: list.sort.key === key && list.sort.direction === "asc" ? "desc" : "asc"};
    try { desk.prefs.setItem(list.prefix + "sort", JSON.stringify(list.sort)); } catch {}
    list.page = 1;
    draw();
  }
  function sortValue(r) {
    const key = list.sort.key;
    if (key === "status") return priorities.indexOf(r.status);
    if (key === "tier") return tiers.indexOf(r.tier);
    if (key === "protocol") return upstreamProtocols[r.protocol];
    if (key === "last_failure") return r.last_failure || null;
    return r[key]?.value ?? r[key];
  }
  function compare(a,b) {
    const x = sortValue(a), y = sortValue(b);
    if ((x == null) !== (y == null)) return x == null ? 1 : -1;
    const delta = typeof x === "number" ? x - y : collator.compare(x ?? "", y ?? "");
    return (list.sort.direction === "desc" ? -delta : delta) ||
      tiers.indexOf(a.tier) - tiers.indexOf(b.tier) || collator.compare(a.group,b.group) || collator.compare(a.address,b.address);
  }
  function renderCell(td, r, key) {
    let text = r[key], cls = "", title = "", sub = "";
    switch (key) {
      case "address": sub = r.group || "引导 DNS"; break;
      case "protocol": text = upstreamProtocols[r.protocol]; cls = "badge us-" + r.protocol; break;
      case "tier": text = upstreamLabels[r.tier]; cls = "badge " + r.tier; break;
      case "status":
        text = upstreamStates[r.status][0]; cls = "badge " + upstreamStates[r.status][1];
        title = [...r.samples].map(([node,sample]) => node + " · " + upstreamStates[sample.status][0]).join("\n");
        break;
      case "rate": text = upstreamPercent(r); break;
      case "average": text = upstreamMS(r.average); break;
      case "last_failure": text = nodeTime(r.last_failure,true); title = nodeTime(r.last_failure); break;
      case "p95": case "p99": case "successP95": text = r[key]?.label || "—"; break;
      case "fallback_uses": text = r.tier === "fallback" ? upstreamNumber(r.fallback_uses) : "—"; break;
      default: text = upstreamNumber(text);
    }
    const current = JSON.stringify([text, cls, title, sub]);
    if (td.usValue === current) return;
    td.usValue = current;
    td.title = title;
    const value = el("span", text, cls);
    if (sub) value.append(el("small", sub));
    td.replaceChildren(value);
  }
  function rowActions(id) {
    const buttons = el("div", undefined, "record-row-actions");
    if (editable()) buttons.append(button("测试上游", () => {
      const current = all.find(row => row.id === id);
      if (current) return test(current);
    }));
    buttons.append(button("查看运行状态", () => open(id)));
    return buttons;
  }
  function draw() {
    const keyword = list.search.trim().toLowerCase();
    group.title = group.selectedOptions[0]?.textContent || "";
    body.inert=false;
    list.filters={group:group.value,tier:tier.value,protocol:protocol.value,status:status.value,endpoint:selectedEndpoint};
    const filtered=!!keyword||Object.values(list.filters).some(Boolean);
    clear.disabled=!filtered;
    if(selectedEndpoint)interactions.bar(tags,ui.chips(null,[{label:"定位到指定上游",remove:resetPage}]));
    else interactions.bar(tags);
    const rows = all.filter(r =>
      (!selectedEndpoint || [...r.samples.values()].some(s => s.id === selectedEndpoint)) &&
      (!keyword || (r.group + " " + r.address).toLowerCase().includes(keyword)) &&
      (!group.value || r.group === group.value) && (!tier.value || r.tier === tier.value) &&
      (!protocol.value || r.protocol === protocol.value) && (!status.value || r.status === status.value));
    rows.sort(compare);
    const pages = Math.max(1, Math.ceil(rows.length / list.size));
    list.page = Math.min(pages, list.page);
    pager.update(pages);
    count.textContent = rows.length === all.length ? "共 " + rows.length + " 项" : "匹配 " + rows.length + " / " + all.length + " 项";
    const visible = columns.filter(c => list.visible.has(c.key));
    const layout = JSON.stringify([visible, list.sort]);
    const reveal = keys===layout ? listMotion.begin(body,list) : null;
    if (keys !== layout) {
      keys = layout;
      sortBy.value = list.sort.key;
      direction.textContent = list.sort.direction === "asc" ? "升序 ↑" : "降序 ↓";
      const headers = visible.map(c => recordSortHeader(c, sort, list.sort));
      grid = table([...headers, "操作"], []);
      const active = $("button.active", grid);
      if (active) active.parentElement.setAttribute("aria-sort", list.sort.direction === "asc" ? "ascending" : "descending");
      const widths={address:0,protocol:72,tier:66,status:106,last_failure:124,successP95:100,fallback_uses:88};
      zonePage.layout(grid,[...visible.map(c=>widths[c.key]??84),editable()?192:108],160);
      listMotion.replace(body,grid,list);
    }
    // 保持行、按钮与分页控件身份；后台采样不打断已聚焦的控件。
    const tbody = $("tbody", grid);
    const old = new Map([...tbody.rows].map(row => [row.usID, row]));
    const start = (list.page - 1) * list.size;
    const focused = tbody.contains(document.activeElement) ? document.activeElement : null;
    const canProbeBootstrap = editable() && upstreamBootstrapHosts().length > 0;
    rows.slice(start, start + list.size).forEach((r, i) => {
      let tr = old.get(r.id);
      if (!tr) {
        tr = el("tr");
        tr.usID = r.id;
        for (const c of visible) tr.insertCell().dataset.label = c.label;
        tr.insertCell().append(rowActions(r.id));
      }
      old.delete(r.id);
      if (editable()) {
        const probe = $("button",tr.cells[visible.length]);
        const noHost = r.tier === "bootstrap" && !canProbeBootstrap;
        probe.disabled = noHost || ![...r.samples.values()].some(s => !s.disabled);
        probe.title = noHost ? "当前未配置使用域名的加密上游" :
          probe.disabled ? "上游已停用" : "从指定后端执行一次实际查询";
      }
      visible.forEach((c, j) => renderCell(tr.cells[j], r, c.key));
      if (tbody.rows[i] !== tr) tbody.insertBefore(tr, tbody.rows[i] || null);
    });
    for (const row of old.values()) row.remove();
    $(".empty", grid).hidden = rows.length > 0;
    if(!rows.length)ui.empty(grid,filtered?"没有符合条件的上游":"当前没有可用的上游统计",filtered?button("清除筛选",clearFilters):undefined);
    reveal?.();
    if (focused?.isConnected && document.activeElement !== focused) focused.focus({preventScroll:true});
  }
  let desired = saved.group;
  return {
    update(rows) {
      all = rows;
      const names = [...new Set(rows.map(r => r.group).filter(Boolean))].sort(collator.compare);
      const next = JSON.stringify(names);
      if (selections !== next) {
        selections = next;
        const previous = desired || group.value;
        if (previous && !names.includes(previous)) names.push(previous);
        group.replaceChildren(new Option("全部上游组",""), ...names.map(n => new Option(n,n)));
        group.value = previous;
        desired = "";
      }
      draw();
    },
    dispose() { clearTimeout(delay); },
  };
}

function upstreamBudgets(row, sample) {
  const group = state.groups?.find(g => g.name === row.group);
  if (!group || row.tier === "bootstrap") return [];
  const total = sample.report.query_timeout_ms;
  const fallback = group.fallback_servers?.some(s => !group.disabled_fallback_servers?.includes(s));
  const budget = [
    ["查询总超时", Number.isFinite(total) ? total + " ms" : "—"],
    ["首选单次超时", group.server_timeout || (fallback ? "1s" : "跟随总超时")],
  ];
  if (fallback) budget.push(["首选阶段超时", (group.primary_timeout || "2s") + "，至多占剩余时间的 2/3"],
    ["备用单次超时", group.fallback_server_timeout || "300ms"]);
  return budget;
}

function upstreamFacts(row, sample) {
  const detail = sample.details || {};
  const encrypted = row.protocol === "https" || row.protocol === "tls";
  const fields = [
    ["配置层级",upstreamLabels[row.tier]],["节点配置版本",String(sample.report.revision??"—")],
    ["时段内实际尝试",upstreamNumber(sample.requests)+" 次"],["最近目标 IP", detail.ip],
    ["统计起点", nodeTime(sample.since)],
    ["最近成功时间", nodeTime(detail.last_success)],
    ["最近失败时间", nodeTime(detail.recent_failures?.[0]?.time || sample.last_failure)],
  ];
  if (row.protocol === "https") fields.push(["HTTP 协议", detail.http_protocol]);
  if (encrypted) fields.push(["TLS 证书到期时间", nodeTime(detail.tls_expires_at)],
    ["最近校验通过", nodeTime(detail.tls_verified_at)],
    ["TLS 证书校验错误", detail.tls_error && (detail.tls_error + " · " + nodeTime(detail.last_tls_failure))]);
  if (sample.report.revision === state.revision) fields.push(...upstreamBudgets(row, sample));
  else fields.push(["超时策略", "节点版本与当前配置不同，请刷新后查看"]);
  fields.push(["最近失败原因", detail.recent_failures?.[0]?.reason]);
  return upstreamFactList(fields);
}

function upstreamFailureList(sample, minutes) {
  const failures = sample.details?.recent_failures || [];
  const summary = Object.entries(sample.failure_counts || {}).sort((a,b) => b[1] - a[1]);
  const body = el("div");
  body.append(el("h3", "失败分类 · " + overviewRangeLabel(minutes * 60000)),
    upstreamTable(["失败原因","次数"],summary.map(([label,count]) => [label, upstreamNumber(count)]),
      sample.failures ? "缺少分类数据" : "所选时段无失败记录"));
  const title = el("h3", "最近失败记录");
  title.append(el("small", "最近 24 小时 · 最多 10 条"));
  body.append(title);
  if (!failures.length) {
    body.append(el("p", "最近 24 小时无失败记录", "upstream-clear"));
    return body;
  }
  const items = el("ol", undefined, "upstream-failures");
  for (const failure of failures) {
    const item = el("li");
    const target = [failure.ip, failure.http_protocol].filter(Boolean).join(" · ");
    const description = el("div", failure.reason);
    if (target) description.append(el("small", target));
    item.append(el("time", nodeTime(failure.time)), description, el("span", upstreamMS(failure.duration_us)));
    items.append(item);
  }
  body.append(items);
  return body;
}

function upstreamCompare(members, samples) {
  return upstreamTable(["后端节点", "状态", "尝试次数", "成功率", "平均延迟", "P95 延迟", "超时", "失败", "最近目标 IP"],
    members.map(name => {
      const s = samples.get(name);
      const [label, tone] = upstreamStates[s?.status || "missing"];
      const buckets = s?.buckets?.map((n,i) => [s.report.bounds_ms[i] ?? Infinity, n]);
      return [name, el("span",label,"badge " + tone), upstreamNumber(s?.requests), upstreamPercent(s),
        upstreamMS(s?.duration_us / s?.requests), buckets && upstreamQuantile(buckets,s.requests,.95)?.label,
        upstreamNumber(s?.timeouts), upstreamNumber(s?.failures), s?.details?.ip || "—"];
    }));
}

// 统计桶对齐 Unix 分钟，漏采不补零。趋势复用总览图例、悬停参考线和北京时间刻度。
const upstreamMetrics = {
  requests: ["尝试次数", "次", p => p.requests],
  average: ["平均延迟", "ms", p => p.duration_us / p.requests / 1000],
  p95: ["P95 延迟", "ms", null, .95],
  p99: ["P99 延迟", "ms", null, .99],
  success: ["成功率", "%", p => (p.requests - p.failures) * 100 / p.requests],
  timeouts: ["超时次数", "次", p => p.timeouts],
  failures: ["失败次数", "次", p => p.failures],
};
function upstreamTrend(samples, minutes, metric) {
  const [,unit,project,ratio] = upstreamMetrics[metric];
  const series = Object.create(null);
  const interval = Math.max(1, Math.floor(minutes / 60)) * 60000;
  const end = samples.size ? Math.max(...[...samples.values()].map(s => s.report.now)) * 1000 : Date.now();
  const start = end - minutes * 60000;
  const lastBucket = Math.floor(end / interval) * interval;
  let overflow = false;
  for (const [name,sample] of samples) {
    const points = [];
    // 后端只发送产生过请求的桶。将空桶标为缺值，避免悬浮时跨桶读取上一次请求。
    const byTime = new Map((sample.trend || []).map(item => [Math.floor(item.time * 1000 / interval) * interval, item]));
    for (let bucket = Math.floor(start / interval) * interval; bucket <= lastBucket; bucket += interval) {
      const t = Math.max(start, bucket);
      const item = byTime.get(bucket);
      if (!item?.requests) { points.push({t, missing:true}); continue; }
      let value;
      if (ratio) {
        const buckets = item.buckets.map((n,i) => [sample.report.bounds_ms[i] ?? Infinity, n]);
        value = upstreamQuantile(buckets, item.requests, ratio)?.value;
        if (value === Infinity) overflow = true;
      } else value = project(item);
      if (!Number.isFinite(value)) { points.push({t, missing:true}); continue; }
      points.push({t, v:value});
    }
    const valid = points.filter(p => !p.missing);
    const peak = valid.reduce((best,p) => !best || p.v > best.v ? p : best, null);
    const observed=sample.report.now*1000>=lastBucket&&!sample.disabled&&(Array.isArray(sample.trend)||sample.requests===0);
    const currentLabel=!observed?"暂无采样":!byTime.get(lastBucket)?.requests?"无请求":ratio?"无上界":"暂无采样";
    const current=observed?points.at(-1)?.v??null:null;
    series[name] = {points, current, currentLabel, peak:peak?.v, peak_time: peak?.t,
      average:valid.length ? valid.reduce((sum,p) => sum + p.v,0) / valid.length : null};
  }
  const idle=samples.size&&[...samples.values()].every(row=>!row.disabled&&row.requests===0);
  return {
    start, end, interval_ms:interval, bucket_ms:interval, window_ms:minutes*60000, retention_ms:minutes*60000,
    emptyLabel:idle?"所选时段无请求":"暂无有效采样",
    charts: {["upstream-" + metric]: series},
    caption: "每 " + interval/60000 + " 分钟统计一次，悬浮图例查看各时段" + (unit === "ms" && ratio ? "分位上界" : "数值") +
      "的均值与峰值。无请求时留空。" + (overflow ? "超过最高延迟桶的点无上界，图中留空。" : ""),
  };
}

function upstreamDetails(signal, members, query) {
  const dialog = $("#upstream-details"), selector = $("#upstream-detail-node");
  const body = $("#upstream-detail-body");
  const tabs = el("div", undefined, "ui-segments us-detail-tabs");
  const choices = ["基本信息","性能趋势","失败分析","节点对比"];
  const options = Object.entries(upstreamMetrics).map(([key,[title]]) => [key,title]);
  const metric = upstreamSelect("趋势指标", options, "requests");
  const chartBox = el("div", undefined, "us-chart");
  const caption = el("p","","help us-caption");
  const content = el("div", undefined, "us-detail-content");
  const info = el("div", "", "upstream-warning");
  let tab = 0, row, names, chart, currentView, samples, minutes, serial = 0, stale = "";
  const positions=new Map();
  let request;
  const isOpen = () => dialog.open && row && !signal.aborted;
  function resetChart() {
    chart?.destroy();
    chart = null;
  }
  function destroy() {
    row = null;
    request?.abort();
    resetChart();
    selector.onchange = null;
    if (dialog.open) dialog.close();
    motion.afterExit(dialog,()=>{
      selector.replaceChildren();
      body.replaceChildren();
      $("#upstream-endpoint").textContent = $("#upstream-group").textContent = "";
      content.replaceChildren();
      chartBox.replaceChildren();
    });
    samples = null;
    dialog.removeEventListener("close", destroy);
  }
  function renderDetails() {
    if (!isOpen()) return;
    const key=tab===1 ? "trend/"+metric.value : tab+"/"+selector.value;
    const changed=key!==currentView;
    const restore=changed?positions.get(key):null;
    if(changed && currentView)positions.set(currentView,{top:dialog.scrollTop,left:content.querySelector(".table-wrap")?.scrollLeft||0});
    currentView=key;
    [...tabs.children].forEach((entry,i)=>entry.setAttribute("aria-pressed",String(i===tab)));
    const useNode=tab!==1 && tab!==3;
    selector.style.visibility=useNode?"":"hidden";
    selector.disabled=!useNode||names.length===1;
    metric.hidden=tab!==1;
    if(!samples){
      if(!content.querySelector(".detail-pending,.detail-retry"))ui.detailLoading(content);
      return;
    }
    const missing=names.filter(name=>!samples.has(name));
    ui.hint(info,[stale,missing.length?"未取得此上游的数据 · "+missing.join("、"):""].filter(Boolean).join("。"));
    if(tab===1){
      if(!chart){
        const [title,unit]=upstreamMetrics[metric.value];
        chart=createTrendChart(names.map((name,colorIndex)=>({name,colorIndex})),
          "upstream-"+metric.value,title,unit);
        chartBox.replaceChildren(chart.panel,caption);
      }
      if(content.firstChild!==chartBox)content.replaceChildren(chartBox);
      const data=upstreamTrend(samples,minutes,metric.value);
      chart.update(data);
      ui.hint(caption,data.caption);
    }else{
      const sample=samples.get(selector.value);
      const next=tab===3?upstreamCompare(names,samples):
        !sample?el("p","该后端当前没有可用的上游详情。","upstream-clear"):
        tab===0?upstreamFacts(row,sample):upstreamFailureList(sample,minutes);
      const old=content.firstElementChild;
      if(!old?.isEqualNode(next)){
        // 基本信息只更新变化的字段；表格和失败记录按块替换，保留横向阅读位置。
        if(!changed&&old?.matches("dl")&&next.matches("dl")&&old.children.length===next.children.length){
          [...next.children].forEach((item,i)=>{
            if(!old.children[i].isEqualNode(item))old.children[i].replaceWith(item);
          });
        }else{
          const left=old?.matches(".table-wrap")?old.scrollLeft:0;
          content.replaceChildren(next);
          if(!changed&&left)next.scrollLeft=left;
        }
      }
    }
    if(changed){
      dialog.scrollTop=restore?.top||0;
      const grid=content.querySelector(".table-wrap");
      if(grid&&restore)grid.scrollLeft=restore.left;
      interactions.fade(content);
    }
  }
  function refreshDetails() {
    if(!isOpen())return;
    const selection=getSelection();
    if(selection&&!selection.isCollapsed&&selection.anchorNode&&body.contains(selection.anchorNode))return;
    if(!samples&&content.querySelector(".detail-retry")){
      if(content.contains(document.activeElement))tabs.children[tab].focus({preventScroll:true});
      ui.detailLoading(content);
    }
    request?.abort();
    request=new AbortController();
    const token=++serial;
    query(names,{action:"stats",minutes,detail:true,endpoint:row.endpoint},request.signal).then(({reports,health,messages})=>{
      if(token!==serial||!isOpen())return;
      if(!reports.length)throw Error(messages?.join(" · ")||"没有读取到上游详情");
      const merged=mergeUpstreams(reports,names,health);
      stale="";
      samples=merged.rows.find(r=>r.id===row.id)?.samples||new Map();
      renderDetails();
    }).catch(err=>{
      if(!isOpen()||token!==serial||err.name==="AbortError")return;
      if(samples){stale="更新失败，当前为上次结果 · "+err.message;ui.hint(info,stale);}
      else ui.detailError(content,err.message,refreshDetails);
    });
  }
  for(const [i,title] of choices.entries())tabs.append(button(title,()=>{
    if(i===tab)return;
    tab=i;renderDetails();
  }));
  metric.onchange=()=>{resetChart();renderDetails();};
  signal.addEventListener("abort", destroy, {once:true});
  return {
    open(selected, preferred, period) {
      minutes = period;
      if (signal.aborted || dialog.open || !selected) return;
      row = {...selected, endpoint:[...selected.samples.values()][0]?.id};
      samples = null;stale="";
      tab = 0;
      currentView = null;
      positions.clear();
      names = members.slice();
      $("#upstream-endpoint").textContent = row.address;
      $("#upstream-group").textContent = [upstreamLabels[row.tier], row.group, overviewRangeLabel(minutes*60000)].filter(Boolean).join(" · ");
      selector.replaceChildren(...names.map(name => new Option(name,name)));
      selector.value = preferred || [...row.samples.keys()][0] || names[0];
      selector.disabled = names.length === 1;
      selector.onchange = renderDetails;
      body.replaceChildren(tabs, metric, info, content);
      info.textContent = "";
      dialog.addEventListener("close", destroy, {once:true});
      ui.drawer(dialog,"wide");motion.open(dialog);
      syncMessageSurface();
      renderDetails();
      refreshDetails();
    },
    refresh: refreshDetails,
  };
}

function upstreamBootstrapHosts() {
  const hosts = new Set();
  for (const g of state.groups || []) {
    if (g.disabled) continue;
    for (const key of ["servers","fallback_servers"]) {
      for (const address of g[key] || []) {
        if (g["disabled_" + key]?.includes(address)) continue;
        try {
          const url = new URL(address);
          if (["https:", "tls:"].includes(url.protocol) && !/^(\d+\.){3}\d+$/.test(url.hostname) &&
              !url.hostname.includes(":")) hosts.add(url.hostname.toLowerCase());
        } catch { /* 不使用旧配置中无法识别的目标。 */ }
      }
    }
  }
  return [...hosts];
}

function upstreamTestResult(result) {
  const body = el("div", undefined, "us-test-result");
  const title = el("h3");
  title.append(el("span",result.ok ? "测试成功" : "测试失败","badge " + (result.ok ? "good" : "bad")),
    el("strong", [result.rcode, "总耗时 " + upstreamMS(result.duration_us)].filter(Boolean).join(" · ")));
  body.append(title);
  for (const [i, attempt] of (result.attempts || []).entries()) {
    const {address, tier, reason, reused} = attempt;
    const name = el("div",undefined,"us-attempt");
    name.append(el("span", String(i+1) + " · " + upstreamLabels[tier], "badge " + tier),
      el("strong", address));
    const facts = [["目标 IP", attempt.ip], ["耗时", upstreamMS(attempt.duration_us)]];
    if (attempt.tcp_retry) facts.push(["UDP 截断","已改用 TCP 重试"]);
    if (attempt.bootstrap_us) facts.push(["引导解析",upstreamMS(attempt.bootstrap_us)]);
    if (!/^udp:/i.test(address) || attempt.connect_us) facts.push(["连接", reused ? "复用连接" : upstreamMS(attempt.connect_us)]);
    if (/^(https|tls):/i.test(address)) {
      facts.push(["TLS 握手",reused ? "复用连接" : upstreamMS(attempt.tls_us)],
        ["TLS 证书到期时间",nodeTime(attempt.tls_expires_at)]);
    }
    if (/^https:/i.test(address)) facts.push(["HTTP 协议", attempt.http_protocol]);
    facts.push(["DNS 耗时", upstreamMS(attempt.dns_us)], ["响应码", attempt.rcode]);
    body.append(name, upstreamFactList(facts));
    if (reason) body.append(el("p",reason,"us-error"));
  }
  return body;
}

// 只向指定后端提交已保存的组或地址，每次点击发起一次，关闭弹窗即取消。
async function routingOpenTest(group, tier, address, preferred) {
  if (!editable()) throw Error("仅管理员可发起上游测试");
  const members = routingMembers();
  if (!members.length) throw Error("当前管理对象无可用后端");
  const boot = tier === "bootstrap", hosts = boot ? upstreamBootstrapHosts() : [];
  if (boot && !hosts.length) throw Error("当前没有启用中的 DoH 或 DoT 上游域名可供引导测试");
  if ($("#routing-test")) return;
  const controller = new AbortController();
  const dialog = el("dialog");
  dialog.id = "routing-test";
  dialog.setAttribute("aria-labelledby", "routing-test-title");
  const heading = el("div",undefined,"dialog-heading");
  const title = el("h2",tier === "group" ? "测试上游组" : boot ? "测试引导 DNS" : "测试上游");
  title.id = "routing-test-title";
  heading.append(title,dialogCloseButton(dialog));
  const destination = el("div",undefined,"us-attempt");
  destination.append(el("span",upstreamLabels[tier],"badge " + tier),
    el("strong",address || group));
  if (address && group) destination.append(el("small",group));
  const form = el("form",undefined,"us-test-form");
  form.id = "routing-test-form";
  const backend = upstreamSelect("测试后端",members.map(name => [name,name]),preferred || members[0]);
  const type = upstreamSelect("记录类型",(boot ? ["A","AAAA"] : recordTypes).map(name => [name,name]));
  const input = boot ? upstreamSelect("加密上游域名",hosts.map(host => [host,host])) : el("input");
  input.required = true;
  if (!boot) {
    input.setAttribute("aria-label","测试域名");
    input.maxLength = 254;
  }
  const submit = el("button","发送实际查询","primary");
  submit.type = "submit";
  submit.setAttribute("form",form.id);
  for (const [text,control] of [["后端节点", backend],[boot ? "加密上游域名" : "测试域名", input], ["记录类型", type]]) {
    const label = el("label",text);
    label.append(control);
    form.append(label);
  }
  const output = el("div");
  output.setAttribute("aria-live","polite");
  const footer = el("div",undefined,"dialog-actions");
  footer.append(button("取消",()=>dialog.close()),submit);
  dialog.append(heading,destination,el("p","从所选后端按其正在使用的配置发出实际 DNS 查询。测试不计入业务统计，不改变正常轮询顺序。","help us-caption"),form,output,footer);
  document.body.append(dialog);
  const parent = pageController.signal;
  const key = managementKey;
  const close = () => dialog.close();
  parent.addEventListener("abort",close,{once:true});
  dialog.addEventListener("close",() => {
    controller.abort();
    parent.removeEventListener("abort",close);
    motion.afterExit(dialog,()=>dialog.remove());
    syncMessageSurface();
  },{once:true});
  form.oninput = () => output.replaceChildren();
  form.onsubmit = async event => {
    event.preventDefault();
    if (submit.disabled) return;
    const name = input.value.trim();
    if (!name) { ui.invalid(input,"请输入测试域名"); return; }
    if (key !== managementKey || !routingMembers().includes(backend.value)) {
      notice("管理对象已变化，请重新选择测试目标");
      return;
    }
    const payload = {action:"test",group,tier,address,name,type:type.value};
    output.replaceChildren();
    for (const item of form.elements) item.disabled = true;
    submit.textContent = "测试中…";
    try {
      const result = await routingRuntime(backend.value,payload,controller.signal);
      if (!controller.signal.aborted) output.replaceChildren(upstreamTestResult(result));
    } catch (err) {
      if (!controller.signal.aborted) notice(err.message);
    } finally {
      for (const item of form.elements) item.disabled = false;
      submit.textContent = "发送实际查询";
    }
  };
  ui.drawer(dialog);motion.open(dialog);
  syncMessageSurface();
  input.focus();
}

function upstreamCacheTable(box, signal, refresh) {
  const body = el("div",undefined,"us-bootstrap-table");
  box.append(el("p","各后端独立缓存加密上游的地址。引导刷新失败时，已有地址最多可再沿用 5 分钟。","help us-caption"),body);
  const pending = new Set();
  const labels = {ok:["正常","good"],stale:["沿用过期地址","warn"],idle:["尚未使用","neutral"],error:["刷新失败","bad"]};
  function update(reports) {
    const rows = [];
    for (const report of reports) {
      for (const item of report.bootstrap || []) {
        const name = report.node;
        const id = JSON.stringify([name,item.host]);
        const [label,tone] = labels[item.status] || ["数据不足","neutral"];
        const addresses = el("div",undefined,"us-ips");
        for (const ip of item.ips || []) addresses.append(el("span",ip));
        if (!addresses.childElementCount) addresses.textContent = "—";
        const last = el("div",nodeTime(item.last_success,true));
        last.title = nodeTime(item.last_success);
        if (item.last_failure) {
          const reason = el("small",nodeTime(item.last_failure,true) + " · " + (item.reason || "刷新失败"));
          reason.title = nodeTime(item.last_failure);
          last.append(reason);
        }
        const ttl = el("div",item.expires_at ? uptime(Math.max(0,item.expires_at - report.now)) : "—");
        ttl.title = item.expires_at ? "到期时间 " + nodeTime(item.expires_at) : "";
        if (item.retry_at > report.now) ttl.append(el("small","重试 " + nodeTime(item.retry_at,true)));
        const row = [item.host,name,addresses,item.server || "—",ttl,last,el("span",label,"badge " + tone)];
        if (editable()) {
          const action = button(pending.has(id) ? "刷新中…" : "刷新缓存",async () => {
            if (signal.aborted || pending.has(id) || !routingMembers().includes(name)) return;
            pending.add(id);
            action.disabled = true;
            try {
              await routingRuntime(name, {action:"refresh", host:item.host},signal);
              if (!signal.aborted) notice(name + " 的引导缓存已刷新",true);
            } catch (err) {
              if (!signal.aborted) notice(err.message);
            } finally {
              pending.delete(id);
              if (!signal.aborted) refresh();
            }
          });
          action.disabled = pending.has(id);
          row.push(action);
        }
        rows.push(row);
      }
    }
    const labelsRow = ["加密上游域名","后端节点","当前解析地址","引导 DNS","剩余有效期","最近成功 / 失败","状态"];
    if (editable()) labelsRow.push("操作");
    updateUpstreamTable(body,labelsRow,rows,reports.length ? "没有使用域名的加密上游" : "暂无可用数据",
      rows.map(r => [r[0],r[1]]));
  }
  return update;
}

function upstreamGroupTable(box, data, test) {
  const headers = ["组名称","首选","备用","转发请求","重试","备用启用","备用挽回","最终失败","最终成功率","平均耗时"];
  if(editable())headers.push("操作");
  const configured=new Map((state.groups||[]).map(group=>[group.name,group]));
  const results=new Map(data.groups.map(item=>[item.group,item]));
  const names=[...new Set([...configured.keys(),...results.keys()])];
  const attempts=new Map();
  for(const item of data.rows){
    if(!item.group||item.tier==="bootstrap")continue;
    const values=attempts.get(item.group)||{primary:0,fallback:0};
    values[item.tier]+=item.requests;
    attempts.set(item.group,values);
  }
  const rows=names.map(name=>{
    const g=results.get(name),config=configured.get(name);
    const group=config?button(name,()=>routingTab("groups",{diagnosis:{groupID:config.id,label:name}}),"plain rc-link"):name;
    const tier=(key,label)=>{
      const cell=el("div",undefined,"us-tier"),items=config?.[key]||[];
      const count=items.filter(a=>!config["disabled_"+key]?.includes(a)).length;
      const actual=attempts.get(name)?.[label];
      const noData=actual==null||!Number.isFinite(actual);
      const desc=!config?"缺少配置":config.disabled?"停用":items.length?"启用 "+count+" / "+items.length:"未配置";
      const text=noData?(config&&!items.length?"—":"暂无统计"):actual?upstreamNumber(actual)+" 次尝试":
        !count||config?.disabled?"0 次尝试":label==="fallback"?"待命":"暂无流量";
      cell.append(el("strong",text),el("small",desc));
      return cell;
    };
    const row=[group,tier("servers","primary"),tier("fallback_servers","fallback"),
      ...["requests","retries","fallback_uses","recovered","failures"].map(k=>upstreamNumber(g?.[k])),
      upstreamPercent(g),upstreamMS(g?.duration_us/g?.requests)];
    if(editable())row.push(config&&!config.disabled?button("测试上游组",()=>test({group:name,tier:"group",address:""})):"—");
    return row;
  });
  updateUpstreamTable(box,headers,rows,"未取得可用的组统计",names);
}
function upstreamPressureTable(box, reports) {
  const rows = [];
  for (const {node, pressure:p} of reports) {
    const meter = el("div",undefined,"us-usage");
    if (p?.limit > 0) {
      const progress = el("progress");
      progress.max = p.limit;
      progress.value = p.inflight;
      progress.setAttribute("aria-label",node+" 上游并发使用率");
      meter.append(progress,el("span",(100*p.inflight/p.limit).toFixed(2) + "%"));
    }
    rows.push([node,upstreamNumber(p?.inflight),upstreamNumber(p?.limit),meter.hasChildNodes() ? meter : "—",
      upstreamNumber(p?.peak),upstreamNumber(p?.rejected),upstreamNumber(p?.merged)]);
  }
  updateUpstreamTable(box,["后端节点","当前并发","并发上限","使用率","峰值并发","并发限制拒绝","合并请求"],
    rows,"暂无可用数据",rows.map(r => r[0]));
}

// 全部后端仅指当前管理对象内的成员。切换对象后销毁原来的定时器、请求、窗口和节点选择。
function routingStatus(tab, container, signal, focus) {
  const management = managementKey;
  const active = () => !signal.aborted && managementKey === management && page === "routing" && container.isConnected;
  const members = routingMembers();
  const isStats = tab === "status";
  const root = el("div",undefined,"us-runtime");
  const controls = el("div",undefined,"us-controls");
  const warning = el("p","","upstream-warning us-caption");
  const feedback = el("div",undefined,"us-feedback");
  const retry = button("重新读取",()=>reloadStats(),"plain");
  warning.setAttribute("role","status");
  retry.hidden=true;
  feedback.append(warning,retry);
  const statsNote = el("small");
  const storage = "hmengine-dns.upstreams.minutes";
  let minutes = 1440;
  try {
    const saved = Number(desk.prefs.getItem(storage));
    if (overviewRanges.includes(saved*60000)) minutes = saved;
  } catch {}
  // 总览跳转只继承当前显示的时间范围，切换统计后端不改写时段偏好。
  if (isStats && overviewRanges.includes(focus?.window_ms)) minutes=focus.window_ms/60000;
  const selector = upstreamSelect("统计后端",[["","全部后端"],...members.map(name => [name,name])]);
  const remembered=desk.scopedList("upstream-status-"+tab,()=>({}));
  const preferred=focus?focus.node:remembered.node;
  if(members.includes(preferred))selector.value=preferred;
  const context=()=>JSON.stringify([state.revision,members,selector.value,minutes]);
  const period = upstreamSelect("统计时间",overviewRanges.map(ms => [ms/60000,overviewRangeLabel(ms)]),minutes);
  controls.append(statsNote,selector);
  if (isStats) controls.append(period);
  const cards = el("div",undefined,"cards");
  const box = panel(isStats ? "上游运行状态" : "加密上游域名解析状态", isStats ? [] : [controls]);
  const groups = panel("上游组配置与实际使用"), pressure = panel("上游并发压力");
  const groupRows = el("div"), pressureRows = el("div");
  groups.classList.add("us-groups");
  groups.append(el("p","首选和备用分别列出所选时段的尝试次数及当前配置的启用数。一次转发可能尝试多台服务器。点击组名查看配置。","help us-caption"),groupRows);
  const poolRows=el("div",undefined,"engine-pools");pressure.append(pressureRows,poolRows);
  root.append(...(isStats ? [controls,feedback,cards,box,groups,pressure] : [box]));
  container.append(root);
  let timer, version = 0, pending, list, cache, data, health, displayed;
  const details = upstreamDetails(signal, members, query);
  const test = row => routingOpenTest(row.group,row.tier,row.address,selector.value);
  if (isStats) {
    box.classList.add("us-endpoints");
    list = upstreamEndpointList(box,focus,key => details.open(data.rows.find(r => r.id === key),selector.value,minutes),test);
  } else {
    box.append(feedback);
    cache = upstreamCacheTable(box,signal,refreshStats);
  }
  const loading = el("div",undefined,"skeleton-surface us-skeleton");
  box.append(loading);
  root.classList.add("us-pending");
  function freeze(value) {
    const sections=isStats?[box,groups,pressure]:[$(".us-bootstrap-table",box)];
    for(const part of sections)part.inert=value;
  }
  function status(text,failed=false) {
    warning.textContent=text;
    warning.title=text;
    retry.hidden=!failed;
    feedback.classList.toggle("caution",failed);
  }
  function rangeLabel(){
    return (selector.value||"全部后端")+(isStats?" · "+overviewRangeLabel(minutes*60000):"");
  }
  function previous(){
    return displayed?" · 保留 "+displayed.at+" 的统计（"+displayed.label+"）":"";
  }

  async function query(names,payload,cancel) {
    const reports = new Array(names.length), messages = [];
    let cursor = 0;
    async function worker() {
      while (cursor < names.length && !cancel.aborted && active()) {
        const i = cursor++, node = names[i];
        try {
          const raw = await routingRuntime(node,payload,cancel);
          if (!Array.isArray(raw.rows) || !Array.isArray(raw.bounds_ms) || raw.minutes !== payload.minutes)
            throw Error("统计数据或时间范围不可用");
          reports[i] = {...raw,node};
        } catch (err) {
          if (!cancel.aborted) messages.push(node + " · " + err.message);
        }
      }
    }
    await Promise.all(Array.from({length: Math.min(6,names.length)},worker));
    return {reports:reports.filter(Boolean),messages,health};
  }
  function apply(reports, names, messages, cached=false) {
    loading.remove();
    root.classList.remove("us-pending");root.removeAttribute("aria-busy");
    if(!reports.length&&displayed){
      freeze(displayed.key!==context());
      status(rangeLabel()+"读取失败"+previous()+" · "+(messages.join("　")||"没有可用的后端"),true);
      details.refresh();
      return;
    }
    freeze(false);
    const detail = [];
    const times = [];
    if (!members.length) messages.push("管理对象无可用后端");
    if (isStats && !health) messages.push("未取得告警状态");
    for (const report of reports) {
      const since = Math.max(0,...(report.groups || []).map(g => g.since || 0),...report.rows.map(r => r.since || 0));
      const seconds = since ? Math.min(minutes * 60, Math.max(0,report.now - since)) : 0;
      if (since) times.push(seconds);
      detail.push([report.node,"配置版本 " + report.revision,since ? "最短覆盖 " + uptime(seconds) : ""].filter(Boolean).join(" · "));
    }
    const differences=reports.filter(r=>r.revision!==state.revision).map(r=>r.node+" 版本 "+r.revision);
    if(differences.length)messages.push("页面配置版本 "+(state.revision??"未知")+"，"+differences.join("、")+"。运行统计来自各后端，请核对同步状态。");
    const minimum = times.length && Math.min(...times);
    const coverage = isStats && times.length && minimum < minutes*60 - 60 ? "最短覆盖 " + uptime(minimum) : "";
    statsNote.textContent = [names.length > 1 ? "已采集 " + reports.length + " / " + names.length + " 个后端" : "", coverage].filter(Boolean).join(" · ");
    statsNote.title = detail.join("\n");
    if(reports.length)displayed={label:rangeLabel(),key:context(),at:beijingClock.format(cached?remembered.last.stamp:Date.now())};
    status(messages.join("　")||(isStats?rangeLabel()+" · "+(cached?"保留上次统计，正在更新":"约每 10 秒更新"):""),!!messages.length);
    if (reports.length&&!cached) markUpdated();
    if (!isStats) { cache(reports); return; }
    data = mergeUpstreams(reports,names,health);
    upstreamSummaryCards(cards,data,!!data.groups.length);
    list.update(data.rows);
    upstreamGroupTable(groupRows,data,test);
    upstreamPressureTable(pressureRows,reports);engineUI.pools(poolRows,reports);
    details.refresh();
  }
  function readingStats(){
    const selection=getSelection();
    return !selection?.isCollapsed&&root.contains(selection?.anchorNode);
  }
  async function refreshStats(force=false) {
    if (!active() || document.hidden) return;
    if(!force&&readingStats()){
      clearTimeout(timer);timer=setTimeout(refreshStats,10000);return;
    }
    const token = ++version;
    clearTimeout(timer);
    pending?.abort();
    pending = new AbortController();
    const cancel = pending.signal;
    const names = selector.value ? [selector.value] : members;
    try {
      const [result, summary] = await Promise.all([
        query(names,{action:"stats",minutes,detail:false},cancel),
        isStats ? api("/api/summary",{signal:cancel}).catch(() => null) : null,
      ]);
      if (token !== version || !active() || cancel.aborted || !force&&readingStats()) return;
      health = summary;
      if(isStats){
        remembered.last=result.reports.length?{key:context(),stamp:Date.now(),reports:result.reports,names,messages:[...result.messages],summary}:null;
      }
      apply(result.reports,names,result.messages);
    } catch (err) {
      if (token===version&&active()&&!cancel.aborted){
        loading.remove();
        root.classList.remove("us-pending");root.removeAttribute("aria-busy");
        freeze(!!displayed&&displayed.key!==context());
        status(rangeLabel()+"读取失败"+previous()+" · "+err.message,true);
      }
    } finally {
      if (token === version && active() && !document.hidden) timer = setTimeout(refreshStats,10000);
    }
  }
  period.onchange = () => {
    minutes = Number(period.value);
    try { desk.prefs.setItem(storage,minutes); } catch {}
    reloadStats();
  };
  selector.onchange=reloadStats;
  function reloadStats(){
    remembered.node=selector.value;
    root.setAttribute("aria-busy","true");
    freeze(true);
    status("正在读取"+rangeLabel()+previous());
    refreshStats(true);
  }
  signal.addEventListener("abort",() => {
    clearTimeout(timer);
    pending?.abort();
    list?.dispose();
  },{once:true});
  document.addEventListener("visibilitychange",() => {
    if (document.hidden) {
      clearTimeout(timer);
      pending?.abort();
    } else refreshStats(box.inert);
  },{signal});
  remembered.node=selector.value;
  // 同一管理对象和业务版本的短时采样只用于刷新过渡，避免用空表挤掉阅读位置。
  const last=remembered.last;
  if(isStats&&last?.key===context()&&Date.now()-last.stamp<30000){
    health=last.summary;
    apply(last.reports,last.names,[...last.messages],true);
  }
  refreshStats(true);
}
