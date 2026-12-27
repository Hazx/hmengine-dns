"use strict";

// 只记住成功保存的引用 ID。展示前由后端按当前对象、类型及启用状态复核。
function libraryRecentKey(type) {
  return "hmengine-dns.common-recent." + JSON.stringify([managementKey || current, user.name, type]);
}
function libraryRecentIDs(type) {
  try {
    const ids = JSON.parse(localStorage.getItem(libraryRecentKey(type)));
    if (Array.isArray(ids)) return [...new Set(ids.filter(id => typeof id === "string" && id))].slice(0, 5);
  } catch {}
  return [];
}
function rememberLibraryUse(type, id) {
  if (!user || !id || !type) return;
  const ids = [id, ...libraryRecentIDs(type).filter(saved => saved !== id)].slice(0, 5);
  try { localStorage.setItem(libraryRecentKey(type), JSON.stringify(ids)); } catch {}
}

function linkedRecordValue(record, links) {
  const wrap = el("div", undefined, "common-value");
  const value = el("span", record.value);
  const entry = links?.get(record.common_record_id)?.item;
  const tag = button("常用", () => libraryDetails(record.common_record_id), "badge common-tag");
  tag.title = entry?.name || record.value;
  tag.setAttribute("aria-label", "查看常用记录详情");
  wrap.append(value, tag);
  return wrap;
}

function commonBinding(label, type, record) {
  const input = $("input", label);
  const binding = {id:record.common_record_id || ""};
  const field = el("div", undefined, "full common-value-field");
  const wrap = el("div", undefined, "common-input");
  const buttons = el("div", undefined, "common-input-actions");
  const unlink = button("解除关联", () => {
    binding.id = "";
    update();
    input.focus();
  });
  const pick = button("常用", () => {
    const dialog = commonWindow("选择常用记录", "picker");
    const rect = $("#edit-form").getBoundingClientRect();
    dialog.style.width = rect.width + "px";
    dialog.style.height = rect.height + "px";
    $("#common-title", dialog).append(badge(type.value + " 记录"));
    const host = el("div", undefined, "library-pane");
    dialog.append(host);
    showCommon(dialog);
    libraryPicker(host, {
      type:type.value, bound:binding.id, signal:libraryLifetime(dialog),
      use(item) {
        requireBusinessWrite();
        if (!input.isConnected || item.type !== type.value || item.disabled) return;
        input.value = item.value;
        binding.id = item.id;
        update();
        dialog.close();
      },
    });
  }, "common-pick");
  function update() {
    type.disabled = input.readOnly = !!binding.id;
    type.title = binding.id ? "请先解除常用记录关联，再修改记录类型" : "";
    type.parentElement.title = type.title;
    unlink.hidden = !binding.id;
    wrap.classList.toggle("linked", !!binding.id);
  }
  input.id = "record-value";
  label.htmlFor = input.id;
  label.classList.remove("full");
  buttons.append(unlink, pick);
  wrap.append(input, buttons);
  field.append(label, wrap);
  update();
  return {field, get id() {return binding.id;}};
}

function libraryLifetime(dialog) {
  const scope = new AbortController();
  const end = () => scope.abort();
  pageController.signal.addEventListener("abort", end, {signal:scope.signal});
  dialog.addEventListener("close", end, {once:true});
  return scope.signal;
}

function libraryTextCell(value) {
  const text = el("span", value || "—", "library-cell");
  text.title = value || "";
  return text;
}

function libraryFacet(label, values, refresh) {
  const select = el("select");
  select.setAttribute("aria-label", label);
  select.add(new Option("全部" + label, ""));
  for (const v of values || []) {
    const [key, name] = Array.isArray(v) ? v : [v, v];
    select.add(new Option(name, JSON.stringify(key)));
  }
  select.onchange = () => refresh();
  return select;
}

// 两种浮窗共用分页和请求生命周期。翻页、切换标签或关闭窗口时放弃迟到的响应。
function libraryBrowser(host, {key, mode, columns, signal, fields, render, toolbar}) {
  const prefix = "hmengine-dns." + (key === "picker" ? "common-picker" : "references") + ".";
  const list = {key, prefix, size:readRecordPageSize(prefix), page:1, search:"", sort:readRecordSort(prefix, columns)};
  const result = el("div", undefined, "library-result");
  const pager = recordPager(() => load(), list);
  let request, timer;
  function stop() {
    clearTimeout(timer);
    request?.abort();
  }
  signal.addEventListener("abort", stop, {once:true});
  function load(reset = false, delay = 0) {
    stop();
    if (reset) list.page = 1;
    const active = request = new AbortController();
    result.inert = true;
    pager.element.inert = true;
    if (toolbar) toolbar.inert = true;
    timer = setTimeout(async () => {
      if (signal.aborted || !host.isConnected) return;
      try {
        const data = await libraryQuery(mode, {
          ...fields(), page:list.page, size:list.size, search:list.search,
          sort:list.sort.key, direction:list.sort.direction,
        }, active.signal);
        if (!host.isConnected || active.signal.aborted) return;
        list.page = data.page;
        const header = columns.map(column => recordSortHeader(column, changeSort, list.sort));
        const grid = render(data, header);
        const cells = $("thead tr", grid).cells;
        for (const cell of cells) {
          const key = $("button", cell)?.dataset.recordSort;
          if (!key) continue;
          cell.classList.add("record-sort-header");
          cell.setAttribute("scope", "col");
          cell.setAttribute("aria-sort", key !== list.sort.key ? "none" : list.sort.direction === "asc" ? "ascending" : "descending");
        }
        result.replaceChildren(grid);
        result.scrollTop = 0;
        pager.element.hidden = false;
        pager.update(Math.max(1, Math.ceil(data.matched / list.size)));
      } catch (err) {
        if (!active.signal.aborted && host.isConnected) {
          result.replaceChildren(el("div", err.message, "empty"));
          pager.element.hidden = true;
        }
      } finally {
        if (request === active) {
          result.inert = false;
          pager.element.inert = false;
          if (toolbar) toolbar.inert = false;
        }
      }
    }, delay);
  }
  function changeSort(key) {
    list.sort = {key, direction:list.sort.key === key && list.sort.direction === "asc" ? "desc" : "asc"};
    try { localStorage.setItem(prefix + "sort", JSON.stringify(list.sort)); } catch {}
    load(true);
  }
  function search(text) {
    return searchBox(text, "", value => {
      list.search = value;
      load(true, 300);
    });
  }
  return {list, pager, result, search, load, reset:() => load(true)};
}

function libraryPicker(host, {type, bound, exclude, use, signal}) {
  const recent = libraryRecentIDs(type);
  const bar = el("div", undefined, "library-search");
  const shortcuts = el("div", undefined, "library-recent");
  const columns = [["name","名称"],["value","记录值"],["project","项目"],["remark","备注"]].map(([key,label]) => ({key,label}));
  let owner, project;
  function fields() {
    const filter = {};
    if (owner?.value) filter.owner = JSON.parse(owner.value);
    if (project?.value) filter.project = JSON.parse(project.value);
    return {type, filter, exclude, recent};
  }
  function eligible(item) {
    return !item.disabled && item.type === type && item.id !== exclude;
  }
  function render(data, header) {
    if (!owner) {
      owner = libraryFacet("负责人", [["","未填写"], ...data.owners], browser.reset);
      project = libraryFacet("项目", [["","未填写"], ...data.projects], browser.reset);
      bar.append(owner, project);
    }
    const saved = (data.recent || []).filter(eligible);
    shortcuts.hidden = !saved.length || !!(browser.list.search || owner.value || project.value);
    shortcuts.replaceChildren(el("span", "最近使用"));
    for (const item of saved) {
      const chip = button(item.name || item.value, () => use(item));
      chip.title = [item.name, item.value, item.project].filter(Boolean).join(" · ");
      chip.disabled = item.id === bound;
      if (chip.disabled) chip.title += " · 当前使用";
      shortcuts.append(chip);
    }
    const rows = (data.common_records || []).filter(eligible).map(item => {
      const action = item.id === bound ? el("span", "当前使用", "badge") :
        button(exclude ? "选择" : "使用", () => use(item), "common-use");
      return [libraryTextCell(item.name || item.value), libraryTextCell(item.value), libraryTextCell(item.project), libraryTextCell(item.remark), action];
    });
    const grid = table([...header, "操作"], rows);
    if (!rows.length && !browser.list.search && !owner.value && !project.value) {
      $(".empty",grid).textContent = exclude ? "没有其他同类型的启用记录" : "当前类型没有已启用的常用记录";
    }
    return grid;
  }
  const browser = libraryBrowser(host, {key:"picker", mode:"picker", signal, columns, fields, render});
  const search = browser.search("搜索名称、记录值、负责人、项目或备注");
  $("input", search).title = "支持 ip:地址、ip:网段、owner:负责人、project:项目";
  bar.append(search);
  host.classList.add("library-picker");
  host.append(bar, shortcuts, browser.result, browser.pager.element);
  shortcuts.hidden = true;
  $("input",search).focus({preventScroll:true});
  browser.load();
}

const libraryFacts = [
  ["name", "名称"], ["type", "记录类型"], ["value", "记录值"], ["disabled", "状态"],
  ["owner", "负责人"], ["project", "项目"], ["remark", "备注"],
];

function libraryFact(record, key) {
  if (!record) return "—";
  if (key === "disabled") return record.disabled ? "已停用" : "启用";
  return record[key] || "—";
}

async function libraryDetails(id, initial = "info") {
  const revision = state.revision;
  const data = await libraryQuery("detail", {id});
  if (state?.revision !== revision || data.revision !== revision || $("dialog[open]")) return;
  const item = data.record;
  const dialog = commonWindow("常用记录详情", "library");
  const lifetime = libraryLifetime(dialog);
  const tabs = el("div", undefined, "record-tabs");
  const header = el("div", undefined, "library-context");
  const body = el("div", undefined, "library-pane");
  const title = item.name ? item.name + " · " + item.value : item.value;
  const caption = el("span", title);
  caption.title = title;
  header.append(badge(item.type), caption);
  let section;
  function switchTab(key) {
    section?.abort();
    section = new AbortController();
    body.replaceChildren();
    body.className = "library-pane";
    dialog.dataset.tab = key;
    for (const tab of tabs.children) {
      const currentTab = tab.dataset.key === key;
      tab.classList.toggle("primary", currentTab);
      tab.setAttribute("aria-pressed", String(currentTab));
    }
    header.hidden = key === "info";
    if (key === "links") return libraryReferences(body, dialog, item, data.stats, revision, section.signal);
    if (key === "history") return libraryHistory(body, dialog, item, revision, section.signal);
    const facts = el("dl", undefined, "common-facts");
    const fields = [...libraryFacts, ["created_by","操作员"], ["created_at","创建时间"], ["updated_at","修改时间"]];
    for (const [field, label] of fields) {
      const cell = el("dd");
      const value = libraryFact(item,field);
      if (field === "disabled") cell.append(libraryCell({key:"status"}, item));
      else if (field === "value") cell.append(copyable(el("span", value), value, label));
      else if (field.endsWith("_at")) cell.textContent = recordTime(item[field]);
      else cell.textContent = value;
      facts.append(el("dt",label), cell);
    }
    body.append(facts);
    if (item.disabled) body.append(el("p",libraryDisabledHint,"help library-disabled"));
    if (businessEditable()) {
      const actions = el("div", undefined, "dialog-actions");
      actions.append(button("编辑", () => { dialog.close(); return editLibrary(id); }, "primary"));
      body.append(actions);
    }
  }
  for (const [key, label] of [["info","基本信息"],["links","关联域名 " + item.references],["history","变更历史"]]) {
    const tab = button(label, () => switchTab(key));
    tab.dataset.key = key;
    tabs.append(tab);
  }
  lifetime.addEventListener("abort", () => section?.abort(), {once:true});
  dialog.append(tabs, header, body);
  showCommon(dialog);
  switchTab(initial);
}

function libraryJump(record, dialog) {
  dialog.close();
  recordList.selected.clear();
  recordList.filters = {id:record.id};
  recordList.search = "domain:" + record.name;
  recordList.page = 1;
  navigate("records");
}

function linkedDomainDetails(row, parent) {
  const dialog = recordModal("关联域名详情");
  const facts = el("dl", undefined, "common-facts");
  const fields = [...domainFields, ["created_by","操作员"], ["created_at","创建时间"], ["updated_at","修改时间"]];
  for (const [key,label] of fields) {
    if (key === "common_record_id") continue;
    const cell = el("dd");
    const text = domainText(row, key);
    if (key === "name" || key === "value") cell.append(copyable(el("span",text), key === "name" ? text.replace(/\.$/,"") : text, label));
    else if (key === "disabled") cell.append(recordStatusCell(row));
    else if (key.endsWith("_at")) cell.textContent = recordTime(row[key]);
    else cell.textContent = text;
    facts.append(el("dt",label),cell);
  }
  const actions = el("div", undefined, "dialog-actions");
  actions.append(button("前往域名与记录", () => {dialog.close(); libraryJump(row, parent);}, "primary"));
  dialog.append(facts, actions);
}

function libraryReferences(host, dialog, item, stats, revision, signal) {
  const selected = new Set();
  const scope = {id:item.id};
  const canWrite = businessEditable();
  const summary = el("div", undefined, "library-ref-summary");
  for (const [label, count] of [["关联",item.references], ["启用",stats.enabled], ["停用",stats.disabled], ["已到期",stats.expired]]) {
    summary.append(el("span", label + " " + count.toLocaleString() + " 条"));
  }
  const bar = el("div", undefined, "library-search");
  const actions = el("div", undefined, "library-ref-actions");
  const count = el("span", "", "help");
  count.setAttribute("aria-live","polite");
  const cancel = button("取消选择", () => { selected.clear(); updateSelection(); }, "plain");
  const all = button("选择全部匹配项", async () => {
    const query = selectionQuery();
    const result = await libraryQuery("link_ids",query,signal);
    if (signal.aborted || JSON.stringify(query) !== JSON.stringify(selectionQuery())) return;
    if (result.ids.length !== matched) throw Error("匹配记录已发生变化，请重新筛选。");
    selected.clear();
    for (const id of result.ids) selected.add(id);
    allMatching = JSON.stringify(query);
    updateSelection();
  }, "plain");
  const move = button("变更关联", () => {
    requireBusinessWrite();
    const ids = [...selected];
    const target = el("div", undefined, "library-pane");
    const section = new AbortController();
    const stop = () => section.abort();
    signal.addEventListener("abort", stop, {once:true});
    const suspended = [...host.children].filter(node => !node.hidden);
    suspended.forEach(node => node.hidden = true);
    const title = el("div", undefined, "library-ref-actions");
    title.append(el("strong","选择目标常用记录 · " + ids.length + " 条域名"), button("返回关联列表", () => {
      signal.removeEventListener("abort",stop);
      stop();
      target.remove();
      suspended.forEach(node => node.hidden = false);
      updateSelection();
    }, "plain"));
    target.append(title);
    host.append(target);
    libraryPicker(target, {
      type:item.type, exclude:item.id, signal:section.signal,
      use:destination => libraryChange({action:"relink", source:item.id, target:destination.id, ids}, {parent:dialog, revision, hold:true, sourceItem:item, targetItem:destination}),
    });
  });
  function unlink(ids) {
    return libraryChange({action:"unlink",source:item.id,ids}, {parent:dialog, revision, hold:true, sourceItem:item});
  }
  const remove = button("批量解除关联", () => unlink([...selected]));
  const download = button("导出关联记录", async () => {
    const result = await libraryQuery("link_export", {...fields(),search:browser.list.search,ids:[...selected]},signal);
    if (signal.aborted) return;
    const records = (result.records || []).map(({common_record_id,...r}) => r);
    if (!records.length) throw Error("没有可导出的关联记录。");
    DNSForms.download("hmengine-dns-records.json", {format:"hmengine-dns-records/2",records});
  });
  actions.append(count);
  if (canWrite) actions.append(all, cancel, move, remove, download);
  const columns = [["name","域名"],["view","视图"],["ttl","TTL"],["owner","负责人"],["project","项目"],["status","状态"]]
    .map(([key,label]) => ({key,label}));
  let checks = [], matched = 0, view, project, owner, allMatching;
  const status = libraryFacet("状态", [
    ["enabled","启用"],["disabled","停用"],["soon","即将到期"],["expired","已到期"],
  ], () => browser.reset());
  function fields() {
    const filter = {};
    for (const [key,choice] of Object.entries({status, view, owner, project})) {
      if (choice?.value) filter[key] = JSON.parse(choice.value);
    }
    return {...scope,filter};
  }
  function selectionQuery() {
    return {...fields(),search:browser.list.search};
  }
  function updateSelection() {
    const total = selected.size;
    let checked = 0;
    for (const box of checks) {
      box.checked = selected.has(box.value);
      if (box.checked) checked++;
    }
    const toggle = browser.pager.selectAll;
    toggle.disabled = !checks.length;
    toggle.checked = !!checked && checked === checks.length;
    toggle.indeterminate = checked > 0 && checked < checks.length;
    if (!toggle.checked) allMatching = undefined;
    all.hidden = !toggle.checked || total === matched && (checked === total || allMatching === JSON.stringify(selectionQuery()));
    all.textContent = "选择全部匹配的 " + matched + " 条";
    cancel.hidden = !total;
    move.disabled = remove.disabled = !total;
    download.disabled = !total && !matched;
    download.textContent = total ? "导出所选记录" : "导出关联记录";
    count.textContent = "匹配 " + matched + " 条" + (total ? " · 已选 " + total + " 条" : "");
    if (total > checked) count.textContent += "（含本页以外 " + (total - checked) + " 条）";
  }
  function render(data, header) {
    checks = [];
    matched = data.matched;
    if (canWrite) header.unshift(el("span","选择","visually-hidden"));
    const rows = (data.records || []).map(r => {
      const tools = el("div",undefined,"record-row-actions");
      tools.append(button("详情", () => linkedDomainDetails(r,dialog)));
      if (canWrite) tools.append(button("解除关联",()=>unlink([r.id])));
      const jump = button(r.name, () => libraryJump(r, dialog), "plain library-link");
      jump.title = "前往域名与记录 · " + r.name;
      const row = [jump, libraryTextCell(r.view || "默认"), r.ttl, libraryTextCell(r.owner), libraryTextCell(r.project),recordStatusCell(r),tools];
      if (canWrite) {
        const box = el("input",undefined,"record-selection");
        box.type = "checkbox";
        box.value = r.id;
        box.setAttribute("aria-label","选择 " + r.name + " " + (r.view || "默认"));
        box.onchange = () => {
          if (box.checked) selected.add(r.id);
          else selected.delete(r.id);
          updateSelection();
        };
        checks.push(box);
        row.unshift(box);
      }
      return row;
    });
    updateSelection();
    return table([...header,"操作"],rows);
  }
  const browser = libraryBrowser(host,{key:"links",mode:"links",columns,signal,fields,render,toolbar:actions});
  browser.pager.selectAll.onchange = () => {
    for (const box of checks) {
      if (browser.pager.selectAll.checked) selected.add(box.value);
      else selected.delete(box.value);
    }
    updateSelection();
  };
  if (!canWrite) browser.pager.selectAll.closest("label").hidden = true;
  bar.append(browser.search("搜索域名、负责人、项目或备注"),status);
  host.classList.add("library-references","records-panel");
  host.classList.toggle("can-select",canWrite);
  host.append(summary,bar,actions,browser.result,browser.pager.element);
  updateSelection();
  browser.load();
  libraryQuery("link_options", scope, signal).then(options => {
    if (signal.aborted) return;
    const views = (options.views || []).map(v=>v.name ?? v);
    view = libraryFacet("视图",[["","默认"],...views.filter(Boolean)],browser.reset);
    owner = libraryFacet("负责人",[["","未填写"], ...options.owners],browser.reset);
    project = libraryFacet("项目",[["","未填写"], ...options.projects],browser.reset);
    bar.append(view,owner,project);
  }).catch(err => { if (!signal.aborted) notice(err.message); });
}

function libraryHistory(host, dialog, item, revision, signal) {
  const records = el("div", undefined, "library-result library-history");
  const hint = el("p", "恢复时保留当前关联关系，记录值变更将同步到当前关联的域名。", "help");
  const controls = el("div", undefined, "library-ref-actions");
  const previous = button("上一页", () => show(pageNumber - 1));
  const next = button("下一页", () => show(pageNumber + 1));
  const location = el("span", "", "help");
  let pageNumber = 1;
  controls.append(location, previous, next);
  host.append(hint,records,controls);
  const labels = {
    "common.create":"创建", "common.edit":"修改", "common.disable":"停用", "common.enable":"启用",
    "common.merge":"合并记录", "common.import":"导入", "common.restore":"恢复历史版本",
    "common.relink":"变更关联", "common.unlink":"解除关联", "common.delete":"删除",
    "common.owner":"修改负责人", "common.project":"修改项目", "backup.restore":"恢复备份",
  };
  function row(version) {
    const {before, after, added, removed, affected} = version;
    const changed = libraryFacts.filter(([key]) => (before?.[key] ?? "") !== (after?.[key] ?? ""));
    const title = labels[version.action] || (
      !before && after ? "创建记录" : before && !after ? "删除记录" :
      changed.length ? "修改记录" : "调整关联"
    );
    const details = el("details");
    const fields = changed.map(([,label]) => label).join("、");
    details.append(el("summary", title + (before && after && fields ? " · " + fields : "")));
    details.append(el("div", "业务版本 " + version.revision, "help"));
    if (changed.length) details.append(table(["字段","变更前","变更后"],changed.map(([key,label]) =>
      [label,libraryFact(before,key),libraryFact(after,key)])));
    const impact = el("div", undefined, "library-history-counts");
    if (added) impact.append(el("span", "新增关联 " + added + " 条"));
    if (removed) impact.append(el("span", "解除关联 " + removed + " 条"));
    if (affected || !impact.childElementCount) impact.append(el("span", "影响 " + (affected || 0) + " 条"));
    const cells = [recordTime(version.time), version.actor, details, impact];
    if (businessEditable()) {
      const actions = el("div", undefined, "record-history-actions");
      for (const [snapshot, label] of [[before,"恢复变更前"], [after,"恢复到此版本"]]) {
        if (snapshot?.id !== item.id || !libraryFacts.some(([key]) => (snapshot[key] ?? "") !== (item[key] ?? ""))) continue;
        actions.append(button(label, () => libraryChange(
          {action:"restore",record:{id:item.id},event:version.id,before:snapshot === before},
          {parent:dialog,revision,hold:!!item.references && snapshot.value !== item.value},
        )));
      }
      cells.push(actions.childElementCount ? actions : "—");
    }
    return cells;
  }
  async function show(number) {
    const oldNext = next.disabled;
    previous.disabled = next.disabled = true;
    try {
      const {history} = await libraryQuery("history",{id:item.id,page:number},signal);
      if (signal.aborted) return;
      pageNumber = number;
      const columns = ["时间","操作员","变更内容","关联影响"];
      if (businessEditable()) columns.push("操作");
      const grid = table(columns, (history || []).slice(0,25).map(row));
      if (!history?.length) $(".empty",grid).textContent = "当前后端没有保留此记录的审计历史";
      records.replaceChildren(grid);
      records.scrollTop = 0;
      location.textContent = "第 " + number + " 页";
      previous.disabled = number === 1;
      next.disabled = (history?.length || 0) <= 25;
    } catch (err) {
      if (signal.aborted) return;
      previous.disabled = pageNumber === 1;
      next.disabled = oldNext;
      notice(err.message);
    }
  }
  show(1);
}
