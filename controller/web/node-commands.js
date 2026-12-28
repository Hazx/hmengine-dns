// Copyright (c) 2026 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

"use strict";

const nodeCommands=(()=>{
  let busy=false;
  const label=action=>nodeActionNames[action]||action;
  const mark=result=>nodeFlag(nodeResults[result]||result,({success:"good",failed:"bad",timeout:"warn",unknown:"warn",running:"primary"})[result]||"neutral");
  function batch(names,backend){
    const d=recordModal("批量操作 "+names.length+" 个节点"),box=el("div",undefined,"nm-options");
    for(const action of backend?["refresh","pause","resume","maintenance"]:["clear"]){
      box.append(button(label(action),()=>{d.close();return backend?preview(action,names):nodeCache.clear(names);}));
    }
    box.append(button("取消",()=>d.close(),"plain"));d.append(box);
  }
  function maintenance(names){
    const d=recordModal("设置维护模式"),grid=el("div",undefined,"form-grid");
    const reason=field("维护原因","reason","","text",true),until=field("预计恢复时间（北京时间）","until","","datetime-local");
    const auto=recordSelect("到期处理","auto",[["manual","手动恢复"],["auto","自动恢复"]]);
    const go=button("预览影响",()=>{
      const text=$("input",reason).value.trim(),time=expirySeconds($("input",until).value),restore=$("select",auto).value==="auto";
      if(!text||restore&&!time||time&&time<=Date.now()/1000)throw Error("请填写维护原因并核对预计恢复时间");
      return preview("maintenance",names,{reason:text,until:time,auto:restore},d);
    },"primary");
    grid.append(reason,until,auto);d.append(el("p",names.join("、"),"help"),grid,el("p","维护时暂停解析，保留管理与同步。自动恢复由目标节点执行，控制器离线也会生效。","help"),go);
  }
  async function preview(action,names,extra={},parent=null){
    if(!control()||busy||nodeReport?.running)throw Error("请等待当前操作完成或核对权限");
    if(!names.length)throw Error("请选择目标节点");
    if(action==="maintenance"&&!extra.reason)return maintenance(names);
    const owner=user,origin=page,source=parent?.firstElementChild;
    busy=true;
    try{
      const rows=await nodeOp("preview",{action,nodes:names,...extra});
      if(page!==origin||owner!==user||parent&&(!parent.open||!source.isConnected))return;
      const d=recordModal("确认"+label(action)+" · "+names.length+" 个节点",true);
      const notes={refresh:"从各节点的本地业务库重新加载解析数据，不清理网关缓存。",pause:"暂停 DNS 后网关将依据心跳分流。主备角色、管理接口和同步保持不变。",resume:"恢复 DNS，网关在后续心跳成功后重新纳入。",maintenance:"进入维护模式并暂停解析，保留管理与集群协作。",clear:"清理范围以预览时的条目为准，后续新增和替换的缓存保留。"};
      d.append(el("p",notes[action],"help"));
      if(action==="clear")d.append(el("p",nodeCache.describe(extra.filter),"zone-warning"));
      const area=el("div",undefined,"nm-data");d.append(area);
      zonePage.pageRows(area,["节点","当前状态",action==="clear"?"预计清理":"操作","检查结果"],rows,x=>[x.name,x.before,action==="clear"?x.count+" 条":x.details||label(action),x.message||"可以执行"],"node-preview");
      const warnings=[...new Set(rows.flatMap(x=>x.impact||[]))];
      if(warnings.length){const list=el("div",undefined,"zone-warning");for(const msg of warnings)list.append(el("div",msg));d.append(list);}
      const active=rows.filter(x=>!x.result);
      const footer=el("div",undefined,"dialog-actions"),guard=new AbortController();
      d.addEventListener("close",()=>guard.abort(),{once:true});
      const accept=()=>{
        if(!d.open||owner!==user||origin!==page||nodeReport?.running)return;
        d.close();parent?.close();
        nodeReport={owner,rows,action,extra,running:true};updateNodeStatuses();
        execute(nodeReport).catch(e=>notice(e.message));
      };
      const hold=active.some(x=>x.risk);
      const confirm=hold?recordHoldButton("长按 3 秒确认",accept,guard.signal,"请长按 3 秒确认此操作"):button("确认执行",accept);
      confirm.classList.add("primary");confirm.disabled=!active.length;
      footer.append(button("取消",()=>d.close()),confirm);d.append(footer);
    }finally{busy=false;}
  }
  async function execute(report){
    const unavailable=new Set();
    try{
      for(const x of report.rows){
        if(x.result)continue;
        const group=managementGroups.find(g=>g.members.includes(x.name))?.key;
        if(report.owner!==user||group&&unavailable.has(group)){x.result="skipped";x.message="会话改变或同组前一操作未能确认";continue;}
        x.result="running";results();
        const started=performance.now();
        try{
          const y=await nodeOp("execute",{id:x.id,confirm:true});Object.assign(x,y);
        }catch(e){
          x.result=e.status===400||e.status===403?"skipped":e.name==="TimeoutError"?"timeout":"unknown";
          x.message=e.message;x.duration=Math.round(performance.now()-started);
        }
        if(x.result!=="success"&&group)unavailable.add(group);
        results();
      }
    }finally{
      report.running=false;
      if(report.owner===user&&page==="nodes"){
        results();await updateSynchronization();await refresh({background:true,force:true});
        notice("节点操作完成，成功 "+report.rows.filter(r=>r.result==="success").length+" / "+report.rows.length,report.rows.every(r=>r.result==="success"));
      }
    }
  }
  async function receipt(x,draw){
    const row=await nodeOp("receipt",{id:x.id});
    Object.assign(x,row);draw();
    if(["running","unknown","timeout"].includes(row.result))notice("尚未取得最终回执，请核对节点状态及原操作 ID");
  }
  function checkButton(x,draw){
    return x.action!=="diagnose"&&["running","timeout","unknown"].includes(x.result)&&control()&&(editable()||x.actor===user.name)?nodeLink("核对结果",()=>receipt(x,draw)):"—";
  }
  function results(){
    const host=$("#node-results"),rep=nodeReport;if(!host||!rep||rep.owner!==user)return;
    for(const b of document.querySelectorAll(".node-panel [data-batch]"))b.disabled=rep.running;
    const done=rep.rows.filter(x=>x.result&&x.result!=="running").length;
    const box=panel(label(rep.action)+"结果 · "+done+"/"+rep.rows.length);
    const actions=$(".actions",box),failures=rep.rows.filter(x=>x.result==="failed");
    if(!rep.running){
      if(failures.length)actions.append(button("重试失败节点",()=>preview(rep.action,failures.map(x=>x.name),rep.extra)));
      actions.append(button("收起",()=>{host.hidden=true;nodeReport=null;},"plain"));
    }
    const area=el("div",undefined,"nm-data");box.append(area);
    zonePage.pageRows(area,["节点","执行状态","耗时","说明","操作"],rep.rows,x=>[x.name,mark(x.result||"pending"),x.duration!=null?x.duration+" ms":"—",x.message||"—",
      !rep.running&&["failed","skipped"].includes(x.result)?nodeLink("重新预览",()=>preview(rep.action,[x.name],rep.extra)):checkButton(x,results)],"node-results");
    host.hidden=false;host.replaceChildren(box);
  }
  function logDetails(x){
    if(x.action!=="clear")return x.details||"—";
    try{return nodeCache.describe(JSON.parse(x.details));}catch{return x.details||"—";}
  }
  function history(name="",host){
    const body=el("div",undefined,"nm-data");
    (host||recordModal("节点操作历史")).append(body);let page=1;
    async function load(){
      const seq=page,r=await nodeOp("history",{node:name,page});if(!body.isConnected||seq!==page)return;
      const nav=el("div",undefined,"dialog-actions"),prev=button("上一页",()=>{page--;return load();}),next=button("下一页",()=>{page++;return load();});
      prev.disabled=page===1;next.disabled=!r.more;nav.append(prev,el("span","第 "+page+" 页"),next);
      body.replaceChildren(el("p","本控制器的操作记录，节点本地审计可在「操作审计」核对。","help"),table(["时间 / 节点","操作员","操作","结果","耗时","明细"],r.items.map(x=>{
        const d=el("details");d.append(el("summary","展开"),el("p","操作 ID "+x.id),el("p",logDetails(x)),el("p",(x.before||"—")+" → "+(x.after||"—")),el("p",x.message||"—"),checkButton(x,load));
        return [beijingTime(new Date(x.time))+" · "+x.name,x.actor,label(x.action),mark(x.result),x.duration+" ms",d];
      })),nav);
    }
    load().catch(e=>notice(e.message));
  }
  async function switchPreview(node){
    if(!editable()||busy)return;
    const owner=user;busy=true;
    try{
      const data=await nodeAPI("/api/ha/preview",{method:"POST",body:JSON.stringify({target:node})},node);
      if(owner!==user||page!=="nodes")return;
      const {changes,nodes:members,counts,dns_revisions,...command}=data;
      const d=$("#ha-switch"),box=$("#ha-switch-preview"),cancel=$("#ha-switch-cancel");
      const old=$("#ha-switch-apply"),id=newID(),other=members.find(x=>x.name!==node)?.name;
      const blocked=members.some(x=>x.sync==="switching"||!x.connected||x.sync==="syncing"||x.sync==="checking");
      box.replaceChildren(el("p",data.force?"保留 "+node+" 的业务数据，完整覆盖 "+other+"。系统将先保存双方恢复快照。":"数据一致。交接后 "+node+" 为主节点，"+other+" 为备节点。",data.force?"zone-warning":"help"));
      const compare=(label,values)=>{
        const same=values.every(x=>x===values[0]);return [label,...values.map(v=>same?v:el("strong",v,"nm-change"))];
      };
      const fields=[["records","域名记录"],["common","常用记录"],["blocks","域名屏蔽"],["sources","来源规则"],["policies","域名策略"],["views","解析视图"],["zones","解析区域"],["groups","上游组"],["forwards","条件转发"]];
      const rows=[compare("角色",members.map(x=>x.primary===x.name?"主节点":"备节点")),compare("业务版本",members.map(x=>x.revision)),
        compare("解析版本",members.map(x=>dns_revisions?.[x.name]??nodeInfo(x.name,true).status?.dns_version?.split(":")[0]??"—")),compare("数据摘要",members.map(x=>x.hash))];
      for(const [k,l] of fields)rows.push(compare(l,members.map(x=>counts?.[x.name]?.[k]??"—")));
      box.append(table(["对比项目",...members.map(x=>x.name)],rows));
      if(changes?.length){
        const names={record:"域名记录",common_record:"常用记录",block:"域名屏蔽",policy:"域名策略",source_rule:"来源规则",source_default:"来源默认动作",zone:"解析区域",view:"解析视图",group:"上游组",forward:"条件转发",bootstrap_dns:"引导 DNS"};
        const bar=el("div",undefined,"nm-toolbar"),host=el("div",undefined,"nm-data");
        const category=recordSelect("分类","kind",[["","全部"],...Array.from(new Set(changes.map(x=>x.kind)),k=>[k,names[k]||k])]);
        const action=recordSelect("操作","action",["全部","新增","修改","删除"].map(v=>[v,v]));
        const type=x=>x.before==null?"新增":x.after==null?"删除":"修改";
        const search=searchBox("搜索名称、内容", "",draw);
        const labels={name:"名称",type:"类型",view:"视图",value:"记录值",owner:"负责人",project:"项目",remark:"备注",id:"标识",created_by:"操作员",created_at:"创建时间",updated_at:"修改时间",expires_at:"到期时间",ttl:"TTL",suffix:"域名",match:"范围",action:"动作",group:"上游组",cidrs:"网段",cidr:"来源",disabled:"停用",priority:"优先级",addresses:"应答地址",types:"类型",servers:"首选上游",fallback_servers:"备用上游",force_resolve:"强制解析",common_record_id:"常用记录"};
        const describe=v=>v==null?"—":Array.isArray(v)?v.map(describe).join("、"):typeof v==="object"?Object.entries(v).map(([k,val])=>(labels[k]||k)+" = "+(k.endsWith("_at")?recordTime(val):describe(val))).join(" · "):String(v);
        let items=[];
        function draw(){
          const k=$("select",category).value,a=$("select",action).value,q=$("input",search).value.trim().toLowerCase();
          items=changes.filter(x=>(!k||x.kind===k)&&(a==="全部"||a===type(x))&&(!q||JSON.stringify(x).toLowerCase().includes(q)));
          zonePage.pageRows(host,["类别","操作","覆盖前","覆盖后"],items,x=>[names[x.kind]||x.kind,type(x),describe(x.before),describe(x.after)],"switch-diff");
        }
        category.onchange=action.onchange=draw;
        bar.append(search,category,action,button("导出差异",()=>DNSForms.download("node-diff.json",items)));
        box.append(el("h3","覆盖变更 · "+changes.length+" 项"),bar,host);draw();
      }
      const input=field("输入要保留数据的主节点名称","target"),text=$("input",input);
      if(data.force)box.append(input);
      const progress=el("p",blocked?"节点正在同步或连接异常，请稍后重新预览。":"","help");box.append(progress);
      const guard=new AbortController();
      const submit=async()=>{
        if(apply.disabled||!d.open||user!==owner||data.force&&text.value!==node)return;
        apply.disabled=cancel.disabled=text.disabled=true;progress.textContent="正在交接 · 操作 ID "+id;
        const monitor=setInterval(()=>{
          const ha=nodeInfo(node,true).status?.ha;
          if(ha?.task?.id===id)progress.textContent=({prepared:"已准备恢复快照，正在交接",installed:"已安装数据，正在核对",done:"完成交接，正在核对同步状态"})[ha.phase]||"正在交接";
        },500);
        try{
          await nodeAPI("/api/ha/switch",{method:"POST",headers:data.force?{"X-HM-Confirm-Primary":encodeURIComponent(node)}:{},body:JSON.stringify({...command,id})},node);
          d.close();notice("主备交接完成，正在核对同步状态。",true);
          await updateSynchronization();await refresh({background:true,force:true});
        }catch(e){progress.textContent="请先核对交接阶段和操作历史。"+e.message+" · "+id;cancel.disabled=false;}finally{clearInterval(monitor);}
      };
      const apply=data.force?recordHoldButton("长按 3 秒覆盖",submit,guard.signal,"请核对名称并长按 3 秒"):button("确认切换",submit);
      apply.id="ha-switch-apply";apply.classList.add(data.force?"danger":"primary");old.replaceWith(apply);
      apply.disabled=blocked||data.force;text.oninput=()=>{apply.disabled=blocked||text.value!==node;};
      cancel.disabled=false;cancel.onclick=()=>d.close();d.oncancel=e=>{if(cancel.disabled)e.preventDefault();};
      d.addEventListener("close",()=>guard.abort(),{once:true});d.showModal();syncMessageSurface();
    }finally{busy=false;}
  }
  return {batch,preview,maintenance,results,history,switchPreview};
})();