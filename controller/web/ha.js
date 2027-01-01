// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

"use strict";

const haUI=(()=>{
  const actions={join:"加入非投票成员",promote:"提升投票资格",replace:"替换投票成员",remove:"移除成员",transfer:"转移领导权"};
  const phases={preparing:"正在准备",prepared:"双方准备",installed:"已安装",done:"交接完成",cancelled:"已取消",checking:"正在核对",installing:"正在安装",switching:"交接中"};
  const methods={log:"日志追平",snapshot:"快照追平",delta:"增量复制",incremental:"增量复制",checking:"核对中",none:"无"};
  const titles={overview:"基本信息",members:"成员节点",data:"数据同步",logs:"复制日志",snapshot:"恢复快照",transfer:"角色交接",history:"操作历史"};
  const value=n=>Number.isFinite(n)?n.toLocaleString("zh-CN"):"—";
  const yes=x=>x===true?"是":x===false?"否":"—";
  const when=t=>nodeTime(t,true);
  const age=t=>Number.isFinite(t)?t+" 秒":"—";
  const phase=h=>phases[h?.phase]||h?.phase||"无进行中的交接";
  const groups=()=>managementGroups.filter(g=>["pair","raft"].includes(g.mode));
  const find=key=>groups().find(g=>g.key===key);
  const describe=g=>{
    const group=synchronization.groups.find(x=>x.mode===g.mode&&x.id===g.cluster_id);
    const rows=g.members.map(name=>nodeInfo(name,true));
    const leader=rows.find(x=>x.name===g.master),first=leader?.status||rows.find(x=>x.status)?.status;
    const ri=first?.raft_info||{},ha=first?.ha||{},pair=g.mode==="pair";
    const modern=rows.length>0&&rows.every(x=>x.status?.ha_schema>=2&&!x.unsafe);
    const sync=nodeSync(first,group);
    return {group,rows,leader,first,ri,ha,pair,modern,sync,write:!g.read_only&&!!leader&&!leader.unsafe};
  };
  const detailURL=(g,node,action)=>"/api/node?"+new URLSearchParams({node,path:"/api/"+action,group:g.key});
  const request=(g,node,action,fields,signal,headers)=>api(detailURL(g,node,action),{method:"POST",body:JSON.stringify(fields),headers,signal});
  let active,busy=false;
  function summaryRow(g){
    const {pair,rows,ri,ha,sync,write}=describe(g);
    const box=el("div",undefined,"ha-row"),title=el("div",undefined,"ha-title");
    title.append(el("strong",g.label),nodeFlag(...sync));
    const fields=[["主节点",g.master||"未确认"],["管理写入",write?"可写":"只读"]];
    if(pair){
      const second=g.master?rows.find(x=>x.name!==g.master):null;
      fields.push(["备节点",second?.name||"未确认"],["待同步",Number.isFinite(ha.pending)?value(ha.pending)+" 条":"—"],
        ["最早积压",age(ha.pending_seconds??(ha.pending===0?0:undefined))],["最近同步",when(ha.last_sync)]);
    }else fields.push(["在线投票成员",Number.isFinite(ri.voters)&&ri.peers_seen?value(ri.online_voters)+" / "+ri.voters:"—"],
      ["多数派要求",value(ri.required)],["剩余容错",ri.peers_seen&&Number.isFinite(ri.online_voters)&&ri.required?value(Math.max(0,ri.online_voters-ri.required)):"—"],["当前任期",value(ri.term)]);
    box.append(title);
    for(const [label,text] of fields){
      const col=el("div");col.append(el("small",label),el("span",text));box.append(col);
    }
    const link=nodeLink("集群详情",()=>open(g.key));link.setAttribute("aria-label",g.cluster_id+" 集群详情");
    if(g.reason)box.title=g.reason;
    box.append(link);box.dataset.cluster=g.key;
    return box;
  }
  function update(){
    const overview=$("#cluster-overview");
    if(!overview)return;
    const list=groups();
    overview.hidden=!list.length;
    for(const old of [...overview.children])if(!list.some(g=>g.key===old.dataset.cluster))old.remove();
    for(const g of list){
      const old=[...overview.children].find(node=>node.dataset.cluster===g.key),next=summaryRow(g);
      if(!old){overview.append(next);continue}
      if(old.textContent!==next.textContent||old.title!==next.title){
        old.title=next.title;old.replaceChildren(...[...next.children].slice(0,-1),old.lastElementChild);
      }
    }
    if(active?.host.isConnected&&active.dialog.open)active.refresh();
  }
  function setup(){
    const holder=el("section",undefined,"panel ha-summary");holder.id="cluster-overview";holder.hidden=true;
    holder.setAttribute("aria-label","集群概览");$("#content").append(holder);
  }
  function info(g,d,host){
    const {leader,ri,pair,rows,ha,modern,sync,write}=d;
    host.append(detailFacts([["运行模式",pair?"双节点主备":"Raft"],["数据同步",nodeFlag(...sync)],["当前主节点",g.master],["管理写入",write?"可写":"只读"],["只读原因",g.reason,true]],
      pair?[["角色代次",value(ha.generation)],["最近探测",nodeTime(ha.last_probe)],["最近成功复制",nodeTime(ha.last_replication)],["最后同步",nodeTime(ha.last_sync)]]:
      [["当前任期",value(ri.term)],["多数派已确认",yes(ri.quorum)],["投票成员",value(ri.voters)],["多数派要求",value(ri.required)],["在线投票成员",ri.peers_seen?value(ri.online_voters):"—"],["成员配置位置",value(ri.configuration_index)],["成员目录一致",yes(ri.directory_ok)]],
      [["协议状态",modern?"高可用协议 2":"节点离线或部分节点为旧协议"],["可用解析节点",rows.filter(x=>!x.unsafe&&x.status?.dns_ready===true).length+" / "+rows.length],["最近核对",nodeTime(synchronization.time)],["业务版本",value(leader?.status?.revision)]]));
    host.append(el("p",pair?"主节点本地提交后确认，尚未复制的变更有丢失风险。任一节点失联后停止管理写入。":"管理写入需要多数派确认。已验证的本地数据可在失去多数派时继续提供解析。","help"));
  }
  function raftActions(g,d,target,isCandidate){
    const bar=el("div",undefined,"nm-actions");
    if(!editable())return "—";
    function action(k,label){
      const b=button(label,()=>raftPreview(g.key,k,target.id));
      b.dataset.raft=k;
      b.disabled=!d.write||d.leader?.status?.ha_schema!==2||!target.id||k==="remove"&&target.voter&&d.ri.voters<=3;
      if(b.disabled)b.title=!d.write?"请等待可写主节点":"不能少于三个投票成员";
      bar.append(b);
    }
    if(isCandidate)action("join","加入");
    else if(g.master!==target.id){
      if(!target.voter){action("promote","升为投票成员");action("replace","替换");}
      action("remove","移除");
    }
    return bar.children.length?bar:"—";
  }
  function members(g,d,host,onlyTransfer=false){
    const {pair,ri,rows,modern}=d;
    if(!pair&&Array.isArray(ri.members)){
      const all=[...ri.members,...(ri.candidates||[]).filter(x=>!ri.members.some(m=>m.id===x.id)&&!nodeInfo(x.id,true).status?.retired)];
      const grid=overviewTable(["成员","Raft / API 地址","身份","状态","操作"],all.map(member=>{
        const v=rows.find(r=>r.name===member.id);
        const candidate=!ri.members.some(r=>r.id===member.id);
        const role=candidate?"已登记":member.id===g.master?"主节点":member.voter?"投票成员":"非投票成员";
        const address=el("div",member.address||"—");address.append(el("small",member.api||"—"));
        return [member.id,address,role,v?nodeFlag(...v.state):candidate?"等待加入":"未纳管",raftActions(g,d,member,candidate)];
      }));
      host.append(grid,el("p","新增节点需预先在各成员和控制器中登记。先以非投票身份加入，追平后再提升或替换。转移领导权请进入「角色交接」。","help"));
      return;
    }
    const data=rows.map(v=>{
      const a=v.status?.ha;
      const change=editable()&&pair&&a?.connected&&(a.primary!==v.name||v.sync[0]==="数据不一致")
        ?button("设为主节点",()=>switchPreview(v.name)):"—";
      if(change!=="—")change.disabled=!modern||busy||!!nodeReport?.running;
      return [v.name,nodeFlag(...v.role),v.version,nodeFlag(...v.state),onlyTransfer?phase(a):when(v.checked),change];
    });
    host.append(overviewTable(["节点","角色","版本","状态",onlyTransfer?"交接阶段":"最近核对","操作"],data));
    if(!modern)host.append(el("p","集群管理操作要求新版高可用接口，主备双方均需在线。","help"));
  }
  function synchronizationView(g,d,host){
    host.append(overviewTable(["节点","业务版本","解析已用业务版本","解析版本","同步状态","数据摘要"],d.rows.map(v=>{
      const s=v.status||{},hash=el("code",s.data_hash||"—");
      const h=el("details");h.append(el("summary",s.data_hash?.slice(0,12)||"未知"),hash,button("复制",()=>copyNodeField(hash)));
      return [v.name,value(s.revision),value(s.published_revision),s.dns_version?.split(":")[0],nodeFlag(...v.sync),h];
    })));
    const lines=[];
    for(const gateway of nodes.gateways){
      const gw=nodeInfo(gateway.name,false);
      for(const p of gw.peers){
        if(!g.members.includes(p.name))continue;
        const source=d.rows.find(v=>v.name===p.name)?.status;
        const applied=p.version===source?.dns_version&&p.policy_applied===source?.policy_version&&p.ready;
        lines.push([gw.name,p.name,p.version?.split(":")[0]||"—",gw.unsafe?"待核对":applied?"已应用":"待核对",p.identity_error||p.dns_reason||p.reason||"—"]);
      }
    }
    host.append(el("h3","网关应用情况"),overviewTable(["网关","后端","解析版本","快照","说明"],lines));
  }
  function logs(d,host){
    if(d.pair){
      host.append(overviewTable(["节点","同步方式","日志条数 / 空间","确认位置","积压","最早积压"],d.rows.map(v=>{
        const h=v.status?.ha||{};
        return [v.name,methods[h.sync_method]||h.sync_method||"—",value(h.log_entries)+" / "+nodeCapacity(h.log_bytes),value(h.checkpoint),value(h.pending),nodeTime(h.oldest_pending)];
      })));
      for(const v of d.rows){
        const h=v.status?.ha||{};
        host.append(detailFacts([["节点",v.name],["写入保护",yes(h.schema>=2?!!h.protected:h.protected)],["最近探测",nodeTime(h.last_probe)],["最近复制",nodeTime(h.last_replication)],["检查点摘要",h.checkpoint_hash,true],["探测 / 复制异常",h.probe_error||h.replication_error,true]]));
      }
    }else{
      host.append(overviewTable(["节点","最新日志","已提交","已投递","已落库","已发布","日志空间"],d.rows.map(v=>{
        const r=v.status?.raft_info||{};
        return [v.name,...["last_log_index","commit_index","applied_index","durable_index","published_index"].map(k=>value(r[k])),nodeCapacity(r.log_bytes)];
      })),overviewTable(["节点","日志条数","最近写入量","最近写入耗时","增量复制","发布时刻"],d.rows.map(v=>{
        const r=v.status?.raft_info||{};
        return [v.name,value(r.log_entries),nodeCapacity(r.write_bytes),Number.isFinite(r.write_us)?value(r.write_us)+" μs":"—",yes(r.incremental),nodeTime(r.published_at)];
      })),el("p","已投递仅表示 Raft 送达状态机。落库和索引发布分别按节点实际结果展示。","help"));
    }
  }
  async function conflicts(v){
    const d=recordModal(v.name+" · 恢复审计冲突",true,"wide"),host=el("div",undefined,"ha-detail nm-data");
    d.append(host);
    const data=await nodeAPI("/api/ha/audit-conflicts",{method:"POST",body:JSON.stringify({limit:20}),signal:controller(d).signal},v.name);
    if(!host.isConnected)return;
    const digest=text=>{const box=el("details"),content=el("code",text);box.append(el("summary",text?.slice(0,12)||"—"),content,button("复制",()=>copyNodeField(content)));return box};
    host.append(el("p","显示本节点最近 20 条不一致的审计摘要。请核对原操作和快照来源。","help"),
      overviewTable(["时间","操作 ID","业务版本","来源","本地摘要","恢复摘要"],(data.items||[]).map(r=>[nodeTime(r.at>1e11?r.at/1000:r.at),r.id,r.revision,r.source,digest(r.local_hash),digest(r.remote_hash)])));
  }
  function snapshots(d,host){
    host.append(overviewTable(["节点","最近快照","快照空间",d.pair?"传输进度":"快照耗时","状态"],d.rows.map(v=>{
      const h=d.pair?v.status?.ha:v.status?.raft_info;
      return [v.name,nodeTime(d.pair?h?.last_snapshot:h?.snapshot_at),nodeCapacity(h?.snapshot_bytes),h?.transfer_total?nodeCapacity(h.transfer_bytes||0)+" / "+nodeCapacity(h.transfer_total):h?.snapshot_ms?value(h.snapshot_ms)+" ms":"—",h?.snapshot_error||h?.task_error||(v.status?.disk_low||h?.disk_low?"空间不足":h?.recovering?"恢复中":v.unsafe||v.status?.ha_schema!==2?"待核对":"无异常")];
    })),el("p","集群快照用于复制追赶和交接。定时业务备份请在「备份与恢复」查看。","help"));
  }
  function recoveryActions(d,host){
    if(!editable()||!d.pair)return;
    const bar=el("div",undefined,"nm-actions");
    for(const v of d.rows)if(v.status?.ha_schema>=2)bar.append(button(v.name+" · 审计冲突 "+value(v.status.recovery_conflict_count),()=>conflicts(v)));
    if(bar.children.length)host.append(bar);
  }
  function transferOptions(g,d,host,excluded=[],select=id=>raftPreview(g.key,"transfer",id)){
    host.append(el("p","当前主节点 · "+(g.master||"未确认")+"。仅列出其他投票成员"+(excluded.length?"，已排除本次维护节点":"")+"。提交前由主节点复核成员身份和同步状态。","help"));
    const voters=(d.ri.members||[]).filter(m=>m.voter&&m.id!==g.master&&!excluded.includes(m.id));
    if(!voters.length){host.append(el("p","当前没有可选的投票成员，请核对集群成员及节点状态。","help"));return;}
    const rows=voters.map(m=>{
      const v=d.rows.find(r=>r.name===m.id),s=v?.status;
      const reason=!d.write?"等待可写主节点":d.leader?.status?.ha_schema!==2?"主节点协议不支持":!v||v.unsafe?"节点状态待核对":
        s.storage_healthy===false?"存储异常":s.dns_ready!==true||s.paused?"解析未就绪":
        s.revision!==d.leader.status.revision||s.published_revision!==s.revision||s.data_hash!==d.leader.status.data_hash?"数据尚未追平":"";
      const action=button(actions.transfer,()=>select(m.id));
      action.disabled=!!reason||busy||!!nodeReport?.running;action.title=reason||"预览转移至 "+m.id;
      return [m.id,reason||nodeFlag(...v.state),value(s?.revision),value(s?.published_revision),...(editable()?[action]:[])];
    });
    host.append(overviewTable(["目标节点","状态","业务版本","解析已用业务版本",...(editable()?["操作"]:[])],rows));
  }
  function maintenanceTransfer(g,names,review,parent){
    const options=el("details",undefined,"ha-detail nm-data nm-transfer-options"),targets=el("div");
    options.append(el("summary","先转移领导权 · "+g.cluster_id),targets);
    options.ontoggle=()=>{
      if(!options.open)return;
      const current=find(g.key);
      targets.replaceChildren();
      if(!current||current.master!==g.master){targets.append(el("p","主节点已变化，请重新预览维护影响。","zone-warning"));return;}
      transferOptions(current,describe(current),targets,names,id=>{
        const form=parent?.querySelector("[name=reason]");
        review.addEventListener("close",()=>{
          if(form?.isConnected&&parent.open&&page==="nodes"){
            if(!$(".nm-transfer-hint",parent))$(".dialog-actions",parent).before(el("p","已保留维护设置。请核对领导权转移结果，再重新预览维护影响。","help nm-transfer-hint"));
            raftPreview(g.key,"transfer",id);
          }
        },{once:true});
        review.close();
      });
    };
    review.append(options);
  }
  function transfer(g,d,host){
    if(!d.pair)return transferOptions(g,d,host);
    members(g,d,host,true);
    const v=d.rows.find(x=>x.status?.ha?.can_resume||x.status?.ha?.can_cancel)||d.rows.find(x=>x.status?.ha?.task);
    const h=v?.status?.ha;
    if(!h?.task)return;
    host.append(detailFacts([["任务 ID",h.task.id,true],["交接目标",h.task.target],["交接代次",h.task.generation],["当前阶段",phase(h)],["最近错误",h.task_error]]));
    if(editable()){
      const bar=el("div",undefined,"nm-actions");
      if(h.can_resume)bar.append(button("续接交接",()=>resume(g,v,false)));
      if(h.can_cancel)bar.append(button("取消交接",()=>resume(g,v,true),"danger"));
      host.append(bar);
    }
  }
  function open(key,initial="overview"){
    const g=find(key);if(!g)return;
    const dialog=recordModal(g.cluster_id+" · 集群详情",false,"wide"),nav=el("div",undefined,"record-tabs ha-tabs ui-segments"),host=el("div",undefined,"nm-data ha-detail");
    let tab=initial,stamp="";
    function refresh(force=false){
      if(!dialog.open||!host.isConnected||tab==="history"&&!force||!force&&host.contains(document.activeElement))return;
      const current=find(key);
      if(!current){host.replaceChildren(el("p","当前管理对象已改变，请重新打开窗口。","help"));return}
      const d=describe(current);
      const sig=JSON.stringify([tab,current,d.rows.map(x=>[x.checked,x.expired,x.status?.revision]),summary.live_at]);
      if(!force&&stamp===sig)return;
      stamp=sig;
      const expanded=[...host.querySelectorAll("details")].map(x=>x.open);
      host.replaceChildren();
      if(tab==="overview")info(current,d,host);
      if(tab==="members")members(current,d,host);
      if(tab==="data")synchronizationView(current,d,host);
      if(tab==="logs")logs(d,host);
      if(tab==="snapshot"){snapshots(d,host);recoveryActions(d,host)}
      if(tab==="transfer")transfer(current,d,host);
      if(tab==="history"){
        const select=recordSelect("成员","member",current.members.map(x=>[x,x])),list=el("div");
        const show=()=>{list.replaceChildren();nodeCommands.history($("select",select).value,list)};
        select.onchange=show;host.append(select,list);show();
      }
      if(!force)[...host.querySelectorAll("details")].forEach((x,i)=>x.open=!!expanded[i]);
    }
    function select(k){
      tab=k;for(const x of nav.children){x.setAttribute("aria-current",x.dataset.tab===tab?"page":"false")}
      refresh(true);
    }
    for(const [k,label] of Object.entries(titles)){const b=button(label,()=>select(k));b.dataset.tab=k;nav.append(b)}
    dialog.append(nav,host);active={host,dialog,refresh};select(initial);
    dialog.addEventListener("close",()=>{if(active?.host===host)active=null},{once:true});
  }

  function controller(d){
    const guard=new AbortController();
    d.addEventListener("close",()=>guard.abort(),{once:true});
    return guard;
  }
  async function submit(g,node,op,fields,d,status,headers){
    if(busy||!d.open||!editable())return;
    busy=true;
    const owner=user,guard=controller(d);
    const current=()=>owner===user&&d.open&&!guard.signal.aborted;
    const abort=e=>{if(busy)e.preventDefault()};
    d.addEventListener("cancel",abort);
    const buttons=[...d.querySelectorAll("button,input,select")];for(const b of buttons)b.disabled=true;
    status.textContent="正在提交 · 操作 ID "+fields.id;
    let tick;
    if(op.startsWith("ha/"))tick=setInterval(()=>{
      const phaseList=g.members.map(name=>name+" "+phase(nodeInfo(name,true).status?.ha));
      if(current())status.textContent=phaseList.join(" · ")+" · "+fields.id;
    },600);
    try{
      let out=await request(g,node,op,fields,undefined,headers);
      for(let i=0;i<4&&current()&&["running","unknown","timeout"].includes(out.result);i++){
        await new Promise(resolve=>setTimeout(resolve,900));
        if(current())out=await nodeOp("receipt",{id:out.id||fields.id});
      }
      if(!current())return;
      const good=out.result==="success",text=out.message||nodeResults[out.result]||"请核对操作回执";
      if(good){d.close();notice(text,true)}
      else status.textContent=text+" · "+(out.id||fields.id)+"，请在「操作进度」核对。";
    }catch(e){if(current())status.textContent=e.message+" · "+fields.id+"。请先核对原操作记录。"}
    finally{
      clearInterval(tick);busy=false;d.removeEventListener("cancel",abort);
      if (current()) {
        for (const b of buttons) {
          if (b.matches(".dialog-close") || ["关闭","取消"].includes(b.textContent)) b.disabled=false;
        }
      }
      if(user===owner){await updateSynchronization();if(page==="nodes")await refresh({background:true,force:true})}
    }
  }
  function hold(d,title,fn){
    const guard=controller(d);
    const button=recordHoldButton(title,()=>void fn().catch(e=>notice(e.message)),guard.signal);
    button.classList.add("primary");return button;
  }
  function resume(g,v,cancel){
    const h=v.status.ha;
    const d=recordModal(cancel?"取消交接":"续接交接",true,"center"),status=el("p",undefined,"help");
    const body={id:h.task.id,task_fingerprint:h.task_fingerprint};
    const controls=el("div",undefined,"dialog-actions");
    controls.append(button("关闭",()=>d.close()),hold(d,cancel?"长按 3 秒取消交接":"长按 3 秒续接",()=>submit(g,v.name,cancel?"ha/cancel":"ha/resume",body,d,status)));
    d.append(el("p",cancel?"仅允许双方均未安装数据时撤销准备。":"按原任务继续交接，保留已确认的覆盖方向。","zone-warning"),
      detailFacts([["操作 ID",h.task.id,true],["目标节点",h.task.target],["交接代次",h.task.generation]]),status,controls);
  }
  async function raftPreview(key,action,target){
    if(!editable()||busy||nodeReport?.running)return;
    const g=find(key);if(!g)return;
    const d=recordModal(actions[action]+" · "+target,true),area=el("div",undefined,"nm-data"),noticeBox=el("p",undefined,"help"),controls=el("div",undefined,"dialog-actions");
    const guard=controller(d),owner=user;
    const q={id:newID(),target,action},node=g.master;
    if(action==="replace"){
      const all=(describe(g).ri.members||[]).filter(m=>m.voter&&m.id!==node);
      const pick=recordSelect("选择被替换的原投票成员","replace",[["","请选择"],...all.map(m=>[m.id,m.id])]);
      pick.onchange=()=>{q.replace=$("select",pick).value;q.id=newID();load()};d.append(pick);
      ui.drawerDraft(d,()=>$("select",pick).value);
    }
    d.append(area,noticeBox,controls);
    let rev=0;
    async function load(){
      const version=++rev;
      area.replaceChildren();controls.replaceChildren(button("关闭",()=>d.close()));noticeBox.textContent="";
      if(action==="replace"&&!q.replace)return;
      try{
        const res=await request(g,node,"cluster/preview",q,guard.signal);
        if(!d.open||version!==rev||user!==owner||!area.isConnected)return;
        area.append(detailFacts([["当前主节点",node],["目标",target],["预览有效至",nodeTime(res.expires_at)],["操作",actions[action]],["影响",res.description,true]]));
        if(q.replace)area.append(el("p","新成员 "+target+" 追平并取得投票资格后，移除 "+q.replace+"。","zone-warning"));
        for(const note of res.warnings||[])area.append(el("p",note,"zone-warning"));
        if(!res.token)throw Error(res.reason||"当前无法执行此变更");
        controls.append(hold(d,"长按 3 秒"+actions[action],()=>submit(g,node,"cluster/apply",{...q,token:res.token},d,noticeBox)));
      }catch(e){if(d.open&&version===rev&&e.name!=="AbortError")noticeBox.textContent=e.message}
    }
    await load();
  }
  function transferTo(name){
    const g=groups().find(x=>x.members.includes(name));
    if(g?.mode==="raft")return raftPreview(g.key,"transfer",name);
    return switchPreview(name);
  }
  async function switchPreview(node){
    if(!editable()||busy||nodeReport?.running)return;
    const g=groups().find(x=>x.mode==="pair"&&x.members.includes(node));
    if(!g||!describe(g).modern)throw Error("主备双方需在线且使用新版交接协议");
    const owner=user,origin=page;busy=true;
    let initial;
    try{initial=await request(g,node,"ha/preview",{target:node,page:1,size:25})}
    finally{busy=false}
    if(owner!==user||page!==origin)return;
    const d=$("#ha-switch"),box=$("#ha-switch-preview"),cancel=$("#ha-switch-cancel"),guard=controller(d);
    const status=el("p",initial.reason||"","help"),members=initial.nodes||[];
    if(members.length!==2||initial.schema!==2||!initial.token)throw Error(initial.reason||"主备交接预览不可用，请核对节点版本和身份");
    const other=members.find(x=>x.name!==node)?.name;
    const compare=(label,values)=>[label,...values.map(v=>values[0]===values[1]?v:el("strong",v,"nm-change"))];
    const labels={records:"域名记录",common:"常用记录",blocks:"域名屏蔽",sources:"来源规则",policies:"域名策略",views:"解析视图",zones:"解析区域",groups:"上游组",forwards:"条件转发"};
    const header=el("div",undefined,"ha-detail nm-data");
    const rows=[compare("角色",members.map(x=>x.primary===x.name?"主节点":"备节点")),compare("业务版本",members.map(x=>x.revision)),
      compare("解析版本",members.map(x=>initial.dns_revisions?.[x.name]??"—")),compare("数据摘要",members.map(x=>x.hash)),compare("回执摘要",members.map(x=>x.receipt_hash||"—"))];
    const counts=el("details"),titles=["对比项目",...members.map(x=>x.name)];
    const numbers=Object.entries(labels).map(([key,label])=>compare(label,members.map(x=>initial.counts?.[x.name]?.[key]??"—")));
    const different=numbers.filter(row=>row.slice(1).some(v=>v instanceof Node)).length;
    counts.append(el("summary",different?"各类数据数量 · "+different+" 项不同":"各类数据数量一致"),overviewTable(titles,numbers));
    counts.open=different>0;
    header.append(overviewTable(titles,rows),counts);
    const numerical=!initial.can_switch&&!initial.can_force?"暂时无法交接，请核对以下状态。":initial.force?"保留 "+node+" 的业务数据并覆盖 "+other+"。双方会先保存恢复快照。":"数据一致，确认交接后 "+node+" 成为主节点。";
    box.replaceChildren(el("p",numerical,initial.force?"zone-warning":"help"),header);
    if(initial.expires)box.append(el("p","预览有效至 "+nodeTime(initial.expires),"help"));
    if(initial.total||initial.changes?.length)diffBox(g,node,initial,box,guard.signal);
    const fields={target:node,id:newID()};
    for(const key of ["expected","result_hash","receipt_hash","force","revision","dns_revision","generation","token"])if(initial[key]!=null)fields[key]=initial[key];
    const input=field("输入要保留数据的主节点名称","target"),text=$("input",input);
    if(initial.force)box.append(input);
    box.append(status);
    const permitted=initial.force?initial.can_force:initial.can_switch;
    const execute=async()=>{
      if(!permitted||owner!==user||initial.force&&text.value!==node||apply.disabled)return;
      await submit(g,node,"ha/switch",fields,d,status,initial.force?{"X-HM-Confirm-Primary":encodeURIComponent(node)}:{});
    };
    const apply=initial.force?hold(d,"长按 3 秒覆盖",execute):button("确认切换",execute,"primary");
    apply.id="ha-switch-apply";
    if(initial.force){apply.classList.remove("primary");apply.classList.add("danger")}
    $("#ha-switch-apply").replaceWith(apply);
    apply.disabled=!permitted||!!initial.force;
    text.oninput=()=>{apply.disabled=!permitted||text.value!==node};
    if(!permitted&&!status.textContent)status.textContent="暂不具备交接资格，请先核对同步状态。";
    const close=$("#ha-switch-close");
    cancel.disabled=close.disabled=false;
    cancel.onclick=close.onclick=()=>{if(!busy)d.close()};
    d.oncancel=null;
    const heading=$("#ha-switch-title");
    heading.tabIndex=-1;
    ui.drawer(d,"wide");motion.open(d);heading.focus({preventScroll:true});d.scrollTop=0;syncMessageSurface();
    if(initial.force)ui.drawerDraft(d,()=>text.value);
  }
  function diffBox(g,target,initial,box,signal){
    const types={record:"域名记录",common_record:"常用记录",block:"域名屏蔽",policy:"域名策略",source_rule:"来源规则",source_default:"来源默认动作",zone:"解析区域",view:"解析视图",group:"上游组",forward:"条件转发",bootstrap_dns:"引导 DNS"};
    const bar=el("div",undefined,"nm-toolbar"),host=el("div",undefined,"ha-detail nm-data");
    const category=recordSelect("分类","category",[["","全部"],...(initial.categories||[]).map(k=>[k,types[k]||k])]);
    const action=recordSelect("操作","action",[["","全部"],["add","新增"],["change","修改"],["remove","删除"]]);
    const q={target,token:initial.token,query:"",page:1,size:25};
    let revision=0,delay,requester;
    const search=searchBox("搜索名称、内容","",value=>{q.query=value;restart()});
    category.onchange=action.onchange=()=>{q.category=$("select",category).value;q.action=$("select",action).value;restart()};
    const exportButton=DNSForms.action("导出差异",async live=>{
      const task=revision;
      exportButton.disabled=true;
      try{
        const base={...q,page:1,size:100},all=[];
        do{
          const data=await request(g,target,"ha/preview",base,signal);
          if(!live()||revision!==task)return;
          if(!data.changes?.length&&all.length<data.total)throw Error("差异分页不完整，请重新预览");
          all.push(...(data.changes||[]));
          if(all.length>=data.total)break;
          base.page++;
        }while(!signal.aborted);
        if(!signal.aborted&&all.length)return DNSForms.download("node-diff",all,q.category||q.action||q.query?"filtered":"all",all.length);
      }finally{if(revision===task)exportButton.disabled=false}
    });
    bar.append(search,category,action,exportButton);
    box.append(el("h3","差异明细 · "+initial.total+" 项"),bar,host);
    const pager=simplePager("主备差异明细",host,page=>load(page));
    const feedback=el("div");
    box.append(feedback,pager.element);
    function restart(){
      revision++;requester?.abort();clearTimeout(delay);exportButton.disabled=true;exportButton.toggleAttribute("data-export-empty",true);
      pager.busy(true);host.inert=true;
      delay=setTimeout(()=>load(1),300);
    }
    function draw(d){
      exportButton.textContent=DNSForms.scopeLabel(q.category||q.action||q.query?"filtered":"all",d.total,"项");
      exportButton.disabled=!d.total;
      exportButton.toggleAttribute("data-export-empty",!d.total);
      const pages=Math.max(1,Math.ceil(d.total/q.size));
      pager.update(q.page,q.page<pages,"第 "+q.page+" / "+pages+" 页 · "+d.total+" 项");
      const parts=(d.changes||[]).map(x=>{
        const item=el("details",undefined,"ha-difference");
        const kind=x.before==null?"新增":x.after==null?"删除":"修改";
        const name=x.after?.name||x.before?.name||x.after?.suffix||x.before?.suffix||x.after?.cidr||x.before?.cidr||x.id;
        item.append(el("summary",[types[x.kind]||x.kind,kind,name].filter(Boolean).join(" · ")));
        item.addEventListener("toggle",()=>{
          if(item.open&&item.children.length===1)item.append(auditDetails.diff(x.before,x.after,false,["覆盖前","覆盖后"]));
        });
        return item;
      });
      host.replaceChildren(...parts);
      if(parts.length<=3)for(const item of parts)item.open=true;
    }
    async function load(page){
      requester?.abort();requester=new AbortController();const seq=++revision;
      pager.busy(true);host.inert=true;
      try{
        const data=await request(g,target,"ha/preview",{...q,page},requester.signal);
        if(seq!==revision||!host.isConnected)return;
        q.page=page;
        feedback.replaceChildren();draw(data);host.inert=false;
      }catch(e){
        if(e.name==="AbortError"||seq!==revision||!host.isConnected)return;
        ui.detailError(feedback,e.message,()=>load(page));
      }
    }
    signal.addEventListener("abort",()=>{requester?.abort();clearTimeout(delay)},{once:true});
    draw(initial);
  }
  return {setup,update,open,transferTo,maintenanceTransfer,raftPreview,switchPreview};
})();
