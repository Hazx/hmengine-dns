// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

"use strict";

const nodeCommands=(()=>{
  let busy=false;
  const label=action=>nodeActionNames[action]||action;
  const mark=result=>nodeFlag(nodeResults[result]||result,({success:"good",partial:"warn",failed:"bad",timeout:"warn",unknown:"warn",running:"primary"})[result]||"neutral");
  function batch(names,backend){
    const d=recordModal("批量操作 "+names.length+" 个节点",false,"center"),box=el("div",undefined,"nm-options");
    for(const action of backend?["refresh","pause","resume","maintenance"]:["clear"]){
      box.append(button(label(action),()=>{d.close();return backend?preview(action,names):nodeCache.clear(names);}));
    }
    box.append(button("取消",()=>d.close(),"plain"));d.append(box);
  }
  function maintenance(names,settings={}){
    const d=recordModal("设置维护模式"),grid=el("div",undefined,"form-grid");
    const reason=field("维护原因","reason",settings.reason||"","text",true),until=field("预计恢复时间（北京时间）","until",expiryInput(settings.until),"datetime-local");
    const auto=recordSelect("到期处理","auto",[["manual","手动恢复"],["auto","自动恢复"]],settings.auto?"auto":"manual");
    const go=button("预览影响",()=>{
      const text=$("input",reason).value.trim(),time=expirySeconds($("input",until).value),restore=$("select",auto).value==="auto";
      if(!text)return ui.invalid($("input",reason),"请填写维护原因");
      if(restore&&!time||time&&time<=Date.now()/1000)return ui.invalid($("input",until),"请选择未来的预计恢复时间");
      return preview("maintenance",names,{reason:text,until:time,auto:restore},d);
    },"primary");
    const footer=el("div",undefined,"dialog-actions");
    footer.append(button("取消",()=>d.close()),go);
    grid.append(reason,until,auto);d.append(el("p",names.join("、"),"help"),grid,el("p","维护时暂停解析，保留管理与同步。自动恢复由目标节点执行，控制器离线也会生效。","help"),footer);
    ui.drawerDraft(d);
  }
  async function preview(action,names,extra={},parent=null){
    if(!control()||busy||nodeReport?.running)throw Error("请等待当前操作完成或核对权限");
    if(!names.length)throw Error("请选择目标节点");
    if(action==="maintenance"&&!parent)return maintenance(names,extra);
    const owner=user,origin=page,source=parent?.firstElementChild;
    busy=true;
    try{
      const rows=await nodeOp("preview",{action,nodes:names,...extra});
      if(page!==origin||owner!==user||parent&&(!parent.open||!source.isConnected))return;
      const layout=names.length>1?"wide":action==="clear"||action==="maintenance"?"drawer":"center";
      const d=recordModal("确认"+label(action)+" · "+names.length+" 个节点",true,layout);
      const notes={refresh:"从各节点的本地业务库重新加载解析数据，不清理网关缓存。",pause:"暂停 DNS 后网关将依据心跳分流。主备角色、管理接口和同步保持不变。",resume:"恢复 DNS，网关在后续心跳成功后重新纳入。",maintenance:"进入维护模式并暂停解析，保留管理与集群协作。",clear:"清理范围以预览时的条目为准，后续新增和替换的缓存保留。"};
      d.append(el("p",notes[action],"help"));
      if(action==="clear")d.append(el("p",nodeCache.describe(extra.filter),"zone-warning"));
      const area=el("div",undefined,"nm-data");d.append(area);
      const aliases=action==="clear"&&extra.filter?.include_aliases;
      const headers=["节点","当前状态",action==="clear"?"预计清理":"操作",...(aliases?["其中关联别名"]:[]),"检查结果"];
      zonePage.pageRows(area,headers,rows,x=>[x.name,x.before,action==="clear"?nodeCache.previewLabel(x):x.details||label(action),
        ...(aliases?[x.result?"—":x.alias_count==null?"未报告":x.alias_count+" 条"]:[]),x.message||"可以执行"],"node-preview");
      const warnings=[...new Set(rows.flatMap(x=>x.impact||[]))];
      if(warnings.length){const list=el("div",undefined,"zone-warning");for(const msg of warnings)list.append(el("div",msg));d.append(list);}
      if(action==="maintenance"&&editable()){
        for(const g of managementGroups.filter(g=>g.mode==="raft"&&names.includes(g.master)&&!g.read_only)){
          haUI.maintenanceTransfer(g,names,d,parent);
        }
      }
      const active=rows.filter(x=>!x.result);
      const footer=el("div",undefined,"dialog-actions"),guard=new AbortController();
      d.addEventListener("close",()=>guard.abort(),{once:true});
      const accept=()=>{
        if(!d.open||owner!==user||origin!==page||nodeReport?.running)return;
        d.close();if(action==="clear"&&parent)nodeCache.finishPreview(parent);else parent?.close();
        nodeReport={owner,rows,action,extra,running:true};updateNodeStatuses();
        execute(nodeReport).catch(e=>notice(e.message));
      };
      const hold=names.length>1||action==="clear"||active.some(x=>x.risk);
      const confirm=hold?recordHoldButton("长按 3 秒"+label(action),accept,guard.signal,names.length>1?"需要长按3秒执行批量命令":""):button("确认"+label(action),accept);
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
      if(report.action==="clear"&&report.owner===user)nodeCache.afterClear(report);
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
  function expand(){
    if(nodeReport?.owner!==user)return notice("本次操作结果已移至节点操作历史");
    const wasCollapsed=nodeReport.collapsed;
    nodeReport.collapsed=false;results(wasCollapsed);
    document.querySelector("#node-results")?.scrollIntoView({block:"nearest"});
  }
  function results(expanding=false){
    const host=$("#node-results"),rep=nodeReport;if(!host||!rep||rep.owner!==user)return;
    for(const b of document.querySelectorAll(".ui-batch-dock [data-batch]"))b.disabled=rep.running;
    const done=rep.rows.filter(x=>x.result&&x.result!=="running").length;
    const box=panel(label(rep.action)+"结果 · "+done+"/"+rep.rows.length);
    const actions=$(".actions",box),failures=rep.rows.filter(x=>x.result==="failed");
    const summary=["success","failed","skipped","partial","unknown","timeout"].map(code=>[code,rep.rows.filter(x=>x.result===code).length]).filter(([,n])=>n);
    box.append(el("div",summary.map(([code,n])=>nodeResults[code]+" "+n).join(" · "),"help"));
    const reopen=button("展开结果",expand);
    reopen.setAttribute("aria-expanded","false");
    if(rep.collapsed&&!rep.running){
      actions.append(reopen);
      host.hidden=false;host.replaceChildren(box);return;
    }
    const area=el("div",undefined,"nm-data");box.append(area);
    const collapse=button("收起结果",()=>{
      rep.collapsed=true;
      actions.replaceChildren(reopen);
      reopen.focus({preventScroll:true});
      interactions.show(area,false,true);
    },"plain");
    collapse.setAttribute("aria-expanded","true");
    if(!rep.running){
      if(failures.length)actions.append(button("重试失败节点",()=>recheck(failures.map(x=>x.name))));
      actions.append(collapse);
    }
    zonePage.pageRows(area,["节点","执行状态","耗时","说明","操作"],rep.rows,x=>[x.name,mark(x.result||"pending"),x.duration!=null?x.duration+" ms":"—",(x.message||"—")+(x.freed_bytes!=null?" · 释放 "+nodeCache.bytes(x.freed_bytes):""),
      !rep.running&&["failed","skipped","partial"].includes(x.result)?nodeLink("重新预览",()=>recheck([x.name])):checkButton(x,results)],"node-results");
    host.hidden=false;host.replaceChildren(box);
    if(expanding){area.hidden=true;interactions.show(area,true);collapse.focus({preventScroll:true});}
    function recheck(names){
      if(rep.action==="clear"&&rep.extra.filter?.include_aliases)return nodeCache.clear(names,rep.extra.filter);
      return preview(rep.action,names,rep.extra);
    }
  }
  function logDetails(x){
    if(x.action!=="clear")return x.details||"—";
    try{return nodeCache.describe(JSON.parse(x.details));}catch{return x.details||"—";}
  }
  function history(name="",host){
    const body=el("div",undefined,"nm-data nm-history"),area=el("div"),nav=el("div",undefined,"dialog-actions");
    const alert=el("div",undefined,"zone-warning nm-history-alert"),message=el("span"),pageText=el("span");
    pageText.tabIndex=-1;
    let page=1,more=false,pending=false,retryPage=1;
    const prev=button("上一页",()=>load(page-1)),next=button("下一页",()=>load(page+1));
    const retry=button("重试",()=>load(retryPage));
    alert.setAttribute("role","alert");alert.hidden=true;alert.append(message,retry);
    nav.hidden=true;nav.append(prev,pageText,next);
    body.append(el("p","本控制器的操作记录，节点本地审计可在「操作审计」核对。","help"),alert,area,nav);
    (host||recordModal("节点操作历史",false,"wide")).append(body);
    const dialog=body.closest("dialog");
    ui.detailLoading(area,"读取节点操作历史");
    const controller=new AbortController();
    dialog.addEventListener("close",()=>controller.abort(),{once:true});
    async function load(target=page){
      if(pending||!body.isConnected||!dialog.open||target<1||target>page+Number(more))return;
      pending=retry.disabled=true;
      area.setAttribute("aria-busy","true");
      for(const b of [prev,next])b.setAttribute("aria-disabled","true");
      try{
        const result=await nodeOp("history",{node:name,page:target},controller.signal);
        if(!body.isConnected||!dialog.open||controller.signal.aborted)return;
        const previous=$(".table-wrap",area),left=previous?.scrollLeft||0;
        const expanded=new Set([...area.querySelectorAll("details[open]")].map(d=>d.dataset.id));
        const grid=table(["时间 / 节点","操作员","操作","结果","耗时","明细"],(result.items||[]).map(x=>{
          const d=el("details");d.dataset.id=x.id;d.open=expanded.has(x.id);
          d.append(el("summary","展开"),el("p","操作 ID "+x.id),el("p",logDetails(x)),el("p",(x.before||"—")+" → "+(x.after||"—")),el("p",x.message||"—"),checkButton(x,()=>load()));
          return [beijingTime(new Date(x.time))+" · "+x.name,x.actor,label(x.action),mark(x.result),x.duration+" ms",d];
        }));
        alert.hidden=true;nav.hidden=false;
        area.replaceChildren(grid);grid.scrollLeft=left;
        const moved=target!==page;
        page=target;more=!!result.more;
        const focused=nav.contains(document.activeElement)?document.activeElement:null;
        prev.disabled=page===1;next.disabled=!more;pageText.textContent="第 "+page+" 页";
        if(moved){
          if(focused?.disabled)pageText.focus({preventScroll:true});
          grid.scrollIntoView({block:"start",inline:"nearest"});
          interactions.fade($("tbody",grid));
        }
      }catch(e){
        if(!body.isConnected||controller.signal.aborted||e.name==="AbortError")return;
        if($(".detail-pending",area))area.replaceChildren();
        retryPage=target;alert.hidden=false;
        message.textContent="节点操作历史读取失败"+(area.firstChild?"，已保留第 "+page+" 页":"")+"。"+e.message;

      }finally{
        pending=retry.disabled=false;
        area.removeAttribute("aria-busy");
        for(const b of [prev,next])b.removeAttribute("aria-disabled");
      }
    }
    load();
  }
  const switchPreview=node=>haUI.transferTo(node);
  return {batch,preview,maintenance,results,history,switchPreview,expand};
})();
