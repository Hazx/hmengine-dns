// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

"use strict";

const engineUI=(()=>{
 const orders={fixed:"固定顺序",rotate:"轮询顺序",random:"随机顺序",source:"来源一致性"};
 const checks={off:"关闭",tcp:"TCP",http:"HTTP",https:"HTTPS"};
 const number=n=>Number.isFinite(n)?n.toLocaleString("zh-CN"):"—";
 const rate=(n,d)=>d?(n*100/d).toFixed(1)+"%":"—";
 function describe(v={}){
  if(!v)return "—";
  const a=[orders[v.order||"fixed"]];
  if(v.check)a.push(checks[v.check]+" "+v.port+(v.path||""),"每 "+v.interval+" 秒 · 超时 "+v.timeout+" 秒","失败 "+v.failures+" 次 · 恢复 "+v.successes+" 次",v.all_down==="servfail"?"全部异常时返回 SERVFAIL":"全部异常时返回全部有效地址");
  else a.push("不检查");
  return a.join(" · ")
 }
 function edit(data,detail){
  const r=data.record,v=r.rrset||{},editor=$("#editor"),form=$("#edit-form");
  $("#edit-title").textContent="记录集设置";
  const grid=el("div",undefined,"form-grid"),tip=el("p",r.name+" · "+r.type+" · "+(r.view||"默认视图")+" · "+data.members.length+" 个地址","full help");
  const order=recordSelect("响应顺序","order",Object.entries(orders),v.order||"fixed");
  const method=recordSelect("健康检查","check",Object.entries(checks),v.check||"off");
  grid.append(tip,order,method);
  const port=field("检查端口","port",v.port||443,"number");
  const path=field("请求路径","path",v.path||"/");
  const options=[port,path];
  for(const [k,title,def] of [["interval","检查间隔 / 秒",30],["timeout","单次超时 / 秒",2],["failures","连续失败次数",3],["successes","连续恢复次数",2]]){
   const box=field(title,k,v[k]||def,"number");
   options.push(box);
  }
  const down=recordSelect("全部异常时","all_down",[["all","返回所有有效地址"],["servfail","返回 SERVFAIL"]],v.all_down||"all");
  const help=el("p","请先在所有后端的 service_checks.allowed_targets 中授权具体 IP 和端口。只对已启用的地址进行检查。HTTP 使用 GET，仅 2xx 视为成功，HTTPS 校验证书。","full zone-warning");
  options.push(down,help);grid.append(...options);
  function toggle(){
   const key=$("select",method).value;
   for(const box of options){
    box.hidden=key==="off"||box===path&&key==="tcp";
    const input=$("input,select",box);
    if(input){input.disabled=box.hidden;input.required=!box.hidden}
   }
  }
  method.onchange=()=>{const k=$("select",method).value;if(k==="http"||k==="https")$("input",port).value=k==="https"?443:80;toggle()};
  toggle();
  $("#edit-fields").replaceChildren(grid);
  form.onsubmit=async e=>{
   e.preventDefault();const submit=$("[type=submit]",form);
   if(submit.disabled)return;
   const opts=Object.fromEntries(new FormData(form));
   for(const k of ["port","interval","timeout","failures","successes"])if(Object.hasOwn(opts,k))opts[k]=Number(opts[k]);
   submit.disabled=true;
   try{await planRecordChange({action:"rrset",record:{id:r.id,rrset:opts}},{parent:editor,detail,revision:data.revision,hold:true})}
   catch(err){notice(err.message)}
   finally{submit.disabled=!businessEditable()}
  };
  openEditor(true,r.id)
 }
 function members(host,data){
  const r=data.record;
  host.replaceChildren(el("p",describe(r.rrset),"help"));
  if(r.rrset?.check)host.append(el("p","结果来源 "+(data.health_source||"等待采样")+" · 各网关在收到心跳后更新缓存。","help"));
  host.append(table(["地址","当前状态","最近检查","耗时","最近原因"],data.members.map(x=>{
   const h=x.health;
   const t=x.status==="disabled"?"停用":x.status==="expired"?"已到期":!r.rrset?.check?"未启用":!x.allowed?"未授权":!h?.checked?"等待检查":h.down?"异常":h.error?"观察中":"正常";
   return [x.address,nodeFlag(t,t==="异常"?"bad":t==="正常"?"good":t==="观察中"||t==="未授权"?"warn":"neutral"),h?.checked?recordTime(h.checked):"—",h?.checked?(h.latency_us/1000).toFixed(2)+" ms":"—",h?.error||(h?.last_failure?h.last_failure+" · "+recordTime(h.failed_at):"—")]
  })));
 }
 const counters=[["local","本地应答"],["authority","权威应答"],["wildcard","通配符命中"],["cname","别名查询"],["nxdomain","NXDOMAIN"],["nodata","NODATA"]];
 function renderSummary(host){
  const byName=trend.report.engine||{};
  const samples=nodes.backends.map(n=>byName[n.name]);
  const covered=samples.filter(x=>x?.seconds>0);
  if(!host.children.length){
   const box=panel("解析引擎",[nodeLink("查看引擎详情",engineDetails)]);
   box.append(el("div",undefined,"desk-metrics"),el("small",undefined,"help"));host.append(box);
  }
  const metrics=$(".desk-metrics",host);
  metrics.replaceChildren(...counters.map(([k,label])=>{
   const b=el("div");
   const total=covered.length?covered.reduce((n,v)=>n+v[k],0):null;
   b.append(el("small",label),el("strong",number(total)));return b;
  }));
  $("small.help",host).textContent=overviewCoverage(samples,"seconds","后端")+" · 按后端增量统计，部分指标可重叠，不含网关直接应答";
 }
 function engineDetails(){
  const {d,body}=workspace.dialog("解析引擎详情");
  const data=trend.report.engine||{};
  body.append(el("p",overviewRangeLabel(trend.window_ms)+" · 截至 "+beijingTime(new Date(trend.to))+"（北京时间）","help"));
  for(const n of nodes.backends){
   const s=data[n.name],heading=el("div",undefined,"toolbar");
   const link=nodeLink("查看节点引擎",()=>openNodeDetails(n.name,true,"engine",d));
   heading.append(el("h3",n.name+" · "+(s?.seconds>0?"已采集 "+uptime(Math.floor(s.seconds)):"暂无有效采样")),link);
   const grid=el("div",undefined,"desk-metrics");
   for(const [k,label]of counters){
    const b=el("div");b.append(el("small",label),el("strong",number(s?.seconds>0?s[k]:null)));grid.append(b);
   }
   body.append(heading,grid);
  }
  if(!nodes.backends.length)body.append(el("p","未纳管后端","ui-empty"));
 }
 // 采样刷新仅变更数值，保留用户正在复制的内容和字段节点。
 function liveFacts(host,rows,caption=""){
  const labels=JSON.stringify(rows.map(row=>row[0]));
  if(host.dataset.fields!==labels){
   host.dataset.fields=labels;
   host.replaceChildren(...(caption?[el("p",caption,"help")]:[]),detailFacts(rows));
   return;
  }
  const selection=getSelection();
  host.querySelectorAll("dd").forEach((cell,i)=>{
   const value=rows[i][1],text=value==null||value===""?"—":String(value);
   if(cell.textContent===text||selection&&!selection.isCollapsed&&selection.containsNode(cell,true))return;
   cell.textContent=text;
   cell.classList.toggle("fact-empty",text==="—");
  });
 }
 function facts(host,x,backend){
  if(!x){
   if(host.dataset.fields!=="empty"){
    host.dataset.fields="empty";
    host.replaceChildren(el("p","暂无解析引擎采样","help"));
   }
   return;
  }
  const p=x.pool||{};
  let rows=backend?[
   ["最近成功加载",recordTime(x.loaded_at)],["最近构建耗时",(x.build_us/1000).toFixed(2)+" ms"],["索引加载失败",x.load_failures],["强制解析",x.forced],["本地应答",x.local],["权威应答",x.authority],["通配符",x.wildcard],["CNAME 查询",x.cname],["平均 / 最大跳数",(x.cname?(x.hops/x.cname).toFixed(2):"—")+" / "+x.max_hops],["NXDOMAIN",x.nxdomain],["NODATA",x.nodata],["TCP 截断重试",x.tcp_retries],["合并等待",x.merged],["合并率",rate(x.merged,x.merged+x.outbound)],["协议拒绝",x.invalid],["DoH 429 / 503",x.doh_429+" / "+x.doh_503],["连接池活动 / 空闲",p.active+" / "+p.idle],["UDP、TCP、DoT 复用率",rate(p.reused,p.dials+p.reused)],["DoH 复用率",rate(p.doh_reused,p.doh_requests)]
  ]:[["后端请求次数",x.attempts],["合并等待",x.merged],["精确失效批次",x.delta],["全量失效批次",x.full],["精确移除缓存",x.invalidated],["预刷新使用 / 上限",x.prefetch_active+" / "+x.prefetch_limit],["跳过预刷新",x.prefetch_skipped],["无效请求",x.invalid]];
  liveFacts(host,rows,"当前进程启动以来累计，运行状态为本次采样值。");
 }
 function pools(host,reports){
  const rows=reports.filter(v=>v.pool).map(v=>{
   const p=v.pool;
   return [v.node,p.active,p.idle,number(p.dials),rate(p.reused,p.dials+p.reused),rate(p.doh_reused,p.doh_requests),number(p.reconnected),number(p.waiting_total)]
  });
  host.hidden=!rows.length;
  if(rows.length)host.replaceChildren(el("h3","上游连接池"),el("p","按后端进程累计。活动和空闲为普通 DNS 与 DoT 套接字，DoH 使用独立 HTTP 连接池。","help"),table(["后端","活动","空闲","新建","套接字复用率","DoH 复用率","重连","等待次数"],rows));
 }
 return {edit,members,describe,summary:renderSummary,facts,liveFacts,pools};
})();
