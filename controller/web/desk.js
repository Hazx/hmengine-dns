// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

"use strict";

// 每个资源只注册一次，登录页不请求业务代码。沿用服务端构建标识。
const desk=(()=>{
 const manifest=[...document.querySelectorAll("meta[data-asset]")],loaded=new Map();
 const core="engine communication storage nodes audit diagnostics common trend events overview routing records record-operations library-links node-commands node-tools node-cache ha";
 const business="recovery record-editor record-insights library library-impact library-tools zone-ptr";
 const rules="zones zone-dialogs views view-details policies policy-edit policy-tools policy-stats";
 const specific={
  overview:"audit-details",nodes:"audit-details zones",audit:"audit-details",
  backup:"audit-details backups backup-dialogs",diagnose:"diagnostic-report upstreams",
  blocks:"blocks block-tools "+business,
  records:business+" zones",common_records:business+" zones",
  routing:"recovery routing-config upstreams zones policies",zones:rules+" "+business,
  views:rules+" "+business,policies:rules+" "+business
 };
 const units=new Map(),listMemory=new Map();
 function load(id){
  const set=new Set((core+" "+(specific[id]||"")+" "+({common_records:"library",backup:"backups",diagnose:"diagnostics"}[id]||id)).split(" "));
  const all=manifest.filter(m=>set.has(m.dataset.asset.split(".")[0])||m.dataset.asset==="record-editor.css");
  return Promise.all(all.map(m=>{
   const file=m.dataset.asset;
   if(!loaded.has(file)){
    const p=new Promise((resolve,reject)=>{
     const css=file.endsWith(".css");
     const n=document.createElement(css?"link":"script");
     n.onload=resolve;
     n.onerror=()=>{n.remove();loaded.delete(file);reject(Error("栏目资源读取失败，请刷新重试 · "+file));};
     if(css){n.rel="stylesheet";n.href=m.dataset.src}else{n.async=false;n.src=m.dataset.src}
     document.head.append(n);
    });
    loaded.set(file,p);
   }
   return loaded.get(file);
  }));
 }
 let unlocked=false,sessionID="",lastKey="",formBase=[],editing=null,dirtyPlan=null,pending=0;
 let groupSaved=new Map(),scroll=new Map(),lastRoute="";
 const bc=typeof BroadcastChannel==="function"?new BroadcastChannel("hm-dns-account"):null;
 function signal(){bc?.postMessage("changed")}
 if(bc)bc.onmessage=()=>{if(user)validate().catch(()=>{})};
 async function validate(){
  if(!user)return;
  const owner=user;
  const info=await api("/api/me");
  if(user===owner&&!matches(info))showLogin("登录身份已改变，请重新登录");
 }
 function matches(info){return user&&user.name===info.name&&user.role===info.role&&user.diagnostic_session===info.diagnostic_session}
 function nameKey(k,group=managementKey||""){return "hm-ui.2."+JSON.stringify([user?.name||"",group,k])}
 const prefs={
  getItem(k){
   const key=nameKey(k);
   let v=localStorage.getItem(key);
   if(v==null&&user&&managementKey&&!localStorage.getItem(nameKey("reset"))&&!localStorage.getItem(nameKey("reset",null))&&/(?:\.columns|\.pageSize|\.sort|\.window)$/.test(k)){
    const old=localStorage.getItem(k);if(old!=null){localStorage.setItem(key,old);v=old}
   }
   return v;
  },
  setItem(k,v){localStorage.setItem(nameKey(k),v)},
  removeItem(k){localStorage.removeItem(nameKey(k))}
 };
 function clearPrefs(all=false){
  if(!confirmPrefs()||!user)return;
  try{
   const scope=managementKey||"";
   for(const k of Object.keys(localStorage)){
    if(!k.startsWith("hm-ui.2."))continue;
    let row;
    try{row=JSON.parse(k.slice(8))}catch{continue}
    if(!Array.isArray(row))continue;
    const [account,group]=row;
    if(account===user.name&&(all||group===scope))localStorage.removeItem(k);
   }
   // 标记已重置的范围，阻止旧版未分组的偏好再次迁入。
   localStorage.setItem(nameKey("reset",all?null:scope),"1");
   location.reload();
  }catch{notice("无法重置，请检查浏览器的本地存储权限")}
 }
 function confirmPrefs(){return !dirty()&&!pending}
 let formIdentity="",recovery;
 const tempKey="hmengine-dns.temp.form";
 function readDraft(){
  try{
   const v=JSON.parse(sessionStorage.getItem(tempKey));
   if(recovery?.account!==user.name)recovery=null;
   if(v&&v.account===user.name&&v.expires>Date.now())recovery=v;
   else sessionStorage.removeItem(tempKey);
  }catch{}
 }
 function forget(){
  recovery=null;
  try{sessionStorage.removeItem(tempKey)}catch{}
  $("#desk-draft")?.remove();
 }
 function rememberDraft(v){
  if(!v?.values?.length)throw Error("当前表单仅支持复制后重新填写");
  const {values,key,account,title,page,revision,identity}=v;
  if(/password|secret|凭据|密钥|口令|密码|token|private.key|:\/\/[^/]*@/i.test(identity))throw Error("仅允许普通字段");
  sessionStorage.setItem(tempKey,JSON.stringify({values,key,account,title,page,revision,identity,expires:Date.now()+1800000}));
 }
 function offer(){
  if(!recovery||!user||recovery.key!==managementKey||recovery.account!==user.name||page!==recovery.page)return;
  if(recovery.expires<Date.now()){forget();return}
  const box=$("#editor"),editing=box.open;
  const host=editing?$("#edit-fields"):$("#content");
  $("#desk-draft")?.remove();
  const note=el("div",undefined,"desk-restore");note.id="desk-draft";
  const data=recovery;
  note.append(el("span","已保留「"+data.title+"」的普通字段，请核对后恢复。"));
  if(editing&&formIdentity===data.identity&&$("#edit-title").textContent===data.title||!editing&&page==="backup"&&dirtyPlan?.root.isConnected){
   const now=page==="backup"?dirtyPlan.version():state?.revision;
   if(now!==data.revision)note.append(el("small","业务版本已变化，仅允许手动核对。"));
   else note.append(button("恢复填写",()=>{
    if(dirty())return notice("当前已有修改，请先核对草稿");
    if(page==="backup")dirtyPlan.fill(data.values);
    else{
     const all=inputs();
     const ok=data.values.every(v=>all[v.i]?.name===v.name&&all[v.i].type===v.type&&all[v.i].dataset.draftIdentity===v.binding&&!all[v.i].readOnly&&!all[v.i].disabled);
     if(!ok)throw Error("表单字段已变化，请手动核对");
     for(const f of data.values){
      const x=all[f.i];if(["radio","checkbox"].includes(x.type))x.checked=f.value;else x.value=f.value;
      x.dispatchEvent(new Event("input",{bubbles:true}));x.dispatchEvent(new Event("change",{bubbles:true}));
     }
    }
    forget();notice("草稿已恢复，请核对并重新提交",true);
   }));
  }
  note.append(button("查看",()=>workspace.dialog("暂存草稿").body.append(el("pre",data.values.map(v=>v.text+" · "+v.value).join("\n")))),button("丢弃",forget,"plain"));
  host.prepend(note);
 }
 function inputs(){return [...document.querySelectorAll("#editor input,#editor textarea,#editor select")].filter(x=>!["password","file","hidden","submit","button"].includes(x.type))}
 function backupFields(){
  return [...dirtyPlan.root.elements].filter(x=>x.name&&x.type!=="submit").map(x=>({name:x.name,text:x.name,type:x.type,value:x.type==="checkbox"?x.checked:x.value})).concat({text:"星期",name:"weekdays",value:dirtyPlan.read().weekdays});
 }
 function fields(){
  return inputs().map((x,i)=>({
   i,binding:x.dataset.draftIdentity,name:x.name||"",type:x.type,text:x.labels?.[0]?.firstChild?.textContent.trim()||x.name||"字段 "+(i+1),
   value:["checkbox","radio"].includes(x.type)?x.checked:x.value
  }));
 }
 const editKey=()=>[user?.name,managementKey,page,$("#edit-title").textContent].join("|");
 function begin(id){formIdentity=id||"";formBase=fields();editing=editKey();queueMicrotask(offer)}
 function changed(){
  if(!editing||!$("#editor").open)return [];
  return fields().filter((v,i)=>v.value!==formBase[i]?.value||v.binding!==formBase[i]?.binding);
 }
 function dirty(){
  const editor=$("#editor");
  const edited=editing&&editor.open&&(editor.classList.contains("ui-drawer")?ui.drawerDirty(editor):changed().length);
  return !!edited||!!dirtyPlan?.root.isConnected&&dirtyPlan.changed();
 }
 function draft(){
  if(!dirty())return;
  const edits=changed();
  const plan=!!dirtyPlan?.root.isConnected&&dirtyPlan.changed();
  const ordinary=edits.filter(x=>x.binding===formBase[x.i]?.binding&&x.name&&/^(?:name|owner|project|remark|ttl|view|expires|expires_at|status|cidr|priority|network|category|source|source_id|suffix|group|every|value)$/.test(x.name)&&!/(?:password|secret|凭据|密钥|口令|密码|token|private.key|:\/\/[^/]*@)/i.test(x.value)&&(x.name!=="value"||["A","AAAA"].includes($("#editor [name=type]")?.value)));
  return {account:user?.name,key:managementKey,title:plan?"定时备份":$("#edit-title").textContent,page,revision:plan?dirtyPlan.version():state?.revision,values:plan?backupFields():ordinary,identity:formIdentity,
    text:edits.map(x=>x.text+" · "+x.value+(x.binding!==formBase[x.i]?.binding?(x.binding?"（常用记录关联已更改，请重新选择）":"（已解除关联，请重新核对）"):"")).join("\n")+(dirtyPlan?.root.isConnected&&dirtyPlan.changed()?dirtyPlan.text():"")};
 }
 function guard(fn){
  if(pending){notice("正在提交，请稍候。结果可在操作进度中核对。");return false}
  if(!dirty()){fn();return true}
  if($("#desk-guard"))return false;
  const dlg=el("dialog",undefined,"desk-dialog desk-guard");dlg.id="desk-guard";dlg.setAttribute("aria-label","存在未保存的修改");
  const controls=el("div",undefined,"dialog-actions");
  controls.append(button("继续编辑",()=>dlg.close()),button("放弃修改",()=>{editing=dirtyPlan=null;dlg.close();if($("#editor").open)$("#editor").close();fn()},"danger"));
  dlg.append(el("h2","存在未保存的修改"),el("p","离开后将丢失当前修改。请确认是否放弃。","help"),controls);
  document.body.append(dlg);dlg.addEventListener("close",()=>motion.afterExit(dlg,()=>dlg.remove()),{once:true});motion.open(dlg);return false;
 }
 function scopedList(key,create){
  const k=JSON.stringify([managementKey,key]);
  if(!listMemory.has(k))listMemory.set(k,create());
  const item=listMemory.get(k);
  if(item.selected)item.selected.clear();
  return item;
 }
 function lists(){return [recordList,commonList,blockList]}
 function saveFilters(){
  if(!lastKey)return;
  groupSaved.set(lastKey,lists().map(v=>({filters:structuredClone(v.filters||{}),search:v.search,page:v.page})));
 }
 function restoreFilters(){
  for(const [i,v] of lists().entries()){
   Object.assign(v,groupSaved.get(managementKey)?.[i]||{filters:{},search:"",page:1});
   v.selected.clear();v.revision=undefined;
   v.size=readRecordPageSize(v.prefix);v.visible=readRecordColumns(v.prefix,v.columns);v.sort=readRecordSort(v.prefix,v.columns);
  }
  lastKey=managementKey;
 }
 function select(group){
  if(!group||group.key===managementKey)return;
  saveFilters();
  for(const list of listMemory.values())list.selected?.clear();
  ++refreshSerial;pageController?.abort();refreshPending=false;
  resetRecordView();state=null;
  managementKey=group.key;current=group.anchor;managementReadOnly=group.read_only;managementReason=group.reason;
  restoreFilters();
  routingFocus=undefined;
  if(typeof routingView!=="undefined"){
   try{const saved=prefs.getItem("dns.routing.view");routingView=Object.hasOwn(routingPages,saved)?saved:"status"}catch{}
  }
  $("#backend").value=group.key;
  updateManagementHeader();clearChange();
 }
 function allowed(id){return pages.some(x=>x[0]===id)&&(id!=="backup"||editable())}
 function hash(){const id=location.hash.slice(2);return allowed(id)?id:"overview"}
 function remember(){
  if(!user||!lastRoute)return;
  const box=$(".table-wrap",$("#content"));
  scroll.set(JSON.stringify([lastKey,lastRoute]),[window.scrollY,box?.scrollLeft||0]);
 }
 function route(id,push=true){
  if(!allowed(id))id="overview";
  if(push&&lastRoute!==id){remember();window.scrollTo(0,0)}
  lastRoute=page=id;
  if(location.hash!=="#/"+id)history[push?"pushState":"replaceState"](null,"","#/"+id);
  clearChange();
 }
 function restored(id){
  const stored=scroll.get(JSON.stringify([managementKey,id]));
  offer();if(!stored)return;
  requestAnimationFrame(()=>{if(page!==id)return;window.scrollTo(0,stored[0]);const box=$(".table-wrap",$("#content"));if(box)box.scrollLeft=stored[1]});
 }
 let highlighted="",refreshDue;
 function clearChange(animate=false){
  highlighted="";clearTimeout(refreshDue);
  const host=$("#desk-info");
  if(animate)interactions.show(host,false,true);
  else interactions.clear(host);
 }
 function busyReading(){
  if(pending||dirty()||document.hidden||$("dialog[open]")||activeColumns||document.activeElement?.matches("input,select,textarea")||$(".record-selection:checked"))return true;
  if(lists().some(v=>v.key===page&&v.selected.size))return true;
  for(const [id,v] of listMemory){
   if(!v.selected?.size||JSON.parse(id)[0]!==managementKey)continue;
   if(v.key===page||page==="routing"&&v.key==="forwards"||page==="policies"&&v.key.startsWith("policy-"))return true;
  }
  return false;
 }
 function revisions(data){
  if(!user||!managementPages.has(page)||page==="backup"||!state?.revision)return;
  const g=managementGroups.find(x=>x.key===managementKey);
  const rev=data.nodes.find(x=>x.name===g?.read_node&&!x.error)?.status?.revision;
  if(!rev||rev<=state.revision)return clearChange(true);
  const key=[page,managementKey,rev].join();
  const unsafe=busyReading;
  if(unsafe()){
   highlighted="";
   const host=$("#desk-info");
   if(host.dataset.change===key&&host.firstChild)return interactions.show(host,true);
   host.dataset.change=key;
   host.replaceChildren(el("span","业务版本已由 "+state.revision+" 更新至 "+rev+"，已保留当前内容，请重新核对后再提交。"),button("重新读取",()=>guard(()=>{if($("dialog[open]"))throw Error("请先关闭当前窗口");refresh()})));
   interactions.show(host,true);
   const modal=$("#editor[open]");
   if(modal&&!$(".desk-stale",modal))$("#edit-fields",modal).prepend(el("div","业务数据已变化，保存前将核对服务器最新内容。","desk-stale zone-warning"));
   return;
  }
  if(key===highlighted||refreshPending)return;
  highlighted=key;
  refreshDue=setTimeout(()=>{if(!unsafe()&&!ui.reading($("#content"))&&highlighted===key)refresh({background:true}).catch(e=>notice(e.message)).finally(()=>{if(highlighted===key)highlighted=""});else highlighted=""},200);
 }
 function schedule(name,run,ms,hide=false,first=ms){
  stop(name);let live=true,timer;
  const tick=async()=>{if(!live)return;
   try{if(!hide||!document.hidden)await run()}catch(e){if(live&&e.name!=="AbortError")notice(e.message)}
   finally{if(live)timer=setTimeout(tick,ms)}
  };
  timer=setTimeout(tick,first);
  units.set(name,()=>{live=false;clearTimeout(timer)});
 }
 function stop(name){units.get(name)?.();units.delete(name)}
 function start(){
  sessionID=user.diagnostic_session;unlocked=true;readDraft();
  restoreFilters();
  try{overviewWindow=Number(prefs.getItem(overviewStorage))||3600000;routingView=prefs.getItem("dns.routing.view")||"status"}catch{}
  route(hash(),false);
  schedule("panel",async()=>{if(["nodes","overview"].includes(page))await refresh({background:true})},10000,true);
  schedule("alerts",workspace.pulse,10000,true,250);
  const saved=sessionID;
  const prefetch=()=>{if(unlocked&&sessionID===saved&&!document.hidden&&!navigator.connection?.saveData)load("records").catch(()=>{})};
  if("requestIdleCallback" in window)setTimeout(()=>requestIdleCallback(prefetch),4500);
 }
 function logout(){
  if(dirty())recovery=draft();if(recovery)recovery.expires=Date.now()+1800000;
  unlocked=false;sessionID="";stop("panel");stop("alerts");lastKey=lastRoute="";
  groupSaved.clear();scroll.clear();listMemory.clear();editing=dirtyPlan=null;pending=0;
  clearChange();workspace.clear();
 }
 window.addEventListener("hashchange",()=>{
  if(!unlocked||hash()===page)return;
  const id=hash();
  if(!guard(()=>{for(const d of document.querySelectorAll("dialog[open]"))d.close();navigate(id)}))history.replaceState(null,"","#/"+page);
 });
 window.addEventListener("beforeunload",e=>{if(unlocked&&(pending||dirty())){e.preventDefault();e.returnValue=""}});
 document.addEventListener("visibilitychange",()=>{if(unlocked&&!document.hidden){validate().catch(()=>{});updateSynchronization();workspace.pulse().catch(()=>{})}});
 return {load,scopedList,busyReading,guard,offer,rememberDraft,forget,dirty,draft,begin,select,signal,prefs,clearPrefs,restored,route,start,logout,revisions,clearChange,matches,schedule,stop,
  plan:v=>{dirtyPlan=v;queueMicrotask(offer)},pending:()=>pending,delta:n=>pending=Math.max(0,pending+n),saved:()=>{editing=dirtyPlan=null}};
})();
