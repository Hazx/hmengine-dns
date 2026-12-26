"use strict";

function bootstrapSection() {
  const available = Array.isArray(state.bootstrap_dns);
  const edit = button("修改列表", () => DNSForms.dialog("引导 DNS", "bootstrap_dns"));
  const box = panel("引导 DNS", available && businessEditable() ? [edit] : []);
  box.classList.add("bootstrap-panel");
  box.append(el("p", "专用于解析 DoH、DoT 上游服务器自身的域名，避免依赖系统 DNS 产生循环解析。普通域名查询不使用此配置。", "help"));
  if (available) {
    const list = el("div", undefined, "bootstrap-list");
    for (const address of state.bootstrap_dns) list.append(el("code", address));
    box.append(list);
  } else box.append(el("p", "当前后端未提供引导 DNS 配置。", "help"));
  $("#content").append(box);
}

// 合并原始计数和直方图，避免用节点平均值或 P95 的平均数代替全体分布。
function mergeUpstreams(reports) {
  const rows = new Map();
  let fallback = 0;
  for (const report of reports) {
    for (const sample of report.rows) {
      const {group, tier, address} = sample;
      const id = JSON.stringify([group, tier, address]);
      if (!rows.has(id)) rows.set(id, {
        group, tier, address, requests: 0, failures: 0, timeouts: 0, duration_us: 0,
        last_failure: 0, buckets: new Map(),
      });
      const row = rows.get(id);
      for (const key of ["requests", "failures", "timeouts", "duration_us"]) row[key] += sample[key];
      fallback += sample.fallback_uses;
      row.last_failure = Math.max(row.last_failure, sample.last_failure);
      sample.buckets.forEach((count, i) => {
        const upper = report.bounds_ms[i] ?? Infinity;
        row.buckets.set(upper, (row.buckets.get(upper) || 0) + count);
      });
    }
  }
  for (const row of rows.values()) {
    let sum = 0, last = 0;
    row.p95 = "—";
    if (!row.requests) continue;
    for (const [upper, count] of [...row.buckets].sort(([a], [b]) => a - b)) {
      sum += count;
      if (sum >= row.requests * .95) {
        row.p95 = (Number.isFinite(upper) ? "≤ " + upper : "> " + last) + " ms";
        break;
      }
      last = upper;
    }
  }
  const order = {primary: 0, fallback: 1, bootstrap: 2};
  return {fallback, rows: [...rows.values()].sort((a, b) => order[a.tier] - order[b.tier])};
}

let upstreamNode = "";
function upstreamStatsPanel(signal) {
  const selector = el("select");
  selector.setAttribute("aria-label", "统计后端");
  selector.append(new Option("全部后端", ""));
  for (const {name} of nodes.backends) selector.append(new Option(name, name));
  selector.value = nodes.backends.some(n => n.name === upstreamNode) ? upstreamNode : "";
  const note = el("span", "", "upstream-note");
  const box = panel("上游运行状态", [note, selector]);
  box.classList.add("upstream-panel");
  const body = el("div");
  box.append(body);
  $("#content").append(box);
  let serial = 0, timer;
  signal.addEventListener("abort", () => clearTimeout(timer), {once: true});

  async function refreshStats() {
    clearTimeout(timer);
    if (signal.aborted || !box.isConnected) return;
    const token = ++serial;
    const members = nodes.backends.filter(n => !selector.value || n.name === selector.value);
    const reports = new Array(members.length);
    let cursor = 0;
    async function worker() {
      while (cursor < members.length && token === serial && !signal.aborted) {
        const i = cursor++;
        try {
          const report = await nodeAPI("/api/upstream-stats", {signal}, members[i].name);
          if (Array.isArray(report?.rows) && Array.isArray(report.bounds_ms)) reports[i] = report;
        } catch { /* 单个后端不可用时保留其他后端的结果。 */ }
      }
    }
    if (!document.hidden) {
      await Promise.all(Array.from({length: Math.min(6, members.length)}, worker));
      if (signal.aborted || token !== serial || !box.isConnected) return;
      const available = reports.filter(Boolean);
      const {rows, fallback} = mergeUpstreams(available);
      const missing = members.filter((_, i) => !reports[i]).map(n => n.name);
      note.textContent = "最近24小时 · 备用启用 " + (available.length ? fallback.toLocaleString() + " 次" : "—");
      const parts = [];
      if (missing.length) parts.push(el("p", "未取得统计数据的后端：" + missing.join("、"), "help upstream-warning"));
      if (available.length) {
        const labels = {primary: "首选", fallback: "备用", bootstrap: "引导"};
        const columns = ["上游服务器", "类型", "请求次数", "成功率", "平均延迟", "P95 延迟", "超时次数", "失败次数", "最近失败时间"];
        const tableView = table(columns, rows.map(r => {
          const endpoint = el("div", r.address, "upstream-address");
          if (r.group) endpoint.append(el("small", r.group));
          return [
            endpoint, el("span", labels[r.tier], "badge " + r.tier),
            r.requests.toLocaleString(),
            r.requests ? ((r.requests - r.failures) * 100 / r.requests).toFixed(2) + "%" : "—",
            r.requests ? trendRate.format(r.duration_us / r.requests / 1000) + " ms" : "—",
            r.p95, r.timeouts.toLocaleString(), r.failures.toLocaleString(), nodeTime(r.last_failure),
          ];
        }));
        for (const row of tableView.querySelectorAll("tbody tr")) {
          [...row.cells].forEach((cell, i) => cell.dataset.label = columns[i]);
        }
        parts.push(tableView);
      }
      body.replaceChildren(...parts);
    }
    timer = setTimeout(refreshStats, 10000);
  }

  selector.onchange = () => {
    upstreamNode = selector.value;
    note.textContent = "";
    body.replaceChildren();
    refreshStats();
  };
  refreshStats();
}
