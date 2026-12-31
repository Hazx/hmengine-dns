// Copyright (c) 2026 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

"use strict";

// 组件通信页只读取控制器已采集的样本，不直接连接其他节点。
const communicationUI=(()=>{
 let overviewLoad,openPanel;
 const httpErrors={400:"请求参数错误",401:"组件认证未通过",403:"访问被拒绝",404:"接口不可用",408:"请求超时",409:"状态冲突",413:"消息过大",429:"请求过多",500:"节点内部错误",502:"转发失败",503:"服务暂不可用",504:"响应超时"};
 const purposes={heartbeat:"心跳",resolve:"解析",metrics:"指标",management:"管理",replication:"复制",snapshot:"快照",bulk:"大文件",control:"控制",shared:"通用"};
 const reasons={TLS_VERIFY:"证书校验失败",NETWORK_ERROR:"网络错误",CLUSTER_MISMATCH:"集群不匹配",AUTH_FAILED:"内部认证未通过",AUTH_CAPACITY:"认证去重容量已满",REPLAY_REJECTED:"重复请求已拒绝",PROTOCOL_INCOMPATIBLE:"协议不兼容",BUSY:"节点繁忙",INVALID_REQUEST:"请求无效",HISTORY_CONFLICT:"历史分叉",NOT_MASTER:"目标不是主节点",DEADLINE_EXCEEDED:"超过时限",CANCELED:"请求取消",TRANSPORT_ERROR:"连接失败",RESPONSE_UNVERIFIED:"响应未经验证",IDENTITY_MISMATCH:"对端身份不符",TLS_ERROR:"TLS 验证失败",CLOCK_SKEW:"节点时差过大",REPLAY_FULL:"去重容量不足",SIGNATURE_INVALID:"认证未通过",REPLAY_DETECTED:"重复请求"};
 const issues={rpc_reload:"证书热更新失败",rpc_clock:"节点时差偏大",rpc_clock_risk:"节点时差接近认证时限",rpc_clock_limit:"节点时差即将影响认证",rpc_replay:"认证去重容量偏高",rpc_auth:"认证拒绝增加",rpc_transport:"组件连接失败",rpc_cert:"内部证书即将到期",rpc_identity:"对端身份未通过核对",rpc_renew:"Raft 证书续期异常",rpc_rotation:"旧密码轮换窗口即将结束",rpc_tls:"内部证书或 TLS 异常"};
 const measures={rate:["出站请求","次/秒"],failed:["出站失败","次/秒"],rejected:["入站认证拒绝","次/秒"],retries:["网关转发与主备传输重试","次/秒"],p95:["链路最高 P95","ms"],offset:["最大估计时差","ms"]};
 const number=(v,s="")=>Number.isFinite(v)?v.toLocaleString("zh-CN",{maximumFractionDigits:2})+s:"—";
 const ms=v=>number(v," ms"),clock=nodeTimeValue=>nodeTime(nodeTimeValue),cap=v=>Number.isFinite(v)?nodeCapacity(v):"—";
 const flag=v=>v===true?"是":v===false?"否":"—";
 const version=v=>Number.isFinite(v)&&v>0?"v"+v:"—";
 const mode=d=>d?.mode==="enhanced"?"增强":d?.mode==="basic"?"基础":"—";
 const tls=d=>d?.mutual_tls?"双向 TLS":d?.tls?"TLS":d?.tls===false?"HTTP":"—";
 function errorCode(value){
  if(!value)return "—";
  const code=/^HTTP_(\d{3})$/.exec(value);
  if(code)return (httpErrors[code[1]]||"节点响应")+" · HTTP "+code[1];
  return reasons[value]?reasons[value]+" · "+value:value;
 }
 const counts=data=>Object.entries(data||{}).filter(([,v])=>v>0).map(([k,n])=>errorCode(k)+" × "+number(n)).join("，")||"—";
 function event(item){
  const kind=item.kind.replace(/_recovered$/,""),done=kind!==item.kind;
  const message=issues[kind.replace(/_critical$/,"")]||"组件通信异常";
  return {message:done?message+" · 已恢复":item.message||item.value||message,level:done?["恢复","good"]:kind.endsWith("_critical")?["严重","bad"]:["提醒","warn"]};
 }
 function grid(head,rows){
  const box=table(head,rows);
  box.classList.add("rpc-table");
  box.querySelectorAll("tbody tr").forEach(row=>[...row.cells].forEach((td,i)=>td.dataset.label=head[i]));
  return box;
 }
 function linkDetails(data,forward){
  const d=recordModal("通信详情 · "+(data.name||data.target||data.host||"节点"));
  const box=el("div",undefined,"rpc-facts");
  box.append(detailFacts([
    ["调用类型",purposes[data.purpose]||data.purpose],["协议",version(data.protocol_version)],["传输",tls(data)],["签名身份已核对",flag(data.identity_verified)],
    ["目标地址",data.host],["集群",data.cluster_id],["实例标识",data.instance_id,true],["启动标识",data.boot_id,true],
    ["上次成功",clock(data.last_success)],["上次失败",clock(data.last_failure)],["失败原因",errorCode(data.last_error),true],
    ["估计时差",ms(data.time_offset_ms)],["估计误差",ms(data.time_uncertainty_ms)],["证书到期",clock(data.cert_expires)],["使用旧密码",flag(data.old_key)]
  ],[
    ["请求量",number(data.requests)],["成功 / 失败",number(data.success)+" / "+number(data.failed)],["累计发送 / 接收",cap(data.sent_bytes)+" / "+cap(data.received_bytes),true],
    ["正在处理",number(data.active)],["当前连接",number(data.connections)],["空闲连接",number(data.idle)],["连接复用",number(data.reused)],
    ["排队耗时",ms(data.queue_ms)],["握手耗时",ms(data.handshake_ms)],["P50 / P95 / P99",[data.p50_ms,data.p95_ms,data.p99_ms].map(ms).join(" / "),true],
    ["失败分类",counts(data.failures),true]
  ]));
  if(forward)box.append(el("h3","网关转发"),detailFacts([
    ["尝试",number(forward.attempts)],["成功",number(forward.success)],["失败",number(forward.failed)],["超时",number(forward.timeout)],
    ["SERVFAIL",number(forward.servfail)],["重试",number(forward.retried)],["重试恢复",number(forward.recovered)],["放弃",number(forward.discarded)],["后台请求",number(forward.background)]
  ]));
  d.append(box);
 }
 function view(frame){
  const host=el("div",undefined,"rpc-facts"),d=frame.detail;
  if(frame.error)host.append(el("p",frame.error,"zone-warning"));
  if(!d){
   if(!frame.error)host.append(el("p","当前节点未提供通信报告，请核对节点版本和采集时间。","help"));
   return host;
  }
  for(const msg of frame.issues||[])host.append(el("p",msg,"zone-warning"));
  const stats=d.auth||{},row=el("div",undefined,"rpc-kpis"),links=d.links||[],local=frame.component==="controller";
  const sum=k=>links.reduce((total,item)=>total+(Number.isFinite(item[k])?item[k]:0),0);
  const failures={};
  for(const x of links)for(const [key,n] of Object.entries(x.failures||{}))if(Number.isFinite(n))failures[key]=(failures[key]||0)+n;
  const cards=local?[
    ["累计出站请求",number(sum("requests")),"成功 "+number(sum("success"))+" · 失败 "+number(sum("failed"))],
    ["出站链路",number(links.length),"双向 TLS "+number(links.filter(x=>x.mutual_tls).length)+" · 旧密码 "+number(links.filter(x=>x.old_key).length)]
  ]:[
    ["认证通过 / 拒绝",number(stats.accepted)+" / "+number(stats.rejected),"使用旧密码 "+number(stats.previous)],
    ["去重容量",number(stats.occupancy)+" / "+number(stats.capacity),"最高分片占用 "+number(stats.shard_percent,"%")]
  ];
  for(const [label,value,note] of [
   ["通信协议",version(d.protocol_version),"最低接受 "+version(d.minimum_version)],
   ["认证模式",mode(d),d.require_tls?"强制 TLS":"按连接配置传输"],
   ...cards
  ]){
   const part=el("div");part.append(el("small",label),el("strong",value),el("small",note));row.append(part);
  }
  host.append(row,el("h3","出站链路"),el("p","成功和失败按本次启动以来累计，P95 取各链路最近 256 次调用。所选时段只影响趋势图。","help"));
  if(!links.length)host.append(el("p","该节点当前没有可展示的出站链路。","help"));
  else host.append(grid(["对端","用途","传输","协议","P95","估计时差","成功 / 失败","操作"],links.map(x=>[
   x.name||x.target||x.host,purposes[x.purpose]||x.purpose,tls(x),version(x.protocol_version),ms(x.p95_ms),ms(x.time_offset_ms),
   number(x.success)+" / "+number(x.failed),nodeLink("链路详情",()=>linkDetails(x,frame.forward?.[x.name||x.target]))
  ])));
  host.append(el("h3","认证与身份"),detailFacts([
   ["集群",d.cluster_id],["证书到期",clock(d.cert_expires)],["要求双向 TLS",flag(d.mutual_tls)],["证书热更新",d.reload_error===true?"失败":d.reload_error===false?"无异常":"—"],["实例标识",d.instance_id,true],["启动标识",d.boot_id,true],
   ["密码轮换",flag(d.rotation_enabled)],["使用旧密码签名",flag(d.sign_previous)],["轮换截止",clock(d.rotation_expires),true],[local?"出站失败分类":"认证拒绝分类",counts(local?failures:stats.failures),true]
  ]));
  if(!local&&stats.pools?.length)host.append(grid(["认证用途","已占用","容量","最高分片占比","拒绝"],stats.pools.map(p=>[purposes[p.name]||p.name,number(p.used),number(p.capacity),number(p.shard_percent,"%"),number(p.rejected)])));
  if(frame.pair){
   const p=frame.pair;
   host.append(el("h3","主备通信"),detailFacts([["要求身份核验",flag(p.require_identity)],["绑定对端实例",flag(p.pinned)],["对端实例",p.peer_instance,true],["传输重试",number(p.transfer_retries)],["传输超时",number(p.transfer_timeouts)],["传输速率上限",p.transfer_rate==="0MB"?"不限速":p.transfer_rate?p.transfer_rate+"/秒":"—"],["传输并发",number(p.transfer_concurrency)],["发送中",number(p.active_senders)],["接收中",number(p.active_receivers)]]));
  }
  if(frame.raft){
   const a=frame.raft;
   host.append(el("h3","Raft 成员通信"),detailFacts([
    ["要求身份核验",flag(a.require_identity)],["独立信任根",flag(a.independent_trust)],["信任根数量",number(a.trust_count)],["证书到期",clock(a.expires_at)],
    ["计划续期",clock(a.renew_at)],["续期 / 失败",number(a.renewals)+" / "+number(a.renew_failed)],["续期异常",a.last_renew_error,true],
    ["握手 / 失败",number(a.handshakes)+" / "+number(a.handshake_failures)],["身份异常",number(a.identity_failures)],
    ["活动连接",number(a.active_connections)],["旧凭据连接",number(a.previous_connections)],["兼容握手",number(a.legacy_handshakes)],["旧凭据握手",number(a.previous_handshakes)],
    ["使用旧凭据签发",flag(a.signing_previous)],["旧凭据截止",clock(a.previous_until)]
   ]));
  }
  if(frame.forward&&Object.keys(frame.forward).length)host.append(el("h3","后端转发与重试"),grid(["后端","尝试","成功 / 失败","超时","重试 / 恢复","放弃","后台"],Object.entries(frame.forward).map(([k,v])=>[k,number(v.attempts),number(v.success)+" / "+number(v.failed),number(v.timeout),number(v.retried)+" / "+number(v.recovered),number(v.discarded),number(v.background)])));
  host.append(el("p","累计计数按本次进程运行期统计。签名身份表示双方核对了身份声明，证书身份还需核对增强模式和双向 TLS。","help"));
  return host;
 }
 function attach(host,fixed){
  const who=user,bar=el("div",undefined,"rpc-controls"),main=el("div"),plot=el("div",undefined,"rpc-plot"),stamp=el("span",undefined,"help");
  host.classList.add("rpc-area");
  let guard,timer,chart,chartKey,latest,serial=0;
  const select=(label,values)=>{
   const s=el("select");s.setAttribute("aria-label",label);s.replaceChildren(...values.map(([k,v])=>new Option(v,k)));s.onchange=()=>load(true);return s;
  };
  const targets=select("组件节点",[]),kind=select("趋势指标",Object.entries(measures).map(([k,[label]])=>[k,label]));
  const period=select("趋势时段",overviewRanges.map(ms=>[ms/60000,overviewRangeLabel(ms)]));period.value=60;
  if(!fixed)bar.append(targets);
  const retry=button("重新读取",()=>load(true));
  const feedback=el("div",undefined,"rpc-feedback");
  retry.hidden=true;stamp.setAttribute("role","status");
  feedback.append(stamp,retry);bar.append(kind,period,feedback);
  if(!fixed)overviewLoad=()=>load(true);
  main.append(el("div",undefined,"dx-shimmer"));host.append(bar,plot,main);
  const valid=id=>id===serial&&host.isConnected&&who===user;
  const pause=()=>{clearTimeout(timer);guard?.abort();serial++;};
  const cleanup=()=>{pause();chart?.destroy();watch.disconnect()};
  const reset=()=>{chart?.destroy();chart=null;chartKey="";plot.replaceChildren()};
  let selection="";
  const watch=new MutationObserver(()=>{if(!host.isConnected||who!==user)cleanup()});
  watch.observe(document.body,{childList:true,subtree:true});
  async function load(force=false){
   if(!host.isConnected||who!==user){cleanup();return}
   clearTimeout(timer);
   if(host.hidden)return;
   if(document.hidden){timer=setTimeout(load,10000);return}
   if(!force&&(ui.reading(main)||ui.reading(plot)||plot.matches(":hover"))){
     if(latest)stamp.textContent="采样于 "+beijingClock.format(latest.at)+" · 阅读时暂停刷新";
     timer=setTimeout(load,10000);return
   }
   const id=++serial;guard?.abort();
   guard=new AbortController();
   const signal=guard.signal;
   const keyOf=()=>JSON.stringify([fixed||targets.value,kind.value,period.value]);
   if(selection!==keyOf()){
    retry.hidden=true;stamp.textContent="";
    reset();plot.append(el("div",undefined,"dx-shimmer"));
    if(latest&&latest.name!==(fixed||targets.value)){
     latest=null;stamp.textContent="";
     main.replaceChildren(el("div",undefined,"dx-shimmer"));
    }
   }
   retry.disabled=true;plot.setAttribute("aria-busy","true");
   try{
    if(!fixed){
     const all=await api("/api/communication",{signal});
     if(!valid(id))return;
     const old=targets.value;
     const choices=[[all.controller,"控制器 · "+all.controller],...nodes.backends.map(x=>[x.name,"后端 · "+x.name]),...nodes.gateways.map(x=>[x.name,"网关 · "+x.name])];
     const info=new Map(all.nodes.map(n=>[n.name,n]));
     const labels=choices.map(([name,label])=>[name,label+(info.get(name)?.issues?.length||info.get(name)?.error?" · 异常":"")]);
     const signature=JSON.stringify(labels);
     if(targets.dataset.signature!==signature){
       targets.replaceChildren(...labels.map(([name,label])=>new Option(label,name)));
       targets.dataset.signature=signature;
     }
     if(choices.some(([k])=>k===old))targets.value=old;
    }
    const target=fixed||targets.value;
    if(latest&&latest.name!==target){
      latest=null;stamp.textContent="";chart?.destroy();chart=null;chartKey="";plot.replaceChildren();
      main.replaceChildren(el("div",undefined,"dx-shimmer"));
    }
    const data=await api("/api/communication?"+new URLSearchParams({node:target,minutes:period.value}),{signal});
    if(!valid(id))return;
    if(!force&&(ui.reading(main)||ui.reading(plot)||plot.matches(":hover")))return;
    const frame=data.nodes[0];
    retry.hidden=true;
    if(!frame){reset();latest=null;stamp.textContent="";main.replaceChildren(el("p","等待该节点的首轮采样。","help"));return;}
    stamp.textContent="采样于 "+beijingClock.format(frame.at);
    for(const item of kind.options){
     item.hidden=item.value==="rejected"&&frame.component==="controller"||item.value==="retries"&&!frame.pair&&!frame.forward;
    }
    if(kind.selectedOptions[0]?.hidden)kind.value="rate";
    selection=keyOf();
    if(force||latest?.at!==frame.at||latest?.name!==frame.name||latest?.error!==frame.error){
     const positions=[...main.querySelectorAll(".table-wrap")].map(x=>x.scrollLeft);
     main.replaceChildren(view(frame));
     if(latest?.name===frame.name)main.querySelectorAll(".table-wrap").forEach((x,i)=>{x.scrollLeft=positions[i]||0});
     latest=frame;
    }
    const key=kind.value,points=(frame.points||[]).map(p=>({t:p.t,v:p[key],missing:p.missing||key==="offset"&&!p.clock||!Number.isFinite(p[key])}));
    const used=points.filter(x=>!x.missing);
    if(!used.length){reset();if(frame.detail)plot.append(el("p","此时段没有连续的有效样本。","help"));return}
    const peak=used.reduce((a,b)=>a.v>b.v?a:b),title=target;
    const series={points,peak:peak.v,peak_time:peak.t,current:used.at(-1).v,average:used.reduce((n,p)=>n+p.v,0)/used.length};
    const [label,unit]=measures[key],tag="rpc-"+key;
    if(!chart||chartKey!==tag+":"+target){
     reset();chartKey=tag+":"+target;
     chart=createTrendChart([{name:title,colorIndex:0}],tag,label,unit);plot.append(chart.panel);
    }
    chart.update({start:points[0].t,end:points.at(-1).t,interval_ms:Math.max(data.interval_ms,(points.at(-1).t-points[0].t)/Math.max(points.length-1,1)),charts:{[tag]:{[title]:series}}});
   }catch(e){
    if(!valid(id)||signal.aborted)return;
    if(e.status===403){reset();latest=null;selection="";}
    stamp.textContent="读取失败"+(latest?" · 上次采样 "+beijingClock.format(latest.at):"");
    if(!latest)main.replaceChildren();
    if(!chart)plot.replaceChildren(el("p",e.message,"zone-warning"));
    retry.hidden=false;
   }finally{
    if(valid(id)){
     plot.removeAttribute("aria-busy");retry.disabled=false;
     timer=setTimeout(load,10000);
    }
   }
  }
  load(true);
  return {pause,resume:()=>load(true)};
 }
 function tabs(){
  const root=$("#content"),nav=el("nav",undefined,"rpc-tabs ui-tabs"),body=el("div",undefined,"rpc-host panel");
  function choose(open){
   const changed=list.hasAttribute("aria-current")&&open!==body.isConnected;
   list.setAttribute("aria-current",open?"false":"page");links.setAttribute("aria-current",open?"page":"false");
   list.setAttribute("aria-pressed",String(!open));links.setAttribute("aria-pressed",String(open));
   if(!open){
    overviewLoad=null;body.remove();body.replaceChildren();
    if(changed)interactions.fade(...[...root.children].filter(el=>el!==nav));
    return;
   }
   if(body.isConnected)return;
   root.append(body);const slot=el("div");body.append(slot);attach(slot,"");
   if(changed)interactions.fade(body);
  }
  const list=button("节点列表",()=>choose(false)),links=button("组件通信",()=>choose(true));
  openPanel=()=>choose(true);nav.append(list,links);root.prepend(nav);choose(false);
 }
 return {event,tabs,attach,refresh:()=>overviewLoad?.(),open:()=>openPanel?.()};
})();
