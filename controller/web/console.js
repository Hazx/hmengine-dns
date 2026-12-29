// Copyright (c) 2026 Hazx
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
 function dialog(title,kind=""){
  const d=el("dialog",undefined,"desk-dialog "+kind),heading=el("div",undefined,"dialog-heading"),body=el("div",undefined,"desk-body");
  const ctrl=new AbortController(),owner=user,previous=document.activeElement,group=managementKey;
  d.setAttribute("aria-label",title);heading.append(el("h2",title),button("关闭",()=>d.close(),"plain"));
  d.append(heading,body);document.body.append(d);
  d.addEventListener("close",()=>{ctrl.abort();d.remove();syncMessageSurface();if(previous?.isConnected&&!$("dialog[open]"))previous.focus({preventScroll:true})},{once:true});
  d.showModal();syncMessageSurface();
  return {d,body,signal:ctrl.signal,valid:()=>owner===user&&d.open&&group===managementKey};
 }
 function actions(...buttons){const a=el("div",undefined,"desk-actions");a.append(...buttons);return a}
 function row(name,desc,...after){
  const r=el("div",undefined,"desk-row"),b=el("div");
  b.append(el("strong",name),el("small",desc||""));r.append(b);if(after.length)r.append(actions(...after));return r;
 }
 function closeAll(){for(const d of document.querySelectorAll("dialog[open]"))d.close()}
 function save(blob,name){const url=URL.createObjectURL(blob),a=el("a");a.href=url;a.download=name;a.click();setTimeout(()=>URL.revokeObjectURL(url),10000)}
 function copy(text){
  const b=button("复制",async()=>{if(navigator.clipboard)await navigator.clipboard.writeText(text);else{const t=el("textarea");t.value=text;b.after(t);t.select();try{if(!document.execCommand("copy"))throw Error("请手动复制")}finally{t.remove()}}notice("已复制",true)},"plain");b.title="复制 "+text;return b
 }
 function jump(item){
  const go=()=>{
   if(item.scope&&item.scope!==managementKey){
    const g=managementGroups.find(g=>g.key===item.scope);if(!g)throw Error("原管理对象不可用");
    desk.select(g)
   }
   closeAll();
   if(page!==item.page)origin={id:page,key:managementKey};
   if(item.page==="routing"&&item.id){routingView=item.kind==="groups"?"groups":"forwards";routingFocus={diagnosis:item.kind==="groups"?{label:item.title}:{id:item.id}}}
   enter=item;
   navigate(item.page);
  };
  desk.guard(go);
 }
 function entered(id,background){
  if(!background)desk.restored(id);
  if(background)return;
  const b=$("#desk-back");b.hidden=true;
  if(origin&&origin.id!==id&&origin.key===managementKey&&enter){
   const previous=origin;
   b.replaceChildren(button("← 返回"+label(previous.id),()=>{origin=null;navigate(previous.id)},"plain"));b.hidden=false;
  }
  if(!enter||enter.page!==id){enter=null;return}
  const item=enter;enter=null;
  if(!item.id)return;
  Promise.resolve().then(async()=>{
   if(page!==id)return;
   if(id==="nodes")return nodeTools.open(item.id,nodes.backends.some(n=>n.name===item.id));
   if(id==="records")return domainDetails(item.id);
   if(id==="blocks")return blockDetails(item.id);
   if(id==="common_records")return libraryDetails(item.id);
   if(["views","zones","policies"].includes(id)){
    const x=id==="views"?state.views?.find(v=>v.id===item.id):id==="zones"?state.zones?.find(v=>v.id===item.id):policyPage.find(item.id);
    if(x)return (id==="views"?viewTools:id==="zones"?zoneDialogs:policyTools).details(x);
    notice("对应条目已变化，请重新核对");
   }
  }).catch(e=>notice(e.message))
 }
 function activeGroup(){return managementGroups.find(g=>g.key===managementKey)}
 function search(){
  if($("dialog[open]")||!user)return;
  const {d,body,signal,valid}=dialog("全局搜索","desk-search");
  const hint=el("small",activeGroup()?.label||"未选择管理对象","help"),result=el("div",undefined,"desk-results");
  let timeout,ctrl,seq=0,index=0;
  const box=searchBox("搜索域名、IP、网段、项目、节点或操作 ID","",text=>{clearTimeout(timeout);ctrl?.abort();timeout=setTimeout(()=>run(text.trim()),300)});
  const input=$("input",box);body.append(box,hint,result);input.focus();
  function add(title,desc,action){
   const a=button("",action,"plain desk-hit");
   a.append(el("strong",title),el("small",desc||""));result.append(a);
  }
  function highlight(delta,move){
   const all=[...result.querySelectorAll("button")];if(!all.length)return;
   index=(index+delta+all.length)%all.length;
   all.forEach((n,i)=>n.classList.toggle("focused",i===index));
   if(move)all[index].scrollIntoView({block:"nearest"});
  }
  d.addEventListener("keydown",e=>{
   if(e.target!==input)return;
   if(["ArrowDown","ArrowUp","Enter"].includes(e.key)&&!e.isComposing){
    e.preventDefault();
    if(e.key==="Enter")result.querySelector(".focused")?.click();else highlight(e.key==="ArrowDown"?1:-1,true);
   }
  });
  signal.addEventListener("abort",()=>{clearTimeout(timeout);ctrl?.abort()},{once:true});
  async function run(text,category="",offset=0){
   const ticket=++seq;ctrl?.abort();ctrl=new AbortController();index=0;result.replaceChildren();
   const term=text.toLowerCase();
   if(category)add("← 全部结果",label(category),()=>run(text));
   if(!category)for(const [p,,title] of pages)if((p!=="backup"||editable())&&(!term||title.includes(term)))add(title,"栏目",()=>jump({page:p}));
   if(!category)for(const [title,fn] of [["控制器状态",health],["任务与回执",tasks],["账号与会话",account],["同步状态",sync],...(editable()?[["配置检查",inspect],["导出运维报告",report]]:[])]){
    if(title.includes(term)&&(control()||fn!==tasks))add(title,"快捷操作",()=>{d.close();return fn()});
   }
   if(!text){highlight(0);return}
   if(!category)for(const n of [...nodes.backends,...nodes.gateways])if((n.name+" "+(nodes.backends.includes(n)?"后端":"网关")).toLowerCase().includes(term))add(n.name,"节点",()=>jump({page:"nodes",id:n.name}));
   try{
    const data=await call("search",{search:text,page:category,offset,limit:category?25:5},ctrl.signal);
    if(ticket!==seq||!valid())return;
    for(const [key] of pages.filter(([k])=>data.counts[k])){
     const items=data.items.filter(v=>v.page===key);
     result.append(el("h3",label(key)+" · "+data.counts[key]));
     for(const v of items)add(v.title,(v.disabled?"已停用 · ":"")+(v.subtitle||label(v.page)),()=>jump(v));
     if(offset>0)add("上一页",label(key),()=>run(text,key,offset-25));
     if(data.counts[key]>items.length+offset)add(category?"下一页":"查看更多",label(key),()=>run(text,key,category?offset+25:0));
    }
   }catch(e){if(ticket!==seq||ctrl.signal.aborted||!valid())return;result.append(el("p",e.message,"help"))}
   if(!category&&control()){
    add("在操作审计中查找",text,()=>{closeAll();auditPage.go("",text,true)});
    if(/^[0-9a-f-]{16,64}$/i.test(text)){
     const results=await api("/api/audit",{method:"POST",body:JSON.stringify({mode:"list",group:managementKey,tab:"all",filter:{search:text},page:1,size:25,sort:"at",dir:"desc"}),signal:ctrl.signal}).catch(()=>null);
     if(ticket!==seq||!valid())return;
     for(const v of results?.rows?.slice(0,5)||[])add(taskName(v.action)+" · "+v.object,"审计 · "+v.id,()=>{closeAll();auditPage.go("",v.id)});
    }
   }
   if(!result.children.length)result.append(el("p","没有匹配的结果","help"));
   highlight(0);
  }
  run("");
 }
 function addLinks(box,kind,id){
  if(!id||!box||$(".desk-link",box))return;
  const b=button("关联信息",()=>links(kind,id),"plain desk-link");
  const head=$(".dialog-heading",box);
  if(head)head.insertBefore(b,head.lastElementChild);else box.prepend(b);
 }
 async function links(kind,id){
  const {body,d,valid,signal}=dialog("关联信息");
  const res=await call("links",{kind,id,limit:10},signal);
  if(!valid())return;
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
    for(const item of data.items.filter(x=>x.page===k))part.append(row(item.title,item.subtitle,button("查看",()=>jump(item))));
    if(start>0)part.append(button("上一页",()=>read(start-10)));
    if(start+10<n)part.append(button("下一页",()=>read(start+10)));
   }
   async function read(start){const data=await call("links",{kind,id,limit:10,page:k,offset:start,revision:res.revision},signal);if(valid())show(data,start)}
   show(res,0)
  }
 }
 function tools(){
  const {d,body}=dialog("管理工具","desk-guard");
  for(const [title,desc,fn] of [
   ["全局搜索","查找配置、节点及功能入口",search],["同步状态","核对主节点和各副本的版本",sync],
   ["控制器状态","查看采集、资源和存储状态",health],
   ...(editable()?[["配置检查","检查当前管理对象的配置及依赖",inspect],["导出运维报告","下载脱敏 ZIP 文件",report]]:[]),
   ["恢复默认界面设置","重置当前账号在本站的显示偏好，保留登录记忆",reset]
  ])body.append(row(title,desc,button("打开",()=>{d.close();return fn()})));
 }
 function reset(){
  const {body,d}=dialog("恢复默认界面设置","desk-guard");
  body.append(el("p","重置当前账号的列、排序、分页、筛选及图表偏好并重新载入。不会清除记忆的登录信息。","help"),
    actions(button("取消",()=>d.close()),button("确认重置",()=>{d.close();desk.guard(desk.clearPrefs)},"primary")));
 }
 function controllerPanel(){
  const box=panel("控制器状态"),host=el("div",undefined,"desk-metrics");
  $(".actions",box).append(nodeLink("详细状态",health),nodeLink("资源趋势",()=>nodeTools.controller()));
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
   const h=await call("health",{},signal);if(!valid())return;
   body.replaceChildren(facts(metrics(h)),el("h3","纳管节点"));
   for(const n of h.nodes)body.append(row(n.name,(n.version||"—")+" · "+fmt(n.at),nodeFlag(n.ok?"采集正常":"未获得有效采样",n.ok?"good":"warn"),copy(n.name),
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
     const child=dialog(all?"注销此用户的其他会话":"注销指定会话","desk-guard");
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
 async function sync(){
  const {body,signal,valid}=dialog("同步状态");
  const render=()=>{
   if(!valid())return;
   body.replaceChildren();
   for(const g of managementGroups){
    const nodesIn=synchronization.nodes.filter(n=>g.members.includes(n.name));
    body.append(el("h3",g.label+" · 主节点 "+(g.master||"未确认")));
    if(["raft","pair"].includes(g.mode))body.append(button("集群详情",()=>{closeAll();haUI.open(g.key)}));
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
 async function inspect(){
  const {d,body,signal,valid}=dialog("配置一致性检查");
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
  let term="",idx=0;
  const render=()=>{
   const rows=items.filter(x=>(!$("select",filter).value||x.level===$("select",filter).value)&&(x.title+x.detail+label(x.page)).toLowerCase().includes(term));
   list.replaceChildren();
   if(!rows.length)list.append(el("p",total?"没有符合当前条件的项目":"检查正常","help"));
   for(const x of rows.slice(idx,idx+25))list.append(row(label(x.page)+" · "+x.title,x.detail,nodeFlag(levels[x.level],x.level==="error"?"bad":x.level==="warn"?"warn":"neutral"),button("定位",()=>jump(x))));
   if(idx>0)list.append(button("上一页",()=>{idx-=25;render()}));
   if(idx+25<rows.length)list.append(button("下一页",()=>{idx+=25;render()}));
  };
  filter.onchange=()=>{idx=0;render()};
  const exportBtn=button("导出检查结果",()=>save(new Blob([JSON.stringify({...data,total,truncated},null,2)],{type:"application/json"}),"dns-inspection.json"));
  body.replaceChildren(caption,el("strong",Object.entries(levels).map(([k,v])=>v+" "+(data.counts[k]||0)).join("　")),actions(searchBox("搜索检查项","",v=>{term=v.toLowerCase();idx=0;render()}),filter,exportBtn),list);
  render();
 }
 async function report(){
  const {body,d,signal}=dialog("导出运维报告","desk-guard");
  const hours=recordSelect("事件和采样时间范围","hours",[[1,"最近 1 小时"],[6,"最近 6 小时"],[24,"最近 24 小时"],[72,"最近 3 天"],[168,"最近 7 天"]],"24");
  body.append(hours,el("p","按可用历史汇总，节点使用代号。报告不包含密码、IP 地址、域名、审计原文或业务配置。","help"));
  for(const [k,v] of Object.entries({health:"控制器资源与存储",nodes:"节点、版本、接口及同步",events:"近期事件（最多 2000 条）",backup:"本控制器备份状态",checks:"所选管理对象配置检查摘要"})){
   const l=el("label",undefined,"desk-tick"),n=el("input");n.type="checkbox";n.value=k;n.checked=true;l.append(n,el("span",v));body.append(l)
  }
  const b=button("下载 ZIP",async()=>{
   b.disabled=true;
   try{const file=await call("report",{parts:[...body.querySelectorAll("input:checked")].map(x=>x.value),hours:Number($("select",hours).value)},signal,true);
    save(file,"hmengine-dns-report-"+Date.now()+".zip");d.close()}finally{b.disabled=false}
  },"primary");body.append(actions(b))
 }
 let syncSince=0,activeServer=0;
 const scopeNames={ha:"主备交接",raft:"Raft",record:"域名记录",common:"常用记录",block:"域名屏蔽",zone:"解析区域",routing:"上游与转发",view:"解析视图",policy:"访问策略",backup:"备份",node:"节点",audit:"审计",console:"控制器",session:"会话",alert:"告警"};
 const taskNames={join:"加入非投票成员",promote:"升为投票成员",transfer:"转移领导权",replace:"替换投票成员",remove:"移除成员",cancel:"取消",update:"更新",edit:"编辑",save:"保存",add:"添加",create:"创建",delete:"删除",clear:"清理缓存",control:"运行控制",refresh:"刷新",resume:"恢复",pause:"暂停",maintenance:"维护",restore:"恢复",verify:"校验",manual:"手动备份",auto:"定时备份",switch:"主备切换",apply:"提交",execute:"执行",export:"导出",download:"下载",settings:"修改计划",pre:"恢复前备份",import:"导入",batch:"批量变更",scan:"扫描",report:"导出报告",check:"配置检查",zip:"打包下载",enable:"启用",disable:"停用",note:"备注",protect:"保护",confirm:"核对",ack:"确认",mute:"静默",revoke:"注销"};
 function taskName(raw){
  if(raw.startsWith("storage.")&&typeof storageUI!=="undefined")return storageUI.names[raw]||"存储维护";
  const pair=raw.split(".");
  return (pair.length>1?(scopeNames[pair[0]]||pair[0])+" · ":"")+(taskNames[pair.at(-1)]||pair.at(-1));
 }
 function jobBadge(){
  const n=Math.max(activeServer,cache.filter(x=>["unknown","running","timeout","waiting"].includes(x.result)).length);
  $("#jobs").textContent="任务"+(n?" "+n:"");$("#jobs").hidden=!control();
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
   task={id:id||newID(),at:Date.now(),actor:user.name,target:activeGroup()?.label||"控制器",result:"running",action:data.action||data.op||data.mode||(action==="backups"?"backup.manual":file?"export":"update")};
   if(action==="storage"){
    task.target=new URLSearchParams(path.split("?")[1]).get("node");
    task.action="storage."+data.action;
   }
   cache.unshift(task);if(cache.length>60)cache.pop();jobBadge();
   if(write)desk.delta(1);
  }
  try{
   const out=await send(path,{...opt,headers,signal:abort.signal},file);
   if(owner===user&&out?.fingerprint&&id&&route.endsWith("/preview")){
    if(receipts.size>=128)receipts.delete(receipts.keys().next().value);
    receipts.set(stamp,out.fingerprint);
   }
   if(task) {
    if(out?.task_id&&out?.id)task.id=out.id;
    task.result=out?.result||(out?.invalid?"partial":"success");
    if(out?.job?.manual?.id&&route==="/api/backups/run")task.id=out.job.manual.id;
    if(route==="/api/console"&&data.op==="check")task.message="已检查 "+out.objects+" 个对象";
   }
   if(data.mode==="result"&&out?.committed){for(const v of cache)if(v.id===data.id)v.result="success";jobBadge()}
   if(out?.revision&&write&&managementPages.has(page))desk.clearChange();
   return out
  }catch(e){
   if(task){task.result=e.committed&&e.id===id?"partial":e.status<500?"failed":write?"unknown":abort.signal.aborted?"canceled":"failed";task.message=e.message}
   if(abort.signal.reason?.name==="TimeoutError")throw Error(write?"操作结果待核对，请先查看任务和操作审计":"读取超时，请稍后重试");
   throw e
  }finally{
   clearTimeout(timer);opt.signal?.removeEventListener("abort",cancel);
   if(task&&owner===user){task.duration=Date.now()-task.at;if(write)desk.delta(-1);jobBadge()}
  }
 }
 async function tasks(){
  const {body,signal,valid}=dialog("任务与回执");
  const list=el("div"),nav=el("div",undefined,"desk-actions");
  let term="",offset=0,all=[],category="";
  nav.append(searchBox("搜索操作、目标、用户或 ID","",v=>{term=v.toLowerCase();offset=0;draw()}));
  const filter=recordSelect("状态","status",[["","全部状态"],...Object.entries(statuses)],"");
  filter.onchange=()=>{offset=0;category=$("select",filter).value;draw()};nav.append(filter,button("刷新",loadTasks));
  body.append(nav,el("p","显示本页近期任务及本控制器保留的最近操作。结果不明确时请先核对回执。","help"),list);
  async function check(t){
   let ok;
   if(t.check==="node")ok=(await nodeOp("receipt",{id:t.id})).result;
   else if(t.check==="restore"){
    const g=managementGroups.find(v=>v.key===t.group);if(!g)throw Error("原管理对象不可用");
    ok=(await api("/api/backups/manage?"+new URLSearchParams({group:g.key,node:g.anchor}),{signal,method:"POST",body:JSON.stringify({op:"result",id:t.id})})).result;
   }else {
    const receipt=await call("receipt",{id:t.key},signal);
    ok=receipt.committed?(receipt.published===false?"partial":"success"):"unknown";
    if(ok==="partial")t.message="已提交，解析发布尚未核实";
   }
   t.result=ok;if(ok==="success"){t.check="";for(const x of cache)if(t.id===x.id)x.result=ok;jobBadge()}draw();notice(ok==="success"?"已确认执行成功":"核对结果 · "+(statuses[ok]||ok),ok==="success")
  }
  function draw(){
   const rows=all.filter(v=>(!category||category===v.result)&&(taskName(v.action)+" "+v.actor+" "+v.target+" "+v.id).toLowerCase().includes(term));
   list.replaceChildren();
   if(typeof nodeReport!=="undefined"&&nodeReport?.owner===user&&nodeReport.rows.length>1){
    const rows=nodeReport.rows,total=rows.length,succeeded=rows.filter(x=>x.result==="success").length,done=rows.filter(x=>x.result&&x.result!=="running").length;
    list.append(row("批量节点操作 · "+(nodeReport.running?"执行中":succeeded===total?"成功":succeeded?"部分成功":"需核对"),"已处理 "+done+" / "+total+" · 成功 "+succeeded,button("查看详情",()=>jump({page:"nodes"}))));
   }
   for(const g of synchronization.groups.filter(x=>x.state!=="synced"))list.append(row("数据同步",g.nodes.join("、"),button("核对进度",()=>sync())));
   if(!rows.length)list.append(el("p","没有符合条件的任务","help"));
   for(const t of rows.slice(offset,offset+20)){
    const r=row(taskName(t.action)+" · "+(t.target||"控制器"),[fmt(t.at),t.actor,t.result==="running"?"执行中":t.duration+" ms",t.message].filter(Boolean).join(" · "),
     nodeFlag(statuses[t.result]||t.result,t.result==="success"?"good":t.result==="failed"?"bad":"warn"),
     ...(t.check?[button("核对结果",()=>check(t))]:[]),button("审计",()=>{closeAll();auditPage.go(t.target==="controller"?"":nodes.backends.concat(nodes.gateways).find(n=>n.name===t.target)?.name||"",t.id)}));
    r.firstChild.append(el("small","ID "+t.id),copy(t.id));
    list.append(r)
   }
   if(offset>0)list.append(button("上一页",()=>{offset-=20;draw()}));
   if(offset+20<rows.length)list.append(button("下一页",()=>{offset+=20;draw()}));
  }
  async function loadTasks(){
   const data=await call("tasks",{},signal);
   if(!valid())return;
   const ids=new Set(data.items.map(v=>v.id));
   const confirmed=new Set(data.items.filter(t=>t.action==="task.confirm"&&t.result==="success").map(t=>JSON.stringify([t.group,t.actor,t.id])));
   for(const t of data.items)if(t.check==="business"&&confirmed.has(JSON.stringify([t.group,t.actor,t.id]))){t.result="success";t.check=""}
   all=[...cache.filter(t=>!ids.has(t.id)),...data.items];
   draw();
  }
  await loadTasks();
  if(valid()){desk.schedule("tasks",loadTasks,5000,true);signal.addEventListener("abort",()=>desk.stop("tasks"),{once:true})}
 }
 async function pulse(){
  if(!session||session!==user||polling)return;
  polling=true;const old=session;
  try{
   const res=await call("pulse");
   if(old!==session)return;
   alertRows=res.alerts;activeServer=res.running||0;jobBadge();
   const active=alertRows.filter(x=>!x.mark.action);
   const b=$("#attention");b.hidden=!alertRows.length;b.classList.toggle("desk-muted",!active.length);
   b.textContent=active.length?"异常 "+active.length:"已处理 "+alertRows.length;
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
    const kind=x.kind.startsWith("backup_")&&editable()?"backup":x.node==="控制器"?"overview":"nodes";
    btns.push(button("详情",()=>{const g=managementGroups.find(g=>x.node==="控制器 · "+g.key);jump({page:kind,scope:g?.key,id:kind==="nodes"&&nodes.backends.concat(nodes.gateways).some(n=>n.name===x.node)?x.node:""})}));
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
  const hook=(key,fn)=>{$(key).onclick=()=>Promise.resolve().then(fn).catch(e=>notice(e.message))};
  hook("#quick",search);hook("#console-tools",tools);hook("#identity",account);hook("#jobs",tasks);hook("#sync-status",sync);hook("#attention",alarms);
  $("#sync-status").onkeydown=e=>{if(["Enter"," "].includes(e.key))sync()};
  if(/Mac/.test(navigator.platform))$("#quick kbd").textContent="⌘ K";
  jobBadge();
 }
 document.addEventListener("keydown",e=>{if(session&&user===session&&(e.ctrlKey||e.metaKey)&&e.key.toLowerCase()==="k"){e.preventDefault();search()}});
 function clear(){session=undefined;cache=[];activeServer=0;lastRoster=null;desk.stop("local-status");receipts.clear();alertRows=[];known.clear();enter=origin=null;$("#attention").hidden=true;$("#desk-back").hidden=true;syncSince=0}
 return {controllerPanel,detail:(kind,id,signal)=>call("detail",{kind,id},signal),request,bind,pulse,clear,entered,addLinks,health,inspect,report,jump,dialog,syncing:on=>syncSince=on?(syncSince||Date.now()):0};
})();
