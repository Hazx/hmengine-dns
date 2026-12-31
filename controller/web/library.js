// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

"use strict";

const libraryDisabledHint = "停用后不能建立新关联。已关联的域名仍正常解析，并随记录值的修改而更新。";


function requestLibraryPage(signal) {
  const {search, filters, sort, page, size, selected} = commonList;
  return libraryCall("query", {search, filter: filters, sort: sort.key, direction: sort.direction, page, size, ids:[...selected]}, signal);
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
      const label = button("同值", () => compareLibrary(item), "badge neutral library-duplicate");
      label.title = "查看同类型、同解析值的常用记录";
      cell.append(label);
    }
    return cell;
  }
  if (key === "type") return badge(item.type);
  if (key === "references") {
    const count = button(item.references.toLocaleString(), () => libraryDetails(item.id, "links"), "common-count");
    count.classList.toggle("zero", item.references === 0);
    if (item.stats) libraryStatsTrigger(count,item);
    else count.title = "查看关联域名记录";
    return count;
  }
  if (key === "status") {
    const label = el("span", libraryFact(item, "disabled"), "badge " + (item.disabled ? "neutral" : "good"));
    if (item.disabled) label.title = libraryDisabledHint;
    return label;
  }
  if (key === "created_at" || key === "updated_at") return recordTime(item[key]);
  const cell = el("span", item[key] || "—");
  cell.title = item[key] || "";
  return cell;
}

function libraryActions(item) {
  if (!businessEditable()) return button("详情",()=>libraryDetails(item.id));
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

// 相邻行共用一个浮层。切换行时交接锚点和内容，不必等待上一行的移出动画。
const libraryStatsPopup = el("dl",undefined,"library-stats-popover");
libraryStatsPopup.setAttribute("role","tooltip");
libraryStatsPopup.hidden=true;
let releaseStatsPopup;
function libraryStatsTrigger(count, item) {
  const stats = item.stats;
  if (!stats) return;
  const pairs = [["全部关联",item.references],["启用且未到期",stats.enabled],["其中即将到期",stats.soon],
    ["停用",stats.disabled],["已到期",stats.expired],["回收站历史关联",stats.recycled],
    ["涉及项目",stats.projects],["涉及视图",stats.views]];
  count.setAttribute("aria-label","查看关联域名记录 · "+pairs.map(([label,n])=>label+" "+(n||0)).join("，"));
  let hide,leave;
  const deferHide=()=>{clearTimeout(leave);leave=setTimeout(()=>hide?.(),150);};
  function show(){
    clearTimeout(leave);
    if (!count.isConnected || hide) return;
    releaseStatsPopup?.();
    const pop=libraryStatsPopup;
    pop.replaceChildren();
    for (const [label,n] of pairs) pop.append(el("dt",label),el("dd",(n||0).toLocaleString()));
    // 脱离表格的滚动裁剪区域；两侧均放不下时在较宽裕的一侧滚动查看。
    if(!pop.isConnected)document.body.append(pop);
    motion.visible(pop,true,"hint");
    pop.style.maxHeight="";
    pop.scrollTop=0;
    const rect=count.getBoundingClientRect(),height=document.documentElement.clientHeight;
    const above=rect.top-14,below=height-rect.bottom-14;
    const up=above>=pop.offsetHeight||above>below;
    pop.style.maxHeight=Math.max(0,up?above:below)+"px";
    pop.style.left=Math.max(8,Math.min(rect.left-40,document.documentElement.clientWidth-pop.offsetWidth-8))+"px";
    pop.style.top=Math.max(8,up?rect.top-pop.offsetHeight-6:rect.bottom+6)+"px";
    const scope=new AbortController();
    function release(){
      clearTimeout(leave);
      scope.abort();
      hide=releaseStatsPopup=undefined;
    }
    releaseStatsPopup=release;
    hide=()=>{
      release();
      motion.visible(pop,false,"hint",()=>pop.remove());
    };
    const options={capture:true,signal:scope.signal};
    pop.addEventListener("pointerenter",()=>clearTimeout(leave),{signal:scope.signal});
    pop.addEventListener("pointerleave",deferHide,{signal:scope.signal});
    document.addEventListener("scroll",event=>{if(event.target!==pop)hide?.();},options);
    count.addEventListener("keydown",event=>{
      if(pop.scrollHeight<=pop.clientHeight||!["ArrowUp","ArrowDown"].includes(event.key))return;
      event.preventDefault();
      pop.scrollTop+=event.key==="ArrowUp"?-48:48;
    },options);
    window.addEventListener("resize",hide,options);
    document.addEventListener("keydown",e=>{ if (e.key==="Escape") hide?.(); },options);
    pageController.signal.addEventListener("abort",hide,{signal:scope.signal});
    const watch = new MutationObserver(()=>{if (!count.isConnected) hide?.();});
    watch.observe($("#content"), {childList:true,subtree:true});
    scope.signal.addEventListener("abort",()=>watch.disconnect(),{once:true});
  }
  count.addEventListener("pointerenter",event=>{if(event.pointerType!=="touch")show();});
  count.addEventListener("focus",show);
  count.addEventListener("pointerleave",deferHide);
  for (const name of ["blur","click"]) count.addEventListener(name,()=>hide?.());
}

// 关联域名和常用记录的选择清单共用同一套移除规则，不触碰实际数据。
function librarySelection(items, selected, outside, redraw, domains = false) {
  const dialog = recordModal(domains ? "已选关联域名" : "已选常用记录",false,"wide");
  const summary=el("p",undefined,"help");
  const tableHost=el("div");
  const remove=button("移除筛选外记录",()=>{
    for(const id of outside)selected.delete(id);
    update();
  });
  function update() {
    redraw();
    if (!selected.size) return dialog.close();
    const rows=items.filter(r=>selected.has(r.id));
    const extra=rows.filter(r=>outside.has(r.id)).length;
    summary.textContent="已选 "+rows.length+" 条 · 当前筛选内 "+(rows.length-extra)+" 条 · 筛选外 "+extra+" 条";
    remove.hidden=!extra;
    const labels=[domains?"域名":"名称",domains?"视图":"类型","记录值","项目","负责人","范围","操作"];
    tableHost.replaceChildren(libraryTable(labels,rows,r=>[
      r.name || "—",domains?(r.view||"默认"):r.type,r.value,r.project||"—",r.owner||"—",
      outside.has(r.id)?el("span","筛选外","badge warn"):"筛选内",
      button("移除",()=>{selected.delete(r.id);update();}),
    ]));
  }
  dialog.append(summary,tableHost,remove);
  update();
}

function libraryIdentity(item) {
  return [item.name,item.value,item.project || "未填写项目",item.owner || "未填写负责人",item.id.slice(0,8)]
    .filter(Boolean).join(" · ");
}
function libraryShortID(item) {
  const code=el("code",item.id.slice(0,8));
  code.title=item.id;
  return code;
}

function compareLibrary(item) {
  const dialog=commonWindow("同值常用记录","library","wide");
  dialog.dataset.tab="same";
  const signal=libraryLifetime(dialog);
  const host=el("div",undefined,"library-pane library-same");
  const enabled=businessEditable(), revision=state.revision;
  const selected=new Set([item.id]);
  const toolbar=el("div",undefined,"library-ref-actions");
  const title=el("span",item.type+" · "+item.value);
  const merge=button("合并所选",()=>{
    if (!browser.ready || selected.size<2) return;
    requireBusinessWrite();
    dialog.close();
    return libraryMerge([...selected]);
  },"primary");
  function update() {
    merge.textContent="合并所选 "+selected.size+" 条";
    merge.disabled=selected.size<2;
  }
  toolbar.append(title);
  if (enabled)toolbar.append(merge);
  const columns=[["name","名称"],["value","记录值"],["project","项目"],["owner","负责人"],
    ["references","关联数量"],["status","状态"]].map(([key,label])=>({key,label}));
  function render(data,headers) {
    if (data.revision!==revision) throw Error("常用记录已变更，请刷新列表后重新查看。");
    if(enabled)headers.unshift("选择");
    const rows=data.common_records.map(entry=>{
      const cells=[libraryTextCell(entry.name),libraryTextCell(entry.value),libraryTextCell(entry.project),
        libraryTextCell(entry.owner),entry.references,libraryCell({key:"status"},entry),libraryShortID(entry)];
      if(enabled){
        const box=el("input",undefined,"record-selection");
        box.type="checkbox";box.value=entry.id;box.checked=selected.has(entry.id);
        box.setAttribute("aria-label","选择 "+libraryIdentity(entry));
        box.onchange=()=>{if(box.checked)selected.add(entry.id);else selected.delete(entry.id);update();};
        cells.unshift(box);
      }
      return cells;
    });
    update();
    return table([...headers,"ID"],rows);
  }
  const browser=libraryBrowser(host,{key:"duplicates",mode:"",columns,signal,render,toolbar,
    fields:()=>({same_value:item.id})});
  host.append(toolbar, browser.result,browser.pager.element);
  dialog.append(host);
  showCommon(dialog);
  browser.load();
}

function libraryPage() {
  const list = commonList;
  list.filters ||= {};
  const signal = pageController.signal;
  const counts = el("div",undefined,"domain-counts record-summary");
  let timer, pending, serial = 0, picked = 0, ready = false;
  const search = searchBox("搜索名称、记录、负责人、项目或备注",list.search,value=>{
    list.search=value;
    list.page=1;
    load(300);
  });
  $("input",search).title="支持 name:、ip:（含 CIDR）、domain:、owner:、project: 精确查询";
  const filter=button("筛选",async()=>{
    const ticket=serial;
    const data=await libraryQuery("options");
    if (currentPage(ticket) && ready) libraryFilters(data,filter,applyFilter);
  });
  const reset=button("重置",()=>{
    list.search=$("input",search).value="";
    applyFilter({});
  },"plain");
  const actions=[search,filter],chips=el("div");
  const add=button("添加常用记录",()=>editLibrary(),"primary");
  if (businessEditable()) actions.push(add);
  const columns=columnButton(paint,list);
  actions.push(columns);
  const selection=el("div");
  selection.setAttribute("aria-live","polite");
  const batch=button("批量操作",()=>{if (ready) libraryBatch();});
  const recycle=button("回收站",()=>openCommonRecycle());
  const find=button("查找与替换",()=>{if(ready)libraryReplace([...list.selected],state.revision,state.outside||[]);});
  const download=button("导出记录",async()=>{
    if (!ready || !editable() || download.disabled) return;
    const ticket=serial, choice=picked;
    const {count,scope}=exportScope();
    if (!count) return;
    download.disabled=true;
    try {
      const {common_records}=await libraryQuery("export",{...selectionQuery(),scope});
      if (!currentPage(ticket,choice)) return;
      if (!Array.isArray(common_records)||common_records.length!==count||
          (scope==="selected"&&common_records.some(item=>!list.selected.has(item.id)))) {
        load();
        throw Error("导出范围已变化，请核对后重试。");
      }
      DNSForms.download("hmengine-dns-common_records.json",{format:"hmengine-dns-common-records/1",common_records});
    } finally {
      if (currentPage(ticket,choice)) download.disabled=!ready||!exportScope().count;
    }
  });

  const file=el("input");
  const upload=button("导入常用记录",()=>file.click());
  if (businessEditable()) {
    file.id="record-import-file";
    file.type="file";
    file.accept=".json";
    file.hidden=true;
    file.onchange=async()=>{
      const chosen=file.files[0];file.value="";
      if (!chosen || !ready) return;
      const ticket=serial, revision=state.revision;
      try {
        if(chosen.size>8*1024*1024)throw Error("文件超过 8 MB，请拆分后导入。");
        const data=JSON.parse(await chosen.text());
        if (!currentPage(ticket)) return;
        if ($("dialog[open]")) throw Error("请关闭当前窗口后重新导入。");
        await libraryChange({action:"import",import:data},{revision,hold:true});
      } catch(err) {
        if (!signal.aborted) notice(err instanceof SyntaxError?"请选择有效的常用记录 JSON 文件。":err.message);
      }
    };
    actions.push(file);
  }
  const more=ui.more(businessEditable()?[upload,download,find,recycle]:editable()?[download]:[]);
  actions.push(more);
  const box=panel("常用记录",actions);
  box.classList.add("records-panel","domain-panel","library-panel");
  const heading=el("div",undefined,"domain-heading");
  const toolbar=$(".toolbar",box);
  heading.append($("h2",toolbar),counts);
  toolbar.prepend(heading);
  const rows=el("div",undefined,"record-table");
  const pager=recordPager(()=>load(),list);
  box.append(chips,rows,pager.element);
  $("#content").append(ui.batchRegion(box,selection));
  const queryNotice=recordQueryNotice(rows,pager,selection,()=>load(),list,()=>reset.click());
  signal.addEventListener("abort",()=>{
    clearTimeout(timer); pending?.abort();
  },{once:true});
  function currentPage(ticket,choice=picked) {
    return !signal.aborted && box.isConnected && ticket===serial && choice===picked;
  }
  function applyFilter(next) {
    list.filters=next;
    list.page=1;
    load();
  }
  function exportScope() {
    if(list.selected.size)return {count:list.selected.size,scope:"selected"};
    if(list.search.trim()||Object.keys(list.filters).length)return {count:state.matched,scope:"filtered"};
    return {count:state.total,scope:"all"};
  }
  function selectionQuery() {
    return {ids:[...list.selected],search:list.search,filter:list.filters,sort:list.sort.key,direction:list.sort.direction};
  }
  function loading() {
    queryNotice.pending();
    ready=false;ui.closeMenu();more.inert=true;
    rows.inert=selection.inert=counts.inert=true;pager.busy(true);
    filter.disabled=batch.disabled=download.disabled=columns.disabled=pager.selectAll.disabled=true;
    add.disabled=recycle.disabled=upload.disabled=true;
    recordFilters(chips,filter,search,list,()=>applyFilter(list.filters),()=>reset.click());
  }
  function failed(message) {
    loading();
    queryNotice.failed(message);
  }
  function load(delay=0) {
    clearTimeout(timer);
    pending?.abort();
    const ticket=++serial;
    loading();
    timer=setTimeout(async()=>{
      if (!currentPage(ticket)) return;
      pending=new AbortController();
      try {
        const next=await requestLibraryPage(pending.signal);
        if (!currentPage(ticket)) return;
        state=next;
        ready=true;
        paint();
        markUpdated();
      } catch(err) {
        if(err.name==="AbortError"||!currentPage(ticket))return;
        if(err.status===403)rows.replaceChildren();
        failed(err.message);
      }
    },delay);
  }

  function sort(key) {
    list.sort = {key, direction: list.sort.key === key && list.sort.direction === "asc" ? "desc" : "asc"};
    try { desk.prefs.setItem(list.prefix + "sort", JSON.stringify(list.sort)); } catch {}
    list.page = 1;
    load();
  }

  function updateSelection() {
    if(!ready||!currentPage(serial))return;
    const selected=list.selected;
    const checks=rows.querySelectorAll("input.record-selection");
    let checked=0;
    for(const input of checks){
      input.checked=selected.has(input.value);
      if(input.checked)checked++;
    }
    const toggle=pager.selectAll;
    toggle.disabled=!businessEditable()||!checks.length;
    toggle.checked=!!checked && checked===checks.length;
    toggle.indeterminate=checked>0 && checked!==checks.length;
    const {scope,count}=exportScope();
    download.textContent=recordDownloadLabel(scope,count);
    download.disabled=!count;
    download.title={selected:"仅导出勾选的记录",filtered:"导出全部筛选结果（含其他页）",all:"导出全部常用记录"}[scope];
    const ticket=serial, choice=++picked;
    const valid=()=>ready&&currentPage(ticket,choice);
    state.outside=(state.outside||[]).filter(id=>selected.has(id));
    download.hidden=!!selected.size&&businessEditable();
    if(!download.hidden)return interactions.bar(selection);
    const extra=state.outside.length, inside=selected.size-extra;
    const commands=[batch,button(download.textContent,()=>download.click())],choices=[];
    const view=async()=>{
      const result=await libraryQuery("selection",selectionQuery());
      if(!valid())return;
      state.outside=result.outside||[];
      librarySelection(result.common_records,selected,new Set(state.outside),updateSelection);
    };
    const removeOutside=()=>{
      for(const id of state.outside)selected.delete(id);
      updateSelection();
    };
    if(inside<state.matched) {
      choices.push(...recordMatchActions(state.matched,extra,async append=>{
        const result=await libraryQuery("ids",{search:list.search,filter:list.filters});
        if(!valid())return;
        if(result.ids.length!==state.matched){load();throw Error("匹配结果已变化，请重新选择。");}
        if(!append)selected.clear();
        for(const id of result.ids)selected.add(id);
        updateSelection();
      }));
    }
    interactions.bar(selection,ui.batch({count:selected.size,offPage:selected.size-checked,outside:extra,actions:commands,choices,view,removeOutside,clear:()=>{selected.clear();updateSelection();}}));
  }

  pager.selectAll.onchange=()=>{
    if(!ready)return;
    for(const row of state.common_records) {
      if(pager.selectAll.checked) list.selected.add(row.id);
      else list.selected.delete(row.id);
    }
    updateSelection();
  };

  function paint() {
    if (!ready || !currentPage(serial)) return;
    if (list.revision !== state.revision) {
      list.selected.clear();
      list.revision = state.revision;
    }
    list.page = state.page;
    const active = new Set(Object.keys(list.filters).map(key =>
      key === "minRefs" || key === "maxRefs" ? "references" : key.replace(/(From|To)$/, ""),
    )).size;
    more.inert=false;
    recordFilters(chips,filter,search,list,()=>applyFilter(list.filters),()=>reset.click());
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
    recordTableLayout(grid,list,visible,state.matched,"常用记录",()=>editLibrary(),()=>reset.click(),sort);
    $(".record-select-all",pager.element).hidden=!businessEditable();
    queryNotice.loaded();
    listMotion.replace(rows,grid,list,state.common_records);
    rows.inert = selection.inert = counts.inert = pager.element.hidden = columns.disabled = filter.disabled = false;
    batch.disabled = add.disabled = recycle.disabled = upload.disabled = !businessEditable();
    pager.update(Math.max(1, Math.ceil(state.matched / list.size)));
    updateSelection();
  }
  if(state.queryError)failed(state.queryError);
  else {ready=true;paint();resumeLibraryJump();}
}

function libraryFilters(data, filterButton, apply) {
  const dialog = recordModal("筛选常用记录");
  ui.filterSummary(dialog,filterButton);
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
  const group = el("div", undefined, "full library-ref-condition");
  const range = el("div", undefined, "library-limits");
  const hint = el("span","选择数量条件后填写数值");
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
  range.append(hint,first,separator,last);
  const select = $("select", condition);
  select.onchange = () => {
    hint.hidden = !!select.value;
    first.hidden = first.disabled = !select.value;
    last.hidden = last.disabled = separator.hidden = select.value !== "between";
    first.setAttribute("aria-label", select.value==="between" ? "最小关联数量" : "关联数量");
    first.min = select.value === "less" ? 1 : 0;
  };
  select.onchange();
  group.append(condition,range);
  form.append(group);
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
  dialog.append(ui.drawerForm(form));
}

async function editLibrary(id = "", copy = false, detail) {
  requireBusinessWrite();
  const target = current, group = managementKey, life = pageController.signal;
  const initial = id ? await libraryQuery("detail",{id,latest:true}) : {revision:state.revision};
  if (life.aborted || target !== current || group !== managementKey || motion.top() !== detail?.closest("dialog")) return;
  if (id && !initial.record) throw Error("常用记录已不存在，请刷新后重试。");
  const existing = !!id && !copy;
  const key = existing ? id : newID();
  const editor = $("#editor"), form = $("#edit-form");
  const submit = $("button[type=submit]",form);
  const scope = new AbortController(), signal = scope.signal;
  let stop = () => {};
  life.addEventListener("abort",()=>scope.abort(),{signal});
  signal.addEventListener("abort",()=>stop(),{once:true});
  editor.addEventListener("close",()=>scope.abort(),{once:true});

  function render(snapshot,draft) {
    stop();
    const {record:original,revision} = snapshot;
    const grid = el("div",undefined,"form-grid record-edit-grid");
    const name = field("名称 / 可选","name",draft.name);
    const kind = recordSelect("记录类型","type",recordTypes.map(t=>[t,t+" 记录"]),draft.type);
    const type = $("select",kind);
    const value = recordEditor.valueControl(type, draft, {});
    if (copy) {
      const summary = el("div",undefined,"record-copy full");
      const line = el("div"), label = el("label"), enabled = el("input");
      enabled.type = "checkbox";
      enabled.name = "enabled";
      enabled.checked = !draft.disabled;
      label.append(enabled,"启用");
      line.append(el("strong","复制自 "+(original.name||original.value)),label);
      summary.append(line, el("p","复制后将生成独立的常用记录，不复制原有关联。"));
      grid.append(summary);
    }
    ui.group(grid,"记录信息");
    grid.append(name,kind);
    if (existing && original.references) {
      type.disabled = true;
      grid.append(el("small","已关联 "+original.references+" 条域名记录。修改记录值将同步更新这些域名，解除全部关联后才可修改类型。","full library-info"));
    }
    grid.append(value.box);
    const feedback = recordEditor.editorFeedback(grid,draft);
    let busy = false, blocked = false;
    const previewTask = ui.previewTask(grid,400);
    const active = () => !signal.aborted && editor.open && grid.isConnected && target === current && group === managementKey;
    function read() {
      const v = Object.fromEntries(new FormData(form));
      return {id:key,name:v.name.trim(),type:type.value,value:value.input.value,
        owner:v.owner,project:v.project,remark:v.remark,disabled:copy ? !v.enabled : !!draft.disabled};
    }
    const command = record => ({action:existing?"edit":"create",record});
    function show(level,...items) {
      feedback.fieldError();
      blocked = level === "error";
      feedback.preview(level,...items);
      submit.disabled = busy || blocked || !businessEditable();
    }
    function valueError(hint,focus) {
      blocked = submit.disabled = true;
      feedback.preview("");
      feedback.fieldError(value.input,hint,focus);
    }
    function showError(message,focus=false) {
      const hint = recordEditor.valueHint(type.value,message);
      if (hint) valueError(hint,focus);
      else show("error",message.replace(key,"当前常用记录"));
    }
    const cancelPreview = () => previewTask.cancel();
    stop = cancelPreview;
    async function lock(task) {
      if (!active() || busy) return;
      busy = grid.inert = submit.disabled = true;
      cancelPreview();
      try {
        await task();
      } catch (err) {
        if (!active() || err.name === "AbortError") return;
        if (feedback.managementError(err)) return show("");
        if (err.status === 400) showError(err.message,true);
        else notice(err.message);
      } finally {
        grid.inert = busy = false;
        if (active()) submit.disabled = blocked || !businessEditable();
      }
    }
    const impact = button("查看影响范围",()=>save(false));
    const conflicts = button("查看冲突与处理",()=>save(false));
    const recheck = button("核对最新数据",()=>lock(()=>rebase(read(),false)));
    const restoreType = button("采用当前类型和记录值",()=>render(snapshot,{...read(),type:original.type,value:original.value}));
    function preview(event) {
      if (recordEditor.metadata.has(event?.target.name) || event?.target.name === "name") return;
      if (!active() || busy) return;
      if (existing && original.references && draft.type!==original.type) {
        cancelPreview();
        return show("error","当前已有域名使用此记录，无法更改类型。请保留服务器的类型和记录值后重新编辑。",restoreType);
      }
      const fields = [type.value,value.input.value,$("[name=enabled]",grid)?.checked,!!$(":invalid",grid)];
      const changed = previewTask.schedule(fields,async (signal,current)=>{
        if (!active() || busy) return;
        if ($(":invalid",grid)) return show("");
        const record = read();
        if (!record.value.trim() || (existing && original.type===record.type &&
            original.value===record.value && !!original.disabled===record.disabled)) return show("");
        try {
          const p = await libraryCall("preview",{...command(record),id:newID(),expected:revision},signal);
          if (!active() || !current()) return;
          const lines = [];
          if (p.affected) lines.push("涉及 "+p.affected+" 条关联记录，启用 "+p.enabled+" 条，停用 "+p.disabled+" 条，已到期 "+p.expired+" 条。");
          if (p.expired_conflicts?.length) lines.push("与 "+p.expired_conflicts.length+" 条已到期的域名记录冲突。");
          if (p.conflicts?.length) lines.push("与 "+p.conflicts.length+" 条有效域名记录冲突，请先处理。");
          lines.push(...(p.warnings||[]));
          if (lines.length || p.blocked) {
            const more = p.blocked || p.expired_conflicts?.length ? conflicts : impact;
            show(p.blocked && !p.expired_conflicts?.length ? "error" : "warning",
              ...lines.slice(0,3),more);
          } else show("");
        } catch (err) {
          if (!active() || !current()) return;
          if (feedback.managementError(err)) return show("");
          if (err.status === 400) showError(err.message);
          else if (err.status === 409) show("warning","记录或关联范围已变化，草稿已保留。",recheck);
          else show("warning","暂时无法预检，保存时将重新校验。");
        }
      });
      if (changed && event?.target === type) show("");
    }
    async function rebase(record, retry) {
      const latest = existing ? await libraryQuery("detail",{id,latest:true},signal) :
        await libraryQuery("",{page:1,size:25},signal);
      if (!active()) return;
      if (latest.revision===revision) {
        show("warning","影响范围已变化，请核对后重新保存。");
        return;
      }
      if (existing) {
        const plan = recordEditor.mergePlan(original,latest.record,record,libraryFacts,["type","value"]);
        if (plan.some(r=>r.fromServer)) {
          recordEditor.mergeDialog(plan,original,latest.record,record,merged=>{
            if (active()) render(latest,merged);
          },libraryFact);
          return;
        }
      }
      const next = render(existing ? latest : {...initial,revision:latest.revision},record);
      if (retry) await next();
      else notice("已保留草稿并重新载入关联范围，请核对后保存。",true);
    }
    function save(direct) {
      return lock(async()=>{
        requireBusinessWrite();
        const record = read();
        if (!record.value.trim()) return valueError("请填写有效的记录值。",true);
        try {
          await libraryChange(command(record),{
            revision,parent:editor,parents:detail ? [detail.closest("dialog")] : [],direct,
            onConflict:()=>lock(()=>rebase(record,false)),
          });
        } catch(err) {
          if (err.status===409 && direct && active()) return rebase(record,true);
          throw err;
        }
      });
    }
    grid.addEventListener("input",preview);
    $("#edit-title").textContent = copy?"复制常用记录":existing?"编辑常用记录":"添加常用记录";
    $("#edit-fields").replaceChildren(grid);
    form.onsubmit = event=>{
      event.preventDefault();
      if (!submit.disabled) void save(true);
    };
    if (!editor.open) {
      openEditor(true,existing?id:"","保存常用记录");
      ui.drawerDraft(editor,()=>recordEditor.drawerValues(editor));
      if (copy) $("input",name).select();
    }
    preview();
    return ()=>!blocked && form.reportValidity() && save(false);
  }
  const original = initial.record;
  render(initial,{name:"",type:"A",value:"",...original});
}

const libraryLabels = {
  bind:"建立关联", replace:"替换常用记录值", recycle_restore:"从回收站恢复", recycle_retention:"修改常用记录保留期限",
  create: "添加常用记录", edit: "修改常用记录", restore: "恢复常用记录", import: "导入常用记录",
  enable: "启用", disable: "停用", delete: "删除", owner: "修改负责人", project: "修改项目",
  merge: "合并常用记录", unlink: "解除关联", relink: "变更关联",
};

function libraryBatch() {
  requireBusinessWrite();
  const ids = [...commonList.selected], revision = state.revision;
  const outsideIDs=[...(state.outside||[])];
  const dialog = $("#record-batch");
  const actions = $("#record-batch-actions");
  $("#record-batch-title").textContent = "批量操作 " + ids.length + " 条常用记录";
  if(!ids.length)return notice("请先选择常用记录。");
  const commands = ["enable", "disable", "owner", "project", "merge", "delete"].map(action => {
    const item = button(libraryLabels[action], async () => {
      dialog.close();
      if (state?.revision !== revision) throw Error("常用记录已变化，请重新选择。");
      if (action === "merge") return libraryMerge(ids,outsideIDs);
      if (action === "owner" || action === "project") return libraryAttribute(action, ids);
      return libraryChange({action, ids}, {hold: true,outsideIDs});
    }, action === "delete" ? "danger" : "");
    item.disabled = action==="merge" && ids.length<2;
    return item;
  });
  actions.replaceChildren(...commands, button("取消", () => dialog.close(), "batch-cancel"));
  dialog.oncancel = null;
  dialog.onclose = () => { motion.afterExit(dialog,()=>actions.replaceChildren()); };
  motion.open(dialog);
  syncMessageSurface();
}

function libraryAttribute(action, ids) {
  const revision = state.revision;
  const dialog = recordModal(libraryLabels[action],false,"center");
  const input = field(action === "owner" ? "负责人" : "项目", "text", "", "textarea", true);
  const content = $("textarea", input);
  content.rows = 1;
  input.classList.add("record-metadata-field");
  const actions = el("div", undefined, "dialog-actions");
  const preview = button("预览变更", async () => {
    preview.disabled = true;
    try {
      await libraryChange({action, ids, text: content.value}, {hold: true, parent: dialog, revision, outsideIDs:state.outside||[]});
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
    listMotion.replace(body,table(head,items.slice(offset,offset+list.size).map(row)),list);
    body.scrollTop = 0;
    pager.update(Math.max(1, Math.ceil(items.length/list.size)));
  }
  wrap.append(body);
  if (items.length > 25) wrap.append(pager.element);
  draw();
  return wrap;
}

async function libraryMerge(ids,outsideIDs=[]) {
  const signal = pageController.signal, revision = state.revision;
  const {common_records: items} = await libraryQuery("selection", {ids});
  if (signal.aborted || revision !== state.revision || $("dialog[open]")) return;
  if (items.length !== ids.length) throw Error("常用记录已变化，请刷新后重新选择。");
  const eligible = items.filter(item=>!item.disabled);
  if (!eligible.length) throw Error("至少需要一条启用的常用记录作为合并目标。");
  let target = eligible.length===1 ? eligible[0] : null;
  const dialog = recordModal("合并常用记录",false,"wide");
  const result = el("p", undefined, "help");
  const references = items.reduce((n, item) => n + item.references, 0);
  function showTarget() {
    submit.disabled = !target;
    result.textContent = target ?
      "保留「" + (target.name || target.value) + "」 · "+(target.project||"未填写项目")+" · "+(target.owner||"未填写负责人")+" · "+target.id.slice(0,8)+"，合并后共关联 " + references + " 条域名记录。" :
      "请明确选择一条启用记录作为合并后的保留项。";
  }
  const candidates = libraryTable(
    ["保留", "名称", "类型", "记录", "负责人", "项目", "备注", "关联数量", "ID"], items, item => {
      const radio = el("input", undefined, "library-target");
      radio.type = "radio";
      radio.name = "keep";
      radio.disabled = !!item.disabled;
      radio.checked = target?.id === item.id;
      radio.setAttribute("aria-label", "保留 " + libraryIdentity(item));
      radio.onchange = () => { target = item; showTarget(); };
      return [radio, item.name || item.value, item.type, item.value, item.owner || "—", item.project || "—",
        item.remark || "—", item.references,libraryShortID(item)];
    });
  const actions = el("div", undefined, "dialog-actions");
  const submit = button("预览合并", () => target &&
    libraryChange({action:"merge", ids, target:target.id}, {parent:dialog, revision, hold:true,outsideIDs,targetItem:target}), "primary");
  actions.append(button("取消", () => dialog.close()), submit);
  showTarget();
  dialog.append(el("p","仅可合并同类型且解析值相同的记录。请选择启用的保留项，合并后沿用其名称、负责人、项目和备注。","help"),
    candidates, result, actions);
  ui.drawerDraft(dialog,()=>target?.id);
}

function libraryItemPreview(parent, command, preview) {
  const items = preview.items;
  const outside = new Set(preview.outside_ids);
  function identity(r) {
    const name = el("span",r.name || r.value);
    name.title=libraryIdentity(r);
    if(outside.has(r.id))name.append(" ",el("span","筛选外","badge warn"));
    return name;
  }
  if (!items?.length) return;
  if (preview.blocked) {
    const restricted = items.filter(item => item.references);
    parent.append(el("h3", "受限项 · " + restricted.length + " 条"),
      libraryTable(["名称", "类型", "记录", "项目", "关联数量"], restricted, ({before:r, references}) =>
        [identity(r), r.type, r.value, r.project || "—", references]));
    return;
  }
  if (command.action === "merge") {
    parent.append(el("p", "合并后，保留项将关联 " + preview.after_references + " 条域名记录。其他选中项将移至回收站。", "help"),
      libraryTable(["处理", "名称", "类型", "记录", "负责人", "项目", "备注", "关联数量"], items, ({before:r, references}) =>
        [r.id === command.target ? badge("保留",true) : badge("合并"), identity(r), r.type, r.value,
          r.owner || "—", r.project || "—", r.remark || "—", references]));
    return;
  }
  const newlyDisabled = items.filter(row => row.after?.disabled && !row.before?.disabled);
  if (newlyDisabled.length) {
    const count = newlyDisabled.reduce((n, row) => n + row.references, 0);
    parent.append(el("p",count?"停用后不能建立新关联。已关联的 "+count+" 条域名记录仍正常解析，并随记录值的修改而更新。":"当前没有关联域名。确认后，新增和编辑域名时不能再选择这条常用记录。","library-info"));
  }
  if (["edit","restore"].includes(command.action)) {
    const {before, after} = items[0];
    const fields = [["name","名称"],["type","类型"],["value","记录值"],["owner","负责人"],
      ["project","项目"],["remark","备注"],["disabled","状态"]];
    parent.append(el("h3", before.name || before.value),
      libraryTable(["字段", "变更前", "变更后"],
        fields.filter(([key]) => (before[key] ?? "") !== (after[key] ?? "")),
        ([key,title]) => [title, libraryFact(before,key), libraryFact(after,key)]));
    if (command.action === "restore") {
      parent.append(el("p", "恢复仅更新常用记录及当前关联的域名值，保留现有的关联关系。", "help"));
    }
    return;
  }
  const key = command.action;
  if (key === "owner" || key === "project") {
    const title = key === "owner" ? "负责人" : "项目";
    parent.append(libraryTable(["名称", "记录", "原"+title, "新"+title], items, ({before, after}) =>
      [identity(before), before.value, before[key] || "—", after[key] || "（清空）"]));
    return;
  }
  const creating=command.action==="create" && command.ids?.length;
  parent.append(libraryTable(["名称", "类型", "记录", "项目", creating?"计划关联":"关联数量"], items, row => {
    const r = row.before || row.after;
    return [identity(r), r.type, r.value, r.project || "—", creating?preview.affected:row.references];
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
  onConflict, outsideIDs = [],
} = {}) {
  requireBusinessWrite();
  if ($("#record-review").open) return;
  const signal = pageController.signal;
  const target = current, group = managementKey, ticket = ++libraryPreviewSerial;
  const origin = parent?.id === "editor" ? $("#edit-fields .form-grid", parent) : parent?.firstElementChild;
  const section=ui.detailGuard(parent);
  const valid = () => section() && !signal.aborted && ticket === libraryPreviewSerial && target === current &&
    group === managementKey && (!parent || (parent.open && origin?.isConnected));
  const listRevision = state?.revision;
  const checkRevision = () => {
    if ((parent?.id === "editor" ? listRevision : revision) !== state?.revision) throw Error("常用记录或关联范围已变化，请重新预览。");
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
  const chosen = new Set(change.ids || []);
  preview.outside_ids = outsideIDs.filter(id => chosen.has(id));
  let comparison;
  if (change.action === "restore" && !preview.blocked) {
    comparison = await libraryQuery("history_detail", {
      id:change.record.id, event:change.event, before:change.before, expected:revision,
    }, signal);
    if (!valid()) return;
  }
  let pending = false;
  async function commit(review) {
    if (pending || !valid() || (review && !review.open)) return;
    requireBusinessWrite();
    checkRevision();
    pending = true;
    try {
      await submitRecordCommand({...command, token:preview.token}, preview, signal, libraryCall, libraryQuery);
      if (signal.aborted || target !== current || group !== managementKey) return;
      if (valid()) {
        review?.close();
        parent?.close();
      }
      for (const ancestor of parents) ancestor?.close();
      commonList.selected.clear();
      notice(change.action==="recycle_retention" ? "常用记录保留期限已更新。" :
        title + "成功，本次变更 " + preview.changed + " 条记录。", true);
      const changed=page==="records"?preview.rows:preview.items;
      await listMotion.commit(changed,{compare:change.action==="import"}).catch(err => notice("变更已提交，刷新失败：" + err.message));
    } finally {
      pending = false;
    }
  }

  const longPress = hold || preview.hold || preview.affected > 0 || preview.outside_ids.length > 0;
  const duplicates = preview.duplicates || [];
  if (direct && !preview.blocked && !longPress && !preview.warnings?.length && !duplicates.length) return commit();
  const conflict = preview.conflicts?.length || preview.expired_conflicts?.length;
  const brief = ["enable","disable","delete","recycle_retention"].includes(change.action) &&
    preview.changed <= 1 && !preview.blocked && !preview.affected && !preview.warnings?.length && !preview.outside_ids.length;
  const dialog = recordModal(preview.blocked ? (conflict ? "关联域名冲突" : "无法提交常用记录") : title + "预览", true, brief ? "center" : "wide");
  const content = el("div", undefined, "library-review");
  if(change.action==="replace")content.append(el("p",change.all?"查找范围 · 全部常用记录（忽略搜索和筛选）":"查找范围 · "+change.ids.length+" 条指定记录",change.all?"domain-warnings":"help"));
  if (preview.ptr_follow && !preview.blocked) {
    const linked=change.ptr_mode==="follow";
    content.append(button((linked?"保留原 PTR":"同时更新关联 PTR")+"（"+preview.ptr_follow+" 条）",()=>{
      dialog.close();
      return libraryChange({...change,ptr_mode:linked?"":"follow"},{parent,parents,revision,hold,sourceItem,targetItem,onConflict,outsideIDs});
    }));
  }
  if (preview.outside_ids.length) {
    content.append(el("p","已选范围中含 "+preview.outside_ids.length+" 条筛选外记录，请核对下方清单。","domain-warnings"));
  }
  if (change.action === "import" && !preview.blocked) {
    content.append(el("p", "新增 " + preview.added + " 条，覆盖 " + preview.overwritten + " 条。", "help"));
  } else if (change.action === "unlink") {
    content.append(el("p","解除与「"+commonIdentity(sourceItem)+"」的关联，域名保留当前解析值。","help"));
  } else if (["enable","disable","owner","project","delete","replace"].includes(change.action) && !preview.blocked) {
    content.append(el("p","本次将变更 "+preview.changed+" 条常用记录。","help"));
  }
  if (comparison) showHistoryComparison(content,comparison.detail,false,command.record.id);
  if (preview.warnings?.length) {
    const warnings = el("div", undefined, "domain-warnings");
    warnings.setAttribute("role", "alert");
    for (const note of preview.warnings) warnings.append(el("p", note));
    content.append(warnings);
  }
  if (conflict) {
    const records = [...(preview.conflicts || []).map(r=>({...r,expired:false})),
      ...(preview.expired_conflicts || []).map(r=>({...r,expired:true}))];
    content.append(libraryTable(["域名","视图","类型","记录值","状态","到期时间"],records, r=>[
      r.name,r.view||"默认",r.type,r.value,r.expired?"已到期":"有效冲突",r.expires_at?recordTime(r.expires_at):"永久",
    ]));
    content.append(el("p",preview.conflicts?.length ? "存在有效冲突，请先处理对应域名或修改常用记录值。" :
      "可先退出并续期原记录，或将以上已到期的冲突项与本次变更一起处理。","help"));
    if (!preview.conflicts?.length && preview.expired_conflicts?.length) {
      const resume = button("同时停用以上已到期记录并重新预览",async()=>{
        if(!valid())return;
        dialog.close();
        try {
          await libraryChange({...change,disable_expired:preview.expired_conflicts.map(r=>r.id)},
            {parent,parents,revision,hold:true,sourceItem,targetItem,onConflict,outsideIDs});
        } catch(err) {
          if(err.status===409 && onConflict) await onConflict(err);
          else notice(err.message);
        }
      },"danger");
      content.append(resume);
    }
    dialog.append(content);
    return;
  }
  if (!preview.blocked && change.action==="delete") {
    content.append(el("p","删除后可在常用记录回收站的保留期内恢复。","help"));
  }
  if (["import","replace"].includes(change.action)) showLibraryImport(content,preview,command);
  else libraryItemPreview(content, command, preview);
  if (duplicates.length) libraryDuplicates(content, duplicates);
  if (!preview.blocked && !preview.affected && !preview.disabled_expired?.length && preview.changed && ["edit","owner","project","restore","import","replace","merge"].includes(change.action)) {
    content.append(el("p","本次变更不影响当前域名解析。","library-info"));
  }
  if (preview.affected || preview.disabled_expired?.length) showLibraryImpact(content,preview,command,sourceItem,targetItem);
  dialog.append(content);
  if (preview.blocked || !preview.changed) return;
  const actions = el("div", undefined, "dialog-actions");
  const events = new AbortController();
  dialog.addEventListener("close", () => events.abort(), {once:true});
  dialog.oncancel = event => { if (pending) event.preventDefault(); };
  const apply = async () => {
    if (!content.isConnected || pending) return;
    const controls = [...dialog.querySelectorAll("button:enabled")];
    for (const b of controls) b.disabled = true;
    try { await commit(dialog); }
    catch (err) {
      if (valid() && err.status===409 && onConflict) {dialog.close();await onConflict(err);}
      else if (!signal.aborted) notice(err.message);
    }
    finally { for (const b of controls) b.disabled = false; }
  };
  const verb=({create:"添加",edit:"保存",import:"导入",replace:"替换",merge:"合并",restore:"恢复",owner:"修改负责人",project:"修改项目",recycle_restore:"恢复"})[change.action]||title;
  const qty=change.action==="recycle_retention"?"":" "+preview.changed+" 条";
  const label=(duplicates.length?"继续":"确认")+verb+qty;
  const confirm=longPress?recordHoldButton("长按 3 秒"+verb+qty,apply,events.signal,hold?"需要长按3秒执行批量命令":"需要长按3秒执行变更"):button(label,apply);
  confirm.classList.add(change.action === "delete" ? "danger" : "primary");
  actions.append(button("取消", () => dialog.close()), confirm);
  dialog.append(actions);
}
