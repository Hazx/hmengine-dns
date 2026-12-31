// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

"use strict";

// 资源与通信趋势复用同一个绘图区。换条件时标明旧图来源，普通轮询不清空内容。
function nodeTrendPlot(plot){
  let chart,identity="",selection="",displayed="",source="",minutes,mount;
  const overlay=el("div",undefined,"node-trend-cover");
  overlay.setAttribute("role","status");
  plot.append(overlay);
  function reset(){
    chart?.destroy();chart=null;identity=displayed=source="";
    plot.replaceChildren(overlay);
  }
  function prepare(target,tag,period,caption,unit){
    const next=JSON.stringify([target,tag]);
    minutes=Number(period);
    mount=()=>{
      if(next!==identity){
        reset();identity=next;
        chart=createTrendChart([{name:target,colorIndex:0}],tag,caption,unit);
        plot.prepend(chart.panel);
      }
      source=target+" · "+caption+" · "+overviewRangeLabel(minutes*60000);
    };
    if(!chart)mount();
    selection=JSON.stringify([target,tag,period]);
    chart.panel.inert=selection!==displayed;
    overlay.hidden=!chart.panel.inert;
    if(!overlay.hidden){
      overlay.classList.toggle("dx-shimmer",!displayed);
      overlay.replaceChildren();
      if(displayed)overlay.append(el("span","切换中，图中仍为 "+source));
      overlay.setAttribute("aria-label",overlay.textContent||"读取"+caption+"趋势");
    }
    plot.setAttribute("aria-busy","true");
  }
  function render(target,tag,data,points,stats,scale=1){
    mount();
    const interval=data.interval_ms||10000;
    const last=points.at(-1);
    const series={points,currentLabel:"暂无采样"};
    // 旧接口没有统计摘要及断点，只能从返回的原始点判断。
    if(!stats){
      const used=points.filter(p=>!p.missing);
      const peak=used.reduce((a,b)=>!a||b.v>a.v?b:a,null);
      if(points.length<600)points.forEach((p,i)=>{
        if(i&&p.t-points[i-1].t>=2*interval)p.break_before=true;
      });
      stats={current:last&&!last.missing&&!(data.now-last.t>=2*interval)?last.v:null,
        peak:peak?.v,peak_time:peak?.t,average:used.length?used.reduce((n,x)=>n+x.v,0)/used.length:null};
    }
    for(const key of ["peak","average","current"])series[key]=Number.isFinite(stats[key])?stats[key]/scale:null;
    if(!last||last.missing||stats.stale)series.current=null;
    series.peak_time=stats.peak_time;
    if(scale!==1)for(const point of points)if(!point.missing)point.v/=scale;
    chart.update({start:points[0]?.t,end:last?.t,window_ms:minutes*60000,interval_ms:interval,charts:{[tag]:{[target]:series}}});
    displayed=selection;chart.panel.inert=false;overlay.hidden=true;
  }
  function failed(error){
    if(error.status===403)reset();
    if(displayed&&displayed===selection)return true;
    overlay.hidden=false;overlay.classList.remove("dx-shimmer");overlay.removeAttribute("aria-label");
    overlay.replaceChildren(el("span",displayed?"读取失败，图中仍为 "+source:error.message||"趋势读取失败"));
    return false;
  }
  return {prepare,render,failed,reset};
}

const nodeTools=(()=>{
  const refs=()=>[...nodes.backends.map(n=>nodeInfo(n.name,true)),...nodes.gateways.map(n=>nodeInfo(n.name,false))];
  const cap=nodeCapacity;
  const fmt=n=>Number.isFinite(n)?n.toLocaleString("zh-CN",{maximumFractionDigits:2}):"—";
  const cut=s=>s?s.slice(0,12):"—";
  const phase=x=>({prepared:"已冻结，等待安装",installed:"已安装，等待交接",done:"交接完成"})[x]||x||"—";
  const box=()=>$("#node-details");
  let current;
  function versions(){
    const d=recordModal("节点版本一致性",false,"wide"),all=refs();
    for(const backend of [true,false]){
      const list=all.filter(x=>x.backend===backend);if(!list.length)continue;
      const mixed=new Set(list.map(x=>x.status?.version).filter(Boolean)).size>1;
      const diff=list.some(x=>list.some(y=>x.version===y.version&&x.status?.build_id&&y.status?.build_id&&x.status.build_id!==y.status.build_id));
      const missing=list.some(x=>!x.status?.build_id||x.unsafe);
      d.append(el("h3",(backend?"后端节点":"网关节点")+" · "+(mixed?"混合版本":diff?"同版本构建不同":missing?"部分信息缺失":"版本和构建一致")));
      d.append(table(["节点","版本","程序摘要","节点协议","策略协议"],list.map(v=>[v.name,v.version,cut(v.status?.build_id),v.status?.node_schema===1?"支持":"需核对",v.status?.policy_schema===1?"支持":"需核对"])));
    }
    d.append(el("p","控制器 "+summary.controller_version+" · 仅比较同组件的版本和程序摘要。混合版本期间请核对协议支持。","help"));
  }
  function resources(host,name){
    const nav=el("div",undefined,"nm-toolbar"),facts=el("div"),plot=el("div");
    const options={cpu_percent:["CPU 使用率","%"],rss_bytes:["进程常驻内存","MB"],heap_bytes:["Go 堆内存","MB"],goroutines:["Goroutine","个"],gc_p95_us:["GC 暂停 P95","μs"],fd_count:["文件描述符","个"]};
    const metric=recordSelect("指标","stat",Object.entries(options).map(([key,[title]])=>[key,title]),"heap_bytes");
    const minutes=recordSelect("统计范围","period",[[15,"15 分钟"],[30,"30 分钟"],[60,"1 小时"],[180,"3 小时"],[360,"6 小时"],[720,"12 小时"],[1440,"24 小时"]],"60");
    const note=el("p","进程 CPU 以一个逻辑核为 100%。容器上限仅在可读取限额时显示。","help");
    const status=el("span",undefined,"help"),retry=button("重新读取",()=>draw());
    status.setAttribute("role","status");retry.hidden=true;
    const feedback=el("div",undefined,"node-read-feedback");
    feedback.append(status,retry);
    nav.append(metric,minutes);
    plot.className="node-trend";facts.className="node-resource-facts";
    host.append(nav,feedback,facts,plot,note);
    ui.detailLoading(facts,"读取运行指标");
    const trend=nodeTrendPlot(plot);
    let timer,request,serial=0;
    function pause(){clearTimeout(timer);request?.abort();serial++;}
    function stop(){pause();trend.reset();observer.disconnect();}
    const observer=new MutationObserver(()=>{if(!host.isConnected)stop();});observer.observe(document.body,{subtree:true,childList:true});
    async function draw(){
      clearTimeout(timer);if(!host.isConnected)return stop();if(host.hidden)return;if(document.hidden){timer=setTimeout(draw,10000);return;}
      const id=++serial,k=$("select",metric).value,m=Number($("select",minutes).value);
      const title=name||"控制器",[caption,unit]=options[k],tag="node-"+k;
      trend.prepare(title,tag,m,caption,unit);
      retry.disabled=true;
      try{
        request?.abort();request=new AbortController();
        const data=await api("/api/node-resources?"+new URLSearchParams({node:name,minutes:m,metric:k}),{signal:request.signal});
        if(id!==serial||!host.isConnected)return;
        const samples=data.samples||[],last=samples.at(-1);
        const stale=data.stats?.stale??(last&&data.now-last.time>=2*data.interval_ms);
        const r=data.resources||(!stale&&last?.values)||{};
        const v=name&&!stale&&last?.values?nodeInfo(name,!!nodes.backends.find(x=>x.name===name)).sample?.metrics:null;
        const fields=[["CPU（单核 %）",fmt(r.cpu_percent)],["RSS",cap(r.rss_bytes)],["Go 堆",cap(r.heap_bytes)],["Goroutine",fmt(r.goroutines)],
          ["GC 次数",fmt(r.gc_count)],["GC 暂停 P95 上界",Number.isFinite(r.gc_p95_us)?fmt(r.gc_p95_us)+" μs":"—"],
          ["文件描述符",r.fd_count==null?"—":fmt(r.fd_count)+" / "+fmt(r.fd_limit)],["Go 并行度",fmt(r.gomaxprocs)],["容器 CPU 限额",r.cgroup_cpu_cores?fmt(r.cgroup_cpu_cores)+" 核":"—"],["容器内存限额",cap(r.cgroup_memory_bytes)]];
        if(name)fields.push(["正在处理的请求",fmt(v?.inflight)],["并发占用 · "+(nodes.backends.some(x=>x.name===name)?"上游请求":"转发与预刷新"),v?.slots_limit?fmt(v.slots_used)+" / "+fmt(v.slots_limit)+" · "+usagePercent(v.slots_used/v.slots_limit):"—"]);
        if(!name)fields.push(["程序版本",data.version],["构建标识",cut(data.build_id)]);
        engineUI.liveFacts(facts,fields);
        retry.hidden=true;
        status.textContent=last?(stale?"采样已过期 · ":Number.isFinite(last.values?.[k])?"最近采样 ":"当前指标缺采 · ")+beijingClock.format(last.time):"当前时段暂无采样";
        const points=samples.map(p=>({t:p.time,v:p.values?.[k],missing:!Number.isFinite(p.values?.[k]),break_before:p.break_before}));
        trend.render(title,tag,data,points,data.stats,unit==="MB"?1048576:1);
      }catch(e){
        if(id!==serial||!host.isConnected||e.name==="AbortError")return;
        if(e.status===403)delete facts.dataset.fields;
        if(e.status===403||$(".detail-pending",facts))facts.replaceChildren();
        status.textContent=trend.failed(e)?"读取失败，保留上次采样。":"读取失败";
        retry.hidden=false;
      }finally{
        if(id===serial&&host.isConnected){
          plot.removeAttribute("aria-busy");retry.disabled=false;
          timer=setTimeout(draw,10000);
        }
      }
    }
    minutes.onchange=metric.onchange=draw;draw();
    return {pause,resume:draw};
  }
  function controller(){
    const d=recordModal("控制器运行指标"),host=el("div");d.append(host);resources(host,"");
  }
  function facts(host,rows){
    const key=JSON.stringify(rows.map(x=>x[0]));
    if(host.dataset.layout!==key){
      host.dataset.layout=key;
      const list=el("dl",undefined,"node-facts");
      for(const [label,,copy] of rows){
        const dd=el("dd"),value=el(copy?"code":"span");dd.append(value);
        if(copy)dd.append(button("复制",()=>copyNodeField(value)));
        list.append(el("dt",label),dd);
      }
      host.replaceChildren(list);
    }
    host.querySelectorAll("dd").forEach((dd,i)=>{
      const v=String(rows[i][1]??"—"),cell=dd.firstElementChild;
      if(cell.textContent!==v)cell.textContent=v;
      if(dd.lastElementChild!==cell)dd.lastElementChild.hidden=v==="—";
    });
  }
  function ruleText(peer){
    if(peer.policy_error)return "访问策略 · "+peer.policy_error;
    if(peer.block_error)return "域名屏蔽 · "+peer.block_error;
    if(!peer.healthy)return "心跳未恢复";
    if(peer.policy_pending||peer.block_pending)return "待同步";
    if(!peer.policy_applied||!peer.block_applied)return "未完整报告";
    return "已同步";
  }
  function update(){
    if(!current||!box().open)return;
    const {backend,name,key,host}=current,v=nodeInfo(name,backend),s=v.status||{},ha=s.ha,m=v.sample?.metrics||{},a=s.resolution||{};
    if(key==="engine"){engineUI.facts(host,m.engine||s.engine,backend);return}
    if(["metrics","history","storage","communication"].includes(key))return;
    if(key==="peers"||key==="rules"){
      const rows=v.peers.map(p=>key==="peers"?[p.name,p.program_version||"—",p.healthy?"正常":"失联",p.ready==null?"未知":p.ready?"是":"否",nodeTime(p.last_success,true),nodeTime(p.checked,true),p.identity_error||p.dns_reason||p.reason||p.error||"—"]:
        [p.name,ruleText(p),cut(p.policy_version)+" / "+cut(p.policy_applied),nodeTime(p.policy_updated,true),cut(p.block_version)+" / "+cut(p.block_applied),nodeTime(p.block_updated,true)]);
      const headers=key==="peers"?["后端","版本","心跳","就绪","最后成功","最后检查","原因"]:["后端","同步状态","访问策略 · 目标 / 已用","应用时间","域名屏蔽 · 目标 / 已用","应用时间"];
      const sig=JSON.stringify(rows);
      if(host.dataset.rows!==sig){host.dataset.rows=sig;const previous=$(".table-wrap",host)?.scrollLeft||0;
        const grid=table(headers,rows);host.replaceChildren(grid);grid.scrollLeft=previous;
        for(const [i,row] of [...grid.querySelectorAll("tbody tr")].entries()){
          const peer=v.peers[i];
          if(key==="peers"){row.cells[4].title=nodeTime(peer.last_success);row.cells[5].title=nodeTime(peer.checked);}
          else{row.cells[2].title=[peer.policy_version,peer.policy_applied].filter(Boolean).join(" / ");row.cells[4].title=[peer.block_version,peer.block_applied].filter(Boolean).join(" / ");}
        }}
      return;
    }
    let rows=[];
    if(key==="basic"){
      const target=[...nodes.backends,...nodes.gateways].find(n=>n.name===name);
      rows=[["管理对象",v.cluster],["管理地址",target?.url],["程序版本",s.version],
        ["启动时间",nodeTime(m.started_at)],["运行时长",Number.isFinite(m.uptime_seconds)?uptime(m.uptime_seconds):"—"],["运行状态",v.state[0]],["状态采集",nodeTime(v.checked)],["最近成功采样",nodeTime(summary.last_success?.[name])],
        ["异常与提示",v.reasons.join("\n")||"—"]];
      if(backend){
        const g=managementGroups.find(g=>g.members.includes(name));
        rows.push(["DNS 解析",!v.status?"未知":s.paused?"暂停":s.storage_healthy===false?"存储异常":s.dns_ready===false?"解析未就绪":"提供服务"],["写入资格",v.unsafe||!g?"未知":!g.read_only&&g.master===name?"可写":"只读"],["审计待转存",s.audit_pending]);
        if(s.maintenance)rows.push(["维护原因",s.maintenance.reason],["维护操作员",s.maintenance.actor],["开始时间",recordTime(s.maintenance.since)],["预计恢复",recordTime(s.maintenance.until)],["自动恢复",s.maintenance.auto?"开启":"关闭"]);
      }else rows.push(["心跳间隔",s.heartbeat_seconds?s.heartbeat_seconds+" 秒":"—"],["故障缓存模式",s.outage==null?"未知":s.outage?"开启":"关闭"]);
    }
    if(key==="basic")rows.push(["程序 SHA-256",s.build_id,true]);
    if(key==="ha"){
      const peer=ha&&nodeInfo(ha.peer,true).status;
      rows=[["运行模式",v.mode],["角色",v.role[0]],["当前主节点",ha?.connected===false?"无可写主节点":s.master||"—"],["业务版本",s.revision],["完整解析版本",s.dns_version,true],["数据摘要",s.data_hash,true],["同步状态",v.sync[0]],["只读原因",v.reason||"—"]];
      if(ha)rows.push(["确认的主节点",ha.primary],["角色代次",ha.generation],["对端",ha.peer],["对端连接",ha.connected?"正常":"失联"],["对端业务版本",ha.peer_revision],["对端解析版本",peer?.dns_version,true],["对端摘要",peer?.data_hash,true],["摘要对比",peer?.data_hash?(peer.data_hash===s.data_hash?"一致":"不同"):"无法核对"],["待同步",ha.pending],["最后同步",nodeTime(ha.last_sync)],["交接阶段",phase(ha.phase)],["交接操作 ID",ha.task?.id,true]);
      if(s.raft)rows.push(["Leader",s.master],["成员",s.members?.join("、")],["任期",s.raft.term],["提交位置",s.raft.commit_index],["已投递位置",s.raft.applied_index],["最后联系",s.raft.last_contact]);
    }
    if(key==="ha"&&s.ha_schema>=2){
      const r=s.raft_info||{};
      rows.push(["解析就绪",s.dns_ready?"是":"否"],["解析说明",s.dns_reason],["解析已用业务版本",s.published_revision],["实际写入资格",s.writable?"可写":"只读"]);
      if(s.mode==="raft")rows.push(["多数派确认",r.quorum?"是":"否"],["已落库位置",r.durable_index],["已发布位置",r.published_index],["配置位置",r.configuration_index]);
      if(ha)rows.push(["复制方式",ha.sync_method],["最近探测",nodeTime(ha.last_probe)],["最近复制",nodeTime(ha.last_replication)],["最近异常",ha.task_error||ha.replication_error||ha.probe_error]);
    }
    if(key==="dns")rows=[["索引加载时间",nodeTime(a.loaded_at)],["最近重载",s.load_error||(!a.loaded_at?"—":"成功")],["当前内存业务版本",a.revision],["解析记录",a.records],["屏蔽规则",a.blocks],["来源规则",a.sources],["域名策略",a.policies],["解析区域",a.zones],["启用视图",a.views],["上游组",a.groups],["访问策略版本",a.policy_version,true],["屏蔽快照版本",a.block_version,true]];
    if(key==="dns"&&s.service_health)rows.push(["健康结果更新",nodeTime(s.service_health.last_success)],["服务检查状态",s.service_health.stale?"结果已过期":s.service_health.total?"检查中":"未启用"],["检查失败原因",s.service_health.error]);
    if(key==="cache")rows=[["缓存用量 / 预算",v.memory],["使用率",usagePercent(v.ratio)],["缓存条数",v.entries],["累计淘汰",v.evictions],["最近采样命中率",Number.isFinite(v.sample?.hit_percent)?fmt(v.sample.hit_percent)+"%":"—"],["累计命中",m.cache_hits],["累计过期响应",m.stale],["故障缓存模式",s.outage==null?"—":s.outage?"开启":"关闭"]];
    if(key==="cache"){
      const snapshot=s.cache_detail,scan=snapshot?.scanned_at?snapshot:m.cache_scan;
      const at=scan?.at||scan?.scanned_at;
      const valid=!v.expired&&!v.error&&at&&Date.now()/1000-at<Math.max(180,(summary.interval_ms||10000)*0.003);
      rows.push(["进程常驻内存",cap(m.resources?.rss_bytes)],["故障可用估算",valid?fmt(scan.usable):"—"],
        ["业务已到期",valid?fmt(scan.hard_expired):"—"],["负缓存",valid?fmt(scan.negative):"—"],
        ["统计时间",nodeTime(at)],["明细状态",valid?"最近一次网关盘点":s.cache_schema>=2?"等待有效快照":"网关不支持扩展明细"]);
    }
    facts(host,rows);
  }
  function open(name,backend,initial="basic",parent){
    const d=box(),tabs=$("#node-tabs"),body=$("#node-details-body"),program=$("#node-program");
    $("#node-details-title").textContent=name+(backend?" · 后端详情":" · 网关详情");
    const labels=[["basic","基本信息"],...(backend?[["ha","集群与同步"],["dns","解析状态"],...(control()?[["storage","数据存储"]]:[])]:[["peers","后端连接"],["rules","规则同步"],["cache","缓存状态"]]),["communication","组件通信"],["engine","解析引擎"],["metrics","运行指标"],["history","操作历史"]];
    // 仅在本次打开的节点内复用页签，后台请求随可见页签暂停和恢复。
    const panels=new Map();
    body.replaceChildren();
    function select(key){
      if(current&&panels.get(current.key)===current){
        current.top=d.scrollTop;
        current.pause?.();
        current.host.hidden=current.nav.hidden=true;
      }
      program.hidden=key!=="basic";
      [...tabs.children].forEach((b,i)=>b.setAttribute("aria-current",labels[i][0]===key?"page":"false"));
      if(panels.has(key)){
        current=panels.get(key);
        current.host.hidden=current.nav.hidden=false;
        update();
        current.resume?.();
        d.scrollTop=current.top;
        interactions.fade(current.host);
        return;
      }
      const host=el("div",undefined,"nm-data"),nav=el("div",undefined,"nm-toolbar nm-node-jumps");
      body.append(host,nav);
      current={key,host,name,backend,nav};
      panels.set(key,current);
      if(key==="history")nodeCommands.history(name,host);
      else if(key==="metrics")Object.assign(current,resources(host,name));
      else if(key==="storage"){current.resume=storageUI.attach(host,name,initial==="queue"?"queue":initial==="db-backups"?"backups":"");initial="";}
      else if(key==="communication")Object.assign(current,communicationUI.attach(host,name));
      else update();
      d.scrollTop=0;
      if(panels.size>1)interactions.fade(host);
      function jump(to){
        if(to==="diagnose")diagnosisDraft={node:name,mode:backend?"query":"gateway"};
        if(to==="audit")return auditPage.go(name);
        if(to==="policies"){
          const groups=managementGroups.filter(g=>backend?g.members.includes(name):nodeInfo(name,false).peers.some(x=>x.cluster_id===g.cluster_id&&g.members.includes(x.name)));
          if(groups.length===1){desk.select(groups[0]);}
          else if(!backend&&managementGroups.length>1){notice("该网关对应多个管理对象或归属不明确，请在访问策略中选择管理对象。");}
        }
        d.close();parent?.close();navigate(to);
      }
      if(key==="basic"){
        if(backend&&control()){const b=button("维护模式",()=>nodeCommands.maintenance([name]));b.disabled=nodeInfo(name,true).unsafe||!!nodeReport?.running;nav.append(b);}
        nav.append(nodeLink("解析诊断",()=>jump("diagnose")),nodeLink("操作审计",()=>jump("audit")));
        nav.append(nodeLink("运行总览",()=>jump("overview")),nodeLink("访问策略",()=>jump("policies")));
      }else if(key==="ha"){
        const group=managementGroups.find(g=>g.members.includes(name)&&["pair","raft"].includes(g.mode));
        if(group)nav.append(nodeLink("集群详情",()=>haUI.open(group.key)));
      }else if(key==="cache"){
        const period=el("select");period.setAttribute("aria-label","缓存统计范围");
        for(const ms of overviewRanges)period.add(new Option(overviewRangeLabel(ms),ms/60000));
        period.value="60";
        const metrics=button("运行详情",async()=>{
          const minutes=Number(period.value);
          const report=await nodeOp("cache_stats",{node:name,minutes});
          if(host.isConnected&&!host.hidden&&d.open&&Number(period.value)===minutes)nodeCache.stats(name,report.cache,minutes*60000);
        });
        nav.append(period,metrics,button("查看缓存",()=>nodeCache.open(name)));
      }
    }
    tabs.classList.add("ui-segments");
    tabs.replaceChildren(...labels.map(([k,title])=>button(title,()=>{if(current?.key!==k)select(k)})));
    ui.drawer(d,"wide");d.dataset.name=name;motion.open(d);syncMessageSurface();
    const requested=["queue","db-backups"].includes(initial)?"storage":initial;
    select(labels.some(([key])=>key===requested)?requested:"basic");programInfo.showNode(name,backend);
    d.addEventListener("close",()=>{
      if(d.open)return;
      current?.pause?.();current=null;panels.clear();
      motion.afterExit(d,()=>{body.replaceChildren();tabs.replaceChildren();});
    },{once:true});
  }
  return {open,update,versions,controller};
})();
