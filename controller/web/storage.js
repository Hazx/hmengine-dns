// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

"use strict";

// 数据库维护始终使用详情中的节点。只有人工操作才会触发预览和提交。
const storageUI=(()=>{
  const databases={business:"业务库",audit:"审计库",raft:"Raft 库",all:"全部数据库",migration:"迁移前备份",conflicts:"冲突审计归档"};
  const actions={inspect:"快速巡检",deep:"深度检查",reindex:"重建派生索引",reclaim:"增量整理空间",backup:"数据库备份",retry:"重试转存",archive:"归档并清理冲突副本"};
  const descriptions={
    inspect:"核对数据库结构和运行状态。",
    deep:"完整性检查会增加磁盘读取压力，建议在业务低峰执行。",
    reindex:"重建派生索引会占用写入资源，请先核对空间和备份。",
    reclaim:"分步回收可释放的空闲页。实际释放量取决于页分布和数据库模式。",
    backup:"在当前后端保存数据库备份及校验清单，请留足可用空间。",
    retry:"仅重新处理选定的隔离事件，保留原审计依据。",
    archive:"归档通过校验后会清理未选用的冲突副本，请核对当前业务分支并妥善保存归档。"
  };
  const alerts={
    storage_disk:"磁盘空间不足",storage_wal:"WAL 增长过快",storage_free_pages:"空闲页占比过高",
    storage_integrity:"完整性检查异常",storage_unavailable:"存储不可用",storage_audit_pending:"审计转存积压",
    storage_audit_isolated:"审计事件被隔离",storage_audit_backfill:"审计回填异常",storage_snapshot:"快照接近容量上限",
    storage_checkpoint:"检查点受阻",storage_slow:"数据库操作耗时偏高",storage_receipts:"操作回执异常",storage_backup:"数据库备份异常"
  };
  const dbTitle=k=>databases[k]||k||"—";
  const fmt=(n,u="")=>Number.isFinite(n)?n.toLocaleString("zh-CN",{maximumFractionDigits:2})+u:"—";
  const bytes=n=>Number.isFinite(n)&&n>=0?nodeCapacity(n):"—";
  const ms=n=>fmt(n," ms");
  const yes=v=>v===true?"是":v===false?"否":"—";
  const names=Object.fromEntries(Object.entries(actions).map(([key,value])=>["storage."+key,value]));
  function event(item){
    const kind=item.kind.replace(/_recovered$/,""),done=kind!==item.kind;
    const [code,db]=kind.replace(/_critical$/,"").split("/");
    const title=[db==="all"?"":dbTitle(db),alerts[code]||"存储状态变化"].filter(Boolean).join(" · ");
    const message=done?title+" · 已解除":item.value&&item.value!==title?title+" · "+item.value:title;
    return {message:item.message||message,level:done?["恢复","good"]:kind.endsWith("_critical")?["严重","bad"]:["提醒","warn"]};
  }
  const call=(node,op,q,signal)=>nodeAPI("/api/storage/"+op,{method:"POST",body:JSON.stringify(q),signal},node);
  function preview(node,action,database,reload,eventID){
    if(!editable()||nodeReport?.running)throw Error("请核对管理员权限并等待当前节点操作结束");
    const owner=user,guard=new AbortController(),q={id:newID(),database,action,event_id:eventID};
    const d=recordModal("确认"+actions[action],true),area=el("div",undefined,"nm-data storage-review"),bar=el("div",undefined,"dialog-actions");
    const valid=()=>d.open&&area.isConnected&&user===owner&&!guard.signal.aborted;
    d.addEventListener("close",()=>guard.abort(),{once:true});
    area.append(el("div",undefined,"dx-shimmer"));d.append(area,bar);
    call(node,"preview",q,guard.signal).then(plan=>{
      if(!valid())return;
      const fields=[["后端节点",node],["作用范围",dbTitle(database)],["操作 ID",q.id,true]];
      if(action==="archive"){
        const count=nodeInfo(node,true).status?.recovery_conflict_count;
        fields.push(["本节点冲突记录",Number.isFinite(count)?count+" 条（含保留分支）":"未报告"]);
        fields.push(["清理范围","仅回收已归档且未选用的冲突副本，保留当前分支和原始操作审计。",true]);
      }
      if(eventID)fields.push(["事件 ID",eventID,true]);
      if(plan.expires_at)fields.push(["预览有效至",nodeTime(plan.expires_at),true]);
      area.replaceChildren(detailFacts(fields),el("p",descriptions[action],"help"));
      if(plan.summary)area.append(el("p",plan.summary));
      for(const note of plan.warnings||[])area.append(el("p",note,"zone-warning"));
      if(!plan.token){area.append(el("p",plan.reason||"当前不满足维护条件。","zone-warning"));return;}
      const execute=async()=>{
        if(!valid()||!editable()||confirm.disabled)return;
        confirm.disabled=true;
        bar.replaceChildren(el("span","已提交，请按原操作 ID 核对结果。","help"));
        try {
          const row=await call(node,"execute",{...q,token:plan.token,confirm:true});
          if(owner!==user)return;
          if(valid())d.close();
          notice(actions[action]+" · "+(nodeResults[row.result]||"待核对")+(row.message?" · "+row.message:""),row.result==="success");
          reload();
        }catch(error){
          if(owner!==user)return;
          const msg=error.message+(error.status<500?"":"。请在操作历史核对原 ID，勿重复提交。");
          if(valid())bar.replaceChildren(el("p",msg,"zone-warning"));
          notice(msg);
        }
      };
      const confirm=recordHoldButton("长按 3 秒"+actions[action],execute,guard.signal);
      confirm.classList.add(action==="archive"?"danger":"primary");bar.append(button("取消",()=>d.close()),confirm);
    }).catch(e=>{if(valid())area.replaceChildren(el("p",e.message,"zone-warning"));});
  }
  function section(host,key,title,opened=false){
    const box=el("details",undefined,"storage-section");
    box.dataset.key=key;box.open=opened;box.append(el("summary",title));
    const body=el("div",undefined,"storage-body");box.append(body);host.append(box);
    return body;
  }
  function list(host,head,rows,empty){
    if(!rows.length){host.append(el("p",empty,"help"));return;}
    const grid=table(head,rows);
    grid.querySelectorAll("tbody tr").forEach(tr=>[...tr.cells].forEach((cell,i)=>cell.dataset.label=head[i]));
    host.append(grid);
  }
  function queueFields(q){
    return [["实时待转存",fmt(q.live)],["历史待回填",fmt(q.backfill)],["已隔离",fmt(q.isolated)],["待转存容量 / 上限",bytes(q.bytes)+" / "+bytes(q.max_bytes)],
      ["最早积压",nodeTime(q.oldest)],["失败次数",fmt(q.failures)],["本次运行已归档",fmt(q.archived)]];
  }
  function attach(host,node,focus=""){
    const owner=user,dialog=$("#node-details");
    let inflight;
    const live=()=>host.isConnected&&dialog.open&&owner===user;
    const observer=new MutationObserver(()=>{
      if(live())return;
      inflight?.abort();observer.disconnect();
    });
    observer.observe($("#node-details-body"),{childList:true});
    host.classList.add("storage-panel");
    const heading=el("div",undefined,"storage-heading"),stamp=el("span",undefined,"help");
    const refresh=button("刷新存储状态",()=>{if(!host.hasAttribute("aria-busy"))return load();}),rows=el("div"),message=el("span",undefined,"storage-error");
    message.setAttribute("role","status");message.hidden=true;
    heading.append(stamp,message,refresh);
    host.append(heading,rows);
    function op(action,db,id){
      return button(actions[action],()=>preview(node,action,db,load,id));
    }
    function database(parent,db){
      const title=dbTitle(db.name),card=el("article"),heading=el("div",undefined,"storage-heading");
      parent.append(card);
      const status=db.enabled===false?["未启用","neutral"]:db.healthy===true?["正常","good"]:db.healthy===false?["异常","bad"]:["未知","neutral"];
      heading.append(el("strong",title),nodeFlag(...status));card.append(heading);
      if(db.enabled===false){card.append(el("p","当前运行模式无需此库。","help"));return;}
      card.append(el("b",bytes(db.bytes)),el("small","WAL "+bytes(db.wal_bytes)+" · 空闲 "+fmt(db.free_percent,"%")));
      if(db.reason)card.append(el("p",db.reason,"zone-warning"));
      const info=button("查看明细",()=>showDB(db));
      info.setAttribute("aria-label","查看"+title+"明细");
      info.dataset.database=db.name;card.append(info);
    }
    function showDB(db){
      const d=recordModal(dbTitle(db.name)+" · "+node),area=el("div",undefined,"nm-data storage-panel");
      d.append(area);
      const fields=[
        ["结构版本",db.schema_version],["日志模式",db.journal_mode],["同步级别",db.synchronous],["外键检查",yes(db.foreign_keys)],
        ["主文件",bytes(db.bytes)],["有效页占用",bytes(db.used_bytes)],["空闲页占用",bytes(db.free_bytes)],["空闲占比",fmt(db.free_percent,"%")],
        ["WAL",bytes(db.wal_bytes)],["SHM",bytes(db.shm_bytes)],["最近检查点",nodeTime(db.checkpoint_at)],["检查点耗时",ms(db.checkpoint_ms)],
        ["已回写 / 日志页",fmt(db.checkpointed_pages)+" / "+fmt(db.wal_pages)],["检查点受阻",yes(db.checkpoint_busy)],
        ["等待次数",fmt(db.wait_count)],["累计等待",ms(db.wait_ms)],["跨库慢读",fmt(db.slow_reads)],["最近写入耗时",ms(db.write_ms)],["空间回收模式",({0:"手动",1:"自动",2:"增量"})[db.auto_vacuum]]
      ];
      area.append(detailFacts(fields));
      if(editable()){
        const bar=el("div",undefined,"storage-tools");
        for(const action of ["inspect","deep",...(db.name==="raft"?[]:["reindex"]),"reclaim"]){
          const b=button(actions[action],()=>preview(node,action,db.name,()=>{if(area.isConnected)d.close();load()}));
          if(action==="reclaim"&&db.auto_vacuum!==2){
            b.disabled=true;
            b.title="仅启用增量回收的数据库支持此操作";
          }
          bar.append(b);
        }
        area.append(bar);
      }
      area.append(el("h3","数据表统计"));
      list(area,["表名","行数","占用空间"],(db.tables||[]).map(t=>[t.name,fmt(t.rows),bytes(t.bytes)]),"当前没有可用的表统计。");
    }
    function recovery(item){
      const d=recordModal("离线恢复指引"),pane=el("div",undefined,"nm-data storage-panel");
      d.append(pane);
      pane.append(detailFacts([["备份 ID",item.id,true],["备份范围",dbTitle(item.kind)],["生成时间",nodeTime(item.at)],
        ["节点名称",item.node],["集群标识",item.cluster],["运行模式",item.mode],["业务版本",item.revision],
        ["程序版本",item.program_version],["备份校验",item.verified?"通过":"需核对"]]));
      const status=nodeInfo(node,true).status;
      const full=item.kind==="all"||item.kind==="migration";
      const match=status&&item.node===node&&item.cluster===status.cluster_id&&item.mode===status.mode;
      if(!full||!match||!item.verified){
        const reason=!full?"单库或归档文件仅供独立核验，不能用于整节点恢复。":!match?"无法确认备份与当前节点身份一致。":"请先核验备份完整性。";
        pane.append(el("p",reason,"zone-warning"));return;
      }
      pane.append(el("p","网页只提供指引。以下操作由管理员在目标后端本机执行。","help"));
      const steps=el("ol");
      for(const step of [
        "核对主备写入资格、Raft 多数派及剩余解析能力。按后端 STORAGE.md 隔离并停止目标后端，保留原完整数据目录。",
        "使用原节点配置，指定 -storage verify -archive <归档目录> 核验清单与文件。",
        "确认节点名、集群和模式一致后，指定 -storage restore -archive <归档目录> -target <不存在的新目录> 生成恢复副本。",
        "核对副本的角色、成员身份与提交历史，再决定是否切换数据目录。启动后复核同步进度及解析状态。"
      ])steps.append(el("li",step));
      pane.append(steps);
    }
    function draw(data,host){
      const opened=new Map([...host.querySelectorAll("details")].map(d=>[d.dataset.key,d.open]));
      const disk=data.disk||{},q=data.queue,r=data.receipts;
      const cards=el("div",undefined,"storage-cards");
      stamp.textContent="SQLite "+(data.sqlite_version||"—")+" · 采样于 "+nodeTime(data.at);
      host.replaceChildren(el("p","磁盘可用 "+bytes(disk.free)+" / "+bytes(disk.total)+" · 使用率 "+fmt(disk.used_percent,"%"),"help"));
      for(const a of data.alerts||[]){
        const tag=a.severity==="critical"?"严重":"提醒";
        const warning=el("p",undefined,"storage-note");
        warning.append(nodeFlag(tag,a.severity==="critical"?"bad":"warn"),el("span",[dbTitle(a.database||"all"),a.message||alerts[a.code]].join(" · ")));
        host.append(warning);
      }
      host.append(cards);
      for(const db of data.databases||[])database(cards,db);
      if(r){
        const pane=section(host,"receipts","操作回执与快照");
        pane.append(detailFacts([["回执数",fmt(r.count)],["含操作者及请求指纹",typeof r.verified==="boolean"?yes(r.verified):fmt(r.verified)],["回执占用",bytes(r.bytes)],["快照估算 / 上限",bytes(r.snapshot_estimate)+" / "+bytes(r.snapshot_limit)],["回执摘要",r.full_hash,true]]));
      }
      if(q){
        const pane=section(host,"queue","审计转存 · 隔离 "+fmt(q.isolated)+" 条",q.isolated>0);
        pane.append(detailFacts(queueFields(q)));
        if(q.retry?.length){
          const buttons=editable()?["操作"]:[];
          if(q.isolated>q.retry.length)pane.append(el("p","按首次失败时间显示前 "+q.retry.length+" 条。","help"));
          list(pane,["事件 ID","首次失败","下次重试","重试次数","原因",...buttons],q.retry.map(x=>[x.id,nodeTime(x.first_failure),nodeTime(x.retry_at),fmt(x.retries),x.error,...(editable()?[op("retry","audit",x.id)]:[])]));
        }
        if(editable()){
          const count=nodeInfo(node,true).status?.recovery_conflict_count,b=op("archive","business");
          b.disabled=count===0;
          pane.append(el("h3","主备冲突副本"),el("p",count===0?"本节点没有需要归档的冲突副本。":"清理前会校验归档，保留当前分支和原始操作审计。","help"));
          if(!b.disabled)pane.append(b);
        }
      }
      const inspections=section(host,"inspections","巡检记录");
      list(inspections,["时间","数据库","类型","结果","耗时","说明"],(data.inspections||[]).map(x=>[nodeTime(x.at),dbTitle(x.database),actions[x.kind]||x.kind,x.ok?"正常":"异常",ms(x.duration_ms),x.message]),"没有可用的巡检记录。");
      const migrations=section(host,"migrations","结构迁移记录");
      list(migrations,["时间","数据库","版本","名称","执行程序","校验值"],(data.migrations||[]).map(x=>[nodeTime(x.at),dbTitle(x.database),x.version,x.name,x.program_version,x.checksum]),"没有可用的结构迁移记录。");
      const backups=section(host,"backups","节点数据库备份与离线恢复");
      backups.append(el("p","文件保存在本后端数据目录下的 storage-backups/。公共业务配置的 JSON 备份请使用「备份与恢复」。","help"));
      if(editable()){
        const bar=el("div",undefined,"storage-tools");
        for(const key of ["business","audit","all"]){
          const b=op("backup",key);b.textContent="备份"+dbTitle(key);bar.append(b);
        }
        const group=managementGroups.find(g=>g.members.includes(node));
        if(group)bar.append(nodeLink("管理全局 JSON 备份",()=>workspace.jump({page:"backup",scope:group.key,tab:"files"})));
        backups.append(bar);
      }
      list(backups,["时间","范围","备份 ID","占用空间","校验","操作"],(data.backups||[]).map(x=>[nodeTime(x.at),dbTitle(x.kind),x.id,bytes(x.bytes),x.verified?"通过":"需核对",nodeLink(x.kind==="all"||x.kind==="migration"?"离线恢复指引":"查看备份信息",()=>recovery(x))]),"未找到数据库备份。");
      backups.append(el("p","整节点恢复仅支持同一身份的完整备份，需停机并恢复到新目录。请参照后端 STORAGE.md 操作。","help"));
      for(const d of host.querySelectorAll("details"))if(opened.has(d.dataset.key))d.open=opened.get(d.dataset.key);
      if(focus){
        const part=[...host.querySelectorAll("details")].find(d=>d.dataset.key===focus);
        focus="";
        if(part){part.open=true;part.querySelector("summary").focus({preventScroll:true});part.scrollIntoView({block:"start"})}
      }
    }
    async function load(){
      if(!live())return;
      inflight?.abort();const req=inflight=new AbortController();
      host.setAttribute("aria-busy","true");
      refresh.setAttribute("aria-disabled","true");
      rows.inert=true;
      if(!rows.firstChild)ui.detailLoading(rows,"读取存储状态");
      try{
        const data=await nodeAPI("/api/storage",{signal:req.signal},node);
        if(!live()||req!==inflight)return;
        if(data?.schema!==1)throw Error("当前节点不支持存储详情。");
        message.hidden=true;
        refresh.textContent="刷新存储状态";
        const positions=[...rows.querySelectorAll(".table-wrap")].map(n=>n.scrollLeft);
        const top=dialog.scrollTop,locate=!!focus;
        draw(data,rows);
        rows.querySelectorAll(".table-wrap").forEach((n,i)=>n.scrollLeft=positions[i]||0);
        rows.inert=false;
        if(!locate&&!host.hidden)dialog.scrollTop=top;
      }catch(e){
        if(!live()||req!==inflight||req.signal.aborted)return;
        if(e.status===403||$(".detail-pending",rows)){rows.replaceChildren();stamp.textContent="";}
        message.textContent=(rows.firstChild?"上次采样仅供参考。":"")+e.message;
        message.title=message.textContent;message.hidden=false;
        refresh.textContent="重新读取";
      }finally{
        if(req===inflight){host.removeAttribute("aria-busy");refresh.removeAttribute("aria-disabled");}
      }
    }
    load();
    return load;
  }
  return {attach,event,queueFields,names};
})();
