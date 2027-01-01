// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

"use strict";

function commonIdentity(item) {
  if (!item) return "—";
  return libraryIdentity(item);
}

async function showCommonRelations(host,dialog,item,revision,signal) {
  ui.detailLoading(host,"读取解析关系");
  try {
    const result=await libraryQuery("relations",{id:item.id,expected:revision},signal);
    if (!signal.aborted && dialog.open) showLibraryRelations(host,result.relations);
  } catch(error) {
    if(!signal.aborted)ui.detailError(host,error.message,()=>showCommonRelations(host,dialog,item,revision,signal));
  }
}

function commonFromDomain(record,parent,revision) {
  const dialog=commonWindow("从域名记录创建常用记录","library","wide");
  const host=el("div",undefined,"library-pane");
  dialog.append(host);
  showCommon(dialog);
  showCommonCandidates(host,dialog,null,revision,libraryLifetime(dialog),record,parent);
}

// 两个入口共用候选列表。来源域名固定勾选，现有关联不能被替换。
function showCommonCandidates(host,dialog,item,revision,signal,source,origin) {
  if (!businessEditable() || item?.disabled) {
    host.append(el("p",item?.disabled?"常用记录已停用，启用后可建立新关联。":"建立关联需要管理员和可写主节点。","help"));
    return;
  }
  const list={key:"candidates",prefix:"hmengine-dns.candidates.",page:1,size:readRecordPageSize("hmengine-dns.candidates.")};
  const base=source?{domain_id:source.id}:{id:item.id};
  const selected=new Set(source?[source.id]:[]);
  let data,serial=0,timer,request,query="",view,project,owner,choice,options=[],outside=[];
  const top=el("div",undefined,"library-create-tools");
  const details=el("div",undefined,"form-grid");
  const fields=el("div",undefined,"library-match-filters");
  const summary=el("span",undefined,"help");
  const selectPage=el("input");selectPage.type="checkbox";selectPage.setAttribute("aria-label","全选当前页");
  const grid=el("div",undefined,"library-result library-matches");
  const status=libraryFacet("状态",[["enabled","启用"],["disabled","停用"],["soon","即将到期"],["expired","已到期"]],reset);
  const search=searchBox("搜索域名、项目或负责人","",text=>{query=text;reset(300);});
  fields.append(search,status);
  function facet(label,options){const s=libraryFacet(label,options,reset);fields.append(s);return s;}
  function filter() {
    const filter={};
    for(const [key,field] of Object.entries({status,view,project,owner})){
      if(field?.value)filter[key]=JSON.parse(field.value);
    }
    return {search:query,filter,...base,expected:revision};
  }
  function reset(delay=0){list.page=1;load(typeof delay==="number"?delay:0);}
  const matches=el("div",undefined,"library-match-actions");
  let choiceVersion=0;
  async function selectMatches(append){
    const ticket=serial,version=choiceVersion,active=ui.detailGuard(dialog);
    const result=await libraryQuery("candidate_ids",filter(),signal);
    if(signal.aborted||ticket!==serial||version!==choiceVersion||!data||host.hidden||!active())return;
    if (result.ids.length!==data.matched){load();return notice("候选范围已发生变化，请重新核对。");}
    if(!append){selected.clear();if(source)selected.add(source.id);}
    result.ids.forEach(id=>selected.add(id));draw();
  }
  const clear=button("清除选择",()=>{selected.clear();if(source)selected.add(source.id);draw();},"plain");
  const submit=button("预览关联",async()=>{
    if(!data||!selected.size)return;
    const ids=[...selected];
    if (choice && (choice.selectedIndex<0 || choice.selectedOptions[0].disabled))return notice("请选择要关联的常用记录或创建独立条目。");
    const target=item||options.find(row=>row.id===choice.value);
    let change;
    if(target)change={action:"bind",target:target.id,ids};
    else {
      if(!source||choice.value!=="")return notice("请选择常用记录或创建独立记录。");
      const record={id:newID(),type:source.type,value:source.value};
      for(const key of ["name","owner","project","remark"])record[key]=$('[name="'+key+'"]',details).value.trim();
      change={action:"create",record,ids};
    }
    await libraryChange(change,{parent:dialog,parents:origin?[origin]:[],revision,hold:true,targetItem:target,outsideIDs:outside});
  },"primary");
  const footer=el("div",undefined,"library-match-actions drawer-footer");
  footer.append(summary,matches,clear,submit);
  const pager=recordPager(()=>load(),list,grid,"可关联域名");
  host.append(top,fields,grid,pager.element,footer);
  function setup(result){
    if(source){
      options=result.alternatives||[];
      const label=el("label","关联方式");
      choice=el("select");label.append(choice);
      for(const r of options){
        const option=new Option((r.disabled?"停用 · ":"")+commonIdentity(r),r.id);
        option.disabled=r.disabled;choice.add(option);
      }
      choice.add(new Option("创建独立的常用记录",""));
      const available=options.filter(r=>!r.disabled);
      if(available.length>1) {
        const prompt=new Option("请选择要关联的常用记录或创建独立条目","");
        prompt.disabled=true;
        choice.add(prompt,0);
        choice.selectedIndex=0;
      } else choice.value=available[0]?.id||"";
      const name=field("名称 / 可选","name","");
      details.append(name,field("负责人","owner",source.owner||""),field("项目","project",source.project||""),field("备注","remark",source.remark||""));
      const update=()=>{
        details.hidden=choice.value!=="" || choice.selectedOptions[0].disabled;
        submit.textContent=details.hidden?"预览关联":"预览创建并关联";
      };
      choice.onchange=update;
      top.append(el("strong",[source.name,source.type,source.value].join(" · ")),label,details);
      update();
      // 来源域名始终勾选，数量变化只会来自额外选择的关联域名。
      ui.drawerDraft(dialog,()=>[choice.selectedIndex,ui.drawerValues(details),selected.size]);
    }
    top.append(el("p","仅列出同类型、同值且尚未关联的域名。建立关联后，记录值跟随常用记录更新，其他属性保留。","help"));
    view=facet("视图",[["","默认"],...(result.views||[]).map(v=>v.name)]);
    owner=facet("负责人",[["","未填写"],...(result.owners||[])]);
    project=facet("项目",[["","未填写"],...(result.projects||[])]);
  }
  function draw(){
    if(!data)return;
    outside=(data.outside||[]).filter(id=>selected.has(id));
    const candidates=data.records.filter(r=>r.id!==source?.id);
    selectPage.disabled=!candidates.length;
    const rows=data.records.map(r=>{
      const box=el("input",undefined,"record-selection");
      box.type="checkbox";box.disabled=r.id===source?.id;box.checked=selected.has(r.id);
      box.setAttribute("aria-label","选择 "+r.name+" "+(r.view||"默认"));
      box.onchange=()=>{if(box.checked)selected.add(r.id);else selected.delete(r.id);updateChecks();};
      return [box,r.name,r.view||"默认",r.type,r.value,r.owner||"—",r.project||"—",recordStatusCell(r)];
    });
    function updateChecks(){
      choiceVersion++;
      const count=candidates.filter(r=>selected.has(r.id)).length;
      selectPage.checked=!!count && count===candidates.length;
      selectPage.indeterminate=count>0 && count<candidates.length;
      submit.disabled=!selected.size;
      clear.disabled=selected.size<=(source?1:0);
      const removable=outside.filter(id=>id!==source?.id).length;
      matches.replaceChildren(...recordMatchActions(data.matched,removable,selectMatches));
      matches.hidden=selected.size-outside.length>=data.matched;
      summary.textContent="匹配 "+data.matched+" 条 · 已选 "+selected.size+" 条"+(outside.length?" · 筛选外 "+outside.length+" 条":"")+
        (outside.includes(source?.id)?"（始终保留来源域名）":"");
    }
    updateChecks();
    selectPage.onchange=()=>{
      for(const r of candidates)selectPage.checked?selected.add(r.id):selected.delete(r.id);
      draw();
    };
    selectPage.className="record-selection";
    const headers=["域名","视图","类型","记录值","负责人","项目","状态"];
    const pageLabel=el("label",undefined,"match-select-page");
    pageLabel.append(selectPage,el("span","全选本页"));
    const matchesGrid=table([pageLabel,...headers],rows);
    ui.labelCells(matchesGrid,["",...headers]);
    listMotion.replace(grid,matchesGrid,{...list,search:query,filters:filter().filter});
    pager.element.hidden=data.matched<=25;
    pager.update(Math.max(1,Math.ceil(data.matched/list.size)));
  }
  function load(delay=0) {
    const ticket=++serial;
    clearTimeout(timer);request?.abort();
    grid.inert=footer.inert=true;pager.busy(true);
    timer=setTimeout(async()=>{
      if(signal.aborted||!host.isConnected)return;
      request=new AbortController();
      try{
        const result=await libraryQuery("candidates",{...filter(),page:list.page,size:list.size,ids:[...selected]},request.signal);
        if(signal.aborted||ticket!==serial)return;
        if(!view)setup(result);
        data=result;list.page=result.page;
        draw();
        grid.inert=footer.inert=false;
      }catch(e){
        if(signal.aborted||ticket!==serial||e.name==="AbortError")return;
        data=null;grid.inert=false;pager.element.hidden=true;
        grid.replaceChildren(el("p",e.message,"help"),button("重新查询",()=>load()));
      }
    },delay);
  }
  signal.addEventListener("abort",()=>{clearTimeout(timer);request?.abort();},{once:true});
  load();
}

function openCommonRecycle() {
  const dialog=recordModal("常用记录回收站",false,"wide");
  const source=state.revision;
  const lifetime=new AbortController();
  const {signal}=lifetime;
  const prefix="hmengine-dns.common-bin.";
  const list={key:"common_bin",prefix,page:1,size:readRecordPageSize(prefix)};
  let timer,serial=0,searchText="",data;
  const toolbar=el("div",undefined,"record-check-toolbar");
  const total=el("p",undefined,"help");
  const results=el("div",undefined,"record-check-list list-recycle");
  const pager=recordPager(()=>load(),list,results,"常用记录回收站");
  const search=searchBox("搜索名称、记录、项目或删除人","",value=>{searchText=value;list.page=1;load(300);});
  const days=field("保留天数","days",30,"number");
  const input=$("input",days);
  Object.assign(input,{required:true,min:1,max:3650,disabled:true});
  const change = body => libraryChange(body,{revision:source,parent:dialog,hold:true});
  const save=button("修改期限",()=>{
    if(input.reportValidity())return change({action:"recycle_retention",retention_days:Number(input.value)});
  });
  toolbar.append(search,days,save);
  dialog.append(toolbar,total,results,pager.element);
  dialog.addEventListener("close",()=>{clearTimeout(timer);lifetime.abort();},{once:true});
  function history(row) {
    const pane=commonWindow("常用记录历史 · "+(row.name||row.value),"library","wide");
    pane.dataset.tab="history";
    const body=el("div",undefined,"library-pane");
    pane.append(body);
    showCommon(pane);
    libraryHistory(body,pane,row,source,libraryLifetime(pane),true);
  }
  function item(row) {
    const r=row.record;
    const identity=el("details");
    const desc=el("summary",r.name||r.value);
    identity.append(desc);
    for(const [key,text] of [["负责人",r.owner],["备注",r.remark],["原操作员",r.created_by],
        ["创建时间",recordTime(r.created_at)],["修改时间",recordTime(r.updated_at)],
        ["原状态",r.disabled?"停用":"启用"],["域名回收站关联",row.references+" 条"],["记录 ID",r.id],["合并保留项 ID",row.target]]){
      if(text)identity.append(el("div",key+" · "+text,"help"));
    }
    const remaining=row.deleted_at+data.retention_days*86400-data.now;
    const controls=el("div",undefined,"record-row-actions");
    controls.append(button("历史",()=>history(r)),button("恢复",()=>change({action:"recycle_restore",ids:[r.id]})));
    return [identity,r.type,r.value,r.project||"—",row.reason==="merge"?"合并移除":"主动删除",
      row.deleted_by,recordTime(row.deleted_at),remaining>=86400?Math.floor(remaining/86400)+" 天":remaining>=3600?Math.floor(remaining/3600)+" 小时":"不足 1 小时",controls];
  }
  function load(delay=0){
    clearTimeout(timer);
    const ticket=++serial;
    results.inert=save.disabled=true;pager.busy(true);
    timer=setTimeout(async()=>{
      try {
        const result=await libraryQuery("recycle",{search:searchText,page:list.page,size:list.size,expected:source},signal);
        if(signal.aborted||ticket!==serial)return;
        if(!data){
          input.value=result.retention_days;input.disabled=false;
          ui.drawerDraft(dialog,()=>input.value);
        }
        data=result;list.page=data.page;
        total.textContent="共 "+data.total+" 条 · 自删除时起保留 "+data.retention_days+" 天，恢复不会自动迁回域名。";
        listMotion.replace(results,table(["名称 / 详情","类型","记录","项目","移除原因","删除人","删除时间","剩余保留","操作"],data.rows.map(item)),
          {...list,search:searchText});
        pager.element.hidden=false;
        pager.update(Math.max(1,Math.ceil(data.total/list.size)));
        save.disabled=!businessEditable();
      } catch(error){
        if(signal.aborted||ticket!==serial)return;
        pager.element.hidden=true;
        results.replaceChildren(el("p",error.message,"help"),button("重新查询",()=>load()));
      } finally {
        if(!signal.aborted&&ticket===serial)results.inert=false;
      }
    },delay);
  }
  load();
}

function showHistoryComparison(host,detail,history=false,id="") {
  const target=history?recordModal("当次关联变化",true,"wide"):host;
  const body=el("div",undefined,"library-audit-compare insight-list");
  if (detail.target) body.append(el("p","操作目标 ID · "+detail.target,"help"));
  if (detail.values_omitted) body.append(el("p","此操作影响范围较大，详情仅展示关联关系。","help"));
  if (!detail.complete) {
    body.append(el("p","保留的审计记录不足以还原当时的完整关联范围，仅列出可追溯的当次变化。","domain-warnings"));
  } else {
    const {both,removed,added}=detail;
    body.append(el("p","当时关联 "+(both.length+removed.length)+" 条 · 当前关联 "+(both.length+added.length)+
      " 条 · 仍关联 "+both.length+" 条 · 已解除 "+removed.length+" 条 · 后来新增 "+added.length+" 条","library-info"));
    if(added.length&&!history)body.append(el("p","恢复旧值也将影响后来新增的 "+added.length+" 条关联，请核对当前范围。","domain-warnings"));
  }
  const rows=[];
  for (const {before,after} of detail.changes||[]) {
    const r=after||before;
    const binding=v=>!v?"无记录":v.common_record_id===id?"当前项":v.common_record_id||"独立";
    rows.push({...r,kind:"change",label:binding(before)+" → "+binding(after),value:detail.values_omitted?"—":(before?.value||"—")+" → "+(after?.value||"—")});
  }
  const labels={"":"全部",change:"当次变化",both:"仍关联",removed:"已解除",added:"后来新增"};
  if(detail.complete)for(const key of ["added","removed","both"]) {
    for(const row of detail[key])rows.push({...row,kind:key,label:labels[key]});
  }
  if(rows.length){
    const box=el("details",undefined,"library-breakdown");
    box.open=history;
    box.append(el("summary","核对历史关联与当前范围"));
    insightList(box,"common-history",rows,["域名","视图","类型","项目","记录值","关联情况"],
      v=>[v.name,v.view||"默认",v.type,v.project||"—",v.value||"—",v.label],
      {labels, placeholder:"搜索域名、项目或关联去向",text:v=>[v.name,v.project,v.label,v.value].join(" ")});
    body.append(box);
  } else body.append(el("p","该事件未记录域名关联变化。","help"));
  target.append(body);
}
