// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

"use strict";

const blockModes = {exact:"精确匹配", sub:"仅子域名", tree:"域名及子域名"};
const blockActions = {block:"屏蔽", allow:"例外放行"};
const blockRelations = {covered:"被覆盖",covers:"覆盖其他规则",orphan:"无对应屏蔽",partial:"部分覆盖"};
const blockLabels = {
  save:"保存规则", enable:"启用规则", disable:"停用规则", delete:"删除规则", undelete:"恢复规则", purge:"彻底删除",
  retention:"调整回收站保留期限", expire:"修改到期时间", restore:"恢复历史版本", edit:"批量编辑",
  import:"导入规则", update_source:"更新来源名单", category:"管理分类", source:"管理来源", batch_undo:"撤销导入",
  batch_enable:"启用批次规则",batch_disable:"停用批次规则",batch_purge:"清理批次历史",
};
function blockCall(path, body, signal = pageController.signal) {
  return nodeAPI("/api/blocks/" + path, {method:"POST",body:JSON.stringify(body),signal});
}
function blockQuery(mode, fields = {}, signal = pageController.signal) {
  return blockCall("query",{mode,expected:state?.revision,...fields},signal);
}
function blockScope() {
  return {
    filter:{...blockList.filters,search:blockList.search.trim()},
    sort:blockList.sort.key,desc:blockList.sort.direction==="desc",ids:[...blockList.selected],
  };
}
function blockHitNotice(sync) {
  if (!sync?.available) return "网关统计不可用，无法判断命中次数和最近命中时间。";
  if (sync.partial) return "网关统计覆盖不完整，仅显示已上报的命中。无法判断无命中、最多命中和最近命中截止时间。";
  return "";
}
async function requestBlockPage(signal) {
  const result = await blockCall("query",{...blockScope(),page:blockList.page,size:blockList.size},signal);
  if (!result.counts || !Number.isInteger(result.total)) throw Error("屏蔽规则列表响应不完整，请刷新重试。");
  // 兼容尚未校验统计覆盖范围的旧后端。
  const f=blockList.filters;
  if ((!result.sync?.available && (f.hits || f.min_hits || f.last_from)) ||
      (blockHitNotice(result.sync) && (f.hits==="no" || f.max_hits || f.last_to))) {
    throw Error(blockHitNotice(result.sync)+"请移除相关筛选条件后重试。");
  }
  result.receivedAt = performance.now();
  return result;
}
function blockNow() {
  return state?.now ? state.now + Math.floor((performance.now()-state.receivedAt)/1000) : Math.floor(Date.now()/1000);
}
function blockMode(name = "") {
  return name.startsWith("**.") ? "tree" : name.startsWith("*.") ? "sub" : "exact";
}
function blockText(rule, key) {
  if (!rule) return "—";
  switch (key) {
    case "match": return blockModes[rule.match || blockMode(rule.name)];
    case "action": return rule.action === "allow" ? "例外放行" : "屏蔽";
    case "view": return rule.view || "所有视图";
    case "category": return rule.category || "未分类";
    case "source": return rule.source || "手动添加";
    case "disabled": return rule.disabled ? "停用" : "启用";
    case "status": return recordStatusCell(rule).textContent;
    case "expires_at": return rule.expires_at ? recordTime(rule.expires_at) : "永久";
    case "last_hit": case "created_at": case "updated_at": return recordTime(rule[key]);
    case "coverage": return blockRelations[rule.coverage] || rule.coverage || "—";
    default: return rule[key] || "—";
  }
}
function blockDownload(rows) {
  if (!editable() || !rows?.length) return;
  const blocks = rows.map(r=>({
    id:r.id,name:r.name,view:r.view || "",action:r.action || "block",disabled:!!r.disabled,
    expires_at:r.expires_at || 0,category:r.category || "",source:r.source || "",source_id:r.source_id || "",
    other_sources:r.other_sources || "",owner:r.owner || "",remark:r.remark || "",batch:r.batch || "",
    created_by:r.created_by,created_at:r.created_at,updated_at:r.updated_at,
  }));
  DNSForms.download("hmengine-dns-blocks.json",{format:"hmengine-dns-blocks/2",blocks});
}
function blockActionBadge(rule) {
  return el("span", blockText(rule,"action"), "badge " + (rule.action==="allow"?"good":"block-deny"));
}
function blockCell(key, rule) {
  if (key==="status") return recordStatusCell(rule);
  if (key==="action") return blockActionBadge(rule);
  if (key==="name") {
    const link=button(rule.name,()=>blockDetails(rule.id),"plain library-link");
    link.title=rule.name+" · 查看规则详情";
    return copyable(link,rule.name,"域名");
  }
  if (key==="hits") {
    const valid=!!state.sync?.available;
    const partial=!!state.sync?.partial;
    const label=!valid || partial && !rule.hits?"—":(partial?"≥ ":"")+(rule.hits || 0).toLocaleString();
    const link=button(label,()=>blockDetails(rule.id,"stats"),"common-count");
    link.classList.toggle("zero",!rule.hits || !valid);
    link.title=blockHitNotice(state.sync)||"最近 24 小时 · 查看各网关命中情况";
    link.setAttribute("aria-label",label+" · "+link.title);
    return link;
  }
  if (key==="coverage" && rule.coverage)
    return button(blockText(rule,key),()=>blockDetails(rule.id,"coverage"),"plain library-link");
  return libraryTextCell(blockText(rule,key));
}
function blockActionsCell(rule) {
  if (!businessEditable()) return button("详情",()=>blockDetails(rule.id));
  const cell=el("div",undefined,"record-row-actions");
  const change=action=>blockChange({action,ids:[rule.id]});
  cell.append(
    button("编辑",()=>blockEditor(rule)),
    button(rule.disabled?"启用":"停用",()=>change(rule.disabled?"enable":"disable")),
    button("删除",()=>change("delete"),"danger"),
  );
  return cell;
}

// 选择按 ID 跨页保留。筛选、排序和分页均在同一业务快照上执行。
function blockPage() {
  const list=blockList, selected=list.selected, signal=pageController.signal;
  const counts=el("div",undefined,"domain-counts");
  const search=searchBox("搜索域名、来源、负责人或备注",list.search,text=>{
    list.search=text;
    list.page=1;
    load(300);
  });
  $("input",search).title="支持 domain:、match:、source:、category:、owner: 和 batch: 查询";
  const filter=button("筛选",()=>blockFilters(filter,applyFilter));
  const clear=()=>applyFilter({},true),chips=el("div");
  const batch=button("批量操作",blockBatch);
  const download=button("导出规则",()=>getSelected(true));
  const actions=[search,filter],extra=[];
  if (businessEditable()) actions.push(button("添加屏蔽",()=>blockEditor(),"primary"));
  actions.push(columnButton(paint,list),button("模拟匹配",()=>blockCheck()));
  if (businessEditable()) extra.push(button("导入规则",()=>blockTools("import")));
  if (editable()) extra.push(download);
  for (const [key,label] of [["categories","分类管理"],["sources","来源管理"],["batches","导入批次"],["update","更新来源名单"]]) {
    if (key==="update" && !businessEditable() || key==="batches" && !editable()) continue;
    extra.push(button(label,()=>blockTools(key),"plain"));
  }
  if (businessEditable())extra.push(button("回收站",()=>blockTools("recycle")));
  const more=ui.more(extra);
  actions.push(more);
  const box=panel("域名屏蔽",actions);
  box.classList.add("records-panel","domain-panel","library-panel","block-panel");
  const toolbar=$(".toolbar",box);
  const heading=el("div",undefined,"domain-heading");
  const sync=button("",()=>blockSync(state.sync),"plain block-sync");
  heading.append($("h2",toolbar),counts,sync);
  toolbar.prepend(heading);
  box.classList.toggle("block-admin",businessEditable());
  const selection=el("div");
  const coverage=el("p",undefined,"help block-hit-coverage");
  coverage.hidden=true;
  selection.setAttribute("aria-live","polite");
  const rows=el("div",undefined,"record-table");
  const pager=recordPager(()=>load(),list);
  box.append(chips,coverage,rows,pager.element);
  $("#content").append(ui.batchRegion(box,selection));
  const queryNotice=recordQueryNotice(rows,pager,selection,()=>load(),list,clear);
  let timer, nextUpdate, pending, serial=0, stamp=0, ready=false, deferred=false;
  let inside=new Set();
  function active(ticket, change=stamp) {
    return !signal.aborted && box.isConnected && ticket===serial && change===stamp;
  }
  signal.addEventListener("abort",()=>{
    clearTimeout(timer);
    clearTimeout(nextUpdate);
    pending?.abort();
  },{once:true});
  function applyFilter(value, clearSearch=false) {
    if (clearSearch) $("input",search).value=list.search="";
    list.filters=value;
    list.page=1;
    load();
  }
  function disable() {
    queryNotice.pending();
    ui.closeMenu();more.inert=true;
    ready=false;
    selection.inert=rows.inert=counts.inert=sync.disabled=pager.selectAll.disabled=true;pager.busy(true);
    for (const b of actions) if (b.tagName==="BUTTON") b.disabled=true;
    recordFilters(chips,filter,search,list,()=>applyFilter(list.filters),clear);
    clearTimeout(nextUpdate);
  }
  function failed(message) {
    disable();
    queryNotice.failed(message);
  }
  function load(delay=0) {
    clearTimeout(timer);
    pending?.abort();
    disable();
    const ticket=++serial;
    timer=setTimeout(async()=>{
      if (!active(ticket)) return;
      pending=new AbortController();
      try {
        const next=await requestBlockPage(pending.signal);
        if (!active(ticket)) return;
        if (box.classList.contains("block-admin")!==businessEditable()) return refresh();
        state=next;
        accept();
        markUpdated();
      } catch(e) {
        if (active(ticket) && e.name!=="AbortError") {
          if(e.status===403)rows.replaceChildren();
          failed(e.message);
        }
      }
    },delay);
  }
  function accept() {
    ready=true;
    if (list.revision!==state.revision) {
      if (selected.size) notice("规则版本已变化，已清除原选择，请重新核对。");
      selected.clear();
      list.revision=state.revision;
    } else if (state.selected) {
      const valid=new Set(state.selected);
      for (const id of selected) if (!valid.has(id)) selected.delete(id);
    }
    inside=new Set(state.inside);
    list.page=state.page || 1;
    paint();
    // 仅在规则临近到期或快照仍在传播时复查。打开编辑器时不更换快照。
    let delay=state.sync?.total>state.sync?.ready ? 10000 : Infinity;
    if (state.next_change) delay=Math.min(delay,(state.next_change-blockNow())*1000+200);
    for (const r of state.rows || []) {
      if (r.disabled || !r.expires_at) continue;
      for (const t of [r.expires_at-7*86400,r.expires_at]) {
        if (t>blockNow()) delay=Math.min(delay,(t-blockNow())*1000+200);
      }
    }
    if (Number.isFinite(delay)) nextUpdate=setTimeout(recheck, Math.max(500,Math.min(delay,2147483647)));
  }
  function recheck() {
    if (!active(serial) || !ready) return;
    deferred=document.hidden || !!$("dialog[open]") || ui.reading(box);
    if (!deferred) load();
  }
  document.addEventListener("visibilitychange",()=>{if (!document.hidden && deferred) recheck();},{signal});
  document.addEventListener("close",()=>{if (deferred) recheck();},{capture:true,signal});
  box.addEventListener("focusout",()=>{if(deferred)queueMicrotask(recheck);},{signal});
  box.addEventListener("pointerleave",()=>{if(deferred)recheck();},{signal});
  function sort(key) {
    list.sort={key,direction:list.sort.key===key && list.sort.direction==="asc"?"desc":"asc"};
    try {desk.prefs.setItem(list.prefix+"sort",JSON.stringify(list.sort));} catch {}
    list.page=1;
    load();
  }
  async function getSelected(exporting) {
    if (!ready || !editable()) return;
    const ticket=serial, choice=stamp, count=selected.size || state.total;
    if (!count) return;
    download.disabled=true;
    try {
      const {rows}=await blockQuery("export",blockScope());
      if (!active(ticket,choice)) return;
      if (!rows || count!==rows.length || (selected.size && rows.some(r=>!selected.has(r.id)))) {
        load();
        throw Error("导出范围已变化，请核对后重试。");
      }
      if (exporting) blockDownload(rows);
      else blockSelection(rows,inside,updateSelection);
    } finally {
      if (active(ticket,choice)) download.disabled=!ready || !count;
    }
  }
  function updateSelection() {
    if (!ready || !active(serial)) return;
    const checks=rows.querySelectorAll(".record-selection");
    let checked=0;
    for (const input of checks) {
      input.checked=selected.has(input.value);
      if (input.checked) checked++;
    }
    const toggle=pager.selectAll;
    toggle.disabled=!businessEditable() || !checks.length;
    toggle.checked=!!checked && checked===checks.length;
    toggle.indeterminate=checked>0 && !toggle.checked;
    const count=selected.size || state.total;
    download.textContent=recordDownloadLabel(selected.size?"selected":list.search.trim()||Object.keys(list.filters).length?"filtered":"all",count);
    download.disabled=!count;
    download.title=selected.size?"导出所选规则":list.search.trim() || Object.keys(list.filters).length?"导出所有筛选结果（含其他页）":"导出全部规则";
    batch.disabled=!selected.size;
    const ticket=serial, choice=++stamp;
    download.hidden=!!selected.size && businessEditable();
    if (!download.hidden) return interactions.bar(selection);
    const outside=[...selected].filter(id=>!inside.has(id));
    state.outside=outside;
    const n=selected.size-outside.length;
    const commands=[batch,button(download.textContent,()=>download.click())],choices=[];
    if (n<state.total)choices.push(...recordMatchActions(state.total,outside.length,async append=>{
      const {ids}=await blockQuery("ids",blockScope());
      if (!active(ticket,choice)) return;
      if (ids?.length!==state.total) {load();throw Error("匹配结果已变化，请重新选择。");}
      if(!append)selected.clear();
      inside=new Set(ids);
      for (const id of ids) selected.add(id);
      updateSelection();
    }));
    interactions.bar(selection,ui.batch({count:selected.size,offPage:selected.size-checked,outside:outside.length,
      actions:commands,choices,noun:"规则",view:()=>getSelected(false),
      removeOutside:()=>{outside.forEach(id=>selected.delete(id));updateSelection();},
      clear:()=>{selected.clear();updateSelection();}
    }));
  }
  function toggleRow(id,checked) {
    inside.add(id);
    if (checked) selected.add(id);
    else selected.delete(id);
  }
  pager.selectAll.onchange=()=>{
    if (!ready) return;
    for (const r of state.rows || []) toggleRow(r.id,pager.selectAll.checked);
    updateSelection();
  };
  function paint() {
    if (!ready || !active(serial)) return;
    ui.closeMenu();more.inert=false;
    for (const b of actions) if (b.tagName==="BUTTON") b.disabled=false;
    const n=Object.keys(list.filters).length;
    recordFilters(chips,filter,search,list,()=>applyFilter(list.filters),clear);
    counts.replaceChildren(el("span","共 "+state.counts.total+" 条"));
    if (n||list.search) counts.append(el("span","筛选结果 "+state.total+" 条"));
    else for (const [key,label] of [["enabled","启用"],["disabled","停用"],["expiring","即将到期"],["expired","已到期"],["allow","例外放行"]]) {
      counts.append(button(label+" "+(state.counts[key]||0),()=>applyFilter(key==="allow"?{action:key}:{status:key}),"plain"));
    }
    const {total=0,ready:synced=0,partial,available=0}=state.sync || {};
    coverage.textContent=blockHitNotice(state.sync);
    coverage.hidden=!coverage.textContent || !["hits","last_hit"].some(k=>list.visible.has(k)) &&
      !["hits","min_hits","max_hits","last_from","last_to"].some(k=>list.filters[k]);
    const status=synced===total?"已同步至全部网关":available<total?"网关同步待核对":"网关同步中";
    sync.textContent=total?status+"（"+synced+"/"+total+"）":"未纳管网关";
    sync.classList.toggle("pending",!!total && synced!==total);
    sync.title="查看规则快照与心跳状态"+(partial?" · 命中统计覆盖不完整":"");
    const visible=list.columns.filter(c=>list.visible.has(c.key));
    const head=[el("span","选择","visually-hidden"),...visible.map(c=>recordSortHeader(c,sort,list.sort)),"操作"];
    const grid=table(head,(state.rows || []).map(r=>{
      const input=el("input",undefined,"record-selection");
      input.type="checkbox";
      input.disabled=!businessEditable();
      input.value=r.id;
      input.setAttribute("aria-label","选择 "+r.name+" · "+blockText(r,"view"));
      input.onchange=()=>{toggleRow(r.id,input.checked);updateSelection();};
      return [input,...visible.map(c=>blockCell(c.key,r)),blockActionsCell(r)];
    }));
    const headers=grid.querySelectorAll("th");
    visible.forEach(({key},i)=>{
      const th=headers[i+1];
      th.classList.add("record-sort-header");
      th.setAttribute("scope","col");
      th.setAttribute("aria-sort",list.sort.key!==key?"none":list.sort.direction==="asc"?"ascending":"descending");
    });
    recordTableLayout(grid,list,visible,state.total,"屏蔽规则",()=>blockEditor(),clear,sort);
    $(".record-select-all",pager.element).hidden=!businessEditable();
    queryNotice.loaded();
    listMotion.replace(rows,grid,list,state.rows || []);
    rows.inert=selection.inert=counts.inert=sync.disabled=sync.hidden=pager.element.hidden=false;
    pager.update(Math.max(1,Math.ceil(state.total/list.size)));
    updateSelection();
  }
  if (state.queryError) failed(state.queryError);
  else accept();
}

function blockSelection(rows,inside,redraw) {
  const dialog=recordModal("已选规则",false,"wide");
  const body=el("div");
  const selected=blockList.selected;
  const remove=button("移除筛选外规则",()=>{
    for (const id of selected) if (!inside.has(id)) selected.delete(id);
    draw();
  });
  const actions=el("div",undefined,"dialog-actions");
  actions.append(remove);dialog.append(body);
  function draw() {
    redraw();
    if (!selected.size) return dialog.close();
    const entries=rows.filter(r=>selected.has(r.id));
    const outside=entries.filter(r=>!inside.has(r.id)).length;
    body.replaceChildren(el("p","已选 "+entries.length+" 条 · 筛选外 "+outside+" 条","help"),
      libraryTable(["域名","视图","动作","范围","操作"],entries,r=>[
        r.name,blockText(r,"view"),blockActionBadge(r),inside.has(r.id)?"筛选内":el("span","筛选外","badge warn"),
        button("移除",()=>{selected.delete(r.id);draw();}),
      ]));
    if(outside && !actions.isConnected)dialog.append(actions);
    if(!outside)actions.remove();
  }
  draw();
}

function blockFilters(filterButton,apply) {
  const dialog=recordModal("筛选屏蔽规则");
  ui.filterSummary(dialog,filterButton);
  const form=el("form",undefined,"form-grid block-filter");
  const filters=blockList.filters;
  const missing=!state.sync?.available,partial=missing||state.sync.partial;
  const terms=(data=[])=>data.map(v=>[v.name || v,v.name || v]);
  const choices=[
    ["匹配方式","match",Object.entries(blockModes)],["动作","action",Object.entries(blockActions)],
    ["视图","view",[["@default","所有视图（全局规则）"],...terms(state.views || [])]],
    ["状态","status",[["enabled","启用"],["disabled","停用"],["expired","已到期"],["expiring","即将到期"]]],
    ["分类","category",[["@empty","未分类"],...terms(state.categories || [])]],["来源","source",terms(state.sources || [])],
    ["负责人","owner",terms(state.owners || [])],["操作员","actor",terms(state.actors || [])],
    ["内网影响","impact",[["yes","有影响"],["no","无影响"]]],["覆盖关系","coverage",Object.entries(blockRelations)],
    ["最近 24 小时命中","hits",[["yes","有命中"],["no","无命中"]]],
  ];
  for (const [title,key,options] of choices) {
    if (filters[key] && !options.some(([k])=>k===filters[key])) options.push([filters[key],filters[key]]);
    const control=recordSelect(title,key,[["","不限"],...options],filters[key]);
    if (key==="hits"){
      $("select",control).disabled=missing;
      $('option[value="no"]',control).disabled=partial;
    }
    form.append(control);
  }
  for (const [title,key] of [["来源编号","source_id"],["导入批次","batch"],["最少命中","min_hits"],["最多命中","max_hits"]]) {
    const number=key.endsWith("_hits");
    const label=field(title,key,filters[key],number?"number":"text");
    if (number) {
      $("input",label).min="0";
      $("input",label).disabled=missing || key==="max_hits" && partial;
    }
    form.append(label);
  }
  if(partial)form.append(el("p",blockHitNotice(state.sync),"full help block-hit-coverage"));
  const time=el("details",undefined,"full block-times");
  time.append(el("summary","限定时间范围（北京时间）"));
  const fields=el("div",undefined,"form-grid");
  for (const [name,key] of [["创建","created"],["修改","updated"],["到期","expires"],["最近命中","last"]]) {
    for (const [suffix,title] of [["_from","从"],["_to","至"]]) {
      const k=key+suffix;
      const label=field(name+"时间 · "+title,k,expiryInput(Number(filters[k])),"datetime-local");
      if(key==="last")$("input",label).disabled=missing || suffix==="_to" && partial;
      if (filters[k]) time.open=true;
      fields.append(label);
    }
  }
  time.append(fields);
  let timeOpen=time.open;
  time.addEventListener("toggle",async()=>{
    const reveal = time.open && !timeOpen;
    timeOpen=time.open;
    if (!reveal) return;
    // 等待 details 正文展开到实际高度，再按固定操作栏的可见边界定位。
    const focus = document.activeElement;
    await new Promise(requestAnimationFrame);
    const transitions = time.getAnimations?.({subtree:true}) || [];
    await Promise.allSettled(transitions.filter(x=>x.transitionProperty==="block-size").map(x=>x.finished));
    if (time.open && time.isConnected && focus===document.activeElement) {
      revealFilterDates(dialog,$('[name="created_from"]',fields),$('[name="created_to"]',fields));
    }
  });
  const actions=el("div",undefined,"dialog-actions full");
  actions.append(button("重置筛选",()=>{dialog.close();apply({});}),el("button","应用筛选","primary"));
  form.append(time,actions);
  form.onsubmit=e=>{
    e.preventDefault();
    const next={};
    for (const [key,input] of new FormData(form)) {
      const value=input.trim();
      if (value) next[key]=/_(from|to)$/.test(key)?String(expirySeconds(value)+(key.endsWith("_to")?59:0)):value;
    }
    for (const [a,b] of [["min_hits","max_hits"],...["created","updated","expires","last"].map(k=>[k+"_from",k+"_to"])]) {
      if (Number(next[a])>Number(next[b])) return notice("筛选范围的起始值不能大于结束值。");
    }
    dialog.close();
    apply(next);
  };
  dialog.append(el("p","搜索框支持 domain: 精确查规则，match: 查可匹配域名，还可使用 source:、category:、owner:、batch:。","help"),ui.drawerForm(form));
}

function blockOption(key, current="") {
  const category=key==="category";
  const options=category?[["","未分类"]]:[];
  const available=category?state.categories:state.sources;
  for (const item of available || []) {
    if (!item.disabled || item.name===current) options.push([item.name,item.name+(item.disabled?"（停用）":"")]);
  }
  if (current && !options.some(([value])=>value===current)) options.push([current,current]);
  if (!category && !current) options.unshift(["","未指定（按手动添加统计）"]);
  return recordSelect(category?"分类":"来源",key,options,current);
}
function blockBatch() {
  requireBusinessWrite();
  const ids=[...blockList.selected], outsideIDs=state.outside || [];
  if (!ids.length) return notice("请先选择规则。");
  const dialog=$("#record-batch");
  const actions=$("#record-batch-actions");
  $("#record-batch-title").textContent="批量操作 "+ids.length+" 条规则";
  const options={hold:true,outsideIDs};
  const choose=key=>{
    dialog.close();
    if (["enable","disable","delete"].includes(key)) return blockChange({action:key,ids},options);
    const titles={expire:"修改到期时间",source:"修改来源",owner:"修改负责人",category:"修改分类",remark:"修改备注"};
    const parent=recordModal(titles[key],false,key==="expire"?"drawer":"center");
    const form=el("form",undefined,"form-grid");
    parent.append(el("p","将修改 "+ids.length+" 条规则。"+(outsideIDs.length?"其中 "+outsideIDs.length+" 条在当前筛选之外。":""),"help"),form);
    let readExpiry;
    if(key==="expire"){
      readExpiry=batchExpiryFields(form,blockNow,"block");
    }else{
      const input=["source","category"].includes(key)?blockOption(key):field(key==="owner"?"负责人":"备注",key,"","textarea");
      input.classList.add("full");
      if ($("textarea",input)) $("textarea",input).rows=2;
      form.append(input);
      if (["remark","owner"].includes(key)) form.append(el("span","留空将清除该字段。","full help"));
    }
    const actions=el("div",undefined,"dialog-actions full");
    const preview=el("button","预览变更","primary");
    actions.append(button("取消",()=>parent.close()),preview);
    form.append(actions);
    if(key==="expire")ui.drawerDraft(parent);
    form.onsubmit=async e=>{
      e.preventDefault();
      if (preview.disabled) return;
      preview.disabled=true;
      const data=Object.fromEntries(new FormData(form));
      try {
        const change=key==="expire"?{action:"expire",ids,...readExpiry()}:{action:"edit",ids,name:key,value:data[key]};
        await blockChange(change,{...options,parent});
      }
      catch (err) {if (parent.open) notice(err.message);}
      finally {preview.disabled=false;}
    };
  };
  const buttons=[["enable","启用"],["disable","停用"],["expire","修改到期时间"],["category","修改分类"],
    ["source","修改来源"],["owner","修改负责人"],["remark","修改备注"],["delete","删除"]];
  actions.replaceChildren(...buttons.map(([key,label])=>button(label,()=>choose(key),key==="delete"?"danger":"")),
    button("取消",()=>dialog.close(),"batch-cancel"));
  dialog.oncancel=null;
  dialog.onclose=()=>{motion.afterExit(dialog,()=>actions.replaceChildren());};
  motion.open(dialog);
  syncMessageSurface();
}

function blockEditor(rule={}) {
  requireBusinessWrite();
  const editor=$("#editor"), form=$("#edit-form");
  const grid=el("div",undefined,"form-grid block-editor");
  $("#edit-title").textContent=rule.id?"编辑屏蔽规则":"添加屏蔽";
  const nameField=el("div",undefined,"block-name-field");
  const heading=el("div",undefined,"block-name-heading");
  const title=el("label","域名"), input=el("input");
  title.htmlFor=input.id="block-name";
  input.name="name";
  input.value=(rule.name || "").replace(/^\*{1,2}\./,"");
  input.required=true;
  input.autocomplete="off";
  input.placeholder="example.com";
  heading.append(title,fieldHelp(grid,input,"block-name-hint","域名匹配说明",
    "example.com 仅匹配本域名\n*.example.com 匹配所有层级的子域名\n**.example.com 同时匹配本域名与所有子域名"));
  nameField.append(heading,input);
  const modes=recordSelect("匹配方式","match",Object.entries(blockModes),blockMode(rule.name));
  const actions=recordSelect("动作","action",Object.entries(blockActions),rule.action || "block");
  const mode=$("select",modes), action=$("select",actions);
  // 例外不能沿用屏蔽范围。切回同一名称时恢复，避免将旧范围默默应用到另一个域名。
  const domainKey=()=>input.value.trim().replace(/\.$/,"").toLowerCase();
  let blockedName=domainKey(), blockedMode=mode.value;
  const choose=new Option("请重新选择匹配方式","");
  choose.disabled=choose.hidden=true;
  mode.prepend(choose);
  mode.required=true;
  const views=(state.views || []).map(v=>v.name || v);
  if (rule.view && !views.includes(rule.view)) views.push(rule.view);
  const view=recordSelect("视图","view",[["","所有视图"],...views.map(v=>[v,v])],rule.view || "");
  const info=el("div",undefined,"full block-examples");
  const source=rule.id ? rule.source : state.sources?.some(s=>!s.disabled && s.name==="手动添加") ? "手动添加" : "";
  const until=field("到期时间（北京时间） · 留空永久","expires_at",expiryInput(rule.expires_at),"datetime-local");
  const expire=$("input",until);
  const shortcuts=el("div",undefined,"expiry-presets full");
  const remark=field("备注","remark",rule.remark,"textarea",true);
  remark.classList.add("record-metadata-field");
  $("textarea",remark).rows=1;
  const notices=el("div",undefined,"full block-notices");
  const feedback=el("div",undefined,"block-feedback");
  feedback.setAttribute("role","status");
  feedback.hidden=true;
  notices.append(feedback);
  ui.group(grid,"处理方式与匹配范围");
  grid.append(actions,view,nameField,modes,info);
  ui.group(grid,"生效设置");
  const status=recordSelect("状态","disabled",[["0","启用"],["1","停用"]],rule.disabled?"1":"0");
  grid.append(until,status,shortcuts,notices);
  ui.group(notices,"分类、来源与归属");
  grid.append(blockOption("category",rule.category),blockOption("source",source),
    field("来源编号","source_id",rule.source_id),field("负责人","owner",rule.owner),remark);
  $("#edit-fields").replaceChildren(grid);
  const submit=$("[type=submit]",form);
  const initialRevision=state.revision;
  let revision=initialRevision, timer, pending, busy=false;
  const signal=pageController.signal;
  const active=()=>!signal.aborted && editor.open && grid.isConnected;
  function cancel() {
    clearTimeout(timer);
    pending?.abort();
  }
  function scope() {
    const prefix={exact:"",sub:"*.",tree:"**."}[mode.value];
    return {
      id:rule.id || "",name:prefix+input.value.trim(),view:$("select",view).value,action:action.value,
      disabled:$("select",status).value==="1",expires_at:expirySeconds(expire.value,rule.expires_at),
    };
  }
  function metadata() {
    const data=Object.fromEntries(new FormData(form));
    return {category:data.category,source:data.source,source_id:data.source_id.trim(),
      owner:data.owner.trim(),remark:data.remark,other_sources:rule.other_sources || ""};
  }
  // 自动预检只比较规则范围。正式预览重新读取全部字段，包括最后一次输入的管理信息。
  const originalMetadata=metadata();
  const limits={source_id:["来源编号",512],owner:["负责人",256],remark:["备注",4096]};
  const bytes=new TextEncoder();
  function validateMetadata(field) {
    const limit=limits[field.name];
    if (limit) {
      const [label,max]=limit;
      const value=field.name==="remark"?field.value:field.value.trim();
      field.setCustomValidity(bytes.encode(value).length>max?label+"不能超过 "+max+" 字节":"");
    }
  }
  function explain() {
    const prefix=blockMode(input.value.trim());
    const allow=action.value==="allow";
    if (allow&&!mode.disabled) {
      blockedMode=mode.value;
      blockedName=domainKey();
    } else if (!allow&&mode.disabled) {
      mode.value=blockedMode==="exact"||blockedName===domainKey()?blockedMode:"";
    }
    // 例外只允许具体域名。粘贴通配符时不能把例外悄悄改成屏蔽。
    const invalidException=action.value==="allow" && input.value.includes("*");
    input.setCustomValidity(invalidException?"例外放行只能填写精确域名，请移除通配符。":"");
    if (prefix!=="exact" && !invalidException && input.value.trim().length>(prefix==="sub"?2:3)) {
      mode.value=prefix;
      input.value=input.value.trim().replace(/^\*{1,2}\./,"");
    }
    if (allow) mode.value="exact";
    mode.disabled=allow;
    choose.hidden=!!mode.value;
    mode.setCustomValidity(mode.value?"":"域名已改变，请重新选择屏蔽范围。");
    const name=input.value.trim().replace(/\.$/,"") || "example.com";
    const examples={exact:"仅匹配 "+name+"，不包括 www."+name,
      sub:"匹配 www."+name+"、a.b."+name+" 等全部子域名，不包括 "+name,
      tree:"匹配 "+name+"、www."+name+"、a.b."+name+" 等本域及全部子域名"};
    const viewName=$("select",view).value||"所有视图";
    const example=mode.value?viewName+" · "+examples[mode.value]+"。"+(allow?"例外只解除此名称的屏蔽，仍检查访问策略与别名目标。":"命中后返回域名不存在（NXDOMAIN），本地记录及上游解析均不会继续。"):mode.validationMessage;
    if (info.textContent!==example) interactions.resize(info,()=>{info.textContent=example;});
    const label=allow?"预览例外放行":"预览屏蔽规则";
    if (submit.textContent!==label) submit.textContent=label;
  }
  function show(kind,text) {
    if (!text) return interactions.show(feedback,false,true);
    if (feedback.dataset.kind!==kind || feedback.textContent!==text) {
      interactions.resize(feedback,()=>{
        feedback.dataset.kind=kind;
        feedback.textContent=text;
      });
    }
    if (editor.open) interactions.show(feedback,true);
    else feedback.hidden=false;
  }
  function check() {
    cancel();
    explain();
    if (input.validity.customError) return show("error",input.validationMessage);
    if (!mode.value) return show();
    if (!input.value.trim()) return show();
    if (!expire.validity.valid) return show("error","请填写有效的到期时间，或留空表示永久。");
    const draft=scope();
    // 未改动时后端没有差异项，直接使用当前版本已规范化的名称和列表中已有的提示。
    if (rule.id && revision===initialRevision && draft.name===rule.name &&
        draft.action===(rule.action || "block") && draft.view===(rule.view || "") &&
        draft.disabled===!!rule.disabled && draft.expires_at===(rule.expires_at || 0)) {
      const lines=["规范化域名 "+rule.name];
      if (rule.impact) lines.push("内网影响 "+rule.impact+" 条");
      if (blockRelations[rule.coverage]) lines.push(blockRelations[rule.coverage]);
      return show(lines.length>1?"warn":"ok",lines.join(" · "));
    }
    timer=setTimeout(async()=>{
      if (!active() || busy) return;
      const request=pending=new AbortController();
      try {
        const result=await blockCall("preview",{id:newID(),expected:revision,action:"save",rule:{...draft,...originalMetadata}},request.signal);
        if (request.signal.aborted || !active() || busy) return;
        const normalized=result.normalized?.[0]?.name || result.changes?.[0]?.after?.name ||
          (!result.blocked && !result.changed && rule.id ? rule.name : draft.name);
        const lines=["规范化域名 "+normalized];
        if (result.impact_total || result.impact?.length) lines.push("内网影响 "+(result.impact_total || result.impact.length)+" 条");
        if (result.coverage_total || result.coverage?.length) lines.push("覆盖关系 "+(result.coverage_total || result.coverage.length)+" 条");
        lines.push(...(result.warnings || []).slice(0,3));
        show(result.blocked?"error":result.high_risk || lines.length>1?"warn":"ok",lines.join(" · "));
      } catch(err) {
        if (request.signal.aborted || !active() || busy) return;
        if (err.status===409) show("warn","规则已被其他操作修改。草稿已保留，保存时将重新核对。");
        else show("error",err.message);
      }
    },400);
  }
  for (const [n,label] of [[0,"永久"],[1,"1 小时"],[6,"6 小时"],[12,"12 小时"],[24,"1 天"],[168,"7 天"],[720,"30 天"],[2160,"90 天"]]) {
    shortcuts.append(button(label,()=>{expire.value=expiryInput(n?blockNow()+n*3600:0);check();}));
  }
  grid.oninput=event=>{
    const field=event.target;
    if (["name","match","action","view","disabled","expires_at"].includes(field.name)) check();
    else validateMetadata(field);
  };
  form.onsubmit=async e=>{
    e.preventDefault();
    if (busy || !active()) return;
    cancel();
    busy=submit.disabled=true;
    try {
      const change={action:"save",rule:{...scope(),...metadata()}};
      grid.inert=true;
      await blockChange(change,{parent:editor,revision,priorRule:rule,rebase:v=>{revision=v;}});
    } catch(err) {
      if (active()) show("error",err.message);
    } finally {
      busy=grid.inert=false;
      if (active()) submit.disabled=!businessEditable();
    }
  };
  editor.addEventListener("close",cancel,{once:true});
  signal.addEventListener("abort",cancel,{once:true});
  editor.addEventListener("close",()=>signal.removeEventListener("abort",cancel),{once:true});
  // 首次排版就包含已保存的规范化域名，打开抽屉后不再补插一行。
  check();
  openEditor(true,rule.id,submit.textContent);
  input.focus();
}

function blockFacts(rule) {
  return detailFacts([
    ["域名",copyable(el("span",rule.name),rule.name,"域名"),true],
    ["匹配方式",blockText(rule,"match")],["视图",blockText(rule,"view")],
    ["动作",blockActionBadge(rule)],["状态",recordStatusCell(rule)],
    ["到期时间",blockText(rule,"expires_at")],["负责人",rule.owner],
  ],[
    ["分类",blockText(rule,"category")],["来源",blockText(rule,"source")],
    ...(rule.other_sources?[["其他来源",rule.other_sources,true]]:[]),
    ["来源编号",rule.source_id],["导入批次",rule.batch],
    ["备注",rule.remark,true],
  ],auditFields(rule));
}
function blockImpact(host,data) {
  const rows=data.impact || [];
  const labels={added:"新增屏蔽",released:"解除屏蔽",retained:"仍被屏蔽",allowed:"例外放行",blocked:"已屏蔽"};
  const total=data.impact_total || rows.length;
  if (!total) {
    host.append(el("p","没有受影响的有效内网记录。","help"));
    return;
  }
  const view=el("div",undefined,"insight-list block-impact");
  host.append(el("h3","内网影响 · "+total+" 条"),view);
  if (total>rows.length) view.append(el("p","以下展示前 "+rows.length+" 条，筛选范围限于所展示的明细。","help"));
  const groups={"":"全部"};
  for (const [key,title] of Object.entries(labels)) if (rows.some(r=>r.change===key)) groups[key]=title;
  insightList(view,"block-impact",rows.map(r=>({...r,kind:r.change})),
    ["域名 / 视图","记录","解析关系","结果","生效规则"],r=>{
      const result=el("span",labels[r.change] || r.change,"badge "+(["allowed","released"].includes(r.change)?"good":"warn"));
      const text=[r.name,r.view || "默认"];
      if (r.forced) text.push("强制解析");
      const winner=r.previous && r.previous!==r.rule ? r.previous+" → "+(r.rule || "无") : r.rule;
      return [text.join("\n"),r.type+" · "+r.value,r.chain?.length>1?r.chain.join(" → "):"直接匹配",result,winner || "—"];
    },{labels:groups,placeholder:"搜索域名、视图、记录值或规则",text:r=>[r.name,r.value,r.type,r.view,r.rule,r.previous,...(r.chain || [])].join(" ")});
}
function blockCoverage(host,data) {
  const rows=data.coverage || [];
  const total=data.coverage_total || rows.length;
  if (!total) {
    host.append(el("p","当前没有重叠的有效规则。","help"));
    return;
  }
  host.append(el("h3","覆盖关系 · "+total+" 条"),
    el("p","根据匹配范围、视图与到期时间判断。仅供参考，保留全部原规则。","help"));
  if (total>rows.length) host.append(el("p","以下展示前 "+rows.length+" 条。","help"));
  const view=el("div",undefined,"insight-list");
  host.append(view);
  insightList(view,"block-coverage",rows,["相关规则","视图","关系"],r=>[r.name,blockText(r,"view"),r.relation],
    {placeholder:"搜索规则、视图或关系",text:r=>[r.name,r.view,r.relation].join(" ")});
}
function blockDiff(before,after) {
  const fields=[["name","域名"],["action","动作"],["view","视图"],["disabled","状态"],["expires_at","到期时间"],
    ["category","分类"],["source","来源"],["other_sources","其他来源"],["source_id","来源编号"],["owner","负责人"],
    ["remark","备注"],["batch","导入批次"]];
  const rows=[];
  for (const [key,title] of fields) {
    const old=blockText(before,key), next=blockText(after,key);
    if (old!==next) rows.push([title,old,next]);
  }
  return rows;
}
function blockReviewRows(host,preview,outside) {
  const changes=preview.changes || [];
  if (!changes.length) return;
  if (changes.length===1) {
    const {before,after}=changes[0];
    host.append(el("h3",after?.name || before?.name),table(["字段","变更前","变更后"],blockDiff(before,after)));
    return;
  }
  const view=el("div",undefined,"insight-list block-diffs");
  host.append(view);
  insightList(view,"block-diffs",changes,["域名","视图","范围","变更明细"],item=>{
    const rule=item.after || item.before;
    const diff=blockDiff(item.before,item.after).map(([label,a,b])=>label+" · "+a+" → "+b);
    return [rule.name,blockText(rule,"view"),outside.has(item.id)?el("span","筛选外","badge warn"):"已选",diff.join("\n")];
  },{placeholder:"搜索变更域名或视图",text:r=>[r.after?.name,r.before?.name,r.after?.view,r.before?.view].join(" ")});
}

// 每次正式提交只使用当前预览的版本、范围、操作 ID 与校验码。新版本须显式重新预览。
let blockReviewSerial=0;
async function blockChange(change,{
  parent,parents=[],revision=state.revision,hold=false,outsideIDs=[],render,rebase,priorRule,
}={}) {
  requireBusinessWrite();
  if ($("#record-review").open) return;
  const ticket=++blockReviewSerial, signal=pageController.signal;
  const target=current, group=managementKey;
  const origin=parent?.id==="editor"?$("#edit-fields .form-grid",parent):parent?.firstElementChild;
  const valid=()=>!signal.aborted && ticket===blockReviewSerial && target===current && group===managementKey &&
    (!parent || parent.open && origin?.isConnected);
  const command={...change,id:newID(),expected:revision};
  async function conflict(error) {
    if (!valid()) return;
    const dialog=recordModal("规则版本已变化",true,"center");
    const section=el("div",undefined,"block-review");
    section.append(el("p",error.message,"domain-warnings"),
      el("p","原操作没有提交。保留草稿并与最新规则重新比较，核对变化后再确认。","help"));
    const actions=el("div",undefined,"dialog-actions");
    const retry=button("按最新版本重新预览",async()=>{
      retry.disabled=true;
      try {
        const data=await blockCall("query",{page:1,size:25},signal);
        if (!valid() || !dialog.open || !section.isConnected) return;
        if (data.revision==null) throw Error("无法获取最新版本。");
        dialog.close();
        rebase?.(data.revision);
        await blockChange(change,{parent,parents,revision:data.revision,hold:true,outsideIDs,render,rebase});
      } finally {retry.disabled=false;}
    },"primary");
    actions.append(button("返回",()=>dialog.close()),retry);
    dialog.append(section,actions);
  }
  let preview;
  try {preview=await collaboration.preview(blockCall,command,signal,priorRule);revision=command.expected;}
  catch(err) {
    if (!valid()) return;
    if (err.status===409&&!priorRule?.id) return conflict(err);
    throw err;
  }
  if (!valid() || (!parent && $("dialog[open]"))) return;
  const title=change.action==="save"?(change.rule.action==="allow"?"保存例外放行":"保存屏蔽规则"):blockLabels[change.action] || "修改屏蔽规则";
  const detailed=!!render||preview.changes?.length>1||preview.impact?.length||preview.coverage?.length;
  const simple=["category","source","retention"].includes(change.action);
  const dialog=recordModal(title+"预览",true,detailed?"wide":simple?"center":"drawer");
  const content=el("div",undefined,"block-review");
  dialog.append(content);
  const chosen=new Set(change.ids || []);
  const outside=new Set(outsideIDs.filter(id=>chosen.has(id)));
  if (outside.size) content.append(el("p","已选范围中含 "+outside.size+" 条筛选外规则，请核对本次操作范围。","domain-warnings"));
  if (chosen.size && hold && blockHitNotice(state.sync)) content.append(el("p",blockHitNotice(state.sync)+"请核对所选规则的实际用途。","domain-warnings"));
  expirySummary(content,preview.expiry_impact);
  if (preview.high_risk && !preview.blocked) {
    content.append(el("p","本次操作影响解析范围或不可撤销，请核对变更明细后长按确认。","domain-warnings"));
  }
  if (preview.warnings?.length) {
    const warnings=el("div",undefined,"domain-warnings");
    warnings.setAttribute("role","alert");
    for (const text of new Set(preview.warnings)) warnings.append(el("p",text));
    content.append(warnings);
  }
  if (preview.blocked) content.append(el("p","请先处理冲突或无效项，本次变更未提交。","domain-warnings"));
  else if (!preview.changed) content.append(el("p","没有需要提交的变更。","help"));
  else if (change.action==="delete") content.append(el("p","删除 "+preview.changed+" 条规则后可在回收站的保留期内恢复。","help"));
  else if (change.action==="purge") content.append(el("p","彻底删除后无法从回收站恢复。","domain-warnings"));
  else if (change.action==="retention") content.append(el("p","回收站保留期改为 "+change.retention_days+" 天。","help"));
  else if (["category","source"].includes(change.action)) {
    const value={add:"新增",rename:"重命名",enable:"启用",disable:"停用"}[change.mode];
    content.append(el("p",[value,change.name,change.name && change.value?"→":"",change.value].filter(Boolean).join(" "),"help"));
  } else content.append(el("p","本次变更 "+preview.changed+" 条规则。","help"));
  if (render) render(content,preview,command);
  else blockReviewRows(content,preview,outside);
  if (preview.impact_total || preview.impact?.length) blockImpact(content,preview);
  if (preview.coverage_total || preview.coverage?.length) blockCoverage(content,preview);
  if (preview.blocked || !preview.changed) return;
  const longPress=hold || preview.high_risk || outside.size || chosen.size>1 ||
    ["purge","batch_undo","batch_disable","batch_enable","batch_purge","import","update_source"].includes(change.action);
  const events=new AbortController();
  dialog.addEventListener("close",()=>events.abort(),{once:true});
  let pending=false;
  dialog.oncancel=e=>{if (pending) e.preventDefault();};
  async function commit() {
    if (pending || !valid() || !dialog.open || !content.isConnected) return;
    pending=true;
    const enabled=[...dialog.querySelectorAll("button:enabled")];
    for (const b of enabled) b.disabled=true;
    try {
      requireBusinessWrite();
      await submitRecordCommand({...command,token:preview.token},preview,signal,blockCall,blockQuery);
      if (!valid()) return;
      dialog.close();
      parent?.close();
      for (const item of parents) item?.close();
      ui.closeDrawers();
      blockList.selected.clear();
      notice(title+"成功。",true);
      await listMotion.commit(preview.changes).catch(e=>notice("变更已保存，刷新失败。"+e.message));
    } catch(err) {
      if (!valid()) return;
      if (err.status===409) {
        dialog.close();
        return conflict(err);
      }
      notice(err.message);
    } finally {
      pending=false;
      for (const b of enabled) b.disabled=false;
    }
  }
  const actions=el("div",undefined,"dialog-actions");
  const verb=({enable:"启用",disable:"停用",delete:"删除",undelete:"恢复",import:"导入",expire:"调整有效期",edit:"修改"})[change.action]||title;
  const label=verb+(["retention","category","source","batch_purge"].includes(change.action)?"":" "+preview.changed+" 条");
  const apply=longPress?recordHoldButton("长按 3 秒"+label,commit,events.signal,hold&&chosen.size?"需要长按3秒执行批量命令":"需要长按3秒执行变更"):button("确认"+label,commit);
  apply.classList.add(["delete","purge"].includes(change.action)?"danger":"primary");
  actions.append(button("取消",()=>dialog.close()),apply);
  dialog.append(actions);
}

function blockSync(sync) {
  const dialog=recordModal("网关同步状态",false,"wide");
  const panel=el("div",undefined,"block-sync-detail");
  dialog.append(panel);
  const signal=libraryLifetime(dialog);
  const reload=button("刷新状态",async()=>{
    reload.disabled=true;
    try {
      const result=await blockQuery("stats",{},signal);
      if (signal.aborted || !panel.isConnected) return;
      if (result.revision!==state.revision) throw Error("规则已变化，请关闭窗口并刷新列表。");
      draw(result.sync);
    } catch(err) {if (!signal.aborted) notice(err.message);}
    finally {reload.disabled=false;}
  });
  function draw(data) {
    const key=value=>{
      const text=el("code",value?value.slice(0,12):"—");
      text.title=value || "";
      return text;
    };
    const bar=el("div",undefined,"block-subhead");
    bar.append(el("strong","已同步 "+(data?.ready || 0)+" / "+(data?.total || 0)),
      el("span","当前规则快照","muted"),key(data?.version),reload);
    panel.replaceChildren(bar,el("p","心跳与规则版本独立核对。网关失联期间继续使用最后成功同步的快照。","help"));
    if (!data?.total) return panel.append(el("p","当前管理对象没有可核对的网关。","help"));
    panel.append(table(["网关","心跳","快照状态","当前版本","最后应用","最后检查","说明"],data.nodes.map(n=>[
      n.name,n.checked_at ? badge(n.healthy?"正常":"失联",n.healthy):"—",
      n.ready?badge("已同步",true):el("span",n.version?"沿用上次快照":"未确认","badge warn"),
      key(n.version),recordTime(n.updated_at),recordTime(n.checked_at),n.reason || "—",
    ])));
    if (data.partial) panel.append(el("p","部分网关统计不可用或覆盖不足 24 小时。","insight-result caution"));
  }
  draw(sync);
}
function blockCheck() {
  const dialog=recordModal("模拟屏蔽匹配",false,"wide");
  const form=el("form",undefined,"form-grid block-check");
  const domain=field("完整域名","name"), ip=field("客户端 IP（选填）","ip");
  $("input",domain).required=true;
  $("input",domain).placeholder="www.example.com";
  const view=recordSelect("解析视图","view",[["","默认视图"],...(state.views || []).map(v=>[v,v])]);
  const buttonRow=el("div",undefined,"block-check-run");
  const run=el("button","检查匹配","primary");
  buttonRow.append(run);
  const output=el("div",undefined,"block-result");
  form.append(domain,ip,view,buttonRow);
  dialog.append(el("p","只检查当前规则和本地 CNAME 链，不访问上游，不计入命中。填写客户端 IP 时自动选择视图。","help"),form,output);
  const signal=libraryLifetime(dialog);
  let pending;
  signal.addEventListener("abort",()=>pending?.abort(),{once:true});
  form.oninput=()=>{
    pending?.abort();
    $("select",view).disabled=!!$("input",ip).value.trim();
    run.disabled=false;
    output.replaceChildren();
  };
  form.onsubmit=async e=>{
    e.preventDefault();
    if (run.disabled) return;
    run.disabled=true;
    const request=pending=new AbortController();
    try {
      const result=await blockCall("match",{...Object.fromEntries(new FormData(form)),expected:state.revision},request.signal);
      if (request.signal.aborted) return;
      const conclusion=result.blocked?"屏蔽 · NXDOMAIN":"未被域名屏蔽";
      output.replaceChildren(el("p",conclusion+" · 查询视图 "+(result.view || "默认"),"insight-result"+(result.blocked?" caution":"")));
      for (const [index,step] of result.steps.entries()) {
        output.append(el("h3",(index?"CNAME 目标 · ":"查询域名 · ")+step.name));
        if (!step.rules?.length) output.append(el("p","无匹配规则。","help"));
        else output.append(table(["候选规则","匹配方式","视图","动作","判定"],step.rules.map(r=>[
          r.name,blockText(r,"match"),blockText(r,"view"),blockActionBadge(r),step.winner===r.id?badge(r.reason,true):r.disabled?"停用":r.reason,
        ])));
      }
    } catch(err) {
      if (!request.signal.aborted) output.replaceChildren(el("p",err.message,"domain-warnings"));
    } finally {if (!request.signal.aborted) run.disabled=false;}
  };
  $("input",domain).focus();
}

function blockDetails(id,tab="facts") {
  const dialog=recordModal("屏蔽规则详情",false,"wide");
  workspace.addLinks(dialog,"blocks",id);
  const signal=libraryLifetime(dialog),tabs=el("div",undefined,"record-tabs ui-segments");
  const body=el("div",undefined,"block-detail");
  const revision=state.revision,panes=new Map();
  let data,request,active;
  const available=()=>!signal.aborted && body.isConnected && dialog.open;
  signal.addEventListener("abort",()=>request?.abort(),{once:true});
  const choices=[["facts","基本信息"],["impact","影响域名"],["coverage","覆盖关系"],["stats","命中统计"],["history","变更历史"]];
  for(const [section,label] of choices){
    const b=button(label,()=>select(section));
    b.dataset.key=section;
    tabs.append(b);
  }
  dialog.append(tabs,body);
  function select(section){
    if(section===active)return;
    if(active){
      request?.abort();
      const previous=panes.get(active);
      previous.top=dialog.scrollTop;
      previous.restore=ui.rememberPane(body);
      previous.content.replaceChildren(...body.childNodes);
    }
    active=body.dataset.tab=section;
    for(const b of tabs.children){
      b.classList.toggle("primary",b.dataset.key===section);
      b.setAttribute("aria-pressed",String(b.dataset.key===section));
    }
    if(!panes.has(section))panes.set(section,{content:document.createDocumentFragment(),page:1});
    const pane=panes.get(section);
    body.inert=false;
    body.removeAttribute("aria-busy");
    body.append(pane.content);
    dialog.scrollTop=pane.top||0;
    pane.restore?.();
    if(!pane.ready||section==="stats")load(section,pane.page);
  }
  async function load(section,page){
    if(!available()||active!==section)return;
    request?.abort();
    const task=request=new AbortController(),pane=panes.get(section);
    const current=()=>available()&&request===task&&!task.signal.aborted&&section===active;
    const result=document.createDocumentFragment();
    if(!pane.ready)ui.detailLoading(body);
    body.setAttribute("aria-busy","true");
    body.inert=true;
    try{
      if(section==="history"){
        const history=await blockQuery("history",{id,page,size:25,expected:revision},task.signal);
        if(!current())return;
        showHistory(result,history,page);
        if(page!==pane.page)dialog.scrollTop=0;
        pane.page=page;
      }else{
        if(!data||section==="stats"){
          const info=await blockQuery("detail",{id,expected:revision},task.signal);
          if(!current())return;
          data=info;
        }
        if(section==="facts"){
          result.append(blockFacts(data.rule),dnsDiagnostic.buttonTo(dialog,{name:data.rule.name,view:data.rule.view||undefined}));
          if(businessEditable()){
            const actions=el("div",undefined,"dialog-actions");
            actions.append(button("编辑",()=>blockEditor(data.rule),"primary"));
            result.append(actions);
          }
        }
        if(section==="impact")blockImpact(result,data);
        if(section==="coverage"){
          if(data.rule.coverage==="orphan")result.append(el("p","此例外目前没有对应的有效屏蔽范围。","insight-result caution"));
          blockCoverage(result,data);
          if(businessEditable()&&!data.rule.disabled)
            result.append(button("预览停用影响",()=>blockChange({action:"disable",ids:[id]},{parent:dialog})));
        }
        if(section==="stats")blockStats(result,data,pane);
      }
      pane.ready=true;
      body.replaceChildren(result);
    }catch(err){
      if(!current())return;
      pane.ready=false;
      ui.detailError(body,err.message,()=>load(section,page));
    }finally{
      if(current()){body.removeAttribute("aria-busy");body.inert=false;}
    }
  }
  function showHistory(host,result,page){
    const rows=result.rows||[];
    if(!rows.length)return host.append(el("p","无可用的历史变更记录。","help"));
    host.append(el("p","影响数量按整次变更统计。恢复时将与当前版本比较，保留原规则标识和创建信息。","help"));
    const title=el("div",undefined,"block-history-head");
    for(const text of ["时间 / 版本","操作员","操作","影响","变更明细"])title.append(el("span",text));
    host.append(title);
    for(const row of rows){
      const detail=el("details",undefined,"block-history-row"),summary=el("summary");
      const action=blockLabels[row.action?.replace(/^block[.]/,"")]||row.action;
      summary.append(el("span",recordTime(row.time)+" · "+row.revision),el("span",row.actor),el("span",action),
        el("span",row.affected),el("span","查看变化"));
      detail.append(summary,table(["字段","原值","新值"],blockDiff(row.before,row.after)));
      if(businessEditable()){
        const controls=el("div",undefined,"record-history-actions");
        for(const [before,title] of [[true,"恢复至变更前"],[false,"恢复至变更后"]]){
          if(before?!row.before:!row.after)continue;
          controls.append(button(title,()=>blockChange({action:"restore",event:row.id,before,rule:{id}},
            {parent:dialog,revision,hold:true})));
        }
        if(controls.childElementCount)detail.append(controls);
      }
      host.append(detail);
    }
    const actions=el("div",undefined,"dialog-actions");
    const back=button("上一页",()=>load("history",page-1)),next=button("下一页",()=>load("history",page+1));
    back.disabled=page===1;
    next.disabled=!result.more;
    actions.append(el("span","第 "+page+" 页","help"),back,next);
    host.append(actions);
  }
  select(tab);
}
// 使用网关统计窗口内的整点分组。首尾通常只覆盖部分小时，重启前的柱留空。
function blockStats(body,{stats,sync,rule,now},pane) {
  const p=el("div",undefined,"block-stats");
  body.append(p);
  const nodes=stats?.nodes || [];
  const choose=recordSelect("网关","gateway",[["","全部网关"],...nodes.map((n,i)=>[String(i),n.name])]);
  const chart=el("div",undefined,"block-chart");
  const bar=el("div",undefined,"block-subhead");
  bar.append(el("strong","最近 24 小时"),choose);
  p.append(bar);
  if (sync?.partial) p.append(el("p","统计覆盖不完整。部分网关失联、运行不足 24 小时或仅提供部分样本。","insight-result caution"));
  p.append(chart);
  const topList=el("div");
  const draw=()=>{
    const key=$("select",choose).value;
    const selected=key===""?nodes:[nodes[Number(key)]];
    const live=sync?.available?selected.filter(n=>!n.unavailable):[];
    chart.replaceChildren();
    topList.replaceChildren();
    const total=key===""?stats:live[0];
    const labels=el("div",undefined,"block-stats-counts");
    for (const [field,title] of [["hits","合计"],["direct","直接"],["cname","CNAME"],["last_hit","最近命中"]]) {
      const pair=el("div",undefined,field);
      pair.append(el("span",title),el("strong",!live.length?"—":field==="last_hit"?recordTime(total[field]):(total[field] || 0).toLocaleString()));
      labels.append(pair);
    }
    const hours=new Map();
    for (const node of live) for (const h of node.hours || []) {
      const point=hours.get(h.hour) || {direct:0,cname:0};
      point.direct+=h.direct;
      point.cname+=h.cname;
      hours.set(h.hour,point);
    }
    const from=now-86400;
    const maximum=Math.max(1,...Array.from(hours.values(),h=>h.direct+h.cname));
    const scale=el("div",undefined,"block-scale");
    const values=el("div",undefined,"block-y");
    const tick=new Intl.NumberFormat("zh-CN",{notation:"compact",maximumFractionDigits:1});
    for (const y of live.length?[maximum,maximum>1?Math.floor(maximum/2):null,0]:[]) {
      const number=el("span",y===null?"":tick.format(y));
      if (y!==null) {
        number.style.bottom=(y/maximum*100)+"%";
        number.title=y.toLocaleString();
      }
      values.append(number);
    }
    const buckets=el("div",undefined,"block-bars");
    const axis=el("div",undefined,"block-axis");
    const first=(from-from%3600);
    if(!live.length)buckets.append(el("p",key===""?"当前没有可用的网关命中数据。":"此网关统计不可用。","help"));
    for (let h=first,i=0;h<=now;h+=3600,i++) {
      const stamp=beijingClock.format(new Date(h*1000)).slice(0,5);
      const label=el("span",i%4===0?(i===0?"昨日 ":i===24?"今日 ":"")+stamp:"");
      axis.append(label);
      if(!live.length)continue;
      const point=hours.get(h) || {direct:0,cname:0};
      const windowStart=recordTime(Math.max(h,from)), end=recordTime(Math.min(now,h+3600));
      const slot=el("div");
      slot.tabIndex=0;
      const missing=live.every(n=>n.started_at>=h+3600);
      if (missing) slot.className="missing";
      slot.title=windowStart+" — "+end+(missing?" · 没有统计":" · 直接 "+point.direct+" · CNAME "+point.cname);
      slot.setAttribute("aria-label",slot.title);
      for (const part of ["direct","cname"]) {
        const value=el("span",undefined,part);
        value.style.height=(point[part]/maximum*100)+"%";
        slot.append(value);
      }
      buckets.append(slot);
    }
    scale.append(values,buckets,axis);
    chart.append(labels,scale,el("p","按北京时间的整点分组，首尾小时仅统计窗口内的请求。","help"));
    if (blockMode(rule.name)!=="exact" && live.some(n=>n.top_enabled)) {
      const top=live.flatMap(n=>(n.top || []).map(v=>[n.name,v.name,v.hits]));
      topList.append(el("h3","热门子域名"));
      if (top.length) topList.append(libraryTable(["网关","子域名","命中次数"],top,row=>row));
      else topList.append(el("p","暂无子域名样本。","help"));
    }
  };
  const select=$("select",choose);
  const chosen=nodes.findIndex(n=>n.name===pane.gateway);
  select.value=chosen<0?"":String(chosen);
  select.onchange=()=>{pane.gateway=select.value===""?"":nodes[Number(select.value)].name;draw();};
  draw();
  p.append(table(["网关","总次数","直接","CNAME","最近命中","统计起点","覆盖"],nodes.map(n=>[
    n.name,...(n.unavailable?["—","—","—","—","—","不可用"]:[
      n.hits,n.direct,n.cname,recordTime(n.last_hit),recordTime(Math.max(n.started_at,now-86400)),n.partial?"部分":"完整",
    ]),
  ])));
  p.append(topList);
}
