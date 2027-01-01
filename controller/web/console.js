// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

"use strict";

// 公共页面行为只保留当前登录身份的短期状态。
const workspace=(()=>{
 let cache=[],session,alertRows=[],enter=null,origin=null,polling=false,known=new Set(),lastRoster;
 const receipts=new Map(),roles={admin:"管理员",operator:"运维",readonly:"只读"};
 const label=k=>pages.find(p=>p[0]===k)?.[2]||k;
 const fmt=ms=>ms>0?beijingTime(new Date(ms)):"—";
 const age=ms=>ms>3600000?Math.floor(ms/3600000)+" 小时 "+Math.floor(ms/60000)%60+" 分钟":ms>60000?Math.floor(ms/60000)+" 分钟":Math.max(0,Math.floor(ms/1000))+" 秒";
 const call=(op,args={},signal,file=false)=>api("/api/console",{method:"POST",body:JSON.stringify({op,node:current,group:managementKey,...args}),signal},file);
 const statuses={cancelled:"已取消",running:"执行中",unknown:"待核对",timeout:"超时",denied:"拒绝",success:"成功",failed:"失败",partial:"部分成功",skipped:"未执行",canceled:"已取消",waiting:"等待中"};
 function dialog(title,kind="",layout="drawer"){
  const d=el("dialog",undefined,"desk-dialog "+kind),heading=el("div",undefined,"dialog-heading"),body=el("div",undefined,"desk-body");
  const ctrl=new AbortController(),owner=user,previous=document.activeElement,group=managementKey;
  d.setAttribute("aria-label",title);heading.append(el("h2",title),dialogCloseButton(d));
  d.append(heading,body);document.body.append(d);
  d.addEventListener("close",()=>{ctrl.abort();motion.afterExit(d,()=>d.remove());syncMessageSurface();if(previous?.isConnected&&!$("dialog[open]"))previous.focus({preventScroll:true})},{once:true});
  motion.open(ui.drawer(d,layout));syncMessageSurface();
  return {d,body,signal:ctrl.signal,valid:()=>owner===user&&d.open&&group===managementKey};
 }
 function actions(...buttons){const a=el("div",undefined,"desk-actions");a.append(...buttons);return a}
 function row(name,desc,...after){
  const r=el("div",undefined,"desk-row"),b=el("div");
  b.append(el("strong",name),el("small",desc||""));r.append(b);if(after.length)r.append(actions(...after));return r;
 }
 function closeAll(){for(const d of document.querySelectorAll("dialog[open]"))d.close()}
 function copy(text,caption="复制内容"){
  const b=button(caption,async()=>{if(navigator.clipboard)await navigator.clipboard.writeText(text);else{const t=el("textarea");t.value=text;b.after(t);t.select();try{if(!document.execCommand("copy"))throw Error("请手动复制")}finally{t.remove()}}notice("已复制",true)},"plain");b.title="复制 "+text;return b
 }
 function jump(item){
  const go=async()=>{
   const fromGroup=managementKey;
   if(item.scope&&item.scope!==managementKey){
    const g=managementGroups.find(g=>g.key===item.scope);if(!g)throw Error("原管理对象不可用");
    desk.select(g)
   }
   closeAll();
   if(!item.returning&&(item.from||page!==item.page))origin={id:page,key:managementKey,scope:fromGroup,detail:item.from};
   if(item.page==="routing"){
    if(item.tab==="status"){
     routingView="status";
     routingFocus={...item.focus,window_ms:item.window_ms??(page==="overview"?trend?.window_ms:undefined)};
    }else if(item.tab==="forwards"||item.tab==="groups"||item.id){
     routingView=item.tab==="groups"||item.kind==="groups"?"groups":"forwards";
     routingFocus={diagnosis:routingView==="groups"?{groupID:item.id,label:item.title}:item.forward||{id:item.id}};
    }
   }
   if(item.page==="policies"&&item.kind==="source_rules")item.tab="source";
   if(item.page==="policies"&&item.kind==="policies")item.tab="domain";
   if(item.page==="policies"&&["source","domain"].includes(item.tab)){
    await desk.load("policies");
    policyPage.selectTab(item.tab);
   }
   enter=item;
   navigate(item.page);
  };
  desk.guard(()=>go().catch(e=>notice(e.message)));
 }
 function entered(id,background){
  if(!background){desk.restored(id);rememberPage(id)}
  if(background)return;
  const b=$("#desk-back");b.hidden=true;
  if(origin&&(origin.detail||origin.id!==id)&&origin.key===managementKey&&enter){
   const previous=origin;
   b.replaceChildren(button("← 返回"+(previous.detail?.title||label(previous.id)),()=>{origin=null;if(previous.detail)jump({...previous.detail,scope:previous.scope,returning:true});else if(previous.scope!==managementKey)jump({page:previous.id,scope:previous.scope,returning:true});else navigate(previous.id)},"plain"));b.hidden=false;
  }
  if(!enter||enter.page!==id){enter=null;return}
  const item=enter;enter=null;
  if(!item.id&&!item.tab)return;
  Promise.resolve().then(async()=>{
   if(page!==id)return;
   if(id==="nodes"){
    if(item.tab==="batch")return nodeCommands.expand();
    if(item.tab==="connections")return communicationUI.open();
    if(item.tab==="controller")return health();
    if(item.tab==="gateway-list")return $("#gateway-status-table")?.closest(".node-panel")?.scrollIntoView({block:"center"});
    if(item.id)return nodeTools.open(item.id,nodes.backends.some(n=>n.name===item.id),item.tab);
   }
   if(id==="backup"&&item.tab)return backupCenter.openTab(item.tab,item.scope);
   if(!item.id)return;
   if(id==="records")return domainDetails(item.id);
   if(id==="blocks")return blockDetails(item.id);
   if(id==="common_records")return libraryDetails(item.id);
   if(["views","zones","policies"].includes(id)){
    const x=id==="views"?(item.id==="@default"?viewPage.defaultRow():state.views?.find(v=>v.id===item.id)):id==="zones"?state.zones?.find(v=>v.id===item.id):policyPage.find(item.id);
    if(x)return (id==="views"?viewTools:id==="zones"?zoneDialogs:policyTools).details(x,item.detailTab??0);
    notice("对应条目已变化，请重新核对");
   }
  }).catch(e=>notice(e.message))
 }
 function activeGroup(){return managementGroups.find(g=>g.key===managementKey)}
 function recent(){
  try{return JSON.parse(desk.prefs.getItem("recent-pages")||"[]").filter(id=>pages.some(([p])=>p===id)&&(id!=="backup"||editable()))}catch{return []}
 }
 function rememberPage(id){
  try{desk.prefs.setItem("recent-pages",JSON.stringify([id,...recent().filter(p=>p!==id)].slice(0,6)))}catch{}
 }
 function search(){
  if(!user)return;
  if($(".desk-search[open] input"))return $(".desk-search[open] input").focus();
  if($("dialog[open]"))return notice("请先完成或关闭当前窗口");
  activeColumns?.close(true);ui.closeMenu(true);
  if(document.body.classList.contains("nav-open"))ui.showNav(false,true);
  const {d,body,signal,valid}=dialog("全局搜索","desk-search","center");
  const hint=el("small","当前范围 · "+(activeGroup()?.label||"未选择管理对象")+"　↑ ↓ 选择，Enter 进入","help"),result=el("div",undefined,"desk-results");
  let timeout,ctrl,seq=0,index=0;
  function pending(){
   input.removeAttribute("aria-activedescendant");
   result.inert=true;pager.busy(true);
   result.setAttribute("aria-busy","true");
  }
  const box=searchBox("搜索域名、IP、项目、节点、操作 ID 或功能","",text=>{
    clearTimeout(timeout);++seq;ctrl?.abort();pending();
    if(!text.trim())return run("");
    timeout=setTimeout(()=>run(text.trim()),250);
  });
  const input=$("input",box);
  let categoryPage;
  const pager=simplePager("全局搜索",result,number=>{
   input.focus({preventScroll:true});
   return run(categoryPage.text,categoryPage.key,(number-1)*25);
  });
  body.append(box,hint,result,pager.element);
  input.setAttribute("role","combobox");input.setAttribute("aria-expanded","true");
  result.id="search-matches-"+newID();result.setAttribute("role","listbox");result.setAttribute("aria-label","搜索结果");
  input.setAttribute("aria-controls",result.id);input.focus();
  function highlight(delta,move){
   const all=[...result.querySelectorAll("button")];if(!all.length)return;
   index=(index+delta+all.length)%all.length;
   all.forEach((n,i)=>{n.classList.toggle("focused",i===index);n.setAttribute("aria-selected",String(i===index))});
   input.setAttribute("aria-activedescendant",all[index].id);
   if(move){
     const row=all[index].getBoundingClientRect(),bounds=result.getBoundingClientRect();
     if(row.top<bounds.top)result.scrollTop-=bounds.top-row.top;
     else if(row.bottom>bounds.bottom)result.scrollTop+=row.bottom-bounds.bottom;
   }
  }
  d.addEventListener("keydown",e=>{
   if(e.target!==input)return;
   if(["ArrowDown","ArrowUp","Enter"].includes(e.key)&&!e.isComposing){
    e.preventDefault();
    if(result.inert)return;
    if(e.key==="Enter")result.querySelector(".focused")?.click();else highlight(e.key==="ArrowDown"?1:-1,true);
   }
  });
  signal.addEventListener("abort",()=>{clearTimeout(timeout);ctrl?.abort()},{once:true});
  async function run(text,category="",offset=0){
   if(!valid())return;
   const ticket=++seq;
   ctrl?.abort();ctrl=new AbortController();
   // 查询期间保留上一屏的高度，禁用旧操作；只提交最后一轮的完整结果。
   if(result.contains(document.activeElement))input.focus({preventScroll:true});
   pending();
   const next=document.createDocumentFragment();
   let totalPages=0;
   function add(title,desc,action){
    const a=button("",()=>{if(ticket===seq&&valid()&&!result.inert)return action()},"plain desk-hit");
    a.id="match-"+newID();a.setAttribute("role","option");a.tabIndex=-1;
    a.append(el("strong",title),el("small",desc||""));next.append(a);
   }
   function publish(){
    if(ticket!==seq||!valid())return;
    result.replaceChildren(next);
    pager.element.hidden=totalPages<=1;
    if(totalPages>1){
     categoryPage={text,key:category};
     const page=offset/25+1;
     pager.update(page,page<totalPages,"第 "+page+" / "+totalPages+" 页");
    }
    result.scrollTop=0;
    result.inert=false;
    result.removeAttribute("aria-busy");
    index=0;
    highlight(0);
   }
   const term=text.toLowerCase();
   if(category)add("← 全部结果",label(category),()=>run(text));
   if(!category){
    const visited=recent().filter(k=>k!==page).slice(0,4);
    const shortcuts=[
     ["控制器状态",health,"采集 资源 存储"],["账号与会话",account,"登录 权限 用户"],
     ["查看同步状态",sync,"主节点 副本"],
     ["查看网关缓存",()=>jump({page:"nodes",tab:"gateway-list"}),"缓存 清理"],
     ["组件通信",()=>jump({page:"nodes",tab:"connections"}),"认证 证书 链路"],
     ["查看上游状态",()=>jump({page:"routing",tab:"status"}),"转发 上游"],
     ...(control()?[["操作进度",tasks,"任务 回执 待核对"]]:[]),
     ...(editable()?[["检查配置",inspect,"配置检查 依赖"],["导出运维报告",report,"报告 ZIP"]]:[]),
     ["重置界面偏好",reset,"重置 默认设置"],["关于 HMengine-DNS",about,"开源 协议 版本"]
    ].filter(([title,,more])=>term?(title+" "+more).toLowerCase().includes(term):
     ["查看网关缓存","查看上游状态","操作进度","查看同步状态"].includes(title));
    if(!term&&visited.length){
     next.append(el("h3","最近访问"));for(const p of visited)add(label(p),"栏目",()=>jump({page:p}));
    }
    if(shortcuts.length){
     next.append(el("h3","常用功能 · "+shortcuts.length));
     for(const [title,fn] of shortcuts)add(title,fn===inspect||fn===report?activeGroup()?.label:"快捷操作",()=>{d.close();return fn()});
    }
    const matches=pages.filter(([p,,title])=>(p!=="backup"||editable())&&term&&title.includes(term));
    if(matches.length){
     next.append(el("h3","栏目 · "+matches.length));
     for(const [p,,title] of matches)add(title,label(p)===label(page)?"当前栏目":"前往栏目",()=>jump({page:p}));
    }
   }
   if(!text)return publish();
   if(!category)for(const n of [...nodes.backends,...nodes.gateways])if((n.name+" "+(nodes.backends.includes(n)?"后端":"网关")).toLowerCase().includes(term))add(n.name,"节点",()=>jump({page:"nodes",id:n.name}));
   try{
    const data=await call("search",{search:text,page:category,offset,limit:category?25:5},ctrl.signal);
    if(ticket!==seq||!valid())return;
    for(const [key] of pages.filter(([k])=>data.counts[k])){
     const items=data.items.filter(v=>v.page===key);
     next.append(el("h3",label(key)+" · "+data.counts[key]));
     for(const v of items)add(v.title,(v.disabled?"停用 · ":"")+(v.subtitle||label(v.page)),()=>jump(v));
     if(category)totalPages=Math.ceil(data.counts[key]/25);
     else if(data.counts[key]>items.length)add("查看更多",label(key),()=>run(text,key,0));
    }
   }catch(e){if(ticket!==seq||ctrl.signal.aborted||!valid())return;next.append(el("p",e.message,"help"))}
   if(!category&&control()){
    add("在操作审计中查找",text,()=>{closeAll();auditPage.go("",text,true)});
    if(/^[0-9a-f-]{16,64}$/i.test(text)){
     const results=await api("/api/audit",{method:"POST",body:JSON.stringify({mode:"list",group:managementKey,tab:"all",filter:{search:text},page:1,size:25,sort:"at",dir:"desc"}),signal:ctrl.signal}).catch(()=>null);
     if(ticket!==seq||!valid())return;
     for(const v of results?.rows?.slice(0,5)||[])add(taskName(v.action)+" · "+v.object,"审计 · "+v.id,()=>{closeAll();auditPage.go("",v.id)});
    }
   }
   if(!next.children.length)next.append(el("p","没有匹配的结果","help"));
   publish();
  }
  run("");
 }
 function addLinks(box,kind,id){
  if(!id||!box||$(".desk-link",box))return;
  const b=button("关联信息",()=>links(kind,id,box),"plain desk-link");
  const head=$(".dialog-heading",box);
  if(head)head.insertBefore(b,head.lastElementChild);else box.prepend(b);
 }
 async function links(kind,id,box){
  // 保留原详情的节点、页签、监听与滚动位置，在同一抽屉中浏览关联。
  const owner=user,group=managementKey,abort=new AbortController(),signal=abort.signal;
  const d=box,previous=document.activeElement,top=d.scrollTop;
  const body=el("section",undefined,"desk-body related-view");
  const name=$("h2",d)?.textContent||"详情";
  const toolbar=el("div",undefined,"dialog-heading related-head");
  function restore(){
   abort.abort();
   d.classList.remove("related-active");if(!body.isConnected)return;
   body.remove();toolbar.remove();d.scrollTop=top;placeMessage();
   if(d.open)interactions.fade(...[...d.children].filter(c=>!c.matches(".dialog-heading,#message")));
   if(d.open&&previous?.isConnected)previous.focus({preventScroll:true});
  }
  const back=button("← 返回"+name,restore,"plain");
  toolbar.append(back,el("h2","关联信息"),dialogCloseButton(d));
  const source=d.querySelector(":scope > [data-detail-section]:not([hidden])");
  if(source)source.dataset.visit=String(1+Number(source.dataset.visit||0));
  d.classList.add("related-active");d.append(toolbar,body);d.scrollTop=0;interactions.fade(body);back.focus({preventScroll:true});
  placeMessage();
  d.addEventListener("cancel",e=>{e.preventDefault();restore()},{signal});
  d.addEventListener("close",()=>{abort.abort();motion.afterExit(d,restore)},{once:true,signal});
  const valid=()=>d.open&&user===owner&&group===managementKey&&!signal.aborted&&body.isConnected;
  async function loadLinks(){
   if(!valid())return;
   if(body.contains(document.activeElement))back.focus({preventScroll:true});
   ui.detailLoading(body,"读取关联信息");
   try{
    const result=await call("links",{kind,id,limit:10},signal);
    if(valid())renderLinks(result);
   }catch(e){if(valid())ui.detailError(body,"无法读取关联信息 · "+e.message,loadLinks);}
  }
  return loadLinks();
  function renderLinks(res){
   body.replaceChildren();
   const v=res.subject;
   const buttons=[copy(res.object.value||res.object.name||v.title),button("操作审计",()=>{closeAll();auditPage.go("",v.id,true)})];
   if(kind==="records")buttons.push(button("解析诊断",()=>{diagnosisDraft={...res.object,node:activeGroup()?.read_node||current,source:""};jump({page:"diagnose"})}));
   body.append(row(v.title,"业务版本 "+res.revision+" · "+(v.subtitle||label(v.page)),...buttons));
   body.append(el("p","按配置引用和当前名称、视图、类型匹配。实际解析还取决于客户端来源、策略和转发优先级。","help"));
   if(!res.items.length)body.append(el("p","没有直接关联对象","help"));
   for(const [k,n] of Object.entries(res.counts)){
    const part=el("section"),title=el("h3",label(k)+" · "+n);body.append(title,part);
    async function show(data,start){
     part.replaceChildren();
     for(const item of data.items.filter(x=>x.page===k))part.append(row(item.title,item.subtitle,button("查看"+label(k),()=>jump({...item,from:{page:page,id,title:name}}))));
     if(n>10){
      const pager=simplePager(label(k)+"关联信息",part,p=>read((p-1)*10));
      pager.update(1+start/10,start+10<n,"第 "+(1+start/10)+" / "+Math.ceil(n/10)+" 页");
      part.append(pager.element);
     }
    }
    async function read(start){const data=await call("links",{kind,id,limit:10,page:k,offset:start,revision:res.revision},signal);if(valid())show(data,start)}
    show(res,0)
   }
  }
 }
 function about(){document.querySelector(".sidebar-bottom .about-entry button").click()}
 function reset(){
  const group=activeGroup();
  const {body,d}=dialog("重置界面偏好","desk-guard","center");
  const scope=recordSelect("重置范围","scope",[
   ["current","当前管理对象"+(group?" · "+group.label:"")],["all","当前账号的全部管理对象"]
  ],"current");
  body.append(scope,el("p","在本浏览器恢复默认列、分页、排序、图表和最近访问等设置，并重新载入页面。登录记忆和 DNS 配置不受影响。","help"));
  body.append(actions(button("取消",()=>d.close()),button("确认重置",()=>{
   const all=$("select",scope).value==="all";
   if(!all&&group?.key!==activeGroup()?.key)throw Error("管理对象已改变，请重新选择范围");
   d.close();desk.guard(()=>desk.clearPrefs(all));
  },"danger")));
 }
 function controllerPanel(){
  const box=panel("控制器状态"),host=el("div",undefined,"desk-metrics");
  $(".actions",box).append(nodeLink("查看运行状态",health),nodeLink("资源趋势",()=>nodeTools.controller()));
  box.classList.add("node-panel");box.append(host);$("#content").append(box);
  const owner=user;
  // 节点摘要自动刷新会更换请求控制器，以面板实际生命周期判断是否仍可显示。
  const read=async()=>{
   if(!host.isConnected||user!==owner||page!=="nodes"){desk.stop("local-status");return}
   try{
    const h=await call("health");
    if(!host.isConnected||user!==owner)return;
    const r=h.resources;
    host.replaceChildren();
    for(const [key,v] of [
     ["当前版本",h.version],["运行时长",age(h.now-h.started)],["指标采集",fmt(h.collected)],["事件与审计",h.db_ok&&h.audit_ok?"正常":"需检查"],
     ["备份计划",h.backup.issues?"需检查":h.backup.enabled?h.backup.enabled+" 个":"未启用"],
     ...(h.online==null?[]:[["有效会话",h.online+" 个"]])
    ]){
     const item=el("div");item.append(el("small",key),el("strong",v));host.append(item);
    }
   }catch(e){if(host.isConnected)host.replaceChildren(el("p","控制器状态暂时不可用，稍后重试","help"))}
  };
  desk.schedule("local-status",read,10000,true,0);
 }
 function metrics(h){
  const r=h.resources,gb=n=>n===undefined?"—":nodeCapacity(n);
  return [
   ["控制器版本",h.version],["网页构建标识",document.documentElement.dataset.buildId],
   ["启动时间",fmt(h.started)],["运行时长",age(h.now-h.started)],["服务器时间",fmt(h.now)],["有效会话",h.online??"—"],
   ["CPU",Number.isFinite(r.cpu_percent)?r.cpu_percent.toFixed(1)+"%":"—"],["内存",gb(r.rss_bytes)],["Goroutine",r.goroutines],["文件描述符",r.fd_count===undefined?"—":r.fd_count+" / "+r.fd_limit],
   ["指标采集",fmt(h.collected)],["同步状态采集",fmt(h.sync)],["备份调度心跳",fmt(h.scheduler)],["当前任务",h.backup.busy||0],
   ["数据目录",h.root||"—"],["磁盘可用 / 总量",gb(h.free)+" / "+gb(h.total)],
   ["SQLite 内核",h.sqlite_version||"—"],["事件数据库",h.db_ok?"正常":"异常"],["审计写入与清理",h.audit_ok?"正常":"异常"],["数据库 / WAL",gb(h.db)+" / "+gb(h.wal||0)],
   ["已登记备份占用",gb(h.backup_bytes)+(h.incomplete?"（部分）":"")],["最近写入",fmt(h.stored)],["事件清理",fmt(h.cleaned)],["审计清理",fmt(h.audit_pruned)]
  ];
 }
 function facts(rows){
  const box=el("dl",undefined,"desk-facts");
  for(const [name,x] of rows)box.append(el("dt",name),el("dd",String(x??"—")));
  return box;
 }
 async function health(){
  const {d,body,valid,signal}=dialog("控制器状态");
  const draw=async()=>{
   const h=await call("health",{},signal);if(!valid()||ui.reading(body))return;
   body.replaceChildren(facts(metrics(h)),el("h3","纳管节点"));
   for(const n of h.nodes)body.append(row(n.name,(n.version||"—")+" · "+fmt(n.at),nodeFlag(n.ok?"采集正常":"未获得有效采样",n.ok?"good":"warn"),copy(n.name,"复制节点名"),
    button("节点详情",()=>jump({page:"nodes",id:n.name}))));
   body.append(el("h3","主节点发现"));
   for(const g of managementGroups)body.append(row(g.label,g.reason||"可写",el("span",g.master||"未确认")));
  };
  await draw();if(valid()){desk.schedule("health",draw,10000,true);signal.addEventListener("abort",()=>desk.stop("health"),{once:true})}
 }
 async function account(){
  const {d,body,signal,valid}=dialog("账号与会话");
  async function draw(){
   const p=await call(editable()?"sessions":"account",{},signal);
   if(!valid())return;
   const mine=p.sessions.find(x=>x.self);
   if(!mine)return showLogin("登录状态已变化");
   body.replaceChildren(facts([["用户名",mine.name],["角色",roles[mine.role]],["登录来源",mine.ip],["登录时间",fmt(mine.signed)],["最近活动",fmt(mine.active)],["无操作超时",age(p.timeout)],["会话剩余",age(mine.expires-p.now)],["权限",editable()?"管理配置和运行状态":control()?"查看配置和控制节点":"查看授权数据"]]));
   if(!editable())return;
   body.append(el("h3","有效会话 · "+p.sessions.length));
   for(const item of p.sessions){
    const revoke=(all=false)=>{
     const child=dialog(all?"注销此用户的其他会话":"注销指定会话","desk-guard","center");
     child.body.append(row(item.name,all?"保留当前登录的会话":item.ip+" · "+fmt(item.signed)),actions(button("取消",()=>child.d.close()),button("确认注销",async()=>{
      const res=await call("revoke",{target:all?"":item.id,user:item.name,action:all?"others":"one"},child.signal);
      child.d.close();notice("已注销 "+res.removed+" 个会话",true);await draw();
     },"danger")));
    };
    body.append(row(item.name+" · "+roles[item.role]+(item.self?" · 本次登录":""),item.ip+" · 登录 "+fmt(item.signed)+" · 活动 "+fmt(item.active),
     ...(!item.self?[button("注销",()=>revoke())]:[]),...(p.sessions.some(x=>x.name===item.name&&!x.self&&x.id!==item.id)?[button(item.self?"注销其他会话":"注销该账号所有会话",()=>revoke(true))]:[])));
   }
   body.append(el("h3","最近登录失败"));
   if(!p.failures.length)body.append(el("p","没有失败记录","help"));
   for(const a of p.failures)body.append(row(a.name||"未识别账户",fmt(a.at)+" · "+(a.ip||"—")));
  }
  await draw();
 }
 async function sync(preferred=""){
  const {body,signal,valid,d}=dialog("同步状态");
  const render=()=>{
   if(!valid()||ui.reading(body))return;
   body.replaceChildren();
   for(const g of [...managementGroups].sort((a,b)=>Number(b.key===preferred)-Number(a.key===preferred))){
    const nodesIn=synchronization.nodes.filter(n=>g.members.includes(n.name));
    body.append(el("h3",g.label+" · 主节点 "+(g.master||"未确认")));
    if(["raft","pair"].includes(g.mode))body.append(button("查看集群",()=>{closeAll();haUI.open(g.key)}));
    if(g.reason)body.append(el("p",g.reason,"zone-warning"));
    for(const v of nodesIn){
     const a=v.status||{},ha=a.ha||{},ratio=nodeSync(a,synchronization.groups.find(x=>x.nodes.includes(v.name)));
     let last=ha.last_sync||ha.last_contact||ha.last_success;
     if(last&&typeof last==="number"&&last>1e11)last/=1000;
     body.append(row(v.name+" · "+(v.error?"失联":ratio[0]),v.error||"业务 "+(a.revision??"—")+" · 解析 "+(a.dns_version?.split(":")[0]||"—")+" · 待同步 "+(ha.pending??"—")+" · 最近同步 "+nodeTime(last)+" "+(ha.reason||ha.error||""), button("查看节点",()=>jump({page:"nodes",id:v.name}))));
    }
   }
   if(syncSince)body.prepend(el("p","本页观察到的同步持续时间 "+age(Date.now()-syncSince),"help"));
   body.append(el("p","最近核对 "+nodeTime(synchronization.time),"help"));
  };
  render();desk.schedule("sync-window",render,2000,true);signal.addEventListener("abort",()=>desk.stop("sync-window"),{once:true});
 }
 async function inspect(group){
  if(!editable())return;
  if(managementGroups.length>1&&!group){
   const pick=dialog("选择检查对象","desk-guard","center");
   for(const item of managementGroups)pick.body.append(row(item.label,item.master||"未确认主节点",button("检查配置",()=>{pick.d.close();return inspect(item)})));
   return;
  }
  if(group&&group.key!==managementKey){return desk.guard(()=>{desk.select(group);refresh().then(()=>inspect(group)).catch(e=>notice(e.message))})}
  if(!activeGroup())return notice("暂时无法确认管理对象，请检查后端连接");
  const {d,body,signal,valid}=dialog("配置一致性检查","","wide");
  const caption=el("p",(activeGroup()?.label||"—")+" · 只读检查，不修改配置或发起解析。","help");
  body.append(caption,el("div",undefined,"desk-shimmer"));
  const [data,h]=await Promise.all([call("check",{},signal),call("health",{},signal)]);
  if(!valid())return;
  const items=data.items;
  function issue(page,title,detail,level="warn",id=""){items.push({title,page,detail,level,id});data.counts[level]=(data.counts[level]||0)+1}
  const versions={};
  for(const n of h.nodes){
   if(n.backend&&!activeGroup()?.members.includes(n.name))continue;
   if(!n.ok)issue("nodes",n.name,"采集异常或数据已过期，请核对节点状态","warn",n.name);
   const engineSample=summary.latest?.[n.name]?.status;
   if(engineSample?.ha_schema>=2&&engineSample?.published_revision!==engineSample?.revision)issue("nodes",n.name,"业务版本与解析发布版本不一致","warn",n.name);
    if(engineSample?.service_health?.stale)issue("nodes",n.name,"旧健康结果仍在使用，请核对主节点状态","warn",n.name);
    if(engineSample?.ha?.protected)issue("nodes",n.name,"复制积压保护已限制新增写入","error",n.name);
    if(engineSample?.load_error)issue("nodes",n.name,"解析索引加载失败","error",n.name);
   if(engineSample?.service_health?.down)issue("nodes",n.name,"记录集存在异常地址","warn",n.name);
   if(n.backend&&n.ok&&n.schema!==1)issue("nodes",n.name,"不支持联合查询协议","warn",n.name);
   if(n.version)(versions[n.backend?"后端":"网关"]??=new Set()).add(n.version);
  }
  for(const [key,v] of Object.entries(versions))if(v.size>1)issue("nodes",key+"版本不一致",[...v].join("、"));
  for(const g of synchronization.groups)if(g.state!=="synced"&&g.nodes.some(n=>activeGroup()?.members.includes(n)))issue("nodes","副本未同步","请核对主节点、连接及复制进度");
  const bk=await api("/api/backups/manage?"+new URLSearchParams({node:current,group:managementKey}),{method:"POST",signal,body:JSON.stringify({op:"list",size:1})}).catch(()=>null);
  if(!valid())return;
  if(!bk||bk.problem||bk.disk.error||bk.disk.available<bk.disk.reserve||bk.count.bad)issue("backup","存储或完整性异常","核对目录、空间和备份文件","error");
  if(bk){
   if(!bk.job.settings.enabled)issue("backup","定时备份已关闭","建议按恢复需求配置计划","info");
   else if(!bk.job.automatic.success||(bk.job.missed||bk.job.next)+bk.grace<bk.now||bk.job.automatic.error)issue("backup","备份计划需核对","没有成功记录、最近执行异常或已逾期");
  }
  const levels={error:"严重问题",warn:"建议处理",info:"优化建议"};
  const truncated=Object.values(data.counts).reduce((a,b)=>a+b,0)>items.length;
  const total=Object.values(data.counts).reduce((a,b)=>a+b,0);
  caption.textContent+=" 业务版本 "+data.revision+" · "+data.objects+" 个对象"+(truncated?" · 业务明细仅含前 1500 项":"");
  const list=el("div"),filter=recordSelect("等级","level",[["","全部等级"],...Object.entries(levels)],"");
  let term="",idx=0,filtered=[],scope="all";
  const render=()=>{
   const rows=items.filter(x=>(!$("select",filter).value||x.level===$("select",filter).value)&&(x.title+x.detail+label(x.page)).toLowerCase().includes(term));
   list.replaceChildren();
   filtered=rows;
   scope=term||$("select",filter).value?"filtered":"all";
   exportBtn.textContent=DNSForms.scopeLabel(scope,rows.length,"项");
   exportBtn.disabled=!rows.length;
   if(!rows.length)list.append(el("p",total?"没有符合当前条件的项目":"检查正常","help"));
   for(const x of rows.slice(idx,idx+25))list.append(row(label(x.page)+" · "+x.title,x.detail,nodeFlag(levels[x.level],x.level==="error"?"bad":x.level==="warn"?"warn":"neutral"),button(x.id?"查看"+label(x.page):"前往"+label(x.page),()=>jump(x))));
   if(rows.length>25){
    const pager=simplePager("检查结果",list,p=>{idx=(p-1)*25;render()});
    pager.update(1+idx/25,idx+25<rows.length,"第 "+(1+idx/25)+" / "+Math.ceil(rows.length/25)+" 页");
    list.append(pager.element);
   }
  };
  filter.onchange=()=>{idx=0;render()};
  const exportBtn=DNSForms.action("导出检查结果",()=>{
   const counts={};
   for(const row of filtered)counts[row.level]=(counts[row.level]||0)+1;
   return DNSForms.download("inspection",{...data,items:filtered,counts,total:filtered.length,truncated},scope,filtered.length);
  });
  body.replaceChildren(caption,el("strong",Object.entries(levels).map(([k,v])=>v+" "+(data.counts[k]||0)).join("　")),actions(searchBox("搜索检查项","",v=>{term=v.toLowerCase();idx=0;render()}),filter,exportBtn),list);
  render();
 }
 async function report(){
  const {body,d,signal}=dialog("导出运维报告","desk-guard","center");
  body.append(el("p","选择报告内容","ui-caption"));
  const target=recordSelect("配置检查范围","report-group",managementGroups.map(g=>[g.key,g.label]),managementKey);
  if(managementGroups.length>1)body.append(target);
  else body.append(el("p","配置检查范围 · "+(activeGroup()?.label||"无可用管理对象"),"help"));
  const hours=recordSelect("事件和采样时间范围","hours",[[1,"最近 1 小时"],[6,"最近 6 小时"],[24,"最近 24 小时"],[72,"最近 3 天"],[168,"最近 7 天"]],"24");
  body.append(hours,el("p","按可用历史汇总，节点使用代号。报告不包含密码、IP 地址、域名、审计原文或业务配置。","help"));
  for(const [k,v] of Object.entries({health:"控制器资源与存储",nodes:"节点、版本、接口及同步",events:"近期事件（最多 2000 条）",backup:"本控制器备份状态",checks:"所选管理对象配置检查摘要"})){
   const l=el("label",undefined,"desk-tick"),n=el("input");n.type="checkbox";n.value=k;n.checked=true;l.append(n,el("span",v));body.append(l)
  }
  const b=DNSForms.action("下载 ZIP",async live=>{
   b.disabled=true;
   try{
    const parts=[...body.querySelectorAll("input:checked")].map(x=>x.value);
    if(!parts.length)throw Error("请至少选择一项报告内容");
    const selected=managementGroups.find(x=>x.key===$("select",target).value);
    if(parts.includes("checks")&&!selected)throw Error("请先选择配置检查的管理对象");
    const file=await call("report",{parts,group:selected?.key||"",node:selected?.anchor||current,hours:Number($("select",hours).value)},signal,true);
    if(!live())return;
    DNSForms.file(DNSForms.filename("report","zip"),file);d.close();
    if(!file.partial)notice("已发起运维报告下载。",true);}finally{b.disabled=false}
  },"primary");body.append(actions(b))
 }
 let syncSince=0;
 const scopeNames={business:"全局配置",task:"操作进度",ha:"主备交接",raft:"Raft",record:"域名记录",common:"常用记录",block:"域名屏蔽",zone:"解析区域",routing:"上游与转发",view:"解析视图",policy:"访问策略",backup:"备份",node:"节点",audit:"审计",console:"控制器",session:"会话",alert:"告警"};
 const taskNames={
  "alert.ack":"确认告警","alert.resume":"恢复提醒","alert.mute":"静默告警",
  "console.export":"导出运维报告","console.report":"导出运维报告","console.check":"检查配置",
  "task.confirm":"核对提交结果","session.revoke":"注销会话","node.resume":"恢复解析","node.pause":"暂停解析",
  "common.enable":"启用","common.disable":"停用","raft.transfer":"转移领导权",
  "ha.switch":"主备切换","backup.verify_all":"校验全部备份","backup.apply":"恢复全局备份",
  "backup.settings":"修改备份计划","backup.file":"下载备份","backup.run":"立即备份",
  "business.update":"更新业务配置","backup.auto":"定时备份","backup.manual":"立即备份",
  "node.execute":"执行节点指令","audit.restore":"恢复历史配置","audit.export":"导出审计记录",
  "pause":"暂停解析","resume":"恢复解析","refresh":"重载解析数据","execute":"执行节点指令",
  "report":"导出运维报告","check":"检查配置","apply":"提交变更","confirm":"核对结果",
  "batch_export":"导出批次","link_export":"导出关联域名","verify_all":"校验全部备份",
  "raft.promote":"升为投票成员","raft.replace":"替换投票成员","raft.remove":"移除成员","raft.join":"加入非投票成员"
 };
 function taskName(raw="update"){
  if(Object.hasOwn(taskNames,raw))return taskNames[raw];
  if(raw.startsWith("storage.")&&typeof storageUI!=="undefined")return storageUI.names[raw]||"存储维护";
  const pair=raw.split("."),verb=pair.at(-1);
  const label=typeof auditPage!=="undefined"?auditPage.title({action:raw}):"配置变更";
  const noun=pair.length>1&&Object.hasOwn(scopeNames,pair[0])?scopeNames[pair[0]]:"";
  const action=Object.hasOwn(taskNames,verb)?taskNames[verb]:label;
  return noun&&!action.includes(noun)?noun+" · "+action:action;
 }
 const pendingResult=t=>t.pending_publication?"publish":["unknown","timeout"].includes(t.result)?"verify":["running","waiting"].includes(t.result)?"running":"done";
 const buckets={verify:"待核对",publish:"待发布",running:"执行中",done:"最近完成"};
 const taskKey=t=>JSON.stringify([t.actor,t.group||"",t.id]);
 let serverTasks=[],listVersion,requestNumber=0;
 function taskList(){
  // 同一次操作在页面、在途列表及审计日志中只保留一行。以服务端核验结果为准。
  const records=new Map(),checks=new Map(),seen=new Set();
  const identity=v=>JSON.stringify([v.actor,v.id]);
  for(const item of serverTasks){
   if(!item.id)continue;
   const key=taskKey(item);
   if(item.action==="task.confirm"){
    if(!checks.has(key))checks.set(key,item);
    continue;
   }
   const old=records.get(key);
   if(!old||old.source==="active"&&item.source!=="active")records.set(key,{...item});
   seen.add(identity(item));
  }
  for(const item of cache){
   const key=taskKey(item);
   if(!records.has(key)&&!(!item.group&&seen.has(identity(item))))records.set(key,{...item});
  }
  for(const [key,item] of records){
   const receipt=checks.get(key);
   if(receipt?.result==="success"){
    item.check="";item.result="success";item.pending_publication=false;item.message="提交结果已核对";
   }else if(receipt?.result==="partial")item.pending_publication=true;
   if(item.result==="partial"&&item.check==="restore")item.pending_publication=true;
  }
  return [...records.values()].sort((a,b)=>b.at-a.at);
 }
 function jobBadge(rows=taskList()){
  const badge=$("#jobs"),counts={verify:0,publish:0,running:0,done:0};
  for(const t of rows)counts[pendingResult(t)]++;
  const kind=["verify","publish","running"].find(k=>counts[k]>0);
  motion.visible(badge,control()&&!!kind,"status");
  if(!kind)return;
  const items=["verify","publish","running"].filter(k=>counts[k]>0).map(k=>buckets[k]+" "+counts[k]+" 项");
  badge.textContent=items[0]||"操作进度";badge.dataset.state=kind||"";
  badge.title="查看操作进度"+(items.length?" · "+items.join("，"):"");
  badge.setAttribute("aria-label",badge.title);
 }
 async function readTasks(signal,version){
  const owner=session,epoch=++requestNumber;
  const res=await call("tasks",{},signal);
  if(signal?.aborted||epoch!==requestNumber||owner!==session||!owner)return;
  serverTasks=res.items||[];listVersion=version;jobBadge();
 }
 async function request(path,opt,file,send){
  const owner=user,route=path.startsWith("/api/node?")?new URLSearchParams(path.split("?")[1]).get("path"):path.split("?")[0];
  let data={};if(opt.body&&typeof opt.body==="string")try{data=JSON.parse(opt.body)}catch{}
  const write=route==="/api/storage/execute"||route.endsWith("/apply")||route==="/api/state"&&opt.method==="PUT"||["/api/ha/switch","/api/ha/resume","/api/ha/cancel"].includes(route)||route==="/api/backups/settings"||route==="/api/backups/run"||route==="/api/backups/manage"&&["apply","delete","repair","verify","verify_all","protect","note"].includes(data.op)||route==="/api/node-ops"&&data.op==="execute"||route==="/api/audit"&&data.recovery?.mode==="apply";
  const track=write||file||data.mode==="export"||["report","check","zip"].includes(data.op);
  const slow=track||route.startsWith("/api/storage")||route.startsWith("/api/ha/")||route.startsWith("/api/cluster/")||route.includes("backup")||route.includes("audit")||route.includes("diagnos")||route.includes("import")||route==="/api/console"&&data.op==="links";
  const abort=new AbortController(),cancel=()=>abort.abort();
  if(opt.signal?.aborted)cancel();
  opt.signal?.addEventListener("abort",cancel,{once:true});
  const timer=setTimeout(()=>abort.abort(new DOMException("请求超时，请核对结果","TimeoutError")),slow?90000:15000);
  const id=data.id||data.recovery?.id,stamp=managementKey+"/"+route.split("/")[2]+"/"+id;
  const headers={...opt.headers};
  if(id&&route.endsWith("/apply")&&receipts.has(stamp))headers["X-HM-Receipt"]=receipts.get(stamp);
  let task;
  if(track&&owner){
   const action=route.split("/")[2]||"";
   const scope=new URLSearchParams(path.split("?")[1]).get("group")||data.group||managementKey;
   const section={backups:"backup",console:"console","node-ops":"node",audit:"audit",ha:"ha",records:"record",common_records:"common",blocks:"block",policies:"policy",routing:"routing",views:"view",zones:"zone"}[action];
   const verb=data.action||(data.recovery?"restore":"")||data.op||data.mode||(action==="backups"||action==="ha"?route.split("/")[3]:file?"export":"update");
   task={id:id||newID(),generated:!id,group:scope,at:Date.now(),actor:user.name,target:activeGroup()?.label||"控制器",result:"running",action:section?section+"."+verb:verb};
   if(route==="/api/node-ops"||action==="storage"){task.group="";task.target=data.node||""}
   if(action==="storage"){
    task.target=new URLSearchParams(path.split("?")[1]).get("node");
    task.action="storage."+data.action;
   }
   cache.unshift(task);if(cache.length>60)cache.pop();jobBadge();
   if(write)desk.delta(1);
  }
  // 节点指令先关闭确认窗口再逐台执行，后续请求与此时打开的抽屉无关。
  const drawerWrite=(write&&route!=="/api/node-ops")||(route==="/api/console"&&data.op==="alert");
  const releaseDrawer=drawerWrite&&ui.drawerPending(motion.top());
  try{
   const out=await send(path,{...opt,headers,signal:abort.signal},file);
   if(owner===user&&out?.fingerprint&&id&&route.endsWith("/preview")){
    if(receipts.size>=128)receipts.delete(receipts.keys().next().value);
    receipts.set(stamp,out.fingerprint);
   }
   if(task) {
    if(out?.task_id&&out?.id)task.id=out.id;
    task.result=out?.result||(out?.invalid?"partial":"success");
    task.revision=out?.revision;
    task.pending_publication=out?.result==="partial"&&out?.committed===true;
    if(out?.message)task.message=out.message;
    if(out?.job?.manual?.id&&route==="/api/backups/run")task.id=out.job.manual.id;
    if(route==="/api/console"&&data.op==="check")task.message="已检查 "+out.objects+" 个对象";
   }
   if(data.mode==="result"&&out?.committed&&owner===user){
    const group=new URLSearchParams(path.split("?")[1]).get("group")||data.group||managementKey;
    for(const v of cache)if(v.actor===owner.name&&v.group===group&&v.id===data.id){
     v.pending_publication=out.published===false;v.result=v.pending_publication?"partial":"success";
    }
    jobBadge();
   }
   if(out?.revision&&write&&managementPages.has(page))desk.clearChange();
   return out
  }catch(e){
   if(task){task.pending_publication=!!(e.committed&&e.id===id);task.revision=e.revision;task.result=e.committed&&e.id===id?"partial":e.status<500?"failed":write?"unknown":abort.signal.aborted?"canceled":"failed";task.message=e.message}
   if(abort.signal.reason?.name==="TimeoutError")throw Error(write?"操作结果待核对，请先查看操作进度和操作审计":"读取超时，请稍后重试");
   throw e
  }finally{
   if(releaseDrawer)releaseDrawer();
   clearTimeout(timer);opt.signal?.removeEventListener("abort",cancel);
   if(task&&owner===user){task.duration=Date.now()-task.at;if(write)desk.delta(-1);jobBadge();
    if(control()&&write){listVersion=undefined;desk.schedule("latest-jobs",()=>{desk.stop("latest-jobs");return readTasks().catch(()=>{})},300,false,250)}
   }
  }
 }
 async function tasks(){
  if(!control())return;
  const {d,body,signal,valid}=dialog("操作进度","progress-window");
  const tabs=el("div",undefined,"ui-segments job-tabs"),nav=el("div",undefined,"desk-actions job-search");
  const list=el("div",undefined,"job-list"),status=el("p","","help");
  const limit=20;
  let term="",offset=0,tab="",scope="",mine=false,selected=new Set();
  const search=searchBox("搜索操作、目标、用户或操作 ID","",v=>{term=v.trim().toLowerCase();offset=0;draw()});
  nav.append(search);
  if(managementGroups.length>1){
   const group=recordSelect("范围","scope",[["","全部管理对象"],...managementGroups.map(g=>[g.key,g.label]),["@local","本机操作"]],"");
   group.onchange=()=>{scope=$("select",group).value;offset=0;draw()};
   nav.append(group);
  }
  if(editable()){
   const actor=recordSelect("操作人","actor",[["all","全部可见"],["mine","仅本人"]],"all");
   actor.onchange=()=>{mine=$("select",actor).value==="mine";offset=0;draw()};
   nav.append(actor);
  }
  nav.append(button("刷新进度",()=>load(true)));
  body.append(tabs,nav,status,list,el("p","列出当前标签页及本控制器的近期操作。完整记录请查阅操作审计。","help"));
  async function check(t,btn){
   if(btn.disabled)return;btn.disabled=true;
   try{
    let result;
    if(t.check==="node")result=(await nodeOp("receipt",{id:t.id})).result;
    else if(t.check==="restore"){
     const g=managementGroups.find(v=>v.key===t.group);
     if(!g)throw Error("原管理对象不可用，请核对节点");
     const data=await api("/api/backups/manage?"+new URLSearchParams({group:g.key,node:g.anchor}),{signal,method:"POST",body:JSON.stringify({op:"result",id:t.id})});
     result=data.published===false&&data.committed?"partial":data.result;
    }else{
     const receipt=await call("receipt",{id:t.key},signal);
     result=receipt.committed?(receipt.published===false?"partial":"success"):"unknown";
    }
    if(!valid())return;
    for(const v of [...cache,...serverTasks])if(taskKey(t)===taskKey(v)){
     v.result=result;v.pending_publication=result==="partial";
     if(result==="success")v.check="";
    }
    if(result==="success"){tab="done";offset=0}
    jobBadge();draw();
    notice(result==="success"?"已核实操作成功":result==="partial"?"已提交，解析数据待发布，请勿重复提交":"核对结果 · "+(statuses[result]||"待核对"),result==="success");
   }finally{btn.disabled=false}
  }
  function openAudit(t){
   if(t.group&&!managementGroups.some(g=>g.key===t.group))throw Error("原管理对象不可用，请核对节点");
   closeAll();
   const name=[...nodes.backends,...nodes.gateways].find(n=>n.name===t.target)?.name||"";
   auditPage.go(name,t.id,false,t.group||"");
  }
  function draw(){
   if(!valid())return;
   const all=taskList(),filtered=all.filter(t=>(!mine||t.actor===user.name)&&(!scope||(t.group||"@local")===scope)&&
    [taskName(t.action),t.actor,t.target,t.id,t.message,managementGroups.find(g=>g.key===t.group)?.label].join(" ").toLowerCase().includes(term));
   const grouped=Object.fromEntries(Object.keys(buckets).map(k=>[k,filtered.filter(t=>pendingResult(t)===k)]));
   tab||=Object.keys(buckets).find(k=>grouped[k].length)||"done";
   tabs.replaceChildren();
   for(const k of ["running","verify","publish","done"]){
    const b=button(buckets[k]+" "+grouped[k].length,()=>{tab=k;offset=0;draw();tabs.querySelector(".active")?.focus({preventScroll:true})},k===tab?"active":"");
    b.setAttribute("aria-pressed",String(k===tab));tabs.append(b);
   }
   const items=grouped[tab];
   offset=Math.max(0,Math.min(offset,Math.floor((items.length-1)/limit)*limit));
   status.textContent=({running:"正在执行的操作将在完成后移入对应分类。",verify:"提交结果尚未确认。请先核对原操作，避免重复提交。",publish:"变更已保存，解析发布尚待核对。请检查节点状态，不要重复提交。",done:"按操作时间倒序显示，包含成功、失败和已取消的操作。"})[tab];
   list.replaceChildren();
   if(!items.length)list.append(el("p",term||scope||mine?"没有符合当前条件的操作":"暂无"+buckets[tab]+"的操作","ui-empty"));
   for(const t of items.slice(offset,offset+limit)){
    const key=taskKey(t),group=managementGroups.find(g=>g.key===t.group);
    const target=[group?.label,t.target==="controller"?"本控制器":t.target].filter(Boolean);
    const time=[fmt(t.at),t.actor,...new Set(target)].filter(Boolean).join(" · ");
    const title=taskName(t.action)+(t.count>0?" · "+t.count+" 项":"");
    const isLocal=!t.source;
    const state=t.pending_publication?"已提交，待发布":statuses[t.result]||"待核对";
    const tag=nodeFlag(state,t.result==="success"?"good":t.result==="failed"?"bad":"warn");
    const item=row(title,time,tag);
    const buttons=item.lastElementChild;
    const next=t.pending_publication?"核对解析发布状态，无需再次提交":
     t.result==="failed"||t.result==="denied"?"请查看操作详情，核实原因后再处理":
     pendingResult(t)==="verify"?t.check?"使用原操作回执核对，请勿重复提交":t.source?"请核对审计记录和目标状态":"请先核对目标状态，避免重复执行":null;
    if(next)item.firstChild.append(el("small",next,"help"));
    if(t.check&&(t.check==="node"||editable())){
     const b=button("核对结果",()=>check(t,b));buttons.append(b);
    }
    const batch=typeof nodeReport!=="undefined"&&nodeReport?.owner===user&&nodeReport.rows.some(x=>x.id===t.id);
    if(batch){
     const total=nodeReport.rows.length,done=nodeReport.rows.filter(r=>r.result&&r.result!=="running").length;
     if(total>1)item.firstChild.append(el("small","本批次已处理 "+done+" / "+total+" 个节点"));
     buttons.append(button(total>1?"查看批次":"查看节点结果",()=>jump({page:"nodes",tab:"batch"})));
    }
    if(!isLocal&&t.source!=="active")buttons.append(button("查看审计",()=>openAudit(t)));
    const more=el("details",undefined,"task-detail");
    more.open=selected.has(key);
    more.append(el("summary","操作详情"));
    const sub=el("div",undefined,"desk-actions");
    if(t.id&&!t.generated)sub.append(el("span","操作 ID "+t.id),copy(t.id,"复制操作 ID"));
    if(t.revision)sub.append(el("span","业务版本 "+t.revision));
    if(t.action&&taskName(t.action).endsWith("配置变更"))sub.append(el("small","操作标识 "+t.action));
    if(Number.isFinite(t.duration)&&tab!=="running")sub.append(el("span","耗时 "+t.duration+" ms"));
    if(isLocal)sub.append(el("small","仅当前标签页"));
    more.append(sub);
    if(t.message)more.append(el("p",t.message,"help"));
    more.ontoggle=()=>{if(more.isConnected)more.open?selected.add(key):selected.delete(key)};
    item.firstChild.append(more);list.append(item);
   }
   if(items.length>limit){
    const pager=simplePager("操作进度",list,p=>{offset=(p-1)*limit;draw()});
    pager.update(1+offset/limit,offset+limit<items.length,"第 "+(1+offset/limit)+" / "+Math.ceil(items.length/limit)+" 页");
    list.append(pager.element);
   }
  }
  async function load(manual=false){
   if(!manual&&ui.reading(list))return;
   try{await readTasks(signal);if(valid()&&(manual||!ui.reading(list)))draw()}
   catch(e){if(valid()){draw();status.textContent="无法获取最新操作，保留上次结果。请刷新进度。"}}
  }
  await load(true);
  if(valid()){
   desk.schedule("tasks",()=>load(),5000,true);
   signal.addEventListener("abort",()=>desk.stop("tasks"),{once:true});
  }
 }
 async function pulse(){
  if(!session||session!==user||polling)return;
  polling=true;const old=session;
  try{
   const res=await call("pulse");
   if(old!==session)return;
   alertRows=res.alerts||[];
   if(control()&&!$(".progress-window[open]")&&(listVersion===undefined||listVersion!==res.task_version))await readTasks(undefined,res.task_version).catch(()=>{});
   if(old!==session)return;
   jobBadge();
   const active=alertRows.filter(x=>!x.mark.action);
   const b=$("#attention");motion.visible(b,!!alertRows.length,"status");b.classList.toggle("desk-muted",!active.length);
   if(alertRows.length)b.textContent="活动告警 "+alertRows.length+(active.length?" · 待确认 "+active.length:"");
   b.title="当前告警 "+alertRows.length+" 项，未确认 "+active.length+" 项";
   if(active.some(v=>v.level==="严重"&&!known.has(v.id))&&lastRoster)notice("出现严重告警，请查看异常详情");
   known=new Set(active.map(v=>v.id));
   lastRoster=res.now;
  }finally{polling=false}
 }
 async function alarms(){
  const {body,signal,valid}=dialog("当前告警");
  const draw=async()=>{
   await pulse();if(!valid())return;
   body.replaceChildren(el("p","确认或静默只影响当前告警提醒。原始事件和实际状态继续保留。","help"));
   if(!alertRows.length)body.append(el("p","暂无活动告警","help"));
   for(const x of alertRows){
    const mark=x.mark,more=mark.action==="mute"?"静默至 "+fmt(mark.until):mark.action?"已确认":"未确认";
    async function change(action,minutes=0){await call("alert",{id:x.id,action,minutes},signal);await draw()}
    const btns=[];
    if(editable()){
     if(mark.action)btns.push(button("恢复提醒",()=>change("resume")));
     else btns.push(button("确认",()=>change("ack")));
     const silence=recordSelect("静默","mute",[["","选择时长"],[15,"15 分钟"],[60,"1 小时"],[240,"4 小时"],[1440,"24 小时"]],"");
     silence.onchange=()=>{const v=Number($("select",silence).value);if(v)change("mute",v).catch(e=>notice(e.message))};btns.push(silence)
    }
    const link=opsAlertLink(x);
    if(link)btns.push(button(link.label,()=>{closeAll();return link.run()}));
    body.append(row(x.level+" · "+overviewSource(x)+" · "+x.message,[fmt(x.since),"持续 "+age(lastRoster-x.since),"连续观测 "+x.repeats+" 次",more,mark.actor].filter(Boolean).join(" · "),...btns));
   }
  };
  await draw();
  if(valid()){
   desk.schedule("alarm-panel",async()=>{if(!body.matches(":focus-within"))await draw()},10000,true);
   signal.addEventListener("abort",()=>desk.stop("alarm-panel"),{once:true});
  }
 }
 function bind(){
  session=user;
  const hook=(key,fn)=>{$(key).onclick=()=>Promise.resolve().then(fn).catch(e=>{if(e.name!=="AbortError")notice(e.message)})};
  hook("#quick",search);hook("#jobs",tasks);hook("#sync-status",()=>sync($("#sync-status").dataset.group));hook("#attention",alarms);
  const menu=$("#account-menu");
  if(!menu.children.length){
   for(const [name,fn] of [["账号与会话",account],["重置界面偏好",reset]])
    menu.append(button(name,()=>{ui.showNav(false,true);return fn()}));
   ui.menu($("#identity"),menu);
  }

  if(/Mac/.test(navigator.platform))$("#quick kbd").textContent="⌘ K";
  jobBadge();
 }
 document.addEventListener("keydown",e=>{if(session&&user===session&&(e.ctrlKey||e.metaKey)&&e.key.toLowerCase()==="k"){e.preventDefault();search()}});
 function clear(){ui.closeMenu();session=undefined;cache=[];serverTasks=[];listVersion=undefined;requestNumber++;desk.stop("latest-jobs");lastRoster=null;desk.stop("local-status");receipts.clear();alertRows=[];known.clear();enter=origin=null;motion.hide($("#attention"));motion.hide($("#jobs"));$("#desk-back").hidden=true;syncSince=0}
 return {controllerPanel,tasks,sync,account,detail:(kind,id,signal)=>call("detail",{kind,id},signal),request,bind,pulse,clear,entered,addLinks,health,inspect,report,jump,dialog,syncing:on=>syncSince=on?(syncSince||Date.now()):0};
})();
