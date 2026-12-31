// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

"use strict";
let diagnosisDraft;

function recordCall(path, body, signal) {
  return nodeAPI("/api/records/" + path, {method:"POST", body:JSON.stringify(body), signal});
}
function recordQuery(mode, fields = {}, signal = pageController?.signal) {
  return recordCall("query", {mode, expected:state?.revision, ...fields}, signal);
}
async function requestRecordPage(signal) {
  const {search, filters, sort, page, size, selected} = recordList;
  const result = await recordCall("query", {
    search, filter:filters, sort:sort.key, direction:sort.direction, page, size, ids:[...selected],
  }, signal);
  result.receivedAt = performance.now();
  return result;
}
function recordModal(title, review = false, layout = "drawer") {
  const kind = review ? "record-review" : "record-tools";
  const base = document.getElementById(kind);
  // 同类窗口嵌套时保留父级表单、事件处理和滚动位置。
  const dialog = base.open ? el("dialog") : base;
  if (dialog !== base) {
    dialog.id = kind + "-" + newID();
    dialog.setAttribute("aria-labelledby", dialog.id + "-title");
    document.body.append(dialog);
  }
  dialog.classList.add(kind);
  ui.drawer(dialog,layout);
  const heading = el("div", undefined, "dialog-heading");
  const label = el("h2", title);
  label.id = dialog.id + "-title";
  heading.append(label, dialogCloseButton(dialog));
  dialog.replaceChildren(heading);
  dialog.oncancel = null;
  dialog.onclose = () => {
    if (!dialog.open) {
      syncMessageSurface();
      motion.afterExit(dialog,()=>dialog === base ? dialog.replaceChildren() : dialog.remove());
    }
  };
  motion.open(dialog);
  syncMessageSurface();
  return dialog;
}
function recordSelect(title, name, options, value) {
  const label = el("label", title);
  const box = el("select");
  box.name = name;
  for (const [id, text] of options) box.add(new Option(text, id));
  if (value !== undefined) box.value = value;
  label.append(box);
  return label;
}
function recordViewField(views, current) {
  return recordSelect("解析视图", "view", [["","默认"], ...(views || []).map(v => [v.name,v.name+(v.disabled?"（停用）":"")])], current || "");
}
async function editDomain(id = "", copy = false, detail) {
  requireBusinessWrite();
  const group = managementKey;
  const options = await recordQuery("editor", {id, latest: true});
  if (page !== "records" || managementKey !== group || $("#editor").open || motion.top() !== detail?.closest("dialog")) return;
  requireBusinessWrite();
  recordEditor(options, copy, detail);
}

function copyable(content, text, label) {
  const wrap = el("span", undefined, "quick-value");
  const copy = button("⧉", async () => {
    try { await navigator.clipboard.writeText(text); }
    catch {
      const field=el("textarea",undefined,"visually-hidden");
      wrap.append(field); field.value=text; field.select();
      try {if(!document.execCommand("copy"))throw Error("复制失败，请手动复制。");}
      finally {field.remove();copy.focus({preventScroll:true});}
    }
    copy.textContent = "✓";
    setTimeout(() => copy.textContent = "⧉", 1300);
  }, "plain quick-copy");
  copy.title = "复制"+label;
  copy.setAttribute("aria-label",copy.title);
  wrap.append(content, copy);
  return wrap;
}
function domainCell(column, r, links) {
  if (column.key === "name") {
    const name = button(r.name, () => domainDetails(r.id), "plain domain-link");
    name.title = r.name;
    return copyable(name, r.name.replace(/\.$/,""), "域名");
  }
  if (column.key === "value") {
    const content = column.value(r,links);
    const node = typeof content === "string" ? el("span",content) : content;
    node.title = r.value;
    if (r.type==="PTR" && r.reverse_of) {
      const linked=el("span",undefined,"record-status");
      linked.append(node,el("span","关联","badge"));
      return copyable(linked,r.value,"记录值");
    }
    return copyable(node,r.value,"记录值");
  }
  const result=column.value(r,links);
  if (typeof result !== "string" || result === "—") return result;
  const text=el("span",result);
  text.title=result;
  return text;
}
// 三类记录共用条件、批量范围和空态。所有计数都基于当前业务版本。
function recordFilters(host,filter,search,list,reload,clear){
  const labels={types:"类型",view:"视图",status:"状态",owner:"负责人",project:"项目",createdBy:"操作员",actor:"操作员",
    force:"强制解析",linked:"常用关联",duplicate:"重复值",expiry:"有效期",zone:"区域",id:"定位记录",
    category:"分类",source:"来源",source_id:"来源编号",batch:"导入批次",impact:"内网影响",coverage:"覆盖关系",
    hits:"最近 24 小时命中",match:"匹配方式",action:"动作",references:"关联数",hitRange:"命中次数",
    created:"创建时间",updated:"修改时间",expires:"到期时间",last:"最近命中"};
  const filters=list.filters||{},entries=[];
  function chip(key,text,keys=[key]){
    entries.push({label:(labels[key]||key)+" · "+text,remove:()=>{
      for(const name of keys)delete filters[name];
      reload();
    }});
  }
  if(list.search.trim())entries.push({label:"搜索 · "+list.search.trim(),remove:()=>{
    $("input",search).value=list.search="";reload();
  }});
  const ranges={references:["minRefs","maxRefs"],hitRange:["min_hits","max_hits"]};
  for(const key of ["created","updated","expires","last"]){
    ranges[key]=list.key==="blocks"?[key+"_from",key+"_to"]:[key+"From",key+"To"];
  }
  const handled=new Set();
  for(const [key,[a,b]] of Object.entries(ranges)){
    if(filters[a]==null&&filters[b]==null)continue;
    const format=v=>key==="references"||key==="hitRange"?v:recordTime(Number(v));
    const text=filters[a]!=null&&filters[b]!=null?format(filters[a])+" 至 "+format(filters[b])
      :filters[a]!=null?"≥ "+format(filters[a]):"≤ "+format(filters[b]);
    const keys=key==="expires"?[a,b,"expiry"]:[a,b];
    keys.forEach(k=>handled.add(k));chip(key,text,keys);
  }
  for(const [key,v] of Object.entries(filters)){
    if(v==null||handled.has(key))continue;
    const text=key==="types"?v.join("、")
      :key==="view"?v==="@default"?"所有视图":v||"默认视图"
      :key==="status"?({enabled:"启用",disabled:"停用",soon:"即将到期",expiring:"即将到期",expired:"已到期"})[v]
      :key==="force"?v?"开启":"关闭":key==="linked"?v?"已关联":"未关联":key==="duplicate"?v?"有重复":"无重复"
      :key==="expiry"?v==="permanent"?"永久":"指定范围":key==="zone"?state.zone_name||"已指定"
      :key==="match"?blockModes[v]:key==="coverage"?blockRelations[v]:key==="action"?blockActions[v]
      :key==="hits"||key==="impact"?v==="yes"?"有":"无":key==="category"&&v==="@empty"?"未分类":v||"未填写";
    chip(key,text??v);
  }
  interactions.bar(host,ui.chips(filter,entries,clear));
}
function recordDownloadLabel(scope,count){
  return "导出"+({all:"全部",selected:"已选",filtered:"筛选结果"})[scope]+" · "+count+" 条";
}
// 只有在当前查询和勾选都未变化、匹配数量确认无误后，才替换原选择。
function recordMatchActions(count,outside,select) {
  if(!count)return [];
  const make=(label,append)=>{
    const control=button(label+" · "+count+" 条",async()=>{
      control.disabled=true;
      try{await select(append);}finally{control.disabled=false;}
    },"plain");
    control.title=append?"保留筛选外的 "+outside+" 条并选中全部匹配项":
      outside?"移除筛选外的 "+outside+" 条，仅选中全部匹配项":"选择所有页的匹配项";
    return control;
  };
  return outside?[make("仅选择匹配项",false),make("追加匹配项",true)]:[make("选择全部匹配",false)];
}
// 固定高频短字段，仅由用户选择的列决定最低表宽。名称、记录值和备注共享剩余空间。
function recordColumnLayout(grid,list,fields,editable) {
  const table=$("table",grid);
  const heads=table.tHead.rows[0].cells;
  const actionWidth=editable?(list.key==="blocks"?160:210):74;
  const widths={view:list.key==="blocks"?78:68,type:76,ttl:76,owner:80,project:84,created_by:90,
    created_at:166,updated_at:166,expires_at:166,references:98,category:72,match:104,
    action:68,hits:96,last_hit:166,batch:132,coverage:105,source:110,source_id:134,
    status:list.key==="records"?160:list.key==="blocks"?92:78};
  let min=actionWidth+(editable?36:0);
  fields.forEach(({key},i)=>{
    const width=widths[key];
    if(width)heads[i+1].style.setProperty("--field-width",width+"px");
    min+=width||(list.key==="blocks"?103:116);
  });
  table.style.setProperty("--record-min",min+"px");
  table.style.setProperty("--action-width",actionWidth+"px");
  table.classList.add("record-fixed");
}
function recordTableLayout(grid,list,fields,total,subject,add,reset,sort){
  const mobile=el("div",undefined,"record-mobile-sort");
  const by=recordSelect("排序方式","sort",list.columns.map(c=>[c.key,c.label]),list.sort.key);
  const order=button(list.sort.direction==="asc"?"升序 ↑":"降序 ↓",()=>sort(list.sort.key));
  $("select",by).onchange=e=>sort(e.target.value);
  mobile.append(by,order);
  grid.prepend(mobile);
  const readable=businessEditable();
  const tableHead=grid.querySelectorAll("thead th");
  for(const tr of grid.querySelectorAll("tbody tr")){
    fields.forEach((field,i)=>tr.cells[i+1].dataset.label=field.label);
    if(!readable)tr.cells[0].hidden=true;
  }
  if(!readable&&tableHead.length)tableHead[0].hidden=true;
  recordColumnLayout(grid,list,fields,readable);
  if(!total){
    const filtered=list.search.trim()||Object.keys(list.filters||{}).length;
    const help={records:"添加记录，让内网域名解析到指定地址。",common_records:"保存可复用的记录值，供域名记录关联。",blocks:"添加屏蔽规则或为指定域名设置例外。"};
    ui.empty(grid,filtered?"没有符合条件的"+subject:"尚未配置"+subject+"。"+(readable?help[list.key]:""),
      filtered?button("清除筛选",reset):readable?button("添加"+subject,add):undefined);
  }
}
function replacementScope(list,matching){
  const picked=list.selected.size,active=list.search.trim()||Object.keys(list.filters||{}).length;
  const options=[];
  if(picked)options.push(["selected","已选 "+picked+" 条"]);
  if(active&&matching)options.push(["filtered","本次筛选结果 "+matching+" 条（含其他页）"]);
  if(!options.length)options.push(["","请先选择范围"]);
  options.push(["all","全部记录（忽略搜索和筛选）"]);
  const field=recordSelect("查找范围","scope",options);
  $("select",field).required=true;
  return field;
}
async function replacementIDs(scope,list,revision,ids,query){
  if(scope==="selected"&&ids.length)return {ids};
  if(scope==="all")return {all:true};
  if(scope!=="filtered"||!(list.search.trim()||Object.keys(list.filters).length)||!state.matched)
    throw Error("请选择查找范围");
  const count=state.matched;
  const result=await query("ids",{expected:revision,search:list.search,filter:list.filters});
  if(!result.ids?.length||result.ids.length!==count||state?.revision!==revision)
    throw Error("筛选范围已变化，请刷新列表后重试");
  return {ids:result.ids};
}

// 延期与重新定时分开。生成预览时锁定基准时间，确认时沿用。
function batchExpiryFields(grid,nowFn,unit){
  const mode=recordSelect("调整方式","expiry",[["extend","延长有效期"],["reset","从现在起重新计时"],["at","指定到期时间"],["forever","改为永久有效"]]);
  const block=unit==="block";
  const duration=block?field("天数","duration","7","number"):recordSelect("时长","duration",[[1,"1 小时"],[6,"6 小时"],[12,"12 小时"],[24,"1 天"],[168,"7 天"],[720,"30 天"],[2160,"90 天"],[4320,"180 天"],[8760,"365 天"]],"168");
  const until=field("到期时间（北京时间）","time","","datetime-local");
  const type=$("select",mode),amount=$("input,select",duration),end=$("input",until);
  if(block)Object.assign(amount,{min:"1",max:"3650",required:true});
  const hint=el("p","","help full");
  function changed(){
    amount.disabled=duration.hidden=!["extend","reset"].includes(type.value);
    end.disabled=until.hidden=type.value!=="at";end.required=!end.disabled;
    hint.textContent={
      extend:"从原到期时间延长。已到期项从当前时间起算，永久项保持不变。",
      reset:"从预览时间重新计时。可能缩短原有效期，永久项将变为临时项。",
      at:"将所有选中项设为指定日期，永久项将变为临时项。",
      forever:"清除所有选中项的到期时间。"
    }[type.value];
    hint.classList.toggle("domain-warnings",["at","reset"].includes(type.value));
  }
  type.onchange=changed;changed();grid.append(mode,duration,until,hint);
  return ()=>{
    const now=Math.floor(nowFn()),seconds=Number(amount.value)*(block?86400:3600);
    if(!amount.disabled&&!amount.reportValidity())throw Error("请输入有效时长");
    if(type.value==="extend")return block?{days:Number(amount.value),expires_at:now}:{extend_seconds:seconds,anchor:now};
    const expires=type.value==="forever"?0:type.value==="at"?expirySeconds(end.value):now+seconds;
    if(type.value!=="forever"&&!(expires>now)){
      ui.invalid(end,"请选择未来的到期时间");throw Error("请选择未来的到期时间");
    }
    return block?{expires_at:expires}:{expires};
  };
}
function expirySummary(host,impact){
  if(!impact)return;
  const summary=el("p",[
    ["延长",impact.extended],["缩短",impact.shortened],["永久转临时",impact.to_temporary],
    ["转为永久",impact.to_permanent],["不变",impact.unchanged]
  ].map(([name,n])=>name+" "+n+" 条").join(" · "),"help");
  if(impact.shortened||impact.to_temporary)summary.classList.add("domain-warnings");
  host.append(summary);
}
function domainActions(r) {
  if (!businessEditable()) return button("详情",()=>domainDetails(r.id));
  const actions = el("div", undefined, "record-row-actions");
  const single = action => planRecordChange({action,ids:[r.id]});
  actions.append(button("编辑",()=>editDomain(r.id)),button("复制",()=>editDomain(r.id,true)),
    button(r.disabled?"启用":"停用",()=>single(r.disabled?"enable":"disable")),
    button("删除",()=>single("delete"),"danger"));
  return actions;
}

// 只冻结旧数据的操作，不挪动表头、分页和搜索框。错误和重试入口独立于禁用区。
function recordQueryNotice(rows,pager,dock,retry,list,clear) {
  const host=el("div",undefined,"list-query-notice");
  host.hidden=true;rows.before(host);
  return {
    pending(){
      host.hidden=true;
      rows.setAttribute("aria-busy","true");
    },
    loaded(){
      host.hidden=true;rows.removeAttribute("aria-busy");
    },
    failed(message){
      $("#updated").textContent="";
      rows.removeAttribute("aria-busy");
      const old=!!$("table",rows);
      rows.inert=true;
      pager.busy(true);pager.element.hidden=!old;
      interactions.clear(dock);
      host.classList.toggle("over-list",old);
      const bar=el("div");
      const text=el("span",(old?"查询失败，下方为上次结果。":"查询失败。")+message);
      text.setAttribute("role","alert");bar.append(text);
      if(list.search.trim()||Object.keys(list.filters||{}).length)bar.append(button("清空筛选",clear));
      bar.append(button("重新查询",retry));
      host.replaceChildren(bar);host.hidden=false;
    }
  };
}
function domainRecords() {
  const list = recordList;
  list.filters ||= {};
  let timer, pending, expiryTimer, deferred = false, ready = false;
  let serial = 0, selectionSerial = 0;
  const signal = pageController.signal;
  const counts = el("div",undefined,"domain-counts record-summary");
  const search = searchBox("搜索域名、记录、负责人、项目或备注", list.search, value => {
    delete list.filters.id;
    list.search=value;
    resetResults(300);
  });
  $("input",search).title = "支持 domain:、ip:（含 CIDR）、owner:、project: 精确查询";
  const filter = button("筛选", async () => {
    const ticket = serial;
    const settings = await recordQuery("options");
    if (isCurrent(ticket)) filterDialog(settings, filter, next => { list.filters=next;resetResults(); });
  });
  const reset = button("重置", () => {
    list.search = $("input",search).value = "";
    list.filters = {};
    resetResults();
  },"plain");
  const actions=[search,filter],chips=el("div");
  const add = button("添加记录",()=>editDomain(),"primary");
  if (businessEditable()) actions.push(add);
  const columnsButton=columnButton(paint,list);
  actions.push(columnsButton);
  const selection=el("div");
  const batch = button("批量操作",()=>{if (ready) domainBatch();});
  const bin = button("回收站", showRecycleBin);
  const find=button("查找与替换",()=>{if(ready)batchFields("replace");});
  const download = button("导出记录", async()=>{
    if (!ready || download.disabled || !editable()) return;
    const ticket = serial, picked = selectionSerial;
    const {scope, count} = exportRange();
    if (!count) return;
    download.disabled = true;
    try {
      const {records} = await recordQuery("export", {
        scope, ids:[...list.selected], search:list.search, filter:list.filters,
        sort:list.sort.key, direction:list.sort.direction,
      });
      if (!isCurrent(ticket,picked)) return;
      if (!Array.isArray(records) || records.length !== count ||
          (scope === "selected" && records.some(row=>!list.selected.has(row.id)))) {
        load();
        throw Error("导出范围已变化，请重新核对后再导出。");
      }
      DNSForms.download("hmengine-dns-records.json",{format:"hmengine-dns-records/2",records});
    } finally {
      if (isCurrent(ticket,picked)) download.disabled = !ready || !exportRange().count;
    }
  });

  const file = el("input");
  const upload = button("导入记录",()=>file.click());
  if (businessEditable()) {
    file.type="file";file.id="record-import-file";file.accept=".json";file.hidden=true;
    file.onchange = async () => {
      const chosen=file.files[0];file.value="";
      if (!chosen || !ready) return;
      const ticket=serial;
      try {
        if(chosen.size>8*1024*1024)throw Error("文件超过 8 MB，请拆分后导入。");
        const data=JSON.parse(await chosen.text());
        if (!isCurrent(ticket) || !ready) return;
        await planRecordChange({action:"import",import:data},{hold:true});
      } catch(e){notice(e instanceof SyntaxError ? "请选择正确的 JSON 文件" : e.message);}
    };
    actions.push(file);
  }
  const more=ui.more(businessEditable()?[upload,download,find,bin]:editable()?[download]:[]);
  actions.push(more);
  const panelEl = panel("域名记录",actions);
  panelEl.classList.add("records-panel","domain-panel");
  const heading=el("div",undefined,"domain-heading");
  const toolbar=$(".toolbar",panelEl);
  heading.append($("h2",toolbar),counts);
  toolbar.prepend(heading);
  const rows=el("div",undefined,"record-table");
  const pager=recordPager(()=>load(),list);
  appendLibraryReturn(panelEl);
  panelEl.append(chips,rows,pager.element);
  $("#content").append(ui.batchRegion(panelEl,selection));
  const queryNotice=recordQueryNotice(rows,pager,selection,()=>load(),list,()=>reset.click());

  function isCurrent(ticket, picked = selectionSerial) {
    return !signal.aborted && panelEl.isConnected && ticket===serial && picked===selectionSerial;
  }
  function exportRange() {
    if (list.selected.size) return {scope:"selected",count:list.selected.size};
    if (list.search.trim() || Object.keys(list.filters).length) return {scope:"filtered",count:state.matched};
    return {scope:"all",count:state.total};
  }
  function resetResults(delay=0){
    list.page=1;
    load(delay);
  }
  function updateFilters() {
    recordFilters(chips,filter,search,list,()=>resetResults(),()=>reset.click());
  }
  function loading() {
    queryNotice.pending();
    ready=false;ui.closeMenu();more.inert=true;
    updateFilters();
    rows.inert=counts.inert=true;pager.busy(true);
    selection.inert=true;
    filter.disabled=columnsButton.disabled=pager.selectAll.disabled=batch.disabled=download.disabled=add.disabled=upload.disabled=bin.disabled=true;
  }
  function failed(message) {
    loading();
    queryNotice.failed(message);
  }
  function load(delay=0){
    clearTimeout(timer);
    clearTimeout(expiryTimer);
    pending?.abort();
    deferred=false;
    const ticket=++serial;
    loading();
    timer=setTimeout(async()=>{
      if (!isCurrent(ticket)) return;
      pending=new AbortController();
      try {
        const next=await requestRecordPage(pending.signal);
        if (!isCurrent(ticket)) return;
        state=next;
        ready=true;
        paint();
        markUpdated();
      }catch(err){
        if (err.name==="AbortError" || !isCurrent(ticket)) return;
        if(err.status===403)rows.replaceChildren();
        failed(err.message);
      }
    },delay);
  }
  // 到期与提前 7 天的状态切换以服务端时间为准，避免定时重载正在编辑的记录。
  function checkTime(){
    if (!ready || !isCurrent(serial)) return;
    if (document.hidden || $("dialog[open]")) {deferred=true;return;}
    load();
  }
  function scheduleExpiry() {
    clearTimeout(expiryTimer);
    if (!state.next_change) return;
    const ms=(state.next_change-recordServerNow())*1000+150;
    expiryTimer=setTimeout(checkTime, Math.max(100,Math.min(ms,2147483647)));
  }
  signal.addEventListener("abort",()=>{
    clearTimeout(timer);clearTimeout(expiryTimer);pending?.abort();
  },{once:true});
  document.addEventListener("visibilitychange",()=>{
    if (!document.hidden) checkTime();
  },{signal});
  document.addEventListener("close",()=>{
    if (deferred) checkTime();
  },{capture:true,signal});
  function changeSort(key) {
    list.sort={key,direction:list.sort.key===key&&list.sort.direction==="asc"?"desc":"asc"};
    try{desk.prefs.setItem(list.prefix+"sort",JSON.stringify(list.sort));}catch{}
    resetResults();
  }
  function selectState(){
    if (!ready || !isCurrent(serial)) return;
    const picked = ++selectionSerial;
    const selected=list.selected;
    const boxes=[...rows.querySelectorAll(".record-selection")];
    let checked=0;
    for(const box of boxes){box.checked=selected.has(box.value);if(box.checked)checked++;}
    pager.selectAll.disabled=!businessEditable()||!boxes.length;
    pager.selectAll.checked=!!checked&&checked===boxes.length;
    pager.selectAll.indeterminate=checked>0&&checked<boxes.length;
    const {scope,count}=exportRange();
    download.textContent=recordDownloadLabel(scope,count);
    download.title={all:"导出全部记录",selected:"仅导出勾选的记录",filtered:"导出全部筛选结果（含其他页）"}[scope];
    download.disabled=!count;
    download.hidden=!!selected.size&&businessEditable();
    if(!download.hidden)return interactions.bar(selection);
    state.outside=(state.outside||[]).filter(id=>selected.has(id));
    const outside=state.outside.length, inside=selected.size-outside;
    const commands=[batch,button(download.textContent,()=>download.click())],choices=[];
    const view=async()=>{
      const ticket=serial;
      const result=await recordQuery("selection",{ids:[...selected],search:list.search,filter:list.filters,
        sort:list.sort.key,direction:list.sort.direction});
      if (!isCurrent(ticket,picked) || !ready) return;
      state.outside=result.outside || [];
      selectState();
      chosenRecords(result.records,new Set(state.outside),selectState);
    };
    const removeOutside=()=>{
      for (const id of state.outside) selected.delete(id);
      selectState();
    };
    if(inside<state.matched){
      choices.push(...recordMatchActions(state.matched,outside,async append=>{
        const ticket=serial;
        const result=await recordQuery("ids",{search:list.search,filter:list.filters});
        if (!isCurrent(ticket,picked) || !ready) return;
        if(result.ids.length!==state.matched){load();throw Error("匹配结果已变化，请重新选择");}
        if(!append)selected.clear();
        for (const id of result.ids) selected.add(id);
        selectState();
      }));
    }
    interactions.bar(selection,ui.batch({count:selected.size,offPage:selected.size-checked,outside,actions:commands,choices,view,removeOutside,clear:()=>{selected.clear();selectState();}}));
  }
  pager.selectAll.onchange=()=>{
    if (!ready) return;
    for(const r of state.records)pager.selectAll.checked?list.selected.add(r.id):list.selected.delete(r.id);
    selectState();
  };
  function paint(){
    if (!ready || !isCurrent(serial)) return;
    if(list.revision!==state.revision){list.selected.clear();list.revision=state.revision;}
    list.page=state.page;
    updateFilters();
    counts.replaceChildren(el("span","共 "+state.total.toLocaleString()+" 条"));
    if(list.filters.zone&&state.zone_name)counts.append(zonePage.link(state.zone_name,()=>zonePage.open({id:list.filters.zone,tab:1})));
    if(Object.keys(list.filters).length||list.search) counts.append(el("span","筛选结果 "+state.matched.toLocaleString()+" 条"));
    else for(const [key,label] of [["enabled","启用"],["disabled","停用"],["soon","即将到期"],["expired","已到期"]]){
      counts.append(button(label+" "+state.stats[key].toLocaleString(),()=>{list.filters={...list.filters,status:key};resetResults();},"plain"));
    }
    const links=commonIndex(state);
    const columns=list.columns.filter(c=>list.visible.has(c.key));
    const grid=table([el("span","选择","visually-hidden"), ...columns.map(c=>recordSortHeader(c,changeSort,list.sort)), "操作"],state.records.map(r=>{
      const box=el("input",undefined,"record-selection");
      box.type="checkbox";box.disabled=!businessEditable();box.value=r.id;
      box.setAttribute("aria-label","选择 "+r.name+" "+r.type+" "+r.value);
      box.onchange=()=>{box.checked?list.selected.add(r.id):list.selected.delete(r.id);selectState();};
      return [box,...columns.map(c=>domainCell(c,r,links)),domainActions(r)];
    }));
    const headers=grid.querySelectorAll("th");
    columns.forEach(({key},i)=>{
      const th=headers[i+1];th.classList.add("record-sort-header");
      th.setAttribute("aria-sort",key!==list.sort.key?"none":list.sort.direction==="asc"?"ascending":"descending");
    });
    recordTableLayout(grid,list,columns,state.matched,"域名记录",()=>editDomain(),()=>reset.click(),changeSort);
    more.inert=false;
    queryNotice.loaded();
    listMotion.replace(rows,grid,list,state.records);
    rows.inert=selection.inert=counts.inert=false;
    filter.disabled=columnsButton.disabled=false;
    batch.disabled=add.disabled=upload.disabled=bin.disabled=!businessEditable();
    pager.element.hidden=false;
    $(".record-select-all",pager.element).hidden=!businessEditable();
    pager.update(Math.max(1,Math.ceil(state.matched/list.size)));
    selectState();
    scheduleExpiry();
  }
  if (state.queryError) failed(state.queryError);
  else {ready=true;paint();}
}

// 只在用户展开时间条件时定位。首尾能同时放下时显示整对输入框，
// 窗口过矮时先露出起始项，不能滚动抽屉后面的列表。
function revealFilterDates(dialog, first, last) {
  if (!dialog.open || !first.getClientRects().length) return;
  first.focus({preventScroll:true});
  const start = first.parentElement.getBoundingClientRect();
  const end = last.parentElement.getBoundingClientRect();
  const top = $(".dialog-heading",dialog).getBoundingClientRect().bottom + 8;
  const bottom = $(".dialog-actions",dialog).getBoundingClientRect().top - 8;
  const target = end.bottom - start.top <= bottom - top ? end : start;
  if (start.top < top) dialog.scrollTop += start.top - top;
  else if (target.bottom > bottom) dialog.scrollTop += Math.min(start.top - top, target.bottom - bottom);
}

function filterDialog(data, filterButton, apply) {
  const dialog=recordModal("筛选域名记录");
  ui.filterSummary(dialog,filterButton);
  const form=el("form",undefined,"form-grid");
  const current=recordList.filters;
  const types=el("div",undefined,"record-types full");
  types.append(el("span","记录类型"));
  for(const type of recordTypes){
    const label=el("label");
    const box=el("input");box.type="checkbox";box.name="types";box.value=type;
    box.checked=current.types?.includes(type)||false;
    label.append(box,type);types.append(label);
  }
  form.append(types);
  const options=[
    ["解析视图","view",[["","默认"],...(data.views||[]).map(v=>[v.name,v.name])]],
    ["解析区域","zone",(data.zones||[]).map(z=>[z.id,z.name+" · "+(z.view||"所有视图")+(z.disabled?"（停用）":"")])],
    ["状态","status",[["enabled","启用"],["disabled","停用"],["soon","即将到期"],["expired","已到期"]]],
    ["强制解析","force",[[true,"开启"],[false,"关闭"]]],
    ["常用记录","linked",[[true,"已关联"],[false,"未关联"]]],
    ...[["负责人","owner","owners"],["项目","project","projects"],["操作员","createdBy","operators"]].map(([label,key,source])=>
      [label,key,[["","未填写"],...data[source].map(v=>[v,v])]]),
    ["到期时间","expiry",[["permanent","永久"],["range","指定范围"]]],
  ];
  for(const [label,key,items] of options){
    form.append(recordSelect(label,key,[["","全部"],...items.map(([id,text])=>[JSON.stringify(id),text])],JSON.stringify(current[key])||""));
  }
  const ranges=[["到期时间","expires"],["创建时间","created"],["修改时间","updated"]];
  for(const [label,key] of ranges){
    form.append(field(label+"起（北京时间）",key+"From",expiryInput(current[key+"From"]),"datetime-local"),
      field(label+"止（北京时间）",key+"To",expiryInput(current[key+"To"]),"datetime-local"));
  }
  const fields=form.elements;
  fields.expiry.parentElement.classList.add("full");
  const update=()=>{
    const hidden=fields.expiry.value!==JSON.stringify("range");
    for(const key of ["expiresFrom","expiresTo"])fields[key].parentElement.hidden=fields[key].disabled=hidden;
  };
  fields.expiry.onchange=()=>{
    update();
    if(!fields.expiresFrom.disabled)revealFilterDates(dialog,fields.expiresFrom,fields.expiresTo);
  };
  update();
  form.append(el("p","精确搜索支持 domain:域名、ip:地址或网段、owner:负责人、project:项目。","help full"));
  const buttons=el("div",undefined,"dialog-actions full");
  const submit=el("button","应用筛选","primary");submit.type="submit";
  buttons.append(button("重置筛选",()=>{dialog.close();apply({});}),submit);
  form.append(buttons);
  form.onsubmit=e=>{
    e.preventDefault();
    const filter={},values=new FormData(form);
    const types=values.getAll("types");
    if(types.length)filter.types=types;
    for(const [,key] of options) if(values.get(key)) filter[key]=JSON.parse(values.get(key));
    for(const [label,key] of ranges){
      if(key==="expires"&&filter.expiry!=="range")continue;
      const a=values.get(key+"From"),b=values.get(key+"To");
      if(a&&b&&a>b)return notice(label+"的开始时间不能晚于结束时间。");
      if(key==="expires"&&!a&&!b)return notice("请指定到期时间范围。");
      if(a)filter[key+"From"]=expirySeconds(a);
      if(b)filter[key+"To"]=expirySeconds(b)+59;
    }
    dialog.close();apply(filter);
  };
  dialog.append(ui.drawerForm(form));
}

const domainFields=[["rrset","记录集设置"],
  ["name","域名"],["type","类型"],["value","记录值"],["ttl","TTL / 秒"],["view","解析视图"],
  ["force_resolve","强制解析"],["common_record_id","常用记录关联"],["disabled","状态"],["expires_at","到期时间"],
  ["owner","负责人"],["project","项目"],["remark","备注"],
];
function domainText(r,key) {
  if (!r)return "—";
  if(key==="rrset")return engineUI.describe(r.rrset);
  if (key==="view")return r.view||"默认";
  if (key==="force_resolve")return r[key]?"开启":"关闭";
  if (key==="disabled")return r.disabled?"停用":"启用";
  if (key==="expires_at")return r[key]?recordTime(r[key]):"永久";
  return r[key]??"—";
}
function changedFields(before,after) {
  const fields=domainFields.filter(([k])=>domainText(before,k)!==domainText(after,k));
  return table(["字段","原内容","变更后"],fields.map(([key,label])=>[label,domainText(before,key),domainText(after,key)]));
}
// 详情按用途分组，长值和可复制内容独占整行。
function detailFacts(...groups) {
  const facts = el("div", undefined, "common-facts");
  for (const fields of groups) {
    const group = el("dl");
    for (const [label, value, wide] of fields) {
      const field = el("div", undefined, wide ? "fact-wide" : "");
      const data = el("dd");
      if (value == null || value === "" || value === "—") {
        data.textContent = "—";
        data.classList.add("fact-empty");
      } else data.append(value);
      field.append(el("dt", label), data);
      group.append(field);
    }
    facts.append(group);
  }
  return facts;
}

function ownershipFields(record) {
  return [["负责人", record.owner], ["项目", record.project], ["备注", record.remark, true]];
}

function auditFields(record) {
  return [
    ["操作员", record.created_by, true],
    ["创建时间", recordTime(record.created_at)],
    ["修改时间", recordTime(record.updated_at)],
  ];
}

function domainFacts(record, common) {
  const association = common ? [common.name, common.value, common.project, common.disabled ? "停用" : ""]
    .filter(Boolean).join(" · ") : "未关联";
  const value = (key, label) => copyable(el("span", record[key]),
    key === "name" ? record.name.replace(/\.$/, "") : record.value, label);
  return detailFacts([
    ["域名", value("name", "域名"), true],
    ["记录类型", badge(record.type)], ["状态", recordStatusCell(record)],
    ["记录值", value("value", "记录值"), true],
    ["TTL / 秒", record.ttl], ["解析视图", domainText(record, "view")],
    ["强制解析", domainText(record, "force_resolve")], ["到期时间", domainText(record, "expires_at")],
    ["常用记录", association, true],
    ...(record.type==="PTR"?[["反向记录来源",record.reverse_of?"自动关联":"手动维护",true]]:[]),
  ], ownershipFields(record), auditFields(record));
}

// 每次打开详情只创建一组页签，按对象保留已读内容和表单，不跨窗口保存。
function recordSections(dialog,tabs,anchor,activate) {
  const lifetime=libraryLifetime(dialog), sections=new Map();
  let current;
  function select(key) {
    const next=sections.get(key);
    if(lifetime.aborted||!next||next===current)return;
    if(current){
      current.restore=ui.rememberPane(current.pane);
      current.pane.hidden=true;
      current.control.classList.remove("primary");
      current.control.setAttribute("aria-pressed","false");
    }
    current=next;
    next.control.classList.add("primary");
    next.control.setAttribute("aria-pressed","true");
    next.pane.dataset.visit=String(1+Number(next.pane.dataset.visit||0));
    next.pane.hidden=false;
    dialog.dataset.tab=key;
    activate?.(key);
    if(next.started)next.restore?.();
    else {
      next.started=true;
      next.draw(next.pane,lifetime);
    }
  }
  function add(key,title,css,draw) {
    const control=button(title,()=>select(key)),pane=el("div",undefined,css);
    pane.dataset.detailSection=control.dataset.key=key;
    pane.hidden=true;pane.id="section-"+newID();
    control.setAttribute("aria-pressed","false");control.setAttribute("aria-controls",pane.id);
    sections.set(key,{control,pane,draw});
    tabs.append(control);anchor.before(pane);
  }
  return {add,select};
}

// 只在目标页成功后提交页码，历史明细不参与摘要行的列宽分配。
function recordHistory(host,signal,{hint,columns,query,row,empty="没有可显示的历史记录"}) {
  const area=el("div",undefined,"library-result library-history record-timeline");
  const controls=el("div",undefined,"history-controls");
  const label=el("span",undefined,"help"),error=el("div");
  const prev=button("上一页",()=>load(number-1)),next=button("下一页",()=>load(number+1));
  let number=0,more=false,busy=false;
  controls.append(prev,label,next);controls.hidden=error.hidden=true;
  host.classList.add("record-history-view");
  host.append(el("p",hint,"help"),area,error,controls);
  function draw(data,page) {
    const content=[];
    const rows=data.map(entry=>{
      const cells=row(entry);
      const detail=cells[2],summary=$("summary",detail);
      const panel=el("div",undefined,"history-diff");
      panel.id="diff-"+newID();
      panel.append(...Array.from(detail.children).filter(x=>x!==summary));
      panel.hidden=true;
      summary.setAttribute("aria-controls",panel.id);
      content.push({panel,detail});
      return cells;
    });
    const grid=table(columns,rows);
    if(!rows.length)$(".empty",grid).textContent=empty;
    const body=$("tbody",grid);
    Array.from(body.rows).forEach((tr,index)=>{
      const {panel,detail}=content[index];
      for(let j=0;j<tr.cells.length;j++)tr.cells[j].dataset.label=columns[j];
      const expanded=el("tr",undefined,"history-expansion");
      const cell=el("td");cell.colSpan=columns.length;cell.append(panel);expanded.append(cell);
      detail.ontoggle=()=>{
        if(detail.open)tr.after(expanded);
        interactions.show(panel,detail.open);
      };
    });
    listMotion.replace(area,grid,{page});
    area.scrollTop=0;
  }
  async function load(to) {
    if(busy||signal.aborted||to<1)return;
    const focus=document.activeElement,fromControls=controls.contains(focus)||error.contains(focus);
    busy=true;error.hidden=true;
    prev.disabled=next.disabled=area.inert=true;
    if(!number)ui.detailLoading(area,"读取变更历史");
    try{
      const result=await query(to);
      if(signal.aborted||!area.isConnected)return;
      const versions=result.history||[];
      if(to>1&&!versions.length){
        more=false;
        throw Error("该页已无记录，保留当前页。");
      }
      draw(versions.slice(0,25),to);
      number=to;more=versions.length>25;
      controls.hidden=false;label.textContent="第 "+number+" 页";
    }catch(e){
      if(signal.aborted||e.name==="AbortError")return;
      if(!number)area.replaceChildren();
      error.hidden=false;
      ui.detailError(error,e.message,()=>load(to));
    }finally{
      busy=area.inert=false;
      prev.disabled=number<=1;next.disabled=!more;
      if(fromControls&&host.getClientRects().length&&document.activeElement===document.body){
        const control=error.hidden?(focus===prev&&!prev.disabled||next.disabled?prev:next):$("button",error);
        if(control&&!control.disabled)control.focus({preventScroll:true});
      }
    }
  }
  load(1);
}

async function domainDetails(id){
  const data=await ui.readDetail(signal=>recordQuery("detail",{id},signal));
  if(!data||page!=="records"||state?.revision!==data.revision||data.record.id!==id)return;
  const r=data.record;
  const dialog=recordModal("记录详情");
  workspace.addLinks(dialog,"records",id);
  const tabs=el("div",undefined,"record-tabs ui-segments");
  const actions=el("div",undefined,"dialog-actions");
  dialog.append(tabs,actions);
  const sections=recordSections(dialog,tabs,actions);
  sections.add("info","基本信息","domain-details",body=>body.append(domainFacts(r,data.common)));
  function remote(key,title,mode,render) {
    sections.add(key,title,"domain-details",(body,signal)=>{
      async function load() {
        ui.detailLoading(body,title);
        try{
          const result=await recordQuery(mode,{id,expected:data.revision},signal);
          if(signal.aborted||!dialog.open||!body.isConnected)return;
          body.replaceChildren();
          render(body,result);
        }catch(e){
          if(!signal.aborted&&e.name!=="AbortError")ui.detailError(body,e.message,load);
        }
      }
      load();
    });
  }
  remote("relations","解析关系","relations",(body,result)=>showRecordRelations(body,result.relations));
  sections.add("history","变更历史","domain-details",(body,signal)=>{
    recordHistory(body,signal,{
      hint:"按记录 ID 查询当前后端保留的审计历史。",
      columns:["时间","操作员","变更内容","操作"],
      query:page=>recordQuery("history",{id,page,expected:data.revision},signal),
      row(v){
        const details=el("details");
        const keys=domainFields.filter(([k])=>domainText(v.before,k)!==domainText(v.after,k)).map(([,label])=>label);
        details.append(el("summary",!v.before?"创建记录":!v.after?"删除记录":keys.join("、")||"管理信息"),changedFields(v.before,v.after));
        const action=el("div",undefined,"record-history-actions");
        if(businessEditable()){
          for(const [record,label] of [[v.before,"恢复变更前"],[v.after,"恢复到此版本"]]){
            if(record?.id===r.id)action.append(button(label,()=>planRecordChange({action:"restore",record:{id:r.id},event:v.id,before:record===v.before},{parent:dialog,revision:data.revision})));
          }
        }
        return [recordTime(v.time),v.actor,details,action];
      }
    });
  });
  if(data.members)remote("settings","记录集设置","detail",(body,latest)=>{
    engineUI.members(body,latest);
    if(businessEditable())body.append(button("编辑记录集",()=>engineUI.edit(latest,body),"primary"));
  });
  if (businessEditable() && !r.common_record_id) {
    actions.append(button("创建常用记录",()=>commonFromDomain(r,dialog,data.revision)));
  }
  actions.append(button("解析诊断",()=>{
    diagnosisDraft={...r,node:managementGroups.find(g=>g.key===managementKey)?.read_node||current,source:data.view_source||""};
    dialog.close();navigate("diagnose");
  }));
  if(businessEditable())actions.append(button("编辑",()=>editDomain(id,false,actions),"primary"));
  sections.select("info");
}

const recordActions={rrset:"修改记录集设置",recover:"恢复已删除记录",retention:"修改回收站期限",create:"添加记录",edit:"编辑记录",restore:"恢复历史版本",enable:"启用",disable:"停用",delete:"删除",owner:"修改负责人",project:"修改项目",ttl:"修改 TTL",expiry:"修改有效期",replace:"替换记录值",import:"导入记录"};

function domainBatch(){
  requireBusinessWrite();
  const count=recordList.selected.size;
  if(!count)return notice("请先选择记录。");
  const dialog=$("#record-batch"),actions=$("#record-batch-actions");
  $("#record-batch-title").textContent="批量操作 "+count+" 条记录";
  dialog.onclose=()=>{motion.afterExit(dialog,()=>actions.replaceChildren());};
  dialog.oncancel=null;
  const items=["enable","disable","ttl","owner","project","expiry","delete"].map(action=>{
    return button(recordActions[action],async()=>{
      if(!["enable","disable","delete"].includes(action)){
        dialog.close();batchFields(action);return;
      }
      actions.inert=true;
      try{await planRecordChange({action,ids:[...recordList.selected]},{parent:dialog,hold:true});}
      finally{actions.inert=false;}
    },action==="delete"?"danger":"");
  });
  actions.replaceChildren(...items,button("取消",()=>dialog.close(),"batch-cancel"));
  motion.open(dialog);syncMessageSurface();
}
function batchFields(action){
  const dialog=recordModal(action==="replace"?"查找与替换 · 域名记录":recordActions[action],false,
    ["replace","expiry"].includes(action)?"drawer":"center");
  const form=el("form",undefined,"form-grid");
  const ids=[...recordList.selected],revision=state.revision;
  let readExpiry;
  if(action!=="replace")form.append(el("p","已选择 "+ids.length+" 条记录","help full"));
  if(action==="replace"){
    const scope=replacementScope(recordList,state.matched);
    const hint=el("p","","help full");
    function note(){
      const all=$("select",scope).value==="all";
      hint.textContent=(all?"将跨全部域名记录查找，忽略当前搜索和筛选。":"")+"按类型和完整原值匹配，关联常用记录的域名会跳过。";
      hint.classList.toggle("domain-warnings",all);
    }
    scope.onchange=note;note();
    const from=field("原记录值","from"),to=field("新记录值","to");
    $("input",from).required=$("input",to).required=true;
    form.append(recordSelect("记录类型","type",recordTypes.map(v=>[v,v+" 记录"])),scope,from,to,hint);
  }else if(action==="expiry"){
    readExpiry=batchExpiryFields(form,recordServerNow,"domain");
  }else{
    const input=field(recordActions[action].slice(2).trim(),"value","",action==="ttl"?"number":"text",true);
    if(action==="ttl"){const ttl=$("input",input);ttl.min=0;ttl.max=4294967295;ttl.required=true;}
    form.append(input);
    if(action!=="ttl")form.append(el("p","留空将清除该字段。","help full"));
  }
  const buttons=el("div",undefined,"dialog-actions full");
  const submit=el("button","预览变更","primary");submit.type="submit";
  buttons.append(button("取消",()=>dialog.close()),submit);
  form.append(buttons);
  form.onsubmit=async e=>{
    e.preventDefault();
    const v=Object.fromEntries(new FormData(form));
    if(submit.disabled)return;
    submit.disabled=true;
    try{
      const body={action};
      if(action==="replace"){
        const targets=await replacementIDs(v.scope,recordList,revision,ids,recordQuery);
        Object.assign(body,targets,{type:v.type,from:v.from,to:v.to});
      }else{
        body.ids=ids;
        if(action==="expiry")Object.assign(body,readExpiry());
        else if(action==="ttl")body.ttl=Number(v.value);
        else body.text=v.value;
      }
      if(dialog.open&&form.isConnected)await planRecordChange(body,{parent:dialog,hold:true,revision});
    }
    catch(err){notice(err.message);}finally{submit.disabled=false;}
  };
  const drawer=dialog.classList.contains("ui-drawer");
  dialog.append(drawer ? ui.drawerForm(form) : form);
  if(drawer)ui.drawerDraft(dialog);
}

async function planRecordChange(change,{revision=state.revision,parent,detail,direct=false,hold=false,onConflict,onExpired}={}){
  requireBusinessWrite();
  const signal=pageController.signal;
  const command={...change,id:newID(),expected:revision};
  const active=ui.detailGuard(parent);
  let preview;
  try{preview=await recordCall("preview",command,signal);}
  catch(e){if(active())throw e;return;}
  if(signal.aborted||parent&&!parent.open||!active())return;
  if(preview.expired_conflicts?.length){
    if(onExpired)return onExpired(preview.expired_conflicts);
    throw Error(preview.warnings[0]);
  }
  command.token=preview.token;
  let pending=false;
  const commit=async dialog=>{
    if(pending||signal.aborted||parent&&!parent.open||!active())return;
    requireBusinessWrite();
    pending=true;
    try{
      await submitRecordCommand(command,preview,signal,recordCall,recordQuery);
      if(signal.aborted)return;
      if (["create","edit"].includes(change.action) && change.record?.common_record_id) {
        rememberLibraryUse(change.record.type,change.record.common_record_id);
      }
      dialog?.close();parent?.close();
      detail?.closest("dialog")?.close();
      recordList.selected.clear();
      notice(recordActions[change.action]+"成功，共变更 "+preview.changed+" 条记录。",true);
      await listMotion.commit(preview.rows,{imported:preview.import_diff}).catch(e=>notice("已提交，刷新失败："+e.message));
    }finally{pending=false;}
  };
  const outside=new Set(state.outside||[]);
  const hidden=(change.ids||[]).filter(id=>outside.has(id)).length;
  if(direct&&!hold&&!preview.warnings?.length&&!hidden)return commit();
  const brief = ["enable","disable","delete","retention"].includes(change.action) &&
    preview.changed<=1 && !preview.warnings?.length && !preview.linked_ptr?.length && !preview.ptr_follow && !hidden;
  const dialog=recordModal(recordActions[change.action]+"预览",true,brief?"center":"wide");
  const summary=change.action==="import"?
    "新增 "+preview.added+" 条 · 覆盖 "+preview.overwritten+" 条 · 停用冲突记录 "+preview.disabled+" 条":
    "将变更 "+preview.changed+" 条记录";
  if(change.action!=="retention")dialog.append(el("p",summary,"help"));
  if(change.action==="replace")dialog.append(el("p",change.all?"查找范围 · 全部域名记录（忽略搜索和筛选）":"查找范围 · "+change.ids.length+" 条指定记录",change.all?"domain-warnings":"help"));
  expirySummary(dialog,preview.expiry_impact);
  if(change.action==="expiry"&&!preview.changed)dialog.append(el("p","没有需要调整的记录，延长有效期会保留永久项。","help"));
  if(hidden)dialog.append(el("p","本次选择包括 "+hidden+" 条筛选范围外的记录，请核对清单。","domain-warnings"));
  if(change.action==="delete")dialog.append(el("p","删除后可在回收站保留期内恢复。","help"));
  if(preview.ptr_follow){
    const linked=change.ptr_mode==="follow";
    dialog.append(button((linked?"保留原 PTR":"同时更新关联 PTR")+"（"+preview.ptr_follow+" 条）",()=>{
      dialog.close();
      return planRecordChange({...change,ptr_mode:linked?"":"follow"},{revision,parent,detail,hold,onConflict,onExpired});
    }));
  }
  if(change.action==="delete"&&preview.linked_ptr?.length){
    const checked=change.ptr_mode==="delete";
    dialog.append(button((checked?"改为保留":"同时删除")+"关联 PTR（"+preview.linked_ptr.length+" 条）",()=>{
      dialog.close();
      void planRecordChange({...change,ptr_mode:checked?"":"delete"},{revision,parent,detail,hold,onConflict,onExpired}).catch(e=>notice(e.message));
    }));
  }
  if(preview.disabled_expired?.length)dialog.append(table(["将停用的记录","视图","类型","原值","到期时间"],preview.disabled_expired.map(v=>[v.name,v.view||"默认",v.type,v.value,recordTime(v.expires_at)])));
  if(preview.warnings?.length){
    const warnings=el("div",undefined,"domain-warnings");
    for(const message of preview.warnings)warnings.append(el("p",message));
    dialog.append(warnings);
  }
  if(preview.import_diff)showRecordImportDiff(dialog,preview);
  else if(preview.ttl_changes?.length){
    dialog.append(table(["域名","视图","类型","原 TTL","新 TTL"],preview.ttl_changes.map(v=>[v.name,v.view||"默认",v.type,v.before,v.after])));
  }
  if(preview.rows?.length){
    const rows=preview.rows;
    if(["create","edit","restore","recover"].includes(change.action)){
      for(const row of rows){
        if(rows.length>1)dialog.append(el("h3",row.name));
        dialog.append(changedFields(row.before,row.after));
      }
    }else{
      const body=el("div",undefined,"change-preview");
      const prefix="hmengine-dns.changes.";
      const list={key:"changes",prefix,page:1,size:readRecordPageSize(prefix)};
      const pager=recordPager(draw,list);
      const text=v=>change.action==="rrset"?engineUI.describe(v):change.action==="expiry"?v?recordTime(v):"永久":v===""?"（清空）":v??"—";
      function draw(){
        const start=(list.page-1)*list.size;
        listMotion.replace(body,table(["域名","视图","类型","原值","新值",...(hidden?["范围"]:[])],rows.slice(start,start+list.size).map(v=>[
          v.name,v.view||"默认",v.type,text(v.before),v.skipped?"已关联，跳过":text(v.after),...(hidden?[outside.has(v.id)?el("span","筛选外","badge warn"):"筛选内"]:[]),
        ])),list);
        pager.update(Math.ceil(rows.length/list.size));
      }
      draw();dialog.append(body,pager.element);
    }
  }
  const actions=el("div",undefined,"dialog-actions");
  const events=new AbortController();
  dialog.addEventListener("close",()=>events.abort(),{once:true});
  dialog.oncancel=e=>{if(pending)e.preventDefault();};
  const apply=async()=>{
    const buttons=dialog.querySelectorAll("button");
    for(const b of buttons)b.disabled=true;
    try{await commit(dialog);}catch(e){
      if(e.status===409&&onConflict){dialog.close();await onConflict(e);}
      else notice(e.message);
    }
    finally{for(const b of buttons)b.disabled=false;}
  };
  const verb=({create:"添加",edit:"保存",recover:"恢复",restore:"恢复",delete:"删除",replace:"替换",expiry:"调整有效期",retention:"修改保留期限",import:"导入",owner:"修改负责人",project:"修改项目",ttl:"修改 TTL",rrset:"更新记录集"})[change.action]||recordActions[change.action];
  const quantity=change.action==="retention"?"":" "+preview.changed+" 条";
  const confirm=hold?recordHoldButton("长按 3 秒"+verb+quantity,apply,events.signal,"需要长按3秒执行批量命令"):button("确认"+verb+quantity,apply);
  confirm.classList.add(change.action==="delete"?"danger":"primary");
  actions.append(button(preview.changed?"取消":"关闭",()=>dialog.close()));
  if(preview.changed)actions.append(confirm);
  dialog.append(actions);
}
