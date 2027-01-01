// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

"use strict";

// 关系明细和导入计划均来自只读快照。筛选和翻页只改变可见行，不改提交内容。
function insightList(host, key, rows, headings, render, options = {}) {
  const prefix = "hmengine-dns.insights." + key + ".";
  const list = {key, prefix, page: 1, size: readRecordPageSize(prefix)};
  const toolbar = el("div", undefined, "insight-toolbar");
  const total = el("span", "", "insight-total");
  const view = el("div", undefined, "insight-rows");
  const pager = recordPager(draw, list,view,"记录明细");
  let filtered = rows, query = "", kind = "";
  const choices = [];
  function draw() {
    const start = (list.page - 1) * list.size;
    listMotion.replace(view,table(headings,filtered.slice(start,start+list.size).map(render)),{...list,search:query,filters:kind});
    view.scrollTop = 0;
    total.textContent = "显示 " + filtered.length.toLocaleString() + " 条";
    pager.update(Math.max(1, Math.ceil(filtered.length / list.size)));
    pager.element.hidden = filtered.length <= 25;
  }
  function filter() {
    filtered = rows.filter(row => (!kind || row.kind === kind) && (!query || options.text(row).toLowerCase().includes(query)));
    list.page = 1;
    draw();
  }
  if (options.labels) {
    const counts = new Map([["", rows.length]]);
    for (const {kind} of rows) counts.set(kind, (counts.get(kind) || 0) + 1);
    for (const [id, label] of Object.entries(options.labels)) {
      const b = button(label + " " + (counts.get(id) || 0).toLocaleString(), () => {
        kind = id;
        choices.forEach(other => other.setAttribute("aria-pressed", String(other === b)));
        filter();
      });
      b.disabled = !counts.get(id);
      b.setAttribute("aria-pressed", String(id === ""));
      choices.push(b);
    }
    const group = el("div", undefined, "insight-kinds");
    group.append(...choices);
    host.append(group);
  }
  if (options.placeholder) {
    const input = searchBox(options.placeholder, "", value => {
      query = value.trim().toLowerCase();
      filter();
    });
    toolbar.append(input, total);
    host.append(toolbar);
  }
  host.append(view, pager.element);
  draw();
}

function showRecordRelations(body, relations) {
  const {current, chain = [], references = [], same_name: siblings = []} = relations;
  const panel = el("div", undefined, "record-relations");
  const facts = [
    ["解析视图", current.view || "默认"],
    ["记录状态", current.state],
    ["强制解析", relations.force ? "开启" : "关闭"],
    ["权威区域", relations.zone ? zonePage.link(relations.zone,()=>{
      ui.closeDrawers();zonePage.open({name:relations.zone,view:current.view||""});
    }) : "未配置"],
    ["常用记录", relations.common || "未关联", true],
  ];
  if (relations.wildcard) facts.push(["通配关系", relations.wildcard, true]);
  if (relations.rule) facts.push(["命中规则", relations.rule, true]);
  panel.append(detailFacts(facts));
  const panes = el("div", undefined, "record-tabs insight-kinds");
  const details = el("div", undefined, "insight-list");
  const scope = row => row.view || "默认";
  const search = {
    placeholder: "搜索域名、类型、记录值或视图",
    text: r => [r.name, r.type, r.value, scope(r)].join(" "),
  };
  function section(label, draw) {
    const b = button(label, () => {
      for (const tab of panes.children) tab.setAttribute("aria-pressed", String(tab === b));
      details.replaceChildren();
      draw();
    });
    b.setAttribute("aria-pressed", String(!panes.children.length));
    panes.append(b);
  }
  function path() {
    const summary = el("p", relations.result, "insight-result");
    if (relations.rule || relations.result.includes("屏蔽规则")) summary.classList.add("caution");
    details.append(summary);
    const rows = [current, ...(chain || [])];
    insightList(details, "resolution", rows, ["层级", "域名", "视图", "类型", "记录值"], r => [
      r.depth ? "↳ " + r.depth : "起点", r.name, scope(r), badge(r.type), r.value,
    ]);
    details.append(el("p", "按当前视图的本地快照展示。CNAME 按地址查询方向追踪，其他目标主机单独分析，不发起上游请求。", "help"));
  }
  section("本地解析链", path);
  section("引用此名称 " + (references?.length || 0), () => {
    insightList(details, "dependencies", references || [], ["关系", "域名", "视图", "类型", "记录值"], r => [
      r.depth === 1 ? "直接" : "间接 " + r.depth, r.name, scope(r), badge(r.type), r.value,
    ], search);
  });
  section("其他同名记录 " + (siblings?.length || 0), () => {
    insightList(details, "siblings", siblings || [], ["状态", "域名", "视图", "类型", "记录值"], r => [
      r.state, r.name, scope(r), badge(r.type), r.value,
    ], search);
  });
  panel.prepend(el("h3", current.name + " · " + current.type));
  panel.append(panes, details);
  body.replaceChildren(panel);
  body.scrollTop = 0;
  path();
}

function showRecordImportDiff(dialog, preview) {
  const host = el("div", undefined, "record-import-diff insight-list");
  const labels = {"": "全部", added: "新增", updated: "覆盖", conflict: "停用冲突", ttl: "TTL 联动", unchanged: "无变化"};
  const fields = new Map(domainFields);
  function text(key, value) {
    if (value == null) return "—";
    if (value === "") return "（空）";
    return domainText({[key]: value}, key);
  }
  function render(row) {
    const changed = Object.entries(row.changes || {});
    const operation = el("span", labels[row.kind], "badge " +
      ({conflict:"bad", added:"good", updated:"warn", unchanged:"neutral"}[row.kind] || ""));
    const value = row.kind === "conflict" ? "停用，保留原值" : row.value;
    let info = operation;
    if (changed.length) {
      info = el("details");
      const summary = el("summary");
      summary.append(operation, el("span", changed.map(([k]) => fields.get(k) || k).join("、")));
      info.append(summary);
      for (const [key,[oldValue,newValue]] of changed) {
        const line = el("div", undefined, "import-field-change");
        line.append(el("strong", fields.get(key) || key), el("span", text(key,oldValue)),
          el("span", "→"), el("span", text(key,newValue)));
        info.append(line);
      }
    }
    return [row.name, row.view || "默认", badge(row.type), row.kind === "added" ? "—" : row.value, value, info];
  }
  insightList(host, "import", preview.import_diff, ["域名", "视图", "类型", "原记录值", "新记录值", "操作与变更字段"], render, {
    labels,
    placeholder: "搜索域名、视图、类型、记录值或变更",
    text: r => [r.name, r.view || "默认", r.type, r.value, labels[r.kind],
      ...Object.entries(r.changes || {}).flatMap(([k, [a, b]]) => [fields.get(k), text(k, a), text(k, b)])].join(" "),
  });
  if (preview.changed) host.append(el("p", "筛选只影响预览列表，确认后将应用整份导入计划。", "help"));
  dialog.append(host);
}
