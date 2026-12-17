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
  history = { history: {}, events: [] },
  current = "",
  timer,
  editing;
const pages = [
  ["overview", "◫", "运行总览"],
  ["records", "≡", "域名与记录"],
  ["zones", "◇", "解析区域"],
  ["routing", "⇄", "上游与转发"],
  ["views", "◉", "解析视图"],
  ["policies", "⊘", "访问策略"],
  ["nodes", "▦", "节点管理"],
  ["diagnose", "⌕", "解析诊断"],
  ["audit", "↺", "操作审计"],
  ["backup", "↓", "备份与恢复"],
];
async function api(path, options = {}) {
  const r = await fetch(path, {
    ...options,
    headers: { "Content-Type": "application/json", ...options.headers },
  });
  if (r.status === 401 && path != "/api/login") {
    showLogin();
    throw Error("请重新登录");
  }
  const text = await r.text();
  let value;
  try {
    value = JSON.parse(text);
  } catch {
    value = { error: text };
  }
  if (!r.ok) throw Error(value.error || `请求失败 ${r.status}`);
  return value;
}
function notice(text, error = false) {
  const box = $("#notice");
  box.hidden = false;
  box.className = error ? "error" : "";
  box.textContent = text;
}
function nodeAPI(path, options = {}, node = current) {
  return api("/api/node?" + new URLSearchParams({ node, path }), options);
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
      .catch((e) => notice(e.message, true));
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
  head.forEach((h) => tr.append(el("th", h)));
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
function showLogin() {
  $("#login").hidden = false;
  $("#app").hidden = true;
  clearInterval(timer);
}
async function boot() {
  const brand = await api("/api/brand");
  document.title = brand.title;
  const remark = brand.remark || "";
  const hasRemark = !!remark.trim();
  const loginRemark = $("#login-remark");
  loginRemark.textContent = remark;
  loginRemark.hidden = !hasRemark;
  $("#sidebar-subtitle").textContent = hasRemark ? remark : "网络基础设施";
  $("#login-version").textContent = `版本 ${brand.version}`;
  $("#platform-version").textContent = `控制器 ${brand.version}`;
  try {
    user = await api("/api/me");
    await start();
  } catch {
    showLogin();
  }
}
async function start() {
  nodes = await api("/api/nodes");
  current = nodes.backends.some((n) => n.name === current)
    ? current
    : nodes.backends[0].name;
  $("#backend").replaceChildren(
    ...nodes.backends.map((n) => {
      const o = el("option", n.name);
      o.value = n.name;
      return o;
    }),
  );
  $("#backend").value = current;
  $("#identity").textContent = `${user.name} · ${user.role}`;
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
      history = await api("/api/history");
      if (page === "overview") render();
    } catch (e) {
      notice(e.message, true);
    }
  }, 10000);
}
async function refresh() {
  state = await nodeAPI("/api/state");
  history = await api("/api/history");
  $("#updated").textContent = "更新于 " + new Date().toLocaleTimeString();
  render();
}
function navigate(id) {
  page = id;
  render();
}
function render() {
  const item = pages.find((p) => p[0] === page);
  $("#page-title").textContent = item[2];
  document
    .querySelectorAll("#nav button")
    .forEach((n) => n.classList.toggle("active", n.dataset.page === page));
  $("#content").replaceChildren();
  switch (page) {
    case "overview":
      overview();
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
    case "audit":
      audit();
      break;
    case "backup":
      backup();
      break;
  }
}
function overview() {
  const latest = Object.entries(history.history).map(([name, list]) => ({
      name,
      ...list.at(-1),
    })),
    healthy = latest.filter((x) => !x.error),
    sum = (k) => healthy.reduce((a, x) => a + (Number(x.metrics?.[k]) || 0), 0);
  const cards = el("div", undefined, "cards");
  [
    ["纳管节点", nodes.backends.length + nodes.gateways.length, "网关与后端"],
    [
      "请求速率",
      healthy.reduce((a, x) => a + (x.qps || 0), 0).toFixed(1),
      "各节点处理速率之和 · 次/秒",
    ],
    ["缓存命中", sum("cache_hits").toLocaleString(), "网关进程累计"],
    ["过期缓存响应", sum("stale").toLocaleString(), "网关进程累计"],
  ].forEach(([name, value, sub]) => {
    const c = el("div", undefined, "card");
    c.append(el("p", name), el("strong", value), el("small", sub));
    cards.append(c);
  });
  $("#content").append(cards);
  const p = panel("请求速率趋势");
  const canvas = el("canvas", undefined, "chart");
  p.append(canvas);
  $("#content").append(p);
  requestAnimationFrame(() => chart(canvas));
  const status = panel("节点状态");
  status.append(
    table(
      ["节点", "采集状态", "master", "配置版本", "P95 延迟", "错误率"],
      latest.map((x) => [
        x.name,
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
      (history.events || [])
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
function chart(canvas) {
  const rect = canvas.getBoundingClientRect(),
    dpr = window.devicePixelRatio || 1;
  canvas.width = Math.max(1, rect.width * dpr);
  canvas.height = rect.height * dpr;
  const ctx = canvas.getContext("2d");
  ctx.scale(dpr, dpr);
  const w = rect.width,
    h = rect.height;
  const list = history.history[current] || [];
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
    const x = 40 + ((w - 50) * i) / Math.max(1, list.length - 1),
      y = 12 + (h - 40) * (1 - s.qps / max);
    if (connected) ctx.lineTo(x, y);
    else ctx.moveTo(x, y);
    connected = true;
  });
  ctx.stroke();
  ctx.fillStyle = "#98a1b4";
  ctx.fillText(
    current +
      " · " +
      (list.length ? new Date(list[0].time).toLocaleTimeString() : "等待采集"),
    40,
    h - 5,
  );
}
function records() {
  const input = el("input");
  input.placeholder = "搜索域名、记录值、备注或归属";
  const p = panel("域名记录", [
    input,
    ...(editable()
      ? [
          button("添加记录", () => recordEditor(), "primary"),
          button("备注分类", () => jsonDialog("备注分类", "tag_types")),
        ]
      : []),
  ]);
  const rows = el("div");
  p.append(rows);
  const draw = () => {
    const search = input.value.toLowerCase();
    rows.replaceChildren(
      table(
        [
          "域名",
          "视图",
          "类型",
          "记录值",
          "TTL",
          "备注 / 分类",
          "状态",
          "操作",
        ],
        (state.records || [])
          .filter((r) => {
            const d = (state.domains || []).find((d) => d.name === r.name);
            return JSON.stringify([r, d]).toLowerCase().includes(search);
          })
          .map((r) => {
            const d = (state.domains || []).find((d) => d.name === r.name),
              a = el("div");
            if (editable()) {
              a.append(
                button("编辑", () => recordEditor(r)),
                button(r.disabled ? "启用" : "停用", async () => {
                  const next = structuredClone(state);
                  next.records.find((x) => x.id === r.id).disabled =
                    !r.disabled;
                  await save(next);
                }),
                button(
                  "删除",
                  async () => {
                    if (!confirm("删除记录 " + r.name + "？")) return;
                    const next = structuredClone(state);
                    next.records = next.records.filter((x) => x.id !== r.id);
                    await save(next);
                  },
                  "danger",
                ),
              );
            }
            const notes = [
              d?.remark,
              ...Object.entries(d?.tags || {}).map(([k, v]) => k + "：" + v),
            ]
              .filter(Boolean)
              .join(" · ");
            return [
              r.name,
              r.view || "默认",
              badge(r.type),
              r.value,
              r.ttl,
              notes || "—",
              badge(
                r.disabled
                  ? "已停用"
                  : r.expires_at && r.expires_at < Date.now() / 1000
                    ? "已到期"
                    : "启用",
                !r.disabled,
              ),
              a,
            ];
          }),
      ),
    );
  };
  DNSForms.recordsTools(p.querySelector(".actions"));
  input.oninput = draw;
  draw();
  $("#content").append(p);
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
function recordEditor(record) {
  editing = record;
  const r = record || { name: "", type: "A", value: "", ttl: 300, view: "" };
  const d = (state.domains || []).find((d) => d.name === r.name) || {};
  const grid = el("div", undefined, "form-grid");
  grid.append(
    field("域名", "name", r.name),
    field("记录类型", "type", r.type),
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
    field("备注", "remark", d.remark || "", "textarea", true),
    field(
      "分类信息 / 每行“分类=内容”",
      "tags",
      Object.entries(d.tags || {})
        .map(([k, v]) => `${k}=${v}`)
        .join("\n"),
      "textarea",
      true,
    ),
  );
  $("#edit-title").textContent = record ? "编辑记录" : "添加记录";
  $("#edit-fields").replaceChildren(grid);
  $("#edit-form").onsubmit = async (e) => {
    e.preventDefault();
    try {
      const data = Object.fromEntries(new FormData(e.target)),
        next = structuredClone(state),
        name = data.name.toLowerCase().replace(/\.$/, "") + ".",
        tags = Object.create(null);
      next.tag_types = next.tag_types || [];
      for (const line of data.tags.split("\n").filter((x) => x.trim())) {
        const at = line.indexOf("=");
        if (at <= 0) throw Error("分类信息请使用“分类=内容”格式");
        const k = line.slice(0, at).trim();
        tags[k] = line.slice(at + 1).trim();
        if (!next.tag_types.includes(k)) next.tag_types.push(k);
      }
      const item = {
        ...r,
        id: r.id || newID(),
        name,
        type: data.type.toUpperCase(),
        value: data.value,
        ttl: Number(data.ttl),
        view: data.view,
        expires_at: data.expires
          ? Math.floor(new Date(data.expires).getTime() / 1000)
          : 0,
      };
      next.records = next.records || [];
      const i = next.records.findIndex((x) => x.id === item.id);
      if (i >= 0) next.records[i] = item;
      else next.records.push(item);
      next.domains = (next.domains || []).filter((d) => d.name !== name);
      next.domains.push({ name, remark: data.remark, tags });
      await save(next);
      $("#editor").close();
    } catch (err) {
      notice(err.message, true);
    }
  };
  $("#editor").showModal();
}
async function save(next) {
  const preview = await nodeAPI("/api/preview", {
    method: "POST",
    body: JSON.stringify(next),
  });
  if (!confirm(`本次将修改 ${preview.changes?.length || 0} 项内容。确认保存？`))
    return;
  await nodeAPI("/api/state", {
    method: "PUT",
    body: JSON.stringify({
      id: newID(),
      expected: state.revision,
      time: Math.floor(Date.now() / 1000),
      state: next,
    }),
  });
  notice("配置已提交，后端会同步更新解析数据。");
  await refresh();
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
    "支持 udp://、tcp://、tls://、https://。default 为默认上游组。",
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
async function nodePage() {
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
  const cacheSize = (bytes) =>
    bytes >= 1024 ** 3
      ? `${(bytes / 1024 ** 3).toLocaleString(undefined, { maximumFractionDigits: 3 })} GB`
      : `${(bytes / 1024 ** 2).toLocaleString(undefined, { maximumFractionDigits: 3 })} MB`;
  for (const node of [...nodes.backends, ...nodes.gateways]) {
    const sample = history.history[node.name]?.at(-1),
      actions = el("div");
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
            notice(node.name + "：" + JSON.stringify(result));
          }),
        );
    }
    if (control() && nodes.gateways.includes(node)) {
      actions.append(
        button("查看缓存", async () => {
          const cache = await nodeAPI("/api/cache", {}, node.name);
          notice(`${node.name} 缓存列表已加载`);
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
          notice(node.name + "：已清理 " + result.cleared + " 条缓存");
        }),
      );
    }
    const status = sample?.status;
    const cache = nodes.gateways.includes(node) && Number.isFinite(status?.cache_budget_bytes)
      ? `${cacheSize(status.cache_used_bytes)} / ${cacheSize(status.cache_budget_bytes)} · ${status.cache_entries.toLocaleString()} 条 · 淘汰 ${status.cache_evictions.toLocaleString()} 次`
      : "—";
    rows.push([
      node.name,
      nodes.backends.includes(node) ? "后端" : "网关",
      sample?.status?.version || "—",
      sample?.status?.master || "—",
      sample?.status?.paused ? "已暂停" : sample?.error || "正常",
      sample?.status?.dns_version || "—",
      cache,
      actions,
    ]);
  }
  p.append(table(["节点", "类型", "程序版本", "master", "状态", "数据版本", "缓存用量 / 预算", "操作"], rows));
}
function diagnose() {
  const p = panel("解析诊断"),
    f = el("form", undefined, "inline-form");
  f.append(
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
        body: JSON.stringify({ ...values, node: current }),
      });
      out.textContent = `耗时 ${result.elapsed_ms.toFixed(2)} ms · ${result.rcode}\n\n${result.response}`;
    } catch (err) {
      out.textContent = err.message;
    }
  };
  p.append(f, out);
  $("#content").append(p);
}
async function audit() {
  const p = panel("节点操作审计");
  $("#content").append(p);
  try {
    const events = await nodeAPI("/api/audit");
    p.append(
      table(
        ["时间", "操作人", "动作", "配置版本", "结果"],
        events.map((e) => [
          new Date(e.time * 1000).toLocaleString(),
          e.actor,
          e.action,
          e.revision,
          e.result,
        ]),
      ),
    );
    const detail = el("details"),
      summary = el("summary", "查看变更详情");
    detail.append(summary, el("pre", JSON.stringify(events, null, 2)));
    p.append(detail);
  } catch (err) {
    p.append(el("p", err.message, "help"));
  }
}
function backup() {
  const p = panel("配置备份与恢复");
  p.append(
    el(
      "p",
      "备份包含公共配置、域名数据与分类备注。节点专属配置分别管理。恢复前显示变更预览，并校验当前版本。",
      "help",
    ),
  );
  p.append(
    button(
      "导出备份",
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
  if (editable()) {
    const input = el("input");
    input.type = "file";
    input.accept = ".json";
    input.onchange = async () => {
      try {
        const backup = JSON.parse(await input.files[0].text());
        if (
          backup.format !== "hmengine-dns/1" ||
          !backup.state ||
          !backup.sha256
        )
          throw Error("备份格式无效");
        const checked = await nodeAPI("/api/backup/preview", {
          method: "POST",
          body: JSON.stringify(backup),
        });
        await save(checked.state);
      } catch (err) {
        notice(err.message, true);
      }
    };
    const label = el("label", "导入备份并预览");
    label.append(input);
    p.append(label);
  }
  $("#content").append(p);
}
$("#login-form").onsubmit = async (e) => {
  e.preventDefault();
  try {
    user = await api("/api/login", {
      method: "POST",
      body: JSON.stringify(Object.fromEntries(new FormData(e.target))),
    });
    e.target.reset();
    await start();
  } catch (err) {
    $("#login-error").textContent = err.message;
  }
};
$("#logout").onclick = async () => {
  await api("/api/logout", { method: "POST", body: "{}" });
  showLogin();
};
$("#reload").onclick = () => refresh().catch((e) => notice(e.message, true));
$("#backend").onchange = () => {
  current = $("#backend").value;
  refresh().catch((e) => notice(e.message, true));
};
$("#close-dialog").onclick = $("#cancel-dialog").onclick = () =>
  $("#editor").close();
boot().catch((e) => {
  $("#login-error").textContent = e.message;
});
