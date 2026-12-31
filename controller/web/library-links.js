// Copyright (c) 2026 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

"use strict";

// 只记住成功保存的引用 ID。展示前由后端按当前对象、类型及启用状态复核。
function libraryRecentKey(type) {
  return "hmengine-dns.common-recent." + JSON.stringify([managementKey || current, user.name, type]);
}
function libraryRecentIDs(type) {
  try {
    const ids = JSON.parse(desk.prefs.getItem(libraryRecentKey(type)));
    if (Array.isArray(ids)) return [...new Set(ids.filter(id => typeof id === "string" && id))].slice(0, 5);
  } catch {}
  return [];
}
function rememberLibraryUse(type, id) {
  if (!user || !id || !type) return;
  const ids = [id, ...libraryRecentIDs(type).filter(saved => saved !== id)].slice(0, 5);
  try { desk.prefs.setItem(libraryRecentKey(type), JSON.stringify(ids)); } catch {}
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

function commonBinding(label, type, record, {revision:expected,associations,original}) {
  const input = $("input", label);
  const binding = {id:record.common_record_id || ""};
  const field = el("div", undefined, "full common-value-field");
  const wrap = el("div", undefined, "common-input");
  const buttons = el("div", undefined, "common-input-actions");
  const identity = el("div", undefined, "common-binding-info");
  identity.setAttribute("role","status");
  const unlink = button("解除关联", () => {
    binding.id = "";
    update();
    input.dispatchEvent(new Event("bindingchange", {bubbles:true}));
    input.focus();
  });
  const pick = button("常用", () => {
    const dialog = commonWindow("选择常用记录", "picker");
    $("#common-title", dialog).append(badge(type.value + " 记录"));
    const host = el("div", undefined, "library-pane");
    dialog.append(host);
    showCommon(dialog);
    libraryPicker(host, {
      type:type.value, bound:binding.id, signal:libraryLifetime(dialog), expected,
      use(item) {
        requireBusinessWrite();
        if (!input.isConnected || item.type !== type.value || item.disabled) return;
        input.value = item.value;
        associations.set(item.id,item);
        binding.id = item.id;
        update();
        input.dispatchEvent(new Event("bindingchange", {bubbles:true}));
        dialog.close();
      },
    });
  }, "common-pick");
  function describe(id) {
    const item=associations.get(id);
    return [item?.name||"未命名",item?.project||"未填写项目","ID "+id.slice(0,8)].join(" · ");
  }
  function showBinding() {
    const from=original?.common_record_id || "";
    const same=original && original.type===type.value && original.value===input.value;
    const notes=[];
    if(binding.id)notes.push("关联常用记录 · "+describe(binding.id));
    if(same && from!==binding.id) {
      const action=!binding.id?"保存后解除关联，后续单独维护。":from?
        "保存后从「"+describe(from)+"」改绑到上述常用记录，后续跟随新关联更新。":
        "保存后建立关联，后续跟随常用记录更新。";
      notes.push("记录值相同。"+action);
    }
    if(notes.length)ui.hint(identity,notes.join("\n"));
    interactions.show(identity,notes.length>0,true);
    if(identity.title!==binding.id)identity.title=binding.id;
  }
  function update() {
    input.dataset.draftIdentity=binding.id;
    type.disabled = input.readOnly = !!binding.id;
    type.title = binding.id ? "请先解除常用记录关联，再修改记录类型" : "";
    type.parentElement.title = type.title;
    unlink.hidden = !binding.id;
    wrap.classList.toggle("linked", !!binding.id);
    showBinding();
  }
  input.id = "record-value";
  label.htmlFor = input.id;
  label.classList.remove("full");
  buttons.append(unlink, pick);
  wrap.append(input, buttons);
  field.append(label, wrap,identity);
  update();
  return {field,showBinding,get id() {return binding.id;}};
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
function libraryBrowser(host, {key, mode, columns, signal, fields, render, toolbar, onLoading}) {
  const prefix = "hmengine-dns." + (key === "picker" ? "common-picker" : key==="links" ? "references" : key) + ".";
  const list = {key, prefix, size:readRecordPageSize(prefix), page:1, search:"", sort:readRecordSort(prefix, columns)};
  const result = el("div", undefined, "library-result");
  const pager = recordPager(() => load(), list);
  let request, timer, ready = false;
  function stop() {
    clearTimeout(timer);
    request?.abort();
  }
  signal.addEventListener("abort", stop, {once:true});
  function load(reset = false, delay = 0) {
    stop();
    if (reset) list.page = 1;
    const active = request = new AbortController();
    ready = false;
    onLoading?.();
    result.inert = true;
    pager.element.inert = true;
    if (toolbar) toolbar.inert = true;
    timer = setTimeout(async () => {
      if (signal.aborted || !host.isConnected) return;
      try {
        const params = fields();
        const data = await libraryQuery(mode, {
          ...params, page:list.page, size:list.size, search:list.search,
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
        listMotion.replace(result,grid,list,null,params.filter);
        result.scrollTop = 0;
        pager.element.hidden = false;
        pager.update(Math.max(1, Math.ceil(data.matched / list.size)));
        ready = true;
        pager.element.inert = false;
        if (toolbar) toolbar.inert = false;
      } catch (err) {
        if (!active.signal.aborted && host.isConnected) {
          onLoading?.();
          const error = el("div",undefined,"empty");
          error.setAttribute("role","alert");
          error.append(el("p",err.message),button("重新查询",()=>load()));
          result.replaceChildren(error);
          pager.element.hidden = true;
        }
      } finally {
        if (request === active) result.inert = false;
      }
    }, delay);
  }
  function changeSort(key) {
    list.sort = {key, direction:list.sort.key === key && list.sort.direction === "asc" ? "desc" : "asc"};
    try { desk.prefs.setItem(prefix + "sort", JSON.stringify(list.sort)); } catch {}
    load(true);
  }
  function search(text) {
    return searchBox(text, list.search, value => {
      list.search = value;
      load(true, 300);
    });
  }
  return {list, pager, result, search, load, reset:() => load(true), get ready(){return ready;}};
}

function libraryPicker(host, {type, bound, exclude, use, signal, expected}) {
  const recent = libraryRecentIDs(type);
  const bar = el("div", undefined, "library-search");
  const shortcuts = el("div", undefined, "library-recent");
  const columns = [["name","名称"],["value","记录值"],["project","项目"],["owner","负责人"],["remark","备注"]].map(([key,label]) => ({key,label}));
  let owner, project;
  function fields() {
    const filter = {};
    if (owner?.value) filter.owner = JSON.parse(owner.value);
    if (project?.value) filter.project = JSON.parse(project.value);
    return {type, filter, exclude, recent, ...(expected === undefined ? {} : {expected})};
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
      const chip = button([item.name || item.value, item.project || "未填写项目",item.owner || "未填写负责人"].join(" · "),
        () => {if(browser.ready) return use(item);});
      chip.title = libraryIdentity(item);
      chip.disabled = item.id === bound;
      if (chip.disabled) chip.title += " · 当前使用";
      shortcuts.append(chip);
    }
    const rows = (data.common_records || []).filter(eligible).map(item => {
      const action = item.id === bound ? el("span", "当前使用", "badge") :
        button(exclude ? "选择" : "使用", () => {if(browser.ready)return use(item);}, "common-use");
      action.title = libraryIdentity(item);
      const actions = el("div", undefined, "record-row-actions");
      actions.append(button("详情", async () => {
        const parent = host.closest("dialog");
        const data = await libraryQuery("detail", {id:item.id}, signal);
        if (signal.aborted || !host.isConnected || motion.top() !== parent) return;
        const detail = recordModal("常用记录详情");
        detail.append(libraryInfo(data.record));
      }), action);
      return [libraryTextCell(item.name || item.value), libraryTextCell(item.value), libraryTextCell(item.project), libraryTextCell(item.owner), libraryTextCell(item.remark), actions];
    });
    const grid = table([...header, "操作"], rows);
    for (const row of $("tbody",grid).rows) {
      for (const [i,column] of columns.entries()) {
        if (row.cells[i]) row.cells[i].dataset.label = column.label;
      }
    }
    if (!rows.length && !browser.list.search && !owner.value && !project.value) {
      $(".empty",grid).textContent = exclude ? "没有其他同类型的启用记录" : "当前类型没有已启用的常用记录";
    }
    return grid;
  }
  const browser = libraryBrowser(host, {key:"picker", mode:"picker", signal, columns, fields, render, onLoading(){shortcuts.hidden=true;shortcuts.replaceChildren();}});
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
  if (key === "disabled") return record.disabled ? "停用" : "启用";
  return record[key] || "—";
}

function libraryInfo(item, links = item.references.toLocaleString() + " 条") {
  return detailFacts([
    ["名称", item.name], ["记录类型", badge(item.type)],
    ["记录值", copyable(el("span", item.value), item.value, "记录值"), true],
    ["状态", libraryCell({key:"status"}, item)], ["关联数量", links],
  ], ownershipFields(item), auditFields(item));
}

async function libraryDetails(id, initial = "info", saved) {
  const revision = state.revision;
  const data = await libraryQuery("detail", {id});
  if (state?.revision !== revision || data.revision !== revision || $("dialog[open]")) return;
  const item = data.record;
  const dialog = commonWindow("常用记录详情", "library");
  workspace.addLinks(dialog,"common_records",id);
  dialog.dataset.libraryId = item.id;
  const lifetime = libraryLifetime(dialog);
  const tabs = el("div", undefined, "record-tabs ui-segments");
  const header = el("div", undefined, "library-context");
  const body = el("div", undefined, "library-pane");
  const footer = el("div", undefined, "dialog-actions");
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
    dialog.scrollTop = 0;
    body.scrollTop = 0;
    footer.hidden = key !== "info" || !businessEditable();
    for (const tab of tabs.children) {
      const currentTab = tab.dataset.key === key;
      tab.classList.toggle("primary", currentTab);
      tab.setAttribute("aria-pressed", String(currentTab));
    }
    header.hidden = key === "info";
    if (key === "links") return libraryReferences(body, dialog, item, data.stats, revision, section.signal, saved);
    if (key === "candidates" || key === "relations") {
      const load = key === "candidates" ? showCommonCandidates : showCommonRelations;
      const active = section.signal;
      Promise.resolve(load(body,dialog,item,revision,active)).catch(err=>{
        if (!active.aborted)body.replaceChildren(el("p",err.message,"empty"),button("重新查询",()=>switchTab(key)));
      });
      return;
    }
    if (key === "history") return libraryHistory(body, dialog, item, revision, section.signal);
    const links = button(item.references.toLocaleString() + " 条", () => switchTab("links"), "plain fact-links");
    links.setAttribute("aria-label", "查看关联域名 " + item.references + " 条");
    body.append(libraryInfo(item,links));
    if (item.disabled) body.append(el("p",libraryDisabledHint,"help library-disabled"));
  }
  footer.append(button("编辑", () => editLibrary(id,false,footer), "primary"));
  for (const [key, label] of [["info","基本信息"],["links","关联域名 " + item.references],...(businessEditable()?[["candidates","可关联域名"]]:[]),["relations","解析关系"],["history","变更历史"]]) {
    const tab = button(label, () => switchTab(key));
    tab.dataset.key = key;
    tabs.append(tab);
  }
  lifetime.addEventListener("abort", () => section?.abort(), {once:true});
  dialog.append(tabs, header, body, footer);
  switchTab(initial);
  showCommon(dialog);
}

// 只在当前会话和管理对象的页面内保留来源。跳转不改变此前在域名列表中的勾选。
let libraryReturnState;
const libraryPosition = new WeakMap();

function libraryNavigation(next) {
  const saved = libraryReturnState;
  if (!saved) return;
  if (next === "reset" || saved.group!==managementKey || saved.user!==user) {
    libraryReturnState=undefined;
    return;
  }
  if (!saved.returning && next===saved.destination) return;
  if (saved.destination==="records") Object.assign(recordList,saved.domain);
  if (!saved.returning || next!==saved.origin) libraryReturnState=undefined;
}

function resumeLibraryJump() {
  const saved = libraryReturnState;
  if (!saved?.returning || saved.origin!==page) return;
  libraryReturnState=undefined;
  if (user!==saved.user || managementKey!==saved.group) return;
  if (state.revision!==saved.revision) {
    notice("数据已更新，已恢复列表位置，请重新核对关联。");
    return;
  }
  libraryDetails(saved.id,saved.tab,saved.links).catch(err=>notice(err.message));
}

function appendLibraryReturn(host) {
  const saved = libraryReturnState;
  if (!saved || saved.user!==user || saved.group!==managementKey) return;
  if (saved.returning) {
    queueMicrotask(resumeLibraryJump);
    return;
  }
  if (page!==saved.destination) return;
  const back=button("← 返回常用记录",()=>{
    if (saved!==libraryReturnState || saved.user!==user || saved.group!==managementKey) return;
    saved.returning=true;
    navigate(saved.origin);
  },"plain library-return");
  host.prepend(back);
}

function departLibrary(record,dialog,destination) {
  const remember=libraryPosition.get(dialog);
  const {selected,filters,page:pageNumber,search,revision,sort,size}=recordList;
  libraryReturnState={user,group:managementKey,origin:page,destination,revision:state.revision,
    id:dialog.dataset.libraryId,tab:dialog.dataset.tab,links:remember?.(),
    domain:{selected,filters,page:pageNumber,search,revision,sort,size}};
  if (destination==="records") {
    recordList.selected=new Set();
    recordList.filters={id:record.id};
    recordList.search="domain:"+record.name;
    recordList.page=1;
  }
  ui.closeDrawers();
  navigate(destination);
}

function libraryJump(record,dialog) {
  departLibrary(record,dialog,"records");
}

async function libraryDiagnose(record,dialog) {
  const id=dialog.dataset.libraryId, group=managementKey;
  const data=await recordQuery("detail",{id:record.id});
  if (!dialog.open || group!==managementKey || id!==dialog.dataset.libraryId) return;
  diagnosisDraft={...data.record,node:managementGroups.find(g=>g.key===managementKey)?.read_node||current,
    source:data.view_source||""};
  departLibrary(data.record,dialog,"diagnose");
}

function linkedDomainDetails(row,parent,item) {
  const dialog = recordModal("关联域名详情");
  const tabs=el("div",undefined,"record-tabs"), body=el("div",undefined,"domain-details");
  const actions=el("div",undefined,"dialog-actions");
  let change=0;
  const info=button("基本信息",()=>{
    change++;
    info.classList.add("primary");
    relations.classList.remove("primary");
    body.replaceChildren(domainFacts(row,item));
  },"primary");
  const relations=button("解析关系",async()=>{
    const ticket=++change;
    const result=await recordQuery("relations",{id:row.id});
    if (ticket!==change || !dialog.open || !body.isConnected) return;
    relations.classList.add("primary");
    info.classList.remove("primary");
    body.replaceChildren();
    showRecordRelations(body,result.relations);
  });
  tabs.append(info,relations);
  body.append(domainFacts(row,item));
  actions.append(button("解析诊断",()=>libraryDiagnose(row,parent)),
    button("前往域名与记录",()=>libraryJump(row,parent),"primary"));
  dialog.append(tabs,body,actions);
}

function libraryReferences(host,dialog,item,stats,revision,signal,saved) {
  const selected = new Set(saved?.selected || []);
  let outside=new Set(), checks=[], matched=0, version=0, view, project, owner;
  const canWrite = businessEditable();
  const summary = el("div",undefined,"library-ref-summary");
  for (const [label,count] of [["关联",item.references],["启用",stats.enabled],["其中即将到期",stats.soon],
      ["停用",stats.disabled],["已到期",stats.expired],["回收站历史关联",stats.recycled]]) {
    if (Number.isFinite(count)) summary.append(el("span",label+" "+count.toLocaleString()+" 条"));
  }
  const bar=el("div",undefined,"library-search");
  const actions=el("div",undefined,"library-ref-actions drawer-footer");
  const count=el("span","","help");
  count.setAttribute("aria-live","polite");
  const cancel=button("取消选择",()=>{selected.clear();updateSelection();},"plain");
  const showPicked=button("查看已选记录",async()=>{
    const ticket=version;
    const result=await libraryQuery("link_selection",{...selectionQuery(),ids:[...selected]},signal);
    if (!currentChoice(ticket)) return;
    outside=new Set(result.outside||[]);
    librarySelection(result.records,selected,outside,updateSelection,true);
  },"plain");
  const trim=button("移除筛选外记录",()=>{
    for (const id of outside) selected.delete(id);
    updateSelection();
  },"plain");
  const matches=el("div",undefined,"library-match-actions");
  async function selectMatches(append){
    const ticket=version;
    const result=await libraryQuery("link_ids",selectionQuery(),signal);
    if (!currentChoice(ticket)) return;
    if (result.ids.length!==matched) {browser.load();throw Error("匹配记录已发生变化，请重新筛选。");}
    if(!append)selected.clear();
    for (const id of result.ids) selected.add(id);
    updateSelection();
  }
  const move=button("变更关联",()=>{
    requireBusinessWrite();
    const ids=[...selected];
    if (!ids.length || !browser.ready) return;
    const target=el("div",undefined,"library-pane");
    const section=new AbortController();
    const stop=()=>section.abort();
    signal.addEventListener("abort",stop,{once:true});
    const suspended=[...host.children].filter(node=>!node.hidden);
    suspended.forEach(node=>node.hidden=true);
    const title=el("div",undefined,"library-ref-actions");
    title.append(el("strong","选择目标常用记录 · "+ids.length+" 条域名"+
      (outside.size?"（含 "+outside.size+" 条筛选外记录）":"")),button("返回关联列表",()=>{
        signal.removeEventListener("abort",stop);
        stop();
        target.remove();
        suspended.forEach(node=>node.hidden=false);
        updateSelection();
      },"plain"));
    target.append(title);
    host.append(target);
    libraryPicker(target,{
      type:item.type,exclude:item.id,signal:section.signal,
      use:destination=>libraryChange({action:"relink",source:item.id,target:destination.id,ids},
        {parent:dialog,revision,hold:true,sourceItem:item,targetItem:destination,outsideIDs:[...outside]}),
    });
  });
  function unlink(ids) {
    if(!browser.ready || !ids.length)return;
    return libraryChange({action:"unlink",source:item.id,ids},
      {parent:dialog,revision,hold:true,sourceItem:item,outsideIDs:ids.filter(id=>outside.has(id))});
  }
  const remove=button("批量解除关联",()=>unlink([...selected]));
  const download=button("导出关联记录",async()=>{
    if (!browser.ready || download.disabled) return;
    const ticket=version;
    const scope=selected.size?"selected":browser.list.search.trim()||Object.keys(fields().filter).length?"filtered":"all";
    download.disabled=true;
    try {
      const result=await libraryQuery("link_export",{...selectionQuery(),scope,ids:[...selected]},signal);
      if (!currentChoice(ticket)) return;
      const records=(result.records||[]).map(({common_record_id,...r})=>r);
      if (records.length!==(selected.size||matched) || (selected.size && records.some(r=>!selected.has(r.id)))) {
        browser.load();
        throw Error("导出范围已变化，请核对后重试。");
      }
      DNSForms.download("hmengine-dns-records.json",{format:"hmengine-dns-records/2",records});
    } finally { if(currentChoice(ticket))download.disabled=!selected.size&&!matched; }
  });
  actions.append(count);
  if (canWrite)actions.append(matches,showPicked,trim,cancel,move,remove);
  if (editable())actions.append(download);
  const columns=[["name","域名"],["view","视图"],["ttl","TTL"],["owner","负责人"],["project","项目"],
    ["status","状态"],["expires_at","到期时间"]].map(([key,label])=>({key,label}));
  const status=libraryFacet("状态",[["enabled","启用"],["disabled","停用"],["soon","即将到期"],["expired","已到期"]],()=>browser.reset());
  function fields(){
    const filter={};
    for(const [key,choice] of Object.entries({status,view,owner,project})){
      if(choice?.value)filter[key]=JSON.parse(choice.value);
    }
    return {id:item.id,filter};
  }
  function selectionQuery(){
    return {...fields(),search:browser.list.search,sort:browser.list.sort.key,direction:browser.list.sort.direction};
  }
  function currentChoice(ticket){
    return !signal.aborted && browser.ready && version===ticket && host.isConnected;
  }
  function updateSelection(){
    version++;
    const total=selected.size;
    let checked=0;
    for (const box of checks) {
      box.checked=selected.has(box.value);
      if(box.checked) checked++;
    }
    for (const id of outside) if (!selected.has(id)) outside.delete(id);
    const toggle=browser.pager.selectAll;
    toggle.disabled=!checks.length;
    toggle.checked=!!checked && checked===checks.length;
    toggle.indeterminate=checked>0 && checked!==checks.length;
    const inside=total-outside.size;
    matches.hidden=!total || inside>=matched;
    if(canWrite&&!matches.hidden)matches.replaceChildren(...recordMatchActions(matched,outside.size,selectMatches));
    cancel.hidden=showPicked.hidden=!total;
    trim.hidden=!outside.size;
    move.disabled=remove.disabled=!total;
    download.disabled=!total&&!matched;
    download.textContent=recordDownloadLabel(total?"selected":browser.list.search.trim()||Object.keys(fields().filter).length?"filtered":"all",total||matched);
    download.title=total?"仅导出已选关联记录":"导出全部匹配的关联记录";
    count.textContent="匹配 "+matched+" 条"+(total?" · 已选 "+total+" 条 · 筛选内 "+inside+" 条 · 筛选外 "+outside.size+" 条":"");
    count.classList.toggle("outside-count",outside.size>0);
  }
  function render(data,header) {
    checks=[];
    outside=new Set(data.outside||[]);
    matched=data.matched;
    if(canWrite)header.unshift(el("span","选择","visually-hidden"));
    const rows=(data.records||[]).map(r=>{
      const tools=el("div",undefined,"record-row-actions");
      tools.append(button("详情",()=>linkedDomainDetails(r,dialog,item)));
      if(canWrite)tools.append(button("解除关联",()=>unlink([r.id])));
      const jump=button(r.name,()=>libraryJump(r,dialog),"plain library-link");
      jump.title="前往域名与记录 · "+r.name;
      const row=[jump,libraryTextCell(r.view||"默认"),r.ttl,libraryTextCell(r.owner),libraryTextCell(r.project),recordStatusCell(r),
        r.expires_at?recordTime(r.expires_at):"永久",tools];
      if(canWrite) {
        const box=el("input",undefined,"record-selection");
        box.type="checkbox";box.value=r.id;
        box.setAttribute("aria-label","选择 "+r.name+" "+(r.view||"默认"));
        box.onchange=()=>{
          if(box.checked)selected.add(r.id);else selected.delete(r.id);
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
  const browser=libraryBrowser(host,{key:"links",mode:"links",columns,signal,fields:()=>({...fields(),ids:[...selected]}),
    render,toolbar:actions,onLoading(){
      version++;
      count.textContent="";checks=[];matched=0;
      for (const action of [matches,showPicked,trim,cancel])action.hidden=true;
      move.disabled=remove.disabled=download.disabled=true;
    }});
  browser.pager.selectAll.onchange=()=>{
    if(!browser.ready)return;
    for(const box of checks){
      if(browser.pager.selectAll.checked)selected.add(box.value);
      else selected.delete(box.value);
    }
    updateSelection();
  };
  if(!canWrite)browser.pager.selectAll.closest("label").hidden=true;
  if(saved)Object.assign(browser.list,saved.list);
  bar.append(browser.search("搜索域名、负责人、项目或备注"),status);
  host.classList.add("library-references","records-panel");
  host.classList.toggle("can-select",canWrite);
  host.append(summary,bar,browser.result,browser.pager.element,actions);
  updateSelection();
  function remember(){
    return {selected:[...selected],list:{...browser.list},filter:fields().filter};
  }
  libraryPosition.set(dialog,remember);
  signal.addEventListener("abort",()=>libraryPosition.delete(dialog),{once:true});
  // 返回关联清单时先还原筛选条件，再发出查询，避免短暂显示全部记录。
  if (saved?.filter?.status) status.value=JSON.stringify(saved.filter.status);
  if (!saved) browser.load();
  libraryQuery("link_options",{id:item.id},signal).then(options=>{
    if (signal.aborted) return;
    const views=(options.views||[]).map(v=>v.name ?? v);
    view=libraryFacet("视图",[["","默认"],...views.filter(Boolean)],browser.reset);
    owner=libraryFacet("负责人",[["","未填写"],...options.owners],browser.reset);
    project=libraryFacet("项目",[["","未填写"],...options.projects],browser.reset);
    if (saved)for(const [key,field] of Object.entries({view,owner,project})) {
      if (key in saved.filter) field.value=JSON.stringify(saved.filter[key]);
    }
    bar.append(view,owner,project);
    if (saved) browser.load();
  }).catch(err=>{if(!signal.aborted){notice(err.message);if(saved)browser.load();}});
}

function libraryHistory(host, dialog, item, revision, signal, archived=false) {
  const records = el("div", undefined, "library-result library-history");
  const hint = el("p", archived?"按当前节点的审计保留范围查看历史。恢复原项请返回回收站。":"恢复时保留当前关联关系，记录值变更将同步到当前关联的域名。", "help");
  const controls = el("div", undefined, "library-ref-actions");
  const previous = button("上一页", () => show(pageNumber - 1));
  const next = button("下一页", () => show(pageNumber + 1));
  const location = el("span", "", "help");
  let pageNumber = 1;
  controls.append(location, previous, next);
  host.append(hint,records,controls);
  const labels = {
    "common.bind":"建立关联","common.replace":"替换记录值","common.recycle_restore":"从回收站恢复",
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
    const association = el("div",undefined,"library-audit-info");
    const comparison = button("查看关联变化",async()=>{
      comparison.disabled=true;
      try {
        const {detail}=await libraryQuery("history_detail",{id:item.id,event:version.id,expected:revision},signal);
        if (signal.aborted || !association.isConnected || association.closest("dialog")!==motion.top()) return;
        // 加载期间临时禁用的按钮不会被原生 dialog 记录为焦点返回位置。
        comparison.disabled=false;
        comparison.focus({preventScroll:true});
        showHistoryComparison(association,detail,true,item.id);
      } finally {comparison.disabled=false;}
    },"plain");
    association.append(comparison);
    details.append(association);
    const cells = [recordTime(version.time), version.actor, details, impact];
    if (!archived && businessEditable()) {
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
      const {history} = await libraryQuery("history",{id:item.id,page:number,expected:revision},signal);
      if (signal.aborted) return;
      pageNumber = number;
      const columns = ["时间","操作员","变更内容","关联影响"];
      if (!archived && businessEditable()) columns.push("操作");
      const grid = table(columns, (history || []).slice(0,25).map(row));
      if (!history?.length) $(".empty",grid).textContent = "当前后端没有保留此记录的审计历史";
      listMotion.replace(records,grid,{page:number});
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
