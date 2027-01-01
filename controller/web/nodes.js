// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

"use strict";

function nodeTime(value, short = false) {
  if (!value) return "—";
  const date = new Date(typeof value === "number" ? value * 1000 : value);
  if (!Number.isFinite(date.getTime()) || date.getTime() <= 0) return "—";
  return short && beijingDate.format(date) === beijingDate.format(new Date())
    ? beijingClock.format(date)
    : beijingTime(date);
}

function nodeCapacity(bytes) {
  if (!Number.isFinite(bytes)) return "—";
  const gb = bytes >= 1024 ** 3;
  return (bytes / 1024 ** (gb ? 3 : 2)).toLocaleString(undefined, {maximumFractionDigits: 3}) + (gb ? " GB" : " MB");
}

function nodeSync(status, group) {
  const ha = status?.ha;
  if (!status || status.mode === "standalone") return ["—", ""];
  const labels = {offline: "节点失联", conflict: "数据不一致", error: "同步异常",
    checking: "正在核对", switching: "正在切换", syncing: "同步中", unknown: "未知"};
  const codes = [ha?.sync, group?.state];
  if (ha?.connected === false) codes.push("offline");
  const error = ["conflict", "offline", "error"].find(code => codes.includes(code));
  if (error) return [labels[error], "bad"];
  if (ha?.pending > 0) return [`待同步 ${ha.pending} 条`, "warn"];
  const pending = ["switching", "checking", "syncing", "unknown"].find(code => codes.includes(code));
  if (pending) return [labels[pending], "warn"];
  return codes.includes("synced") ? ["已同步", "good"] : ["未知", "neutral"];
}

function usagePercent(ratio) {
  return ratio === null ? "—" : ratio.toLocaleString(undefined, {style: "percent", maximumFractionDigits: 3});
}

async function copyNodeField(value) {
  const text = value.textContent;
  try {
    await navigator.clipboard.writeText(text);
  } catch {
    const selection = window.getSelection();
    selection.selectAllChildren(value);
    if (!document.execCommand("copy")) {
      notice("已选中完整内容，请手动复制");
      return;
    }
    selection.removeAllRanges();
  }
  notice("已复制到剪贴板", true);
}

const backendColumns=[["name","节点"],["version","版本"],["mode","运行模式"],["role","角色"],["state","状态"],["revision","数据版本"],["sync","同步状态"],["last","最后同步"],["actions","操作"]];
const gatewayColumns=[["name","节点"],["version","版本"],["state","状态"],["links","后端连接"],["rules","规则同步"],["memory","缓存用量"],["entries","缓存条数"],["evictions","淘汰次数"],["actions","操作"]];
let nodeLists={},nodeAccount,nodeFaults=false,nodeGrids=[],nodeReport;
const nodeActionNames={...storageUI.names,diagnose:"解析诊断",refresh:"重载解析",pause:"暂停解析",resume:"恢复解析",maintenance:"维护模式",clear:"清理缓存",switch:"主备切换","ha.cancel":"取消交接","ha.resume":"续接交接","raft.join":"加入非投票成员","raft.promote":"提升投票资格","raft.transfer":"转移领导权","raft.remove":"移除成员","raft.replace":"替换投票成员"};
const nodeResults={cancelled:"已取消",partial:"部分完成",running:"执行中",success:"成功",failed:"失败",skipped:"未执行",timeout:"超时",unknown:"结果不确定",pending:"等待执行"};
const nodeOp=(op,data={},signal)=>api("/api/node-ops",{method:"POST",signal,body:JSON.stringify({op,...data})});
const nodeFlag=(text,color)=>el("span",text,"badge node-"+color);
const nodeLink=(text,fn)=>button(text,fn,"plain node-link");
function nodeInfo(name,backend){
  const sample=summary.latest?.[name],fresh=backend&&synchronization.nodes.find(x=>x.name===name);
  const live=summary.live&&Object.hasOwn(summary.live,name);
  const useLive=live&&(!fresh||Date.parse(summary.live_at)>Date.parse(synchronization.time));
  const status=useLive?summary.live[name]:fresh?fresh.status:sample?.status;
  const checked=useLive?summary.live_at:fresh?synchronization.time:sample?.time;
  const error=useLive&&!status?"实时状态读取失败":!useLive&&fresh?.error||sample?.error;
  const interval=fresh&&!useLive?synchronization.interval_ms:summary.interval_ms;
  const expired=!!checked&&Date.now()-Date.parse(checked)>Math.max(6000,3*(interval||10000));
  const oldMetrics=sample?.time&&Date.now()-Date.parse(sample.time)>Math.max(6000,3*(summary.interval_ms||10000));
  const ha=status?.ha,primary=status?.master,peers=status?.backends||[];
  const group=backend&&synchronization.groups.find(x=>x.nodes.includes(name));
  const managed=backend&&managementGroups.find(x=>x.members.includes(name));
  const sync=nodeSync(status,group);
  const healthy=peers.filter(p=>p.healthy).length;
  const ready=peers.every(p=>typeof p.ready==="boolean")?peers.filter(p=>p.ready).length:null;
  const reasons=[],issues=[];
  const issue=(label,color,why="")=>{issues.push([label,color]);reasons.push(why?label+" · "+why:label);};
  let role=["—",""];
  if(status?.mode==="standalone")role=["独立","neutral"];
  else if(status?.mode==="raft"&&status.raft_info){
    const r=status.raft_info;
    const self=r.members?.find(x=>x.id===name);
    role=r.state==="Candidate"?["候选","warn"]:r.state==="Leader"?["主节点","primary"]:self?.voter===false?["非投票成员","neutral"]:!self?["未加入","neutral"]:["跟随节点","neutral"];
  }
  else if(primary){
    if(ha&&ha.primary!==primary)role=["临时接管","warn"];
    else role=primary===name?["主节点","primary"]:[ha?"备节点":"跟随节点","neutral"];
  }
  const standby=ha&&ha.primary!==name&&ha.connected&&ha.reason==="备节点只读";
  const reason=status?.write_reason||ha?.reason||(status?.mode==="raft"&&!primary?"未选出主节点":"");
  const ruleError=peers.find(x=>x.policy_error||x.block_error);
  const pending=peers.some(x=>x.block_pending||x.policy_pending);
  const rules=ruleError?["同步异常","bad"]:pending?["同步中","warn"]:!peers.length||peers.some(x=>!x.healthy||!x.policy_applied||!x.block_applied)?["待核对","neutral"]:["已同步","good"];
  if(!status)issue(error?"离线":"暂无数据",error?"bad":"neutral",error);
  if(status?.retired)issue("已退役","warn","该节点已从集群移除");
  const storageIssues=Array.isArray(status?.storage?.alerts)?status.storage.alerts:[];
  if(storageIssues.length||status?.storage_healthy===false){
    const severe=status?.storage_healthy===false||storageIssues.some(a=>a.severity==="critical");
    issue(severe?"存储异常":"存储提醒",severe?"bad":"warn",storageIssues.map(a=>a.message).filter(Boolean).join("、"));
  }
  if(ha?.sync==="conflict"||sync[0]==="数据不一致")issue("数据冲突","bad",reason);
  if(expired)issue("数据已过期","bad",nodeTime(checked));
  if(!expired&&oldMetrics)issue("指标过期","warn",nodeTime(sample.time));
  if(status&&error)issue("采集异常","warn",error);
  if(status?.maintenance_error)issue("维护异常","bad",status.maintenance_error);
  if(status?.retired)role=["已退役","neutral"];
  else if(status?.raft_info?.recovering)issue("正在恢复","warn",status.dns_reason);
  if(status?.dns_ready===false&&!status?.paused&&!status?.raft_info?.recovering)issue("解析未就绪","warn",status.dns_reason);
  if(status?.service_health?.stale)issue("探测结果过期","warn",status.service_health.error);
  if(status?.ha?.protected)issue("积压保护","bad",reason);
  if(status?.ha?.replication_error)issue("复制异常","bad",status.ha.replication_error);
  if(status?.raft_info?.state==="Leader"&&status.writable===false)issue("异常只读","warn",reason);
  if(status?.load_error)issue("重载失败","warn",status.load_error);
  if(status?.audit_error)issue("审计异常","warn",status.audit_error);
  if(status?.maintenance)issue("维护中","neutral",status.maintenance.reason);
  else if(status?.paused)issue("已暂停","neutral");
  if(ha?.sync==="switching")issue("正在交接","primary",ha.phase);
  else if((ha?.read_only&&!standby)||(status?.mode==="raft"&&!primary))issue("异常只读","warn",reason);
  if(backend&&sync[1]==="bad"&&sync[0]!=="数据不一致")issue(sync[0],"bad");
  if(backend&&sync[1]==="warn"&&ha?.sync!=="switching")issue(sync[0],"primary");
  if(!backend&&status&&!peers.length)issue("后端状态未知","warn");
  if(!backend&&peers.length){
    if(!healthy)issue("故障缓存模式","bad","全部后端心跳不健康");
    else if(ready===0)issue("无可用转发后端","bad");
    if(healthy&&healthy<peers.length){
      const maintenance=peers.filter(x=>!x.healthy).every(x=>x.reason==="计划维护");
      issue(maintenance?"部分后端维护":"部分后端失联",maintenance?"neutral":"warn");
    }
    if(peers.some(p=>p.identity_error))issue("节点身份不符","bad",peers.find(p=>p.identity_error)?.identity_error);
    if(ruleError)issue("规则同步异常","bad",ruleError.policy_error||ruleError.block_error);
    else if(pending)issue("规则同步中","primary");
  }
  const state=issues.sort((a,b)=>["bad","warn","neutral","primary"].indexOf(a[1])-["bad","warn","neutral","primary"].indexOf(b[1]))[0]||["正常","good"];
  const dns=String(status?.dns_version??"").split(":")[0];
  const used=status?.cache_used_bytes,budget=status?.cache_budget_bytes;
  const ratio=Number.isFinite(used)&&budget>0?used/budget:null;
  const cluster=backend?managed?.label||status?.cluster_id:([...new Set(peers.map(p=>p.cluster_id).filter(Boolean))].sort().join(" / "));
  return {name,backend,status,error,checked,expired,role,state,reason,reasons,peers,healthy,ready,ratio,sync,rules,cluster:cluster||"未确认",sample,
    mode:{standalone:"单节点",pair:"主备",raft:"Raft"}[status?.mode]||"—",version:status?.version||"—",
    revision:status?"业务 "+(status.revision??"—")+" · 解析 "+(/^\d+$/.test(dns)?dns:"—"):"—",
    last:ha?.last_sync,links:peers.length?healthy+"/"+peers.length:"—",
    memory:ratio===null?"—":nodeCapacity(used)+" / "+nodeCapacity(budget),
    entries:status?.cache_entries?.toLocaleString()??"—",evictions:status?.cache_evictions?.toLocaleString()??"—",
    unsafe:!status||status.retired||expired||!!fresh?.error&&!useLive||!!status.maintenance_error};
}
function nodeActions(name,backend){
  const actions=el("div",undefined,"node-buttons");
  function add(label,fn,key,help){
    const b=button(label,fn);b.dataset.op=key;b.title=help||label;actions.append(b);return b;
  }
  if(backend){
    if(editable())add("设为主节点",()=>previewHASwitch(name),"switch","核对双方数据并预览主备切换");
    if(control()){
      add("重载解析",()=>nodeCommands.preview("refresh",[name]),"refresh","从该节点 SQLite 重新加载解析数据，保留网关缓存");
      const b=add("暂停解析",()=>nodeCommands.preview(b.dataset.action,[name]),"toggle");
    }
  }else{
    add("查看缓存",()=>nodeCache.open(name),"cache");
    if(control())add("清理缓存",()=>nodeCache.clear([name]),"clear");
  }
  add("详情",()=>openNodeDetails(name,backend),"detail");
  return actions;
}
function updateNodeRow(row,info){
  const {status,backend}=info;
  function set(k,v,tone,title=""){
    const cell=$(".node-"+k,row);let span=cell.firstElementChild;
    if(!span){span=el("span");cell.append(span);}
    if(span.textContent!==v)span.textContent=v;
    span.className=tone?"badge node-"+tone:"";cell.title=title;
  }
  set("version",info.version);set("state",...info.state,info.reasons.join("\n"));
  const stateCell=$(".node-state",row);
  let reason=$("small",stateCell);
  const why=info.state[0]==="异常只读"?info.reason.split("，")[0]:info.reasons.length>1?"另有 "+(info.reasons.length-1)+" 项":"";
  if(why){if(!reason){reason=el("small");stateCell.append(reason);}reason.textContent=why;}else reason?.remove();
  if(backend){
    set("role",...info.role);set("mode",info.mode);set("revision",info.revision);set("sync",...info.sync);
    set("last",nodeTime(info.last,true),"",nodeTime(info.last));
  }else{
    set("links",info.links,info.healthy===info.peers.length?"good":info.healthy?"warn":"bad","通过心跳检测的后端数");
    const cell=$(".node-links",row);let note=$("small",cell);
    if(info.ready!=null&&info.peers.length){if(!note){note=el("small");cell.append(note);}note.textContent="就绪 "+info.ready+"/"+info.peers.length;}
    else note?.remove();
    set("rules",...info.rules);set("entries",info.entries);set("evictions",info.evictions);set("memory",info.memory);
    const host=$(".node-memory",row);let bar=$("progress",host);
    if(info.ratio!==null){if(!bar){bar=el("progress");host.append(bar);}bar.value=Math.min(1,info.ratio);bar.title=usagePercent(info.ratio);bar.setAttribute("aria-label","缓存使用率");}else bar?.remove();
  }
  for(const b of row.querySelectorAll("[data-op]")){
    const key=b.dataset.op;
    if(key==="switch"){
      const pair=status?.mode==="pair",raft=status?.mode==="raft";
      const g=managementGroups.find(x=>x.members.includes(info.name));
      const voter=status?.raft_info?.members?.find(x=>x.id===info.name)?.voter;
      b.hidden=!(pair&&(status.ha?.primary!==info.name||info.sync[0]==="数据不一致")||raft&&voter&&g?.master!==info.name);
      b.disabled=info.unsafe||!status?.ha_schema||!g||(pair?(!status.ha?.connected||status.ha?.sync==="switching"):g.read_only||!g.master||status.raft_info?.recovering);
      b.textContent=raft?"转移领导权":"设为主节点";
      b.title=b.disabled?"请先核对连接、协议及交接状态":pair?"预览主备交接与数据差异":"预览 Raft 领导权转移";
    }else if(key==="toggle"){
      b.dataset.action=status?.paused?"resume":"pause";b.textContent=status?.paused?"恢复解析":"暂停解析";
      b.title=status?.paused?"恢复 DNS 解析":"暂停 DNS 解析，保留管理接口和集群同步";
      b.disabled=info.unsafe&&!status?.paused;
    }else if(["refresh","clear"].includes(key))b.disabled=info.unsafe;
    if(nodeReport?.running&&key!=="detail"&&key!=="cache")b.disabled=true;
  }
}
function nodePage(){
  if(nodeAccount!==user){nodeLists={};nodeAccount=user;nodeFaults=false;nodeReport=null;}
  const header=el("div",undefined,"nm-summary"),bar=el("div",undefined,"nm-totals");
  const filters=button("仅看异常",()=>{nodeFaults=!nodeFaults;filters.setAttribute("aria-pressed",String(nodeFaults));for(const x of nodeGrids)x.reset();});
  filters.setAttribute("aria-pressed",String(nodeFaults));
  header.append(bar,filters,nodeLink("同步状态",workspace.sync),nodeLink("版本核对",nodeTools.versions),nodeLink("节点操作历史",()=>nodeCommands.history()));
  const report=el("div");report.id="node-results";report.hidden=true;
  $("#content").append(header,report);nodeCommands.results();haUI.setup();
  nodeGrids=[nodeSection(true),nodeSection(false)];workspace.controllerPanel();communicationUI.tabs();
  updateNodeStatuses();
}
function nodeSection(backend){
  const key=backend?"backend":"gateway",members=backend?nodes.backends:nodes.gateways,columns=backend?backendColumns:gatewayColumns;
  const title=backend?"后端节点":"网关节点";
  const box=panel(title),actions=$(".actions",box),area=el("div",undefined,"node-table"),bulk=el("div");
  box.classList.add("node-panel");
  const sortable=columns.slice(0,-1).map(([key,label])=>({key,label,initial:true}));
  if(!nodeLists[key]){
    const l=nodeLists[key]=createList("node-"+key,sortable);
    if(l.sort.key==="created_at")l.sort={key:"name",direction:"asc"};
  }
  const list=nodeLists[key],search=searchBox("搜索节点、版本或管理对象",list.search,v=>{list.search=v;reset();});
  const pager=recordPager(draw,list);pager.element.setAttribute("aria-label",title+"分页");
  let current=[],matched=[],stamp="",conditionStamp="";
  const chips=el("div"),filterLabels={cluster:"管理对象",version:"程序版本",state:"运行状态",role:"角色"};
  const filter=button("筛选",()=>{
    const d=recordModal("筛选"+title),grid=el("div",undefined,"form-grid");
    ui.filterSummary(d,filter);
    for(const [k,label] of [["cluster","管理对象"],["version","程序版本"],["state","运行状态"],...(backend?[["role","角色"]]:[])]){
      const opts=[...new Set(members.map(x=>value(nodeInfo(x.name,backend),k)))];
      grid.append(recordSelect(label,k,[["","全部"],...opts.map(t=>[t,t])],list.filters?.[k]||""));
    }
    const footer=el("div",undefined,"dialog-actions");
    footer.append(button("重置",()=>{list.filters={};d.close();reset();}),button("应用筛选",()=>{list.filters=Object.fromEntries([...grid.querySelectorAll("select")].map(x=>[x.name,x.value]));d.close();reset();},"primary"));d.append(grid,footer);
  });
  actions.append(search,filter);
  const batch=button("批量操作",()=>nodeCommands.batch([...list.selected],backend));
  batch.dataset.batch=key;
  box.append(chips,area,pager.element);
  $("#content").append(ui.batchRegion(box,bulk));
  const clearAll=()=>{
    list.search="";list.filters={};$("input",search).value="";$("input",search).dispatchEvent(new Event("input"));
    if(nodeFaults)$(".nm-summary>button").click();else reset();
  };
  function reviewSelection(){
    const d=recordModal("已选"+title),items=[...list.selected];
    const outside=new Set(items.filter(name=>!matched.some(x=>x.name===name)));
    d.append(table(["节点","选择范围","操作"],items.map(name=>[name,outside.has(name)?"筛选范围外":current.some(x=>x.name===name)?"本页":"其他页",button("移除",()=>{
      list.selected.delete(name);selection();d.close();if(list.selected.size)reviewSelection();
    })])));
  }
  function value(v,k){return Array.isArray(v[k])?v[k][0]:v[k]??"";}
  function order(v,k){return ({memory:v.ratio,entries:v.status?.cache_entries,evictions:v.status?.cache_evictions,revision:v.status?.revision,links:v.healthy})[k]??value(v,k);}
  function reset(){list.page=1;draw();}
  function sort(k){
    list.sort={key:k,direction:list.sort.key===k&&list.sort.direction==="asc"?"desc":"asc"};
    try{desk.prefs.setItem(list.prefix+"sort",JSON.stringify(list.sort));}catch{}
    reset();
  }
  function selection(){
    const selected=current.filter(r=>list.selected.has(r.name)).length;
    for(const x of area.querySelectorAll("input[data-name]"))x.checked=list.selected.has(x.dataset.name);
    const all=$("thead input",area);
    if(all){all.checked=selected>0&&selected===current.length;all.indeterminate=selected>0&&selected<current.length;all.disabled=!current.length;}
    if(!list.selected.size)interactions.bar(bulk);
    else{
      const extra=[...list.selected].filter(name=>!matched.some(x=>x.name===name));
      batch.disabled=!!nodeReport?.running;
      interactions.bar(bulk,ui.batch({count:list.selected.size,unit:"个节点",noun:"节点",offPage:list.selected.size-selected,outside:extra.length,actions:[batch],
        view:reviewSelection,removeOutside:()=>{extra.forEach(x=>list.selected.delete(x));selection()},clear:()=>{list.selected.clear();selection()}}));
    }
  }
  function draw(){
    const needle=list.search.trim().toLowerCase(),{key:k,direction}=list.sort;
    const all=members.map(x=>nodeInfo(x.name,backend));
    const groups=new Set(all.map(v=>v.cluster));
    matched=all.filter(v=>(!nodeFaults||v.state[1]!=="good"||v.sync[1]==="bad"||!v.backend&&v.rules[1]!=="good")&&
      (!needle||[v.name,v.version,v.cluster].some(x=>x.toLowerCase().includes(needle)))&&Object.entries(list.filters||{}).every(([key,text])=>!text||value(v,key)===text));
    const compare=(a,b)=>typeof a==="number"&&typeof b==="number"?a-b:String(a).localeCompare(String(b),"zh-CN",{numeric:true});
    matched.sort((a,b)=>compare(a.cluster,b.cluster)||(direction==="asc"?1:-1)*compare(order(a,k),order(b,k))||compare(a.name,b.name));
    const pages=Math.max(1,Math.ceil(matched.length/list.size));
    list.page=Math.min(pages,list.page);current=matched.slice((list.page-1)*list.size,list.page*list.size);
    const conditions=JSON.stringify([list.search,list.filters]);
    if(conditionStamp!==conditions){
      conditionStamp=conditions;
      const items=Object.entries(list.filters||{}).filter(([,v])=>v).map(([key,text])=>({label:filterLabels[key]+" · "+text,remove:()=>{delete list.filters[key];reset()}}));
      interactions.bar(chips,ui.chips(filter,items,clearAll));
    }
    pager.element.hidden=members.length<=25;pager.update(pages);
    const next=JSON.stringify([groups.size,list.sort,current.map(x=>[x.cluster,x.name])]);
    if(next!==stamp){
      stamp=next;
      const select=el("input",undefined,"record-selection");select.type="checkbox";select.setAttribute("aria-label","全选本页"+title);
      select.onchange=()=>{for(const x of current)select.checked?list.selected.add(x.name):list.selected.delete(x.name);selection();};
      const heads=sortable.map(x=>recordSortHeader(x,sort,list.sort));heads.push("操作");if(control())heads.unshift(select);
      const grid=table(heads,current.map(v=>{
        const cells=columns.map(([key])=>key==="name"?nodeLink(v.name,()=>openNodeDetails(v.name,backend)):key==="actions"?nodeActions(v.name,backend):"");
        if(control()){
          const x=el("input",undefined,"record-selection");x.type="checkbox";x.dataset.name=v.name;x.setAttribute("aria-label","选择 "+v.name);
          x.onchange=()=>{x.checked?list.selected.add(v.name):list.selected.delete(v.name);selection();};cells.unshift(x);
        }
        return cells;
      }));
      grid.id=key+"-status-table";grid.classList.add("node-table");
      const fields=control()?[["select",""],...columns]:columns;
      for(const row of $("table",grid).rows){
        if(row.rowIndex)row.dataset.node=current[row.rowIndex-1].name;
        fields.forEach(([id,label],i)=>{row.cells[i].className="node-"+id;row.cells[i].dataset.label=label;});
      }
      for(const button of grid.querySelectorAll("thead [data-record-sort]")){
        const th=button.closest("th");
        th.classList.add("record-sort-header");
        th.setAttribute("aria-sort",button.dataset.recordSort!==list.sort.key?"none":direction==="asc"?"ascending":"descending");
      }
      if(groups.size>1){
        let last;
        [...grid.querySelectorAll("tbody tr")].forEach((tr,i)=>{
          const x=current[i];if(last===x.cluster)return;last=x.cluster;
          // 紧凑表格隐藏了后端的模式、最后同步和网关的淘汰次数，分组标题不可额外撑出空列。
          const header=el("tr",undefined,"nm-group");
          const standard=el("td",last),compact=el("td",last,"nm-compact-group");
          standard.colSpan=fields.length;compact.colSpan=fields.length-(backend?2:1);
          header.append(standard,compact);tr.before(header);
        });
      }
      if(!current.length)ui.empty(grid,!members.length?"没有纳管"+title:"没有符合条件的"+title,members.length?button("清空筛选",clearAll):null);
      const old=area.contains(document.activeElement)?document.activeElement:null;
      const name=old?.closest("tr")?.dataset.node;
      listMotion.replace(area,grid,list,null,[list.filters,nodeFaults]);selection();
      if(old){
        const row=[...grid.querySelectorAll("tr[data-node]")].find(tr=>tr.dataset.node===name);
        const next=old.dataset.recordSort?grid.querySelector('[data-record-sort="'+old.dataset.recordSort+'"]'):
          old.closest("thead")?select:old.dataset.op?row?.querySelector('[data-op="'+old.dataset.op+'"]'):
          row?.querySelector(old.matches("input")?"input":".node-name button");
        if(next?.isConnected)next.focus({preventScroll:true});
      }
    }
    const rows=area.querySelectorAll("tr[data-node]");current.forEach((v,i)=>updateNodeRow(rows[i],v));
  }
  return {draw,reset};
}
function updateNodeStatuses(){
  const bar=$(".nm-totals");if(!bar||page!=="nodes")return;
  const back=nodes.backends.map(n=>nodeInfo(n.name,true)),gate=nodes.gateways.map(n=>nodeInfo(n.name,false));
  const items=[["后端正常",back,x=>x.state[1]==="good"],["网关正常",gate,x=>x.state[1]==="good"],["数据同步",back.filter(x=>x.status?.mode!=="standalone"),x=>x.sync[1]==="good"&&!x.unsafe],["规则同步",gate,x=>x.rules[1]==="good"&&!x.unsafe]];
  const key=JSON.stringify(items.map(([,rows,ok])=>[rows.length,rows.filter(ok).length]));
  if(bar.dataset.key!==key){
    bar.dataset.key=key;bar.replaceChildren();
    for(const [title,rows,ok] of items){
      const n=rows.filter(ok).length,bad=n<rows.length;
      const tag=button(title+" "+(rows.length?n+"/"+rows.length:"—"),()=>{if(bad&&!nodeFaults)$(".nm-summary>button").click();},"plain nm-counter "+(bad?"bad":""));
      tag.disabled=!bad;bar.append(tag);
    }
  }
  for(const x of nodeGrids)x.draw();
  haUI.update();nodeTools.update();
}
function openNodeDetails(name,backend,tab,parent){nodeTools.open(name,backend,tab,parent);}
