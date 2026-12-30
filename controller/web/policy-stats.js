// Copyright (c) 2026 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

"use strict";

const policyStats=(()=>{
  const {link,pageRows,label,call,minutes}=policyPage;
  const actions={total:"查询总数",source_refuse:"来源拒绝",refuse:"域名拒绝",nxdomain:"域名不存在",address:"指定地址",nodata:"空答案"};
  const periods=[[15,"15 分钟"],[30,"30 分钟"],[60,"1 小时"],[180,"3 小时"],[360,"6 小时"],[720,"12 小时"],[1440,"24 小时"]];
  const valid=data=>(data?.gateways||[]).filter(g=>g.matched&&!g.unavailable&&g.totals);
  const cache=new WeakMap();
  function range(value,change){
    const label=recordSelect("统计范围","minutes",periods,value);label.className="ap-period";label.onchange=()=>change(Number($("select",label).value));return label;
  }
  function complete(data,m){
    const rows=valid(data);
    return !!rows.length&&data.ready&&data.backends.every(b=>b.online&&b.version===state.version)&&rows.every(g=>g.online&&!g.limited&&g.version===state.version&&!g.pending&&g.now-g.since>=(m-1)*60);
  }
  function hits(data,r){
    if(!data)return {hits:0,last:0,text:"—"};
    if(!cache.has(data)){
      const map=new Map(),gateways=valid(data);
      for(const g of gateways)for(const row of g.rows||[]){
        const key=row.id+"@"+row.generation,value=map.get(key)||{hits:0,last:0};
        value.hits+=row.hits;value.last=Math.max(row.last,value.last);value.text=value.hits.toLocaleString();map.set(key,value);
      }
      cache.set(data,{map,has:!!gateways.length});
    }
    const index=cache.get(data);
    return index.map.get(r.id+"@"+(r.generation||0))||{hits:0,last:0,text:index.has?"0":"—"};
  }
  function sync(host,data,version){
    const rows=[...data.backends,...data.gateways.filter(g=>g.matched||g.unavailable)];
    const result=x=>x.failure||!x.online?"不可用":x.schema!==1?"需升级":x.version!==version||x.pending?"同步中":"正常";
    const ok=rows.filter(x=>result(x)==="正常").length;
    const view=()=>{
      const d=recordModal("策略同步详情",false,"wide");
      d.append(el("p","当前策略版本 "+version.slice(0,12)+" · 网关按心跳获取快照。后端全部失联时保留最后一次有效配置。","help"));
      d.append(table(["节点","类型","策略版本","应用 / 检查时间","状态","说明"],rows.map(x=>[x.name||x.gateway,x.gateway?"网关":"后端",x.version?.slice(0,12)||"—",
        recordTime(x.updated||x.checked),result(x),x.failure||(!x.online&&x.version?"保留最近版本":"—")])));
      if(!data.ready)d.append(el("p","需确认当前组后端和纳管网关均支持新版策略后才能提交。","zone-warning"));
    };
    const good=ok===rows.length&&data.ready;
    host.append(el("span",(good?"策略同步正常 ":"策略待核对 ")+ok+"/"+rows.length,"badge "+(good?"good":"warn")),link("查看同步",view));
  }
  function plot(host,gateways,series,m,detail=false){
    const kind=detail?"policy-rule":"policy-total";
    const chart=createTrendChart(series.map(([name],colorIndex)=>({name,colorIndex})),kind,detail?"按网关统计":"访问策略趋势","次");
    const step=Math.max(1,Math.floor(m/60))*60;
    const end=Math.floor(Math.max(...gateways.map(g=>g.now))/step)*step;
    const first=Math.floor(Math.max(end-(m-1)*60,Math.min(...gateways.map(g=>g.since)))/step)*step;
    const start=Math.min(end-step,first),stats={};
    for(const [name,key,only] of series){
      const points=[];let sum=0,peak=-1,peak_time;
      for(let t=start;t<=end;t+=step){
        const subset=only?[only]:gateways;
        const active=subset.filter(g=>g.since<t+step&&g.now>=t);
        const v=active.reduce((n,g)=>n+(g.trend?.[t]?.[key]||0),0);
        points.push({v,t:t*1000,missing:!active.length});sum+=v;
        if(v>peak){peak=v;peak_time=t*1000;}
      }
      stats[name]={points,peak,peak_time,current:points.at(-1)?.v,average:sum/Math.max(1,points.filter(p=>!p.missing).length)};
    }
    host.append(chart.panel);chart.update({start:start*1000,end:end*1000,interval_ms:step*1000,charts:{[kind]:stats}});
    const watch=new MutationObserver(()=>{if(!chart.panel.isConnected){watch.disconnect();chart.destroy();}});
    watch.observe(document.body,{childList:true,subtree:true});
  }
  function show(host,data,m,change){
    if(!host.isConnected)return;
    const rows=valid(data),top=panel("运行统计",[range(m,change)]);
    host.replaceChildren(top);
    if(!rows.length){top.append(el("p",data?"当前没有可用的网关统计":"正在汇总网关指标","help"));return;}
    const cards=el("div",undefined,"ap-cards");
    for(const [k,name] of Object.entries(actions)){
      const card=el("div"),v=rows.reduce((n,g)=>n+(g.totals?.[k]||0),0);
      card.append(el("span",name),el("strong",v.toLocaleString()));cards.append(card);
    }
    top.append(cards,el("p","来源与域名规则可同时命中。动作汇总计入历史版本，排行只计当前规则版本。每 "+Math.max(1,Math.floor(m/60))+" 分钟一个时间点。","help"));
    if(!complete(data,m)){
      const warnings=[];
      if(!data.ready||rows.some(g=>!g.online))warnings.push("部分节点状态不可用");
      if(data.backends.some(b=>b.version!==state.version)||rows.some(g=>g.pending||g.version!==state.version))warnings.push("策略版本尚未同步");
      if(rows.some(g=>g.limited))warnings.push("部分规则明细达到统计容量");
      const since=Math.max(...rows.map(g=>g.since));
      if(rows.some(g=>g.now-g.since<(m-1)*60))warnings.push("最短统计覆盖从 "+recordTime(since)+" 开始");
      top.append(el("p",warnings.join(" · "),warnings.length===1&&warnings[0].startsWith("最短")?"help":"zone-warning"));
    }
    plot(host,rows,Object.entries(actions).map(([k,name])=>[name,k]),m);
    const rank=panel("命中排行"),area=el("div"),all=policyPage.all().map(r=>({r,...hits(data,r)})).filter(v=>v.hits).sort((x,y)=>y.hits-x.hits);
    rank.classList.add("ap-rank");rank.append(area);host.append(rank);
    if(!all.length){area.append(el("p","所选时间内未采集到当前版本规则的命中记录。","help"));return;}
    pageRows(area,["规则","类别","动作","命中次数","最后命中"],all,x=>[link(label(x.r),()=>policyTools.details(x.r,3)),x.r.cidr?"来源":"域名",policyPage.badgeFor(x.r),x.text,recordTime(x.last)],"policy-rank");
  }
  async function detail(host,r){
    const m=minutes(),data=await call("stats",{id:r.id,minutes:m});if(!host.isConnected)return;
    const gateways=valid(data),items=[];
    for(const g of gateways){
      for(const row of g.rows||[])items.push([g.gateway,row.generation===(r.generation||0)?"当前":"历史 · "+row.generation,row.hits.toLocaleString(),recordTime(row.last)]);
      if(!g.rows?.length)items.push([g.gateway,"当前","0","—"]);
    }
    host.append(el("p","最近 "+periods.find(([v])=>v===m)?.[1]+" · 当前版本 "+hits(data,r).text+" 次"+(complete(data,m)?"":" · 统计覆盖不完整"),"help"),
      table(["网关","规则版本","命中次数","最后命中"],items));
    if(gateways.length)plot(host,gateways,gateways.map(g=>[g.gateway,"generation-"+(r.generation||0),g]),m,true);
  }
  return {show,detail,sync,hits,range,complete};
})();