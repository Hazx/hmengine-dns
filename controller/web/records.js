// Copyright (c) 2026 Hazx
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
function recordModal(title, review = false) {
  const dialog = $(review ? "#record-review" : "#record-tools");
  const heading = el("div", undefined, "dialog-heading");
  const label = el("h2", title);
  label.id = dialog.id + "-title";
  heading.append(label, button("关闭", () => dialog.close(), "plain"));
  dialog.replaceChildren(heading);
  dialog.oncancel = null;
  dialog.onclose = () => {
    if (!dialog.open) { syncMessageSurface(); dialog.replaceChildren(); }
  };
  dialog.showModal();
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
  return recordSelect("解析视图", "view", [["","默认"], ...(views || []).map(v => [v.name,v.name+(v.disabled?"（已停用）":"")])], current || "");
}
async function editDomain(id = "", copy = false) {
  requireBusinessWrite();
  const group = managementKey;
  const options = await recordQuery("editor", {id, latest: true});
  if (page !== "records" || managementKey !== group || $("#editor").open) return;
  requireBusinessWrite();
  recordEditor(options, copy);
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
function domainActions(r) {
  if (!businessEditable()) return "";
  const actions = el("div", undefined, "record-row-actions");
  const single = action => planRecordChange({action,ids:[r.id]});
  actions.append(button("编辑",()=>editDomain(r.id)),button("复制",()=>editDomain(r.id,true)),
    button(r.disabled?"启用":"停用",()=>single(r.disabled?"enable":"disable")),
    button("删除",()=>single("delete"),"danger"));
  return actions;
}

function domainRecords() {
  const list = recordList;
  list.filters ||= {};
  let timer, pending, expiryTimer, deferred = false, ready = false;
  let serial = 0, selectionSerial = 0;
  const signal = pageController.signal;
  const counts = el("div",undefined,"domain-counts");
  const search = searchBox("搜索域名、记录、负责人、项目或备注", list.search, value => {
    delete list.filters.id;
    list.search=value;
    resetResults(300);
  });
  $("input",search).title = "支持 domain:、ip:（含 CIDR）、owner:、project: 精确查询";
  const filter = button("筛选", async () => {
    const ticket = serial;
    const settings = await recordQuery("options");
    if (isCurrent(ticket)) filterDialog(settings, next => { list.filters=next;resetResults(); });
  });
  const reset = button("重置", () => {
    list.search = $("input",search).value = "";
    list.filters = {};
    resetResults();
  },"plain");
  const actions=[search,filter,reset];
  const add = button("添加记录",()=>editDomain(),"primary");
  if (businessEditable()) actions.push(add);
  actions.push(button("选择列",()=>chooseRecordColumns(paint,list)));
  const selection = el("div",undefined,"domain-selection");
  const batch = button("批量操作",()=>{if (ready) domainBatch();});
  const bin = button("回收站", showRecycleBin);
  if (businessEditable()) actions.push(batch, bin);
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
  if (editable()) actions.push(download);
  const file = el("input");
  const upload = button("导入记录",()=>file.click());
  if (businessEditable()) {
    file.type="file";file.id="record-import-file";file.accept=".json";file.hidden=true;
    file.onchange = async () => {
      const chosen=file.files[0];file.value="";
      if (!chosen || !ready) return;
      const ticket=serial;
      try {
        const data=JSON.parse(await chosen.text());
        if (!isCurrent(ticket) || !ready) return;
        await planRecordChange({action:"import",import:data});
      } catch(e){notice(e instanceof SyntaxError ? "请选择正确的 JSON 文件" : e.message);}
    };
    actions.push(upload,file);
  }
  const panelEl = panel("域名记录",actions);
  panelEl.classList.add("records-panel","domain-panel");
  const heading=el("div",undefined,"domain-heading");
  const toolbar=$(".toolbar",panelEl);
  heading.append($("h2",toolbar),counts);
  toolbar.prepend(heading);
  const rows=el("div",undefined,"record-table");
  const pager=recordPager(()=>load(),list);
  appendLibraryReturn(panelEl);
  panelEl.append(selection,rows,pager.element);
  $("#content").append(panelEl);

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
    const count = Object.keys(list.filters).length;
    filter.textContent=count?"筛选 "+count:"筛选";
    reset.hidden=!(count||list.search);
  }
  function loading() {
    ready=false;
    updateFilters();
    rows.inert=counts.inert=pager.element.inert=true;
    selection.hidden=true;
    pager.selectAll.disabled=batch.disabled=download.disabled=add.disabled=upload.disabled=bin.disabled=true;
  }
  function failed(message) {
    loading();
    state.queryError=message;
    rows.inert=false;
    const retry=el("div",undefined,"empty");
    retry.setAttribute("role","alert");
    retry.append(el("p",message),button("重新查询",()=>load()));
    rows.replaceChildren(retry);
    counts.replaceChildren();
    pager.element.hidden=true;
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
    download.textContent=scope==="all"?"导出记录":"导出 "+count+" 条";
    download.title={all:"导出全部记录",selected:"仅导出勾选的记录",filtered:"导出全部筛选结果（含其他页）"}[scope];
    download.disabled=!count;
    selection.replaceChildren();
    selection.hidden=!selected.size;
    state.outside=(state.outside||[]).filter(id=>selected.has(id));
    if(!selected.size)return;
    const outside=state.outside.length, inside=selected.size-outside;
    selection.append(el("span","已选择 "+selected.size+" 条记录 · 当前筛选内 "+inside+" 条 · 筛选外 "+outside+" 条",outside?"outside-count":""));
    selection.append(button("查看已选记录",async()=>{
      const ticket=serial;
      const result=await recordQuery("selection",{ids:[...selected],search:list.search,filter:list.filters,
        sort:list.sort.key,direction:list.sort.direction});
      if (!isCurrent(ticket,picked) || !ready) return;
      state.outside=result.outside || [];
      selectState();
      chosenRecords(result.records,new Set(state.outside),selectState);
    },"plain"));
    if (outside) selection.append(button("移除筛选外记录",()=>{
      for (const id of state.outside) selected.delete(id);
      selectState();
    },"plain"));
    if(pager.selectAll.checked && inside<state.matched){
      selection.append(button("选择全部符合条件的 "+state.matched+" 条记录",async()=>{
        const ticket=serial;
        const result=await recordQuery("ids",{search:list.search,filter:list.filters});
        if (!isCurrent(ticket,picked) || !ready) return;
        if(result.ids.length!==state.matched){load();throw Error("匹配结果已变化，请重新选择");}
        for (const id of result.ids) selected.add(id);
        selectState();
      },"plain"));
    }
    selection.append(button("取消全部选择",()=>{list.selected.clear();selectState();},"plain"));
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
      counts.append(button(label+" "+state.stats[key],()=>{list.filters={status:key};resetResults();},"plain"));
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
    const left=$(".table-wrap",rows)?.scrollLeft||0;
    rows.replaceChildren(grid);grid.scrollLeft=left;
    rows.inert=counts.inert=pager.element.inert=false;
    batch.disabled=add.disabled=upload.disabled=bin.disabled=!businessEditable();
    pager.element.hidden=false;
    pager.update(Math.max(1,Math.ceil(state.matched/list.size)));
    selectState();
    scheduleExpiry();
  }
  if (state.queryError) failed(state.queryError);
  else {ready=true;paint();}
}

function filterDialog(data, apply) {
  const dialog=recordModal("筛选域名记录");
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
  const ranges=[["创建时间","created"],["修改时间","updated"],["到期时间","expires"]];
  for(const [label,key] of ranges){
    form.append(field(label+"起（北京时间）",key+"From",expiryInput(current[key+"From"]),"datetime-local"),
      field(label+"止（北京时间）",key+"To",expiryInput(current[key+"To"]),"datetime-local"));
  }
  const fields=form.elements;
  const update=()=>{
    for(const key of ["expiresFrom","expiresTo"])fields[key].parentElement.hidden=fields.expiry.value!==JSON.stringify("range");
  };
  fields.expiry.onchange=update;update();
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
  dialog.append(form);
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
  const association = common ? [common.name, common.value, common.project, common.disabled ? "已停用" : ""]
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

async function domainDetails(id){
  const data=await recordQuery("detail",{id});
  if(page!=="records"||state.revision!==data.revision)return;
  const r=data.record;
  const dialog=recordModal("记录详情");
    workspace.addLinks(dialog,"records",id);
  const tabs=el("div",undefined,"record-tabs");
  const body=el("div",undefined,"domain-details");
  let pageNumber=1,request=0;
  const showInfo=()=>{
    request++;
    info.classList.add("primary");history.classList.remove("primary");relations.classList.remove("primary");
    body.replaceChildren(domainFacts(r, data.common));
    body.scrollTop = 0;
  };
  async function loadHistory(){
    const serial=++request;
    const {history:versions}=await recordQuery("history",{id,page:pageNumber});
    if(!dialog.open||!tabs.isConnected||request!==serial)return;
    history.classList.add("primary");info.classList.remove("primary");relations.classList.remove("primary");
    body.scrollTop = 0;
    const rows=versions.slice(0,25).map(v=>{
      const details=el("details");
      const keys=domainFields.filter(([k])=>domainText(v.before,k)!==domainText(v.after,k)).map(([,label])=>label);
      details.append(el("summary",!v.before?"创建记录":!v.after?"删除记录":keys.join("、")||"管理信息"),changedFields(v.before,v.after));
      const action=el("div",undefined,"record-history-actions");
      if(businessEditable()){
        for(const [record,label] of [[v.before,"恢复变更前"],[v.after,"恢复到此版本"]]){
          if(!record||record.id!==r.id)continue;
          action.append(button(label,()=>planRecordChange({action:"restore",record:{id:r.id},event:v.id,before:record===v.before},{parent:dialog,revision:data.revision})));
        }
      }
      return [recordTime(v.time),v.actor,details,action];
    });
    const prev=button("上一页",()=>{pageNumber--;return loadHistory();});
    const next=button("下一页",()=>{pageNumber++;return loadHistory();});
    prev.disabled=pageNumber===1;next.disabled=versions.length<=25;
    const footer=el("div",undefined,"dialog-actions");
    footer.append(prev,el("span","第 "+pageNumber+" 页"),next);
    body.replaceChildren(el("p","按记录 ID 查询当前后端保留的审计历史。","help"),table(["时间","操作员","变更内容","操作"],rows),footer);
  }
  const info=button("基本信息",showInfo);
  const history=button("变更历史",loadHistory);
  const relations=button("解析关系",async()=>{
    const serial=++request;
    const result=await recordQuery("relations",{id});
    if(!dialog.open||!tabs.isConnected||request!==serial)return;
    relations.classList.add("primary");info.classList.remove("primary");history.classList.remove("primary");
    body.replaceChildren();
    body.scrollTop=0;
    showRecordRelations(body,result.relations);
  });
  tabs.append(info,relations,history);
  if(data.members){
   const config=button("记录集设置",async()=>{
     const serial=++request;
     const latest=await recordQuery("detail",{id});
     if(!dialog.open||!tabs.isConnected||request!==serial)return;
     for(const child of tabs.children)child.classList.toggle("primary",child===config);
     engineUI.members(body,latest);
     if(businessEditable())body.append(button("编辑记录集",()=>{dialog.close();engineUI.edit(latest)},"primary"));
   });
   tabs.append(config);
   for(const b of [info,history,relations])b.addEventListener("click",()=>config.classList.remove("primary"));
  }
  const actions=el("div",undefined,"dialog-actions");
  if (businessEditable() && !r.common_record_id) {
    actions.append(button("创建常用记录",()=>commonFromDomain(r,dialog,data.revision)));
  }
  actions.append(button("解析诊断",()=>{
    diagnosisDraft={...r,node:managementGroups.find(g=>g.key===managementKey)?.read_node||current,source:data.view_source||""};
    dialog.close();navigate("diagnose");
  }));
  if(businessEditable())actions.append(button("编辑",()=>{dialog.close();return editDomain(id);},"primary"));
  dialog.append(tabs,body,actions);showInfo();
}

const recordActions={rrset:"修改记录集设置",recover:"恢复已删除记录",retention:"修改回收站期限",create:"添加记录",edit:"编辑记录",restore:"恢复历史版本",enable:"启用",disable:"停用",delete:"删除",owner:"修改负责人",project:"修改项目",ttl:"修改 TTL",expiry:"修改有效期",replace:"替换记录值",import:"导入记录"};

function domainBatch(){
  requireBusinessWrite();
  const count=recordList.selected.size;
  const outsideCount=(state.outside||[]).filter(id=>recordList.selected.has(id)).length;
  const dialog=$("#record-batch"),actions=$("#record-batch-actions");
  $("#record-batch-title").textContent="批量操作 "+count+" 条记录";
  const events=new AbortController();
  dialog.onclose=()=>{events.abort();actions.replaceChildren();};
  dialog.oncancel=null;
  let busy=false;
  const items=["enable","disable","ttl","owner","project","expiry","replace","delete"].map(action=>{
    const label=recordActions[action];
    if(!["enable","disable","delete"].includes(action)){
      const item=button(label,()=>{dialog.close();batchFields(action);});
      item.disabled=!count && action!=="replace";
      return item;
    }
    if (action==="delete" || outsideCount) {
      const item=button(label,()=>planRecordChange({action,ids:[...recordList.selected]},{parent:dialog,hold:true}),action==="delete"?"danger":"");
      item.disabled=!count;
      return item;
    }
    const item=recordHoldButton(label,async()=>{
      if(busy)return;
      busy=true;
      try{
        await planRecordChange({action,ids:[...recordList.selected]},{parent:dialog,direct:true,hold:true});
      }catch(e){notice(e.message);}finally{busy=false;}
    },events.signal);
    item.disabled=!count;
    if(action==="delete")item.classList.add("danger");
    return item;
  });
  actions.replaceChildren(...items,button("取消",()=>dialog.close(),"batch-cancel"));
  dialog.showModal();syncMessageSurface();
}
function batchFields(action){
  const dialog=recordModal(recordActions[action]);
  const form=el("form",undefined,"form-grid");
  const ids=[...recordList.selected];
  form.append(el("p",ids.length?"已选择 "+ids.length+" 条记录":"按记录类型和原值匹配全部记录","help full"));
  if(action==="replace"){
    form.append(recordSelect("记录类型","type",recordTypes.map(v=>[v,v+" 记录"])),
      recordSelect("替换范围","scope",[...(ids.length?[["selected","已选择的记录"]]:[]),["all","全部匹配记录（忽略筛选）"]]),
      field("原记录值","from","","text",true),field("新记录值","to","","text",true));
  }else if(action==="expiry"){
    form.append(recordSelect("有效期","expiry",[[7,"延长 7 天"],[30,"延长 30 天"],[90,"延长 90 天"],[180,"延长 180 天"],[365,"延长 1 年（365 天）"],["at","指定到期时间"],["forever","永久有效"]]),
      field("到期时间（北京时间）","time","","datetime-local"));
    const fields=form.elements;
    fields.expiry.onchange=()=>fields.time.disabled=fields.expiry.value!=="at";
    fields.expiry.onchange();
    form.append(el("p","未到期记录从原到期时间延期。已到期或永久记录从当前时间起算。","help full"));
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
    const body={action,ids};
    if(action==="replace"){
      Object.assign(body,{type:v.type,from:v.from,to:v.to,all:v.scope==="all"});
      if(body.all)delete body.ids;
    }else if(action==="expiry"){
      if(v.expiry==="at"&&!v.time)return notice("请选择到期时间");
      if(Number(v.expiry)){body.days=Number(v.expiry);body.anchor=recordServerNow();}
      else body.expires=expirySeconds(v.time);
    }else if(action==="ttl")body.ttl=Number(v.value);
    else body.text=v.value;
    submit.disabled=true;
    try{await planRecordChange(body,{parent:dialog,hold:true});}
    catch(err){notice(err.message);}finally{submit.disabled=false;}
  };
  dialog.append(form);
}

async function planRecordChange(change,{revision=state.revision,parent,direct=false,hold=false,onConflict,onExpired}={}){
  requireBusinessWrite();
  const signal=pageController.signal;
  const command={...change,id:newID(),expected:revision};
  const preview=await recordCall("preview",command,signal);
  if(signal.aborted||parent&&!parent.open)return;
  if(preview.expired_conflicts?.length){
    if(onExpired)return onExpired(preview.expired_conflicts);
    throw Error(preview.warnings[0]);
  }
  command.token=preview.token;
  let pending=false;
  const commit=async dialog=>{
    if(pending||signal.aborted||parent&&!parent.open)return;
    requireBusinessWrite();
    pending=true;
    try{
      await submitRecordCommand(command,preview,signal,recordCall,recordQuery);
      if(signal.aborted)return;
      if (["create","edit"].includes(change.action) && change.record?.common_record_id) {
        rememberLibraryUse(change.record.type,change.record.common_record_id);
      }
      dialog?.close();parent?.close();
      recordList.selected.clear();
      notice(recordActions[change.action]+"成功，共变更 "+preview.changed+" 条记录。",true);
      await refresh().catch(e=>notice("已提交，刷新失败："+e.message));
    }finally{pending=false;}
  };
  const outside=new Set(state.outside||[]);
  const hidden=(change.ids||[]).filter(id=>outside.has(id)).length;
  if(direct&&!preview.warnings?.length&&!hidden)return commit();
  const dialog=recordModal(recordActions[change.action]+"预览",true);
  const summary=change.action==="import"?
    "新增 "+preview.added+" 条 · 覆盖 "+preview.overwritten+" 条 · 停用冲突记录 "+preview.disabled+" 条":
    "将变更 "+preview.changed+" 条记录";
  if(change.action!=="retention")dialog.append(el("p",summary,"help"));
  if(hidden)dialog.append(el("p","本次选择包括 "+hidden+" 条筛选范围外的记录，请核对清单。","domain-warnings"));
  if(change.action==="delete")dialog.append(el("p","删除后可在回收站保留期内恢复。","help"));
  if(preview.ptr_follow){
    const linked=change.ptr_mode==="follow";
    dialog.append(button((linked?"保留原 PTR":"同时更新关联 PTR")+"（"+preview.ptr_follow+" 条）",()=>{
      dialog.close();
      return planRecordChange({...change,ptr_mode:linked?"":"follow"},{revision,parent,hold,onConflict,onExpired});
    }));
  }
  if(change.action==="delete"&&preview.linked_ptr?.length){
    const checked=change.ptr_mode==="delete";
    dialog.append(button((checked?"改为保留":"同时删除")+"关联 PTR（"+preview.linked_ptr.length+" 条）",()=>{
      dialog.close();
      void planRecordChange({...change,ptr_mode:checked?"":"delete"},{revision,parent,hold,onConflict,onExpired}).catch(e=>notice(e.message));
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
        body.replaceChildren(table(["域名","视图","类型","原值","新值",...(hidden?["范围"]:[])],rows.slice(start,start+list.size).map(v=>[
          v.name,v.view||"默认",v.type,text(v.before),v.skipped?"已关联，跳过":text(v.after),...(hidden?[outside.has(v.id)?el("span","筛选外","badge warn"):"筛选内"]:[]),
        ])));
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
  const confirm=hold?recordHoldButton("长按 3 秒确认",apply,events.signal):button("确认"+(change.action==="delete"?"删除":change.action==="import"?"导入":"提交"),apply);
  confirm.classList.add(change.action==="delete"?"danger":"primary");
  actions.append(button(preview.changed?"取消":"关闭",()=>dialog.close()));
  if(preview.changed)actions.append(confirm);
  dialog.append(actions);
}
