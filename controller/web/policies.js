// Copyright (c) 2026 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

"use strict";

const policyPage=(()=>{
  const {link,pageRows}=zonePage;
  const actions={allow:"允许",refuse:"拒绝",nxdomain:"域名不存在",address:"指定地址",nodata:"空答案",forward:"指定上游组"};
  const modes={exact:"精确匹配",sub:"仅子域名",suffix:"自身及子域名",default:"默认动作"};
  const types=["A","AAAA","CNAME","TXT","MX","SRV","PTR","NS","SOA"];
  const tabs={source:"来源访问控制",domain:"域名访问策略",match:"策略匹配检查",stats:"运行统计"};
  const read=(key,fallback)=>{try{return desk.prefs.getItem("hmengine-dns.policy."+key)||fallback;}catch{return fallback;}};
  const remember=(key,v)=>{try{desk.prefs.setItem("hmengine-dns.policy."+key,v);}catch{}};
  let tab=read("tab","source"), minutes=Number(read("minutes","1440")), scope,account,lists={},report,focus,pending,timer,changedAt;
  if(![15,30,60,180,360,720,1440].includes(minutes))minutes=1440;
  if(!Object.hasOwn(tabs,tab))tab="source";
  const call=(op,body,signal=pageController.signal)=>nodeAPI("/api/policies/"+op,{method:"POST",body:JSON.stringify(body),signal});
  const query=(mode,fields={},signal)=>call("query",{mode,expected:state.revision,...fields},signal);
  const label=r=>r.cidr||(r.match==="default"?"默认动作":(r.match==="sub"?"*.":r.match==="exact"?"":"**.")+r.suffix);
  const kind=r=>r.cidr?"source":"domain";
  const details=r=>policyTools.details(r);
  const all=()=>[...state.sources,...state.rules];
  const now=()=>state.now+Math.floor((Date.now()-changedAt)/1000);
  const status=r=>r.expires_at&&r.expires_at<=now()?"已到期":r.disabled?"停用":r.expires_at&&r.expires_at<=now()+604800?"即将到期":"启用";
  const badgeFor=r=>el("span",actions[r.action],"badge ap-"+r.action);
  const target=r=>r.action==="address"?(r.addresses||[r.value]).join("、"):r.action==="forward"?r.value:"";
  const parts=r=>!r?"—":[r.id==="source-default"?"来源默认动作":label(r),!r.cidr&&r.id!=="source-default"&&(r.view||"所有视图"),r.types?.join(" / "),actions[r.action],target(r),
    r.other&&"其他类型 "+actions[r.other],r.ttl!=null&&"TTL "+r.ttl,r.disabled&&"停用",r.expires_at&&"到期 "+recordTime(r.expires_at),r.owner,r.project,r.remark].filter(Boolean).join(" · ");
  const find=id=>all().find(r=>r.id===id);
  function diff(host,changes){
    const area=el("div");host.append(area);
    pageRows(area,["操作","变更前","变更后"],changes,c=>[!c.before?"新增":!c.after?"删除":"调整",parts(c.before),parts(c.after)],"policy-diff");
  }
  function backup(host,changes){
    const rows=changes.filter(c=>["policy","source_rule","source_default"].includes(c.kind));if(!rows.length)return;
    const d=el("details",undefined,"zone-preview");d.append(el("summary","访问策略变更 · "+rows.length+" 项"));diff(d,rows);host.append(d);
  }
  function review(p,hold,title,signal){
    const dialog=recordModal(title||"确认策略变更",true),box=el("div",undefined,"zone-preview ap-review");
    box.append(el("p","变更 "+p.changes.length+" 项 · "+(p.dns_changed?"更新解析版本":"仅变更管理信息"),"help"));
    if(p.warnings?.length){const warn=el("div",undefined,"zone-warning");for(const msg of p.warnings)warn.append(el("div",msg));box.append(warn);}
    diff(box,p.changes);
    if(p.ranges?.length){
      const area=el("div");box.append(el("h3","访问结果变化 · "+p.ranges.length+" 段"),area);
      pageRows(area,["起始地址","结束地址","IPv4 地址数","调整前","调整后"],p.ranges,r=>[r.start,r.end,r.count?.toLocaleString()||"—",r.before,r.after],"policy-range");
    }
    if(p.impact?.length){
      const d=el("details"),area=el("div");d.append(el("summary","涉及配置 · "+p.impact.length+" 项（最多 200 项）"),area);
      pageRows(area,["类别","对象","视图","内容"],p.impact,v=>[v.kind,v.name,v.view||"—",v.detail],"policy-links");box.append(d);
    }
    const guard=new AbortController();
    return new Promise(resolve=>{
      const bar=el("div",undefined,"dialog-actions");
      const accept=()=>dialog.close("ok");
      const apply=hold||p.high_risk?recordHoldButton("长按 3 秒确认",accept,guard.signal):button("确认保存",accept);
      apply.classList.add("primary");
      bar.append(button("取消",()=>dialog.close()),apply);
      dialog.returnValue="";
      dialog.append(box,bar);
      signal.addEventListener("abort",()=>dialog.close(),{signal:guard.signal,once:true});
      dialog.addEventListener("close",()=>{guard.abort();resolve(dialog.returnValue==="ok");},{once:true});
    });
  }
  async function save(change,hold=false,title){
    requireBusinessWrite();
    const signal=pageController.signal,login=user,group=managementKey,original=state;
    const parent=$("dialog[open]"),origin=parent?.querySelector("#edit-fields>*")||parent?.firstElementChild;
    if(pending&&!pending.aborted)throw Error("请等待当前策略操作完成");
    const valid=()=>!signal.aborted&&user===login&&group===managementKey&&state===original&&page==="policies";
    const cmd={...structuredClone(change),id:newID(),expected:state.revision};
    pending=signal;
    try{
      const p=await collaboration.preview(call,cmd,signal,state);
      if(!valid()||(parent?!parent.open||!origin?.isConnected:$("dialog[open]")))return;
      if(!p.changes?.length)return notice("策略配置没有变化");
      if(!await review(p,hold,title,signal)||!valid())return;
      requireBusinessWrite();
      const result=await submitRecordCommand({...cmd,token:p.token},p,signal,call,query);
      if(!valid())return;
      parent?.close();notice("策略配置已保存 · 业务版本 "+result.revision,true);
      await refresh();
    }catch(err){
      if(!signal.aborted)notice(err.status===409?err.message+"，请核对后重试。":err.message);
    }finally{if(pending===signal)pending=null;}
  }
  function changeTab(key){tab=key;remember("tab",tab);focus=null;render();}
  function setMinutes(value){minutes=value;remember("minutes",value);report=null;render();}
  function show(){
    clearTimeout(timer);
    if(state?.queryError){const box=panel("访问策略读取失败",[button("重新读取",()=>refresh())]);box.append(el("p",state.queryError,"zone-warning"));$("#content").append(box);return;}
    if(scope!==managementKey||account!==user){scope=managementKey;account=user;lists={};report=null;if(!focus){tab=read("tab","source");minutes=Number(read("minutes","1440"))}}
    if(!state.clientTime)state.clientTime=Date.now();
    changedAt=state.clientTime;
    state.sources??=[];state.rules??=[];state.views??=[];state.groups??=[];
    const host=$("#content"),bar=el("div",undefined,"ap-nav"),nav=el("div",undefined,"ap-tabs"),sync=el("div",undefined,"ap-sync");
    for(const [key,name] of Object.entries(tabs)){
      const b=button(name,()=>changeTab(key),"plain");b.setAttribute("aria-pressed",String(key===tab));nav.append(b);
    }
    bar.append(nav,sync);host.append(bar);
    const body=el("div",undefined,"ap-body");host.append(body);
    const signal=pageController.signal;
    let redraw;
    if(tab==="match")policyTools.match(body);
    else if(tab==="stats")redraw=()=>policyStats.show(body,report,minutes,setMinutes);
    else redraw=showList(body,tab);
    const current=()=>!signal.aborted&&sync.isConnected&&page==="policies"&&account===user&&scope===managementKey;
    function update(){
      sync.replaceChildren();
      if(report&&tab!=="match")policyStats.sync(sync,report,state.version);
      else sync.append(el("span","正在核对策略版本","help"));
      redraw?.();
    }
    async function poll(){
      if(!current())return;
      if(document.hidden){timer=setTimeout(poll,10000);return;}
      try{
        const data=await call("stats",{minutes,sync:tab==="match"});
        if(!current())return;
        if(tab!=="match")report=data;
        sync.replaceChildren();policyStats.sync(sync,data,state.version);if(tab!=="match"&&!$("dialog[open]")&&!body.contains(document.activeElement))redraw?.();
      }catch(e){if(current())sync.replaceChildren(el("span","策略状态不可用","help"));}
      if(current())timer=setTimeout(poll,10000);
    }
    update();poll();
    if(focus){const ref=focus;focus=null;const row=find(ref.target||ref.id)||state.rules.find(p=>p.suffix===ref.name&&(p.view||"")===(ref.view||""));if(row)details(row);}
  }
  function showList(host,kind){
    const src=kind==="source",rows=src?state.sources:state.rules.filter(v=>v.match!=="default"),can=businessEditable();
    const columns=[["name",src?"来源网段":"域名",true],...(src?[["family","地址族"]]:[["view","视图"],["types","查询类型"],["target","地址 / 上游组",false,false]]),
      ["action","动作",true],["owner","负责人",false,false],["project","项目",false,false],["remark","备注"],["created_by","操作员",false,false],
      ["hits","命中次数"],["last","最后命中",false,false],["disabled","状态",true],["expires_at","到期时间",false,false],["created_at","创建时间",false,false],["updated_at","修改时间",false,false]
    ].map(([key,label,required=false,initial=true])=>({key,label,required,initial}));
    const list=lists[kind]??=desk.scopedList("policy-"+kind,()=>createList("policy-"+kind,columns));
    if(list.revision!==state.revision){list.revision=state.revision;list.selected.clear();}
    const box=panel(src?"来源规则":"域名规则"),counts=el("div",undefined,"domain-counts");
    box.classList.add("records-panel","zone-panel","vp-panel","ap-list");
    const head=el("div",undefined,"domain-heading"),bar=$(".toolbar",box),tools=$(".actions",bar);
    head.append($("h2",bar),counts);bar.prepend(head);
    const search=searchBox(src?"搜索网段、负责人、项目或备注":"搜索域名、视图、地址或备注",list.search,text=>{list.search=text;reset();});
    const filter=button("筛选",()=>policyTools.filter(list,src,reset));
    tools.append(search,filter);
    if(can)tools.append(button(src?"添加来源":"添加策略",()=>policyEdit.editor(kind),"primary"));
    tools.append(button("选择列",()=>chooseRecordColumns(draw,list)),button("策略检查",()=>policyTools.check()));
    const more=el("div",undefined,"zone-more"),menu=el("details"),entries=el("div",undefined,"zone-menu");
    const option=(text,fn)=>entries.append(button(text,()=>{menu.open=false;return fn();},"plain"));
    if(can){option("批量新增",()=>policyEdit.editor(kind,null,false,true));option("导入规则",()=>policyEdit.importFile(kind));}
    if(editable())option("导出规则",async()=>{
      const ids=list.selected.size?[...list.selected]:matched.map(v=>v.id);
      if(!src&&!list.selected.size&&!list.search&&!Object.values(list.filters||{}).some(Boolean))ids.push(...state.rules.filter(v=>v.match==="default").map(v=>v.id));
      if(!ids.length)throw Error("没有可导出的规则");
      DNSForms.download("hmengine-dns-policies-"+kind+".json",await query("export",{kind,ids}));
    });
    option("已删除规则",()=>policyTools.history());
    menu.append(el("summary","更多操作"),entries);more.append(menu);tools.append(more);
    const lead=el("div",undefined,"vp-tools vp-lead ap-context");
    menu.addEventListener("focusout",e=>{if(e.relatedTarget&&!menu.contains(e.relatedTarget))menu.open=false;});
    menu.addEventListener("keydown",e=>{if(e.key==="Escape"){menu.open=false;$("summary",menu).focus();}});
    if(src){
      lead.append(el("span","未匹配来源"),badgeFor({action:state.source_default}),el("span",state.source_default==="allow"?"最长前缀优先。仅允许指定网段时，请同时将默认动作设为拒绝。":"最长前缀优先。未匹配允许规则的来源将被拒绝。","help"));
      if(can)lead.append(button("修改默认动作",()=>policyEdit.sourceDefault(),"plain"));
      lead.append(link("历史",()=>policyTools.history({id:"source-default"})));
    }else{
      const global=state.rules.find(r=>r.match==="default"&&!r.view);
      lead.append(el("span","未匹配域名"),badgeFor(global||{action:"allow"}),el("span","域名屏蔽优先。精确、仅子域名及包含自身的规则按范围匹配。","help"),button("默认策略 · "+state.rules.filter(v=>v.match==="default").length,()=>policyEdit.defaults(),"plain"));
    }
    const windowSelect=policyStats.range(minutes,setMinutes);lead.append(windowSelect);
    const bulk=el("div",undefined,"zone-bulk"),area=el("div",undefined,"record-table"),pager=recordPager(draw,list);
    pager.element.setAttribute("aria-label","访问策略分页");
    const compact=el("div",undefined,"zone-compact");
    const orderBy=recordSelect("排序","sort",columns.map(c=>[c.key,c.label]),list.sort.key);
    const dir=button("",()=>sort(list.sort.key));
    orderBy.onchange=()=>sort($("select",orderBy).value);compact.append(orderBy,dir);
    box.append(lead,bulk,compact,area,pager.element);
    host.append(box);
    let matched=[],visible=[];
    const collator=new Intl.Collator("zh-CN",{numeric:true,sensitivity:"base"});
    function value(v,k){
      switch(k){
        case "name":return label(v);
        case "action":return actions[v.action];
        case "types":return v.types?.join(" / ")||"全部";
        case "match":return v.match||"suffix";
        case "family":return v.cidr?.includes(":")?"IPv6":"IPv4";
        case "view":return v.view||"所有视图";
        case "target":return target(v);
        case "disabled":return status(v);
        case "hits":case "last":return policyStats.hits(report,v)[k]||0;
        default:return v[k]??"";
      }
    }
    function sort(key){
      list.sort={key,direction:list.sort.key===key&&list.sort.direction==="asc"?"desc":"asc"};
      try{desk.prefs.setItem(list.prefix+"sort",JSON.stringify(list.sort));}catch{}
      reset();
    }
    function reset(){list.page=1;draw();}
    function update(){
      const n=visible.filter(v=>list.selected.has(v.id)).length;
      pager.selectAll.disabled=!visible.length;pager.selectAll.checked=n>0&&n===visible.length;pager.selectAll.indeterminate=n>0&&n<visible.length;
      bulk.hidden=!list.selected.size;bulk.replaceChildren();
      if(!list.selected.size)return;
      const outside=list.selected.size-matched.filter(v=>list.selected.has(v.id)).length;
      bulk.append(el("span","已选 "+list.selected.size+" 条规则"+(outside?" · 含筛选外 "+outside+" 个":"")),button("取消选择",()=>{list.selected.clear();draw();},"plain"));
      if(can)bulk.append(button("批量操作",()=>policyEdit.batch(kind,[...list.selected])));
    }
    pager.selectAll.onchange=()=>{for(const v of visible){if(pager.selectAll.checked)list.selected.add(v.id);else list.selected.delete(v.id);}draw();};
    function cell(v,k){
      if(k==="name"){
        const b=link(label(v),()=>details(v));
        if(v.cidr)b.title=viewPage.addressRange(v.cidr);
        return b;
      }
      if(k==="action"){const a=el("div",undefined,"ap-action");a.append(badgeFor(v));if(target(v)&&!list.visible.has("target"))a.append(el("small",target(v),"help"));return a;}
      if(k==="disabled")return el("span",status(v),"badge "+({"已到期":"bad","即将到期":"warn","停用":"neutral","启用":"good"}[status(v)]));
      if(k==="hits")return link(report?policyStats.hits(report,v).text:"—",()=>policyTools.details(v,3));
      const val=value(v,k);return k.endsWith("_at")||k==="last"?recordTime(val):val||"—";
    }
    function draw(){
      const term=list.search.trim().toLowerCase(),{key,direction}=list.sort;
      matched=rows.filter(v=>(!term||[label(v),v.owner,v.project,v.remark,v.created_by,v.view,v.value,target(v),actions[v.action]].some(x=>x?.toLowerCase().includes(term)))&&
        Object.entries(list.filters||{}).every(([k,t])=>!t||(k==="disabled"?status(v)===t:k==="types"?(!v.types?.length||v.types.includes(t)):k==="view"?(v.view||"*")===t:k==="action"?v.action===t:value(v,k)===t)));
      matched.sort((a,b)=>{
        const x=value(a,key),y=value(b,key);
        if((x==="")!==(y===""))return x===""?1:-1;
        return (direction==="asc"?1:-1)*(typeof x==="number"?x-y:collator.compare(x,y))||label(a).localeCompare(label(b));
      });
      const filtered=Object.values(list.filters||{}).some(Boolean);
      filter.textContent=filtered?"已筛选":"筛选";
      counts.replaceChildren(el("span","共 "+rows.length+" 条"));
      for(const text of ["启用","停用","即将到期","已到期"]){
        const count=rows.filter(v=>status(v)===text).length;
        if(count)counts.append(link(text+" "+count,()=>{list.filters={...list.filters,disabled:text};reset();}));
      }
      if(filtered||term)counts.append(link("匹配 "+matched.length+" · 重置",()=>{list.filters={};list.search=$("input",search).value="";reset();}));
      const pages=Math.max(1,Math.ceil(matched.length/list.size));
      list.page=Math.min(list.page,pages);
      visible=matched.slice((list.page-1)*list.size,list.page*list.size);
      dir.textContent=direction==="asc"?"升序 ↑":"降序 ↓";$("select",orderBy).value=key;
      const fields=columns.filter(c=>list.visible.has(c.key));
      const grid=table(["",...fields.map(c=>recordSortHeader(c,sort,list.sort)),"操作"],visible.map(v=>{
        const input=el("input",undefined,"record-selection");input.type="checkbox";input.checked=list.selected.has(v.id);input.setAttribute("aria-label","选择 "+label(v));
        input.onchange=()=>{if(input.checked)list.selected.add(v.id);else list.selected.delete(v.id);update();};
        const actions=el("div",undefined,"record-row-actions");
        if(can)actions.append(button("编辑",()=>policyEdit.editor(kind,v)),button("复制",()=>policyEdit.editor(kind,v,true)),
          button(v.disabled?"启用":"停用",()=>save({kind,action:v.disabled?"enable":"disable",ids:[v.id]})),
          button("删除",()=>save({kind,action:"delete",ids:[v.id]}),"danger"));
        else actions.append(button("详情",()=>details(v)));
        return [input,...fields.map(c=>cell(v,c.key)),actions];
      }));
      for(const th of grid.querySelectorAll("th:has(.record-sort-button)"))th.classList.add("record-sort-header");
      for(const tr of grid.querySelectorAll("tbody tr"))fields.forEach((c,i)=>tr.cells[i+1].dataset.label=c.label);
      area.replaceChildren(grid);pager.update(pages);update();
    }
    return draw;
  }
  return {show,call,query,save,actions,modes,types,kind,label,target,parts,status,all,find,backup,now,link,pageRows,badgeFor,
    report:()=>report,minutes:()=>minutes,focus(ref){focus=ref;tab=ref?"domain":"source";}};
})();
