// Copyright (c) 2026 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

"use strict";

const libraryDisabledHint = "已停用的常用记录不能新增关联，已关联的域名记录仍然正常解析。";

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

function requestLibraryPage(signal) {
  const {search, filters, sort, page, size} = commonList;
  return libraryCall("query", {search, filter: filters, sort: sort.key, direction: sort.direction, page, size}, signal);
}

function libraryCell(column, item) {
  const key = column.key;
  if (key === "name" || key === "value") {
    if (key === "name" && !item.name?.trim()) return el("span", "—", "library-name-empty");
    const text = item[key];
    const link = button(text, () => libraryDetails(item.id), "plain library-link");
    link.title = text;
    if (key === "name") return link;
    const cell = copyable(link, item.value, "记录值");
    if (item.duplicate) {
      const label = el("span", "同值", "badge neutral library-duplicate");
      label.title = "存在类型相同、解析值相同的其他常用记录。";
      cell.append(label);
    }
    return cell;
  }
  if (key === "type") return badge(item.type);
  if (key === "references") {
    const count = button(item.references.toLocaleString(), () => libraryDetails(item.id, "links"), "common-count");
    count.classList.toggle("zero", item.references === 0);
    count.title = "查看关联域名记录";
    return count;
  }
  if (key === "status") {
    const label = el("span", item.disabled ? "已停用" : "启用", "badge " + (item.disabled ? "neutral" : "good"));
    if (item.disabled) label.title = libraryDisabledHint;
    return label;
  }
  if (key === "created_at" || key === "updated_at") return recordTime(item[key]);
  const cell = el("span", item[key] || "—");
  cell.title = item[key] || "";
  return cell;
}

function libraryActions(item) {
  if (!businessEditable()) return "";
  const cell = el("div", undefined, "record-row-actions");
  const change = action => libraryChange({action, ids: [item.id]});
  cell.append(
    button("编辑", () => editLibrary(item.id)),
    button("复制", () => editLibrary(item.id, true)),
    button(item.disabled ? "启用" : "停用", () => change(item.disabled ? "enable" : "disable")),
    button("删除", () => change("delete"), "danger"),
  );
  return cell;
}

function libraryPage() {
  const list = commonList;
  list.filters ||= {};
  const signal = pageController.signal;
  const counts = el("div", undefined, "domain-counts");
  const search = searchBox("搜索名称、记录、负责人、项目或备注", list.search, value => {
    list.search = value;
    list.page = 1;
    load(300);
  });
  $("input", search).title = "支持 name:、ip:（含 CIDR）、domain:、owner:、project: 精确查询";
  const filter = button("筛选", async () => {
    const data = await libraryQuery("options");
    if (box.isConnected && !signal.aborted) libraryFilters(data, applyFilter);
  });
  const reset = button("重置", () => {
    list.search = $("input", search).value = "";
    applyFilter({});
  }, "plain");
  const actions = [search, filter, reset];
  if (businessEditable()) actions.push(button("添加记录", () => editLibrary(), "primary"));
  const columns = button("选择列", () => chooseRecordColumns(paint, list));
  actions.push(columns);
  const batch = button("批量操作", libraryBatch);
  if (businessEditable()) actions.push(batch);
  const download = button("导出记录", async () => {
    const {common_records} = await libraryQuery("export", {ids: [...list.selected]});
    if (!signal.aborted) DNSForms.download("hmengine-dns-common_records.json", {
      format: "hmengine-dns-common-records/1", common_records,
    });
  });
  if (editable()) actions.push(download);
  if (businessEditable()) {
    const file = el("input");
    file.id = "record-import-file";
    file.type = "file";
    file.accept = ".json";
    file.hidden = true;
    file.onchange = async () => {
      const chosen = file.files[0];
      file.value = "";
      if (!chosen) return;
      const revision = state.revision;
      try {
        const data = JSON.parse(await chosen.text());
        if (!box.isConnected || signal.aborted) return;
        if ($("dialog[open]")) throw Error("请关闭当前窗口后重新导入。");
        await libraryChange({action: "import", import: data}, {revision});
      } catch (err) {
        if (!signal.aborted) notice(err instanceof SyntaxError ? "请选择有效的常用记录 JSON 文件。" : err.message);
      }
    };
    actions.push(button("导入记录", () => file.click()), file);
  }
  const box = panel("常用记录", actions);
  box.classList.add("records-panel", "domain-panel", "library-panel");
  const heading = el("div", undefined, "domain-heading");
  const toolbar = $(".toolbar", box);
  heading.append($("h2", toolbar), counts);
  toolbar.prepend(heading);
  const selection = el("div", undefined, "domain-selection");
  selection.setAttribute("aria-live", "polite");
  const rows = el("div", undefined, "record-table");
  const pager = recordPager(() => load(), list);
  box.append(selection, rows, pager.element);
  $("#content").append(box);

  let timer, pending, serial = 0, selectedMatch;
  signal.addEventListener("abort", () => {
    clearTimeout(timer);
    pending?.abort();
  }, {once: true});

  function applyFilter(next) {
    list.filters = next;
    list.page = 1;
    load();
  }

  function load(delay = 0) {
    clearTimeout(timer);
    pending?.abort();
    const ticket = ++serial;
    rows.inert = selection.hidden = true;
    batch.disabled = download.disabled = columns.disabled = pager.selectAll.disabled = true;
    reset.hidden = !(list.search || Object.keys(list.filters).length);
    timer = setTimeout(async () => {
      if (!box.isConnected || signal.aborted) return;
      pending = new AbortController();
      try {
        const next = await requestLibraryPage(pending.signal);
        if (!box.isConnected || ticket !== serial || signal.aborted) return;
        state = next;
        paint();
        markUpdated();
      } catch (err) {
        if (err.name === "AbortError" || !box.isConnected || ticket !== serial) return;
        counts.replaceChildren();
        pager.element.hidden = true;
        rows.replaceChildren(el("div", err.message, "empty"));
      }
    }, delay);
  }

  function sort(key) {
    list.sort = {key, direction: list.sort.key === key && list.sort.direction === "asc" ? "desc" : "asc"};
    try { localStorage.setItem(list.prefix + "sort", JSON.stringify(list.sort)); } catch {}
    list.page = 1;
    load();
  }

  function updateSelection() {
    const selected = list.selected;
    const checks = rows.querySelectorAll("input.record-selection");
    let checked = 0;
    for (const input of checks) {
      input.checked = selected.has(input.value);
      if (input.checked) checked++;
    }
    const all = pager.selectAll;
    all.disabled = !businessEditable() || !checks.length;
    all.checked = checked > 0 && checked === checks.length;
    all.indeterminate = checked > 0 && checked !== checks.length;
    selection.replaceChildren();
    selection.hidden = !selected.size || !businessEditable();
    if (selection.hidden) return;
    const extra = selected.size - checked;
    selection.append(el("span", "已选择 " + selected.size + " 条常用记录" + (extra ? "（含本页以外 " + extra + " 条）" : "")));
    if (all.checked && (checked < state.matched || extra) && selectedMatch !== serial) {
      const selectMatches = button("选择全部符合条件的 " + state.matched + " 条记录", async () => {
        const ticket = serial;
        selectMatches.disabled = true;
        try {
          const data = await libraryQuery("ids", {search: list.search, filter: list.filters});
          if (!selectMatches.isConnected || signal.aborted || ticket !== serial) return;
          if (data.ids.length !== state.matched) {
            load();
            throw Error("匹配结果已变化，请重新选择。");
          }
          list.selected = new Set(data.ids);
          selectedMatch = serial;
          updateSelection();
        } finally {
          selectMatches.disabled = false;
        }
      }, "plain");
      selection.append(selectMatches);
    }
    selection.append(button("取消全部选择", () => {
      selectedMatch = undefined;
      list.selected.clear();
      updateSelection();
    }, "plain"));
  }

  pager.selectAll.onchange = () => {
    for (const row of state.common_records) {
      if (pager.selectAll.checked) list.selected.add(row.id);
      else list.selected.delete(row.id);
    }
    selectedMatch = undefined;
    updateSelection();
  };

  function paint() {
    if (list.revision !== state.revision) {
      list.selected.clear();
      list.revision = state.revision;
    }
    list.page = state.page;
    const active = new Set(Object.keys(list.filters).map(key =>
      key === "minRefs" || key === "maxRefs" ? "references" : key.replace(/(From|To)$/, ""),
    )).size;
    filter.textContent = active ? "筛选 " + active : "筛选";
    reset.hidden = !(active || list.search);
    counts.title = "共关联 " + state.stats.references.toLocaleString() + " 条域名记录";
    counts.replaceChildren(button("共 " + state.total.toLocaleString() + " 条", () => reset.click(), "plain"));
    if (active || list.search) {
      counts.append(el("span", "筛选结果 " + state.matched.toLocaleString() + " 条"));
    } else {
      for (const [key, title] of [["enabled", "启用"], ["disabled", "停用"], ["unlinked", "未关联"]]) {
        counts.append(button(title + " " + state.stats[key].toLocaleString(), () => {
          applyFilter(key === "unlinked" ? {linked: false} : {status: key});
        }, "plain"));
      }
    }
    const visible = list.columns.filter(c => list.visible.has(c.key));
    const head = [el("span", "选择", "visually-hidden"), ...visible.map(c => recordSortHeader(c, sort, list.sort)), "操作"];
    const grid = table(head, state.common_records.map(item => {
      const input = el("input", undefined, "record-selection");
      input.type = "checkbox";
      input.disabled = !businessEditable();
      input.value = item.id;
      input.setAttribute("aria-label", "选择 " + (item.name || item.value) + " " + item.type);
      input.onchange = () => {
        if (input.checked) list.selected.add(item.id);
        else list.selected.delete(item.id);
        selectedMatch = undefined;
        updateSelection();
      };
      return [input, ...visible.map(c => libraryCell(c, item)), libraryActions(item)];
    }));
    const headers = grid.querySelectorAll("th");
    visible.forEach(({key}, i) => {
      const th = headers[i + 1];
      th.classList.add("record-sort-header");
      th.setAttribute("scope", "col");
      th.setAttribute("aria-sort", list.sort.key !== key ? "none" : list.sort.direction === "asc" ? "ascending" : "descending");
    });
    const left = $(".table-wrap", rows)?.scrollLeft || 0;
    rows.replaceChildren(grid);
    grid.scrollLeft = left;
    rows.inert = columns.disabled = download.disabled = pager.element.hidden = false;
    batch.disabled = !businessEditable();
    pager.update(Math.max(1, Math.ceil(state.matched / list.size)));
    updateSelection();
  }
  paint();
}

function libraryFilters(data, apply) {
  const dialog = recordModal("筛选常用记录");
  const form = el("form", undefined, "form-grid");
  const current = commonList.filters;
  const types = el("div", undefined, "record-types full");
  types.append(el("span", "记录类型"));
  for (const type of recordTypes) {
    const label = el("label");
    const box = el("input");
    box.type = "checkbox";
    box.name = "types";
    box.value = type;
    box.checked = current.types?.includes(type) || false;
    label.append(box, type);
    types.append(label);
  }
  form.append(types);
  const options = [
    ["状态", "status", [["enabled", "启用"], ["disabled", "停用"]]],
    ["关联状态", "linked", [[true, "已关联"], [false, "未关联"]]],
    ["重复值", "duplicate", [[true, "存在重复值"], [false, "无重复值"]]],
    ...[["负责人", "owner", "owners"], ["项目", "project", "projects"], ["操作员", "createdBy", "operators"]]
      .map(([title, name, key]) => [title, name, [["", "未填写"], ...(data[key] || []).map(v => [v, v])]]),
  ];
  for (const [label, key, choices] of options) {
    const entries = [["", "全部"], ...choices.map(([id, text]) => [JSON.stringify(id), text])];
    form.append(recordSelect(label, key, entries, JSON.stringify(current[key]) || ""));
  }
  const minimum = current.minRefs, maximum = current.maxRefs;
  const comparison = minimum != null && maximum != null ? (minimum === maximum ? "equal" : "between")
    : minimum != null ? "more" : maximum != null ? "less" : "";
  const condition = recordSelect("关联数量", "compare", [
    ["", "全部"], ["equal", "等于"], ["more", "大于"], ["less", "小于"], ["between", "指定范围（含边界）"],
  ], comparison);
  const range = el("div", undefined, "library-limits");
  const first = el("input"), last = el("input"), separator = el("span", "至");
  for (const input of [first, last]) {
    input.type = "number";
    input.min = 0;
    input.max = 100000;
    input.required = true;
    input.setAttribute("aria-label", input === first ? "关联数量" : "最大关联数量");
  }
  if (comparison === "more") first.value = minimum - 1;
  else if (comparison === "less") first.value = maximum + 1;
  else first.value = minimum ?? "";
  last.value = maximum ?? "";
  range.append(first, separator, last);
  const select = $("select", condition);
  select.onchange = () => {
    condition.classList.toggle("full", !select.value);
    range.hidden = first.disabled = !select.value;
    last.hidden = last.disabled = separator.hidden = select.value !== "between";
    first.min = select.value === "less" ? 1 : 0;
  };
  select.onchange();
  form.append(condition, range);
  const times = [["创建时间", "created"], ["修改时间", "updated"]];
  for (const [title, key] of times) {
    form.append(field(title + "起（北京时间）", key + "From", expiryInput(current[key+"From"]), "datetime-local"),
      field(title + "止（北京时间）", key + "To", expiryInput(current[key+"To"]), "datetime-local"));
  }
  form.append(el("p", "搜索框支持 name:名称、ip:地址或网段、domain:关联域名、owner:负责人、project:项目。", "help full"));
  const actions = el("div", undefined, "dialog-actions full");
  const submit = el("button", "应用筛选", "primary");
  submit.type = "submit";
  actions.append(button("重置筛选", () => { dialog.close(); apply({}); }), submit);
  form.append(actions);
  form.onsubmit = event => {
    event.preventDefault();
    const filters = {}, values = new FormData(form);
    const chosenTypes = values.getAll("types");
    if (chosenTypes.length) filters.types = chosenTypes;
    for (const [, key] of options) if (values.get(key)) filters[key] = JSON.parse(values.get(key));
    const count = first.valueAsNumber;
    switch (select.value) {
      case "equal": filters.minRefs = filters.maxRefs = count; break;
      case "more": filters.minRefs = count + 1; break;
      case "less": filters.maxRefs = count - 1; break;
      case "between":
        if (count > last.valueAsNumber) return notice("最小关联数量不能大于最大关联数量。");
        filters.minRefs = count;
        filters.maxRefs = last.valueAsNumber;
        break;
    }
    for (const [title, key] of times) {
      const start = values.get(key+"From"), end = values.get(key+"To");
      if (start && end && start > end) return notice(title + "的开始时间不能晚于结束时间。");
      if (start) filters[key+"From"] = expirySeconds(start);
      if (end) filters[key+"To"] = expirySeconds(end) + 59;
    }
    dialog.close();
    apply(filters);
  };
  dialog.append(form);
}

async function editLibrary(id = "", copy = false) {
  requireBusinessWrite();
  const revision = state.revision, signal = pageController.signal;
  const target = current, group = managementKey;
  const original = id ? (await libraryQuery("detail", {id})).record : null;
  if (signal.aborted || target !== current || group !== managementKey || $("dialog[open]")) return;
  if (revision !== state?.revision) throw Error("常用记录已变化，请重新选择。");
  if (id && !original) throw Error("常用记录已不存在，请刷新后重试。");
  const editingExisting = original && !copy;
  const grid = el("div", undefined, "form-grid");
  const name = field("名称 / 可选", "name", original?.name || "");
  const kind = recordSelect("记录类型", "type", recordTypes.map(type => [type, type + " 记录"]), original?.type || "A");
  const type = $("select", kind);
  const value = field("记录", "value", original?.value || "", "text", true);
  $("input", value).required = true;
  grid.append(name, kind);
  if (editingExisting && original.references) {
    type.disabled = true;
    grid.append(el("small", "已关联 " + original.references + " 条域名记录。解除全部关联后可修改类型。", "full"));
  }
  grid.append(value);
  appendRecordMetadata(grid, original || {});
  const editor = $("#editor"), form = $("#edit-form");
  const submit = $("button[type=submit]", form);
  $("#edit-title").textContent = editingExisting ? "编辑常用记录" : "添加常用记录";
  $("#edit-fields").replaceChildren(grid);
  form.onsubmit = async event => {
    event.preventDefault();
    if (submit.disabled || !grid.isConnected) return;
    const values = Object.fromEntries(new FormData(form));
    const record = {
      id: editingExisting ? id : newID(), name: values.name.trim(), type: type.value,
      value: values.value, owner: values.owner, project: values.project, remark: values.remark,
      disabled: editingExisting ? !!original.disabled : false,
    };
    submit.disabled = grid.inert = true;
    try {
      await libraryChange({action: editingExisting ? "edit" : "create", record}, {
        revision, parent: editor, direct: true,
      });
    } catch (err) {
      if (!signal.aborted) notice(err.message);
    } finally {
      grid.inert = false;
      if (grid.isConnected) submit.disabled = !businessEditable();
    }
  };
  openEditor(true);
  if (copy) $("input", name).select();
}

const libraryLabels = {
  create: "添加常用记录", edit: "修改常用记录", restore: "恢复常用记录", import: "导入常用记录",
  enable: "启用", disable: "停用", delete: "删除", owner: "修改负责人", project: "修改项目",
  merge: "合并常用记录", unlink: "解除关联", relink: "变更关联",
};

function libraryBatch() {
  requireBusinessWrite();
  const ids = [...commonList.selected], revision = state.revision;
  if (!ids.length) return notice("请先选择常用记录。");
  const dialog = $("#record-batch");
  const actions = $("#record-batch-actions");
  $("#record-batch-title").textContent = "批量操作 " + ids.length + " 条常用记录";
  const commands = ["enable", "disable", "owner", "project", "merge", "delete"].map(action => {
    const item = button(libraryLabels[action], async () => {
      dialog.close();
      if (state?.revision !== revision) throw Error("常用记录已变化，请重新选择。");
      if (action === "merge") return libraryMerge(ids);
      if (action === "owner" || action === "project") return libraryAttribute(action, ids);
      return libraryChange({action, ids}, {hold: true});
    }, action === "delete" ? "danger" : "");
    if (action === "merge") item.disabled = ids.length < 2;
    return item;
  });
  actions.replaceChildren(...commands, button("取消", () => dialog.close(), "batch-cancel"));
  dialog.oncancel = null;
  dialog.onclose = () => { if (!dialog.open) actions.replaceChildren(); };
  dialog.showModal();
  syncMessageSurface();
}

function libraryAttribute(action, ids) {
  const revision = state.revision;
  const dialog = recordModal(libraryLabels[action]);
  const input = field(action === "owner" ? "负责人" : "项目", "text", "", "textarea", true);
  const content = $("textarea", input);
  content.rows = 1;
  input.classList.add("record-metadata-field");
  const actions = el("div", undefined, "dialog-actions");
  const preview = button("预览变更", async () => {
    preview.disabled = true;
    try {
      await libraryChange({action, ids, text: content.value}, {hold: true, parent: dialog, revision});
    } finally {
      preview.disabled = false;
    }
  }, "primary");
  actions.append(button("取消", () => dialog.close()), preview);
  dialog.append(el("p", "将修改 " + ids.length + " 条常用记录，留空将清除该字段。", "help"), input, actions);
  content.focus();
}

// 大批量预览、合并候选和受影响的关联域名只渲染当前页。
function libraryTable(head, items, row) {
  const wrap = el("div", undefined, "library-preview-table");
  const body = el("div", undefined, "change-preview");
  const prefix = "hmengine-dns.library-preview.";
  const list = {key:"changes", prefix, page:1, size:readRecordPageSize(prefix)};
  const pager = recordPager(draw, list);
  function draw() {
    const offset = (list.page - 1) * list.size;
    body.replaceChildren(table(head, items.slice(offset, offset+list.size).map(row)));
    body.scrollTop = 0;
    pager.update(Math.max(1, Math.ceil(items.length/list.size)));
  }
  wrap.append(body);
  if (items.length > 25) wrap.append(pager.element);
  draw();
  return wrap;
}

async function libraryMerge(ids) {
  const signal = pageController.signal, revision = state.revision;
  const {common_records: items} = await libraryQuery("selection", {ids});
  if (signal.aborted || revision !== state.revision || $("dialog[open]")) return;
  if (items.length !== ids.length) throw Error("常用记录已变化，请刷新后重新选择。");
  let target = items.find(item => !item.disabled);
  if (!target) throw Error("至少需要一条启用的常用记录作为合并目标。");
  const dialog = recordModal("合并常用记录");
  const result = el("p", undefined, "help");
  const references = items.reduce((n, item) => n + item.references, 0);
  function showTarget() {
    result.textContent = "保留「" + (target.name || target.value) + "」，合并后共关联 " + references + " 条域名记录。";
  }
  const candidates = libraryTable(
    ["保留", "名称", "类型", "记录", "负责人", "项目", "备注", "关联数量"], items, item => {
      const radio = el("input", undefined, "library-target");
      radio.type = "radio";
      radio.name = "keep";
      radio.disabled = !!item.disabled;
      radio.checked = target.id === item.id;
      radio.setAttribute("aria-label", "保留 " + (item.name || item.value));
      radio.onchange = () => { target = item; showTarget(); };
      return [radio, item.name || item.value, item.type, item.value, item.owner || "—", item.project || "—",
        item.remark || "—", item.references];
    });
  const actions = el("div", undefined, "dialog-actions");
  actions.append(button("取消", () => dialog.close()), button("预览合并", () =>
    libraryChange({action:"merge", ids, target:target.id}, {parent:dialog, revision, hold:true}), "primary"));
  showTarget();
  dialog.append(el("p","仅可合并同类型且解析值相同的记录。请选择启用的保留项，合并后沿用其名称、负责人、项目和备注。","help"),
    candidates, result, actions);
}

function libraryImpact(parent, preview) {
  const numbers = el("dl", undefined, "library-impact");
  for (const [title, value] of [
    ["受影响域名记录", preview.affected], ["启用", preview.enabled], ["停用", preview.disabled],
    ["已到期", preview.expired], ["涉及视图", preview.views], ["涉及项目", preview.projects],
  ]) {
    const pair = el("div");
    pair.append(el("dt", title), el("dd", value.toLocaleString()));
    numbers.append(pair);
  }
  parent.append(numbers);
  const details = el("details", undefined, "library-breakdown");
  details.open = preview.rows.length <= 5;
  const states = {enabled: "启用", disabled: "停用", expired: "已到期"};
  details.append(el("summary", "查看受影响的域名记录"),
    libraryTable(["域名", "视图", "类型", "项目", "原值", "新值", "状态"], preview.rows, row => [
      row.name, row.view || "默认", row.type, row.project || "—", row.before, row.after, states[row.status],
    ]));
  parent.append(details);
}

function libraryItemPreview(parent, command, preview) {
  const items = preview.items;
  if (!items.length) return;
  if (preview.blocked) {
    const restricted = items.filter(item => item.references);
    parent.append(el("h3", "受限项 · " + restricted.length + " 条"),
      libraryTable(["名称", "类型", "记录", "项目", "关联数量"], restricted, ({before:r, references}) =>
        [r.name || r.value, r.type, r.value, r.project || "—", references]));
    return;
  }
  if (command.action === "merge") {
    parent.append(el("p", "合并后，保留项将关联 " + preview.after_references + " 条域名记录。其他选中项将被移除。", "help"),
      libraryTable(["处理", "名称", "类型", "记录", "负责人", "项目", "备注", "关联数量"], items, ({before:r, references}) =>
        [r.id === command.target ? badge("保留",true) : badge("合并"), r.name || r.value, r.type, r.value,
          r.owner || "—", r.project || "—", r.remark || "—", references]));
    return;
  }
  const newlyDisabled = items.filter(row => row.after?.disabled && !row.before?.disabled);
  if (newlyDisabled.length) {
    const count = newlyDisabled.reduce((n, row) => n + row.references, 0);
    parent.append(el("p", "本次停用的常用记录已关联 " + count + " 条域名记录。停用后仅禁止新增关联，不影响已有域名的解析。", "library-info"));
  }
  if (["edit","restore"].includes(command.action)) {
    const {before, after} = items[0];
    const fields = [["name","名称"],["type","类型"],["value","记录值"],["owner","负责人"],
      ["project","项目"],["remark","备注"],["disabled","状态"]];
    const text = (r, key) => key === "disabled" ? (r.disabled ? "停用" : "启用") : r[key] || "—";
    parent.append(el("h3", before.name || before.value),
      libraryTable(["字段", "变更前", "变更后"],
        fields.filter(([key]) => (before[key] ?? "") !== (after[key] ?? "")),
        ([key,title]) => [title, text(before,key), text(after,key)]));
    if (command.action === "restore") {
      parent.append(el("p", "恢复仅更新常用记录及当前关联的域名值，保留现有的关联关系。", "help"));
    }
    return;
  }
  const key = command.action;
  if (key === "owner" || key === "project") {
    const title = key === "owner" ? "负责人" : "项目";
    parent.append(libraryTable(["名称", "记录", "原"+title, "新"+title], items, ({before, after}) =>
      [before.name || before.value, before.value, before[key] || "—", after[key] || "（清空）"]));
    return;
  }
  if (key === "import") {
    parent.append(libraryTable(["处理", "名称", "类型", "原值", "导入值", "项目", "关联数量"], items, ({before, after, references}) =>
      [before ? "覆盖" : "新增", after.name || after.value, after.type, before?.value || "—", after.value, after.project || "—", references]));
    return;
  }
  parent.append(libraryTable(["名称", "类型", "记录", "项目", "关联数量"], items, row => {
    const r = row.before || row.after;
    return [r.name || r.value, r.type, r.value, r.project || "—", row.references];
  }));
}

function libraryDuplicates(parent, duplicates) {
  const details = el("details", undefined, "library-breakdown");
  details.open = true;
  details.append(el("summary", "查看已有记录 · " + duplicates.length + " 条同值记录"),
    libraryTable(["名称", "类型", "记录", "负责人", "项目", "备注", "关联数量"], duplicates, item =>
      [item.name || item.value, item.type, item.value, item.owner || "—", item.project || "—", item.remark || "—", item.references]));
  parent.append(details);
}

let libraryPreviewSerial = 0;

// 固定预览时选定的管理对象、版本和请求 ID，后端再次校验影响范围后才允许提交。
async function libraryChange(change, {
  parent, parents = [], revision = state.revision, hold = false, direct = false, sourceItem, targetItem,
} = {}) {
  requireBusinessWrite();
  if ($("#record-review").open) return;
  const signal = pageController.signal;
  const target = current, group = managementKey, ticket = ++libraryPreviewSerial;
  const origin = parent?.id === "editor" ? $("#edit-fields .form-grid", parent) : parent?.firstElementChild;
  const valid = () => !signal.aborted && ticket === libraryPreviewSerial && target === current &&
    group === managementKey && (!parent || (parent.open && origin?.isConnected));
  const checkRevision = () => {
    if (revision !== state?.revision) throw Error("常用记录或关联范围已变化，请重新预览。");
  };
  checkRevision();
  const command = {...change, id: newID(), expected: revision};
  let preview;
  try {
    preview = await libraryCall("preview", command, signal);
  } catch (err) {
    if (valid()) throw err;
    return;
  }
  if (!valid() || (!parent && $("dialog[open]"))) return;
  checkRevision();
  const title = libraryLabels[change.action];
  let pending = false;
  async function commit(review) {
    if (pending || !valid() || (review && !review.open)) return;
    requireBusinessWrite();
    checkRevision();
    pending = true;
    try {
      await libraryCall("apply", {...command, token: preview.token}, signal);
      if (signal.aborted || target !== current || group !== managementKey) return;
      if (valid()) {
        review?.close();
        parent?.close();
      }
      for (const ancestor of parents) ancestor?.close();
      commonList.selected.clear();
      notice(title + "成功，本次变更 " + preview.changed + " 条记录。", true);
      await refresh().catch(err => notice("变更已提交，刷新失败：" + err.message));
    } finally {
      pending = false;
    }
  }

  const longPress = hold || preview.hold || preview.affected > 0;
  const duplicates = preview.duplicates || [];
  if (direct && !preview.blocked && !longPress && !preview.warnings?.length && !duplicates.length) return commit();
  const dialog = recordModal(preview.blocked ? "无法删除常用记录" : title + "预览", true);
  const content = el("div", undefined, "library-review");
  if (change.action === "import") {
    content.append(el("p", "新增 " + preview.added + " 条，覆盖 " + preview.overwritten + " 条。", "help"));
  } else if (change.action === "unlink" || change.action === "relink") {
    const from = sourceItem?.name || sourceItem?.value || preview.rows[0]?.before;
    const to = targetItem?.name || targetItem?.value || preview.rows[0]?.after;
    const note = change.action === "unlink" ? "解除与「" + from + "」的关联，域名记录保留当前解析值。"
      : "将选中的域名记录从「" + from + "」迁移至「" + to + "」。";
    content.append(el("p", note, "help"));
  } else if (!preview.blocked && !["create","edit","restore","merge"].includes(change.action)) {
    const summary = change.action === "project" || change.action === "owner"
      ? "本次将变更 " + preview.changed + " 条常用记录。"
      : "将" + title + " " + preview.changed + " 条常用记录。";
    content.append(el("p", summary, "help"));
  }
  if (preview.warnings?.length) {
    const warnings = el("div", undefined, "domain-warnings");
    warnings.setAttribute("role", "alert");
    for (const note of preview.warnings) warnings.append(el("p", note));
    content.append(warnings);
  }
  libraryItemPreview(content, command, preview);
  if (duplicates.length) libraryDuplicates(content, duplicates);
  if (preview.affected) libraryImpact(content, preview);
  dialog.append(content);
  if (preview.blocked) return;
  const actions = el("div", undefined, "dialog-actions");
  const events = new AbortController();
  dialog.addEventListener("close", () => events.abort(), {once:true});
  dialog.oncancel = event => { if (pending) event.preventDefault(); };
  const apply = async () => {
    if (!content.isConnected || pending) return;
    const controls = [...dialog.querySelectorAll("button:enabled")];
    for (const b of controls) b.disabled = true;
    try { await commit(dialog); }
    catch (err) { if (!signal.aborted) notice(err.message); }
    finally { for (const b of controls) b.disabled = false; }
  };
  const label = duplicates.length && change.action === "create" ? "继续添加"
    : duplicates.length && change.action === "edit" ? "继续修改"
      : change.action === "delete" ? "确认删除" : change.action === "import" ? "确认导入" : "确认提交";
  const confirm = longPress ? recordHoldButton("长按 3 秒确认", apply, events.signal, "需要长按3秒执行变更") : button(label, apply);
  confirm.classList.add(change.action === "delete" ? "danger" : "primary");
  actions.append(button("取消", () => dialog.close()), confirm);
  dialog.append(actions);
}
