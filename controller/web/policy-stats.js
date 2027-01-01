// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

"use strict";

const policyStats=(()=>{
  const {link,label,call,minutes}=policyPage;
  const actions={total:"查询总数",source_refuse:"来源拒绝",refuse:"域名拒绝",nxdomain:"域名不存在",address:"指定地址",nodata:"空答案"};
  const periods=[[15,"15 分钟"],[30,"30 分钟"],[60,"1 小时"],[180,"3 小时"],[360,"6 小时"],[720,"12 小时"],[1440,"24 小时"]];
  const valid=data=>(data?.gateways||[]).filter(g=>g.matched&&!g.unavailable&&g.totals);
  const cache=new WeakMap();
  function range(value,change){
    const label=recordSelect("统计范围","minutes",periods,value);label.className="ap-period";label.onchange=()=>change(Number($("select",label).value));return label;
  }
  function complete(data,m){
    const rows=valid(data);
    return !!rows.length&&data.ready&&!data.gateways.some(g=>g.unavailable)&&data.backends.every(b=>b.online&&b.version===state.version)&&rows.every(g=>g.online&&!g.limited&&g.version===state.version&&!g.pending&&g.now-g.since>=(m-1)*60);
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
  function plot(host,gateways,series,m,detail=false,previous,emptyLabel){
    const kind=detail?"policy-rule":"policy-total";
    const chart=previous||createTrendChart(series.map(([name],colorIndex)=>({name,colorIndex})),kind,detail?"按网关统计":"访问策略趋势","次");
    const step=Math.max(1,Math.floor(m/60))*60;
    const now=gateways.length?Math.max(...gateways.map(g=>g.now)):0;
    const end=Math.floor(now/step)*step;
    // 分桶从 Unix 整分钟对齐，首桶只覆盖所选时段与网关实际采集的交集。
    const start=gateways.length?Math.max(Math.floor(now/60)*60-(m-1)*60,Math.min(...gateways.map(g=>g.since))):0;
    const first=Math.floor(start/step)*step,stats=Object.create(null);
    for(const [name,key,only] of series){
      const points=[];let sum=0,peak=-1,peak_time;
      for(let t=first;gateways.length&&t<=end;t+=step){
        const subset=only?[only]:gateways;
        const active=subset.filter(g=>g.since<t+step&&g.now>=t);
        const v=active.reduce((n,g)=>n+(g.trend?.[t]?.[key]||0),0);
        const time=Math.max(start,t)*1000;
        points.push({v,t:time,missing:!active.length});
        if(!active.length)continue;
        sum+=v;
        if(v>peak){peak=v;peak_time=time;}
      }
      const count=points.filter(p=>!p.missing).length;
      stats[name]={points,peak:count?peak:null,peak_time,current:points.at(-1)?.missing?null:points.at(-1)?.v,average:count?sum/count:null};
    }
    if(!previous)host.append(chart.panel);
    chart.update({start:start*1000,end:gateways.length?now*1000:-1,emptyLabel,window_ms:m*60000,interval_ms:step*1000,bucket_ms:step*1000,charts:{[kind]:stats}});
    if(previous)return chart;
    const watch=new MutationObserver(()=>{if(!chart.panel.isConnected){watch.disconnect();chart.destroy();}});
    watch.observe(document.body,{childList:true,subtree:true});
    return chart;
  }
  function rankList(rank){
    const area=el("div"),[pages,pager]=zonePage.pagerFor("policy-rank",draw,area,"策略排行",true);
    rank.classList.add("ap-rank");rank.append(area,pager.element);
    let all=[],previous;
    function draw(){
      const count=Math.max(1,Math.ceil(all.length/pages.size));
      pages.page=Math.min(pages.page,count);
      const start=(pages.page-1)*pages.size,rows=all.slice(start,start+pages.size);
      const signature=JSON.stringify([pages.page,pages.size,rows.map(x=>[x.r.id,x.hits,x.last])]);
      if(previous!==signature){
        previous=signature;
        const grid=table(["规则","类别","动作","命中次数","最后命中"],rows.map(x=>[
          link(label(x.r),()=>policyTools.details(x.r,3)),x.r.cidr?"来源":"域名",policyPage.badgeFor(x.r),x.text,recordTime(x.last)]));
        if(!rows.length)ui.empty(grid,"所选时间内未采集到当前版本规则的命中记录。");
        [...$("tbody",grid).rows].forEach((tr,i)=>tr.dataset.ruleId=rows[i].r.id);
        zonePage.layout(grid,[0,74,104,104,164],132);
        listMotion.replace(area,grid,pages);
      }
      pager.element.hidden=all.length<=25;
      pager.update(count);
    }
    return data=>{
      all=policyPage.all().map(r=>({r,...hits(data,r)})).filter(v=>v.hits).sort((x,y)=>y.hits-x.hits);
      draw();
    };
  }

  // 定时刷新复用图表、分页器和已显示的规则行。保留同一条规则在视口中的位置。
  function show(host,m,change,reload){
    const top=panel("运行统计",[range(m,change)]);
    const cards=el("div",undefined,"ap-cards"),note=el("p",undefined,"help"),stepLabel=el("span",undefined,"ap-step");
    note.append("来源与域名规则可同时命中。动作汇总计入历史版本，排行只计当前规则版本。每 ",stepLabel," 分钟一个时间点。");
    const feedback=el("div",undefined,"ap-feedback"),warning=el("span"),retry=button("重新读取",()=>{
      status("pending",Number($("select",top).value));reload();
    },"plain");
    warning.setAttribute("role","status");
    feedback.append(warning,retry);
    const fields=Object.entries(actions).map(([key,name])=>{
      const card=el("div"),value=el("strong");
      card.append(el("span",name),value);cards.append(card);
      return {key,value};
    });
    const rank=panel("命中排行"),update=rankList(rank);
    const graph=el("div");
    let chart,shown,stamp;
    top.append(cards,note,feedback);
    host.append(top,graph,rank);
    const series=Object.entries(actions).map(([k,name])=>[name,k]);
    const period=value=>"最近 "+periods.find(([v])=>v===value)[1];
    function status(phase,target,text=""){
      const pending=phase==="pending",failed=phase==="failed";
      const previous=shown?" · 保留 "+stamp+" 的"+period(shown)+"统计":"";
      if(failed)text=period(target)+"读取失败"+previous;
      if(pending)text="正在读取"+period(target)+previous;
      warning.textContent=text||"统计覆盖完整";
      feedback.classList.toggle("caution",!!text&&!pending);
      retry.hidden=!failed&&phase!=="empty";
      cards.setAttribute("aria-busy",String(pending));
      rank.inert=(pending||failed)&&shown!==target;
    }
    return (data,target,phase)=>{
      if(!host.isConnected)return;
      if(phase){
        status(phase,target);
        if(!shown)chart=plot(graph,[],series,target,false,chart,phase==="failed"?"读取失败，请重新读取":"正在汇总网关指标");
        return;
      }
      m=target;
      const rows=valid(data);
      const visible=[...rank.querySelectorAll("tr[data-rule-id]")].find(tr=>{
        const rect=tr.getBoundingClientRect();
        return rect.bottom>0&&rect.top<innerHeight;
      });
      const y=visible?.getBoundingClientRect().top;
      shown=rows.length?m:null;
      stamp=beijingClock.format(Date.now());
      for(const {key,value} of fields){
        const text=rows.length?rows.reduce((n,g)=>n+(g.totals?.[key]||0),0).toLocaleString():"—";
        value.classList.toggle("ap-long",text.length>7);
        if(value.textContent!==text)value.textContent=text;
      }
      stepLabel.textContent=Math.max(1,Math.floor(m/60));
      const warnings=[];
      if(rows.length&&!complete(data,m)){
        if(!data.ready||data.gateways.some(g=>g.unavailable)||rows.some(g=>!g.online))warnings.push("部分节点状态不可用");
        if(data.backends.some(b=>b.version!==state.version)||rows.some(g=>g.pending||g.version!==state.version))warnings.push("策略版本尚未同步");
        if(rows.some(g=>g.limited))warnings.push("部分规则明细达到统计容量");
        const since=Math.max(...rows.map(g=>g.since));
        if(rows.some(g=>g.now-g.since<(m-1)*60))warnings.push("最短统计覆盖从 "+recordTime(since)+" 开始");
        if(!warnings.length)warnings.push("统计覆盖不完整");
      }
      if(rows.length)status("ready",m,warnings.join(" · "));
      else status(data?"empty":"pending",m,"当前没有可用的网关统计");
      chart=plot(graph,rows,series,m,false,chart,data?"当前没有可用的网关统计":"正在汇总网关指标");
      const selection=getSelection();
      if(data&&(!selection?.isCollapsed&&rank.contains(selection?.anchorNode)||rank.querySelector("input:focus")))return;
      update(data);
      if(visible){
        const target=[...rank.querySelectorAll("tr[data-rule-id]")].find(tr=>tr.dataset.ruleId===visible.dataset.ruleId);
        if(target)window.scrollBy(0,target.getBoundingClientRect().top-y);
      }
    };
  }
  async function detail(host,r,signal){
    const m=minutes(),data=await call("stats",{id:r.id,minutes:m},signal);if(!host.isConnected||signal.aborted)return;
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
