// Copyright (c) 2026 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

"use strict";

const nodeCache=(()=>{
  const states={"active":"有效","expired":"已过期","negative":"负缓存"};
  const labels={name:"精确域名",zone:"域名区域",type:"记录类型",backend:"后端",view:"视图",state:"状态",source:"来源",id:"单条缓存"};
  function describe(filter={}){
    if(filter.all)return "清理所选网关的全部缓存";
    return Object.entries(filter).filter(([,v])=>v).map(([k,v])=>labels[k]+" "+(k==="state"?states[v]:v==="@default"?"默认":v)).join(" · ");
  }
  function filters(grid,initial={},backendNames=[]){
    const fields={};
    function add(key,control){
      grid.append(control);fields[key]=$("input,select",control);
      if(initial[key])fields[key].value=initial[key];
    }
    add("backend",recordSelect("来源后端","backend",[["","全部"],...[...new Set([...backendNames,...nodes.backends.map(v=>v.name)])].map(n=>[n,n])]));
    add("type",recordSelect("记录类型","type",[["","全部"],...[...new Set([...recordTypes,"HTTPS","SVCB","CAA","DS","DNSKEY","NAPTR","TLSA","ANY",initial.type].filter(Boolean))].map(n=>[n,n])]));
    add("state",recordSelect("缓存状态","state",[["","全部"],...Object.entries(states)]));
    const view=field("解析视图","view");$("input",view).placeholder="默认视图填 @default";add("view",view);
    add("source",field("客户端 IP 或 CIDR","source"));
    return ()=>Object.fromEntries(Object.entries(fields).map(([k,x])=>[k,x.value.trim()]).filter(([,v])=>v));
  }
  function clear(names,initial={}){
    const d=recordModal("清理网关缓存"),box=el("div",undefined,"form-grid nm-cache-form");
    const mode=recordSelect("清理范围","scope",[["filter","按条件清理"],["expired","所有过期缓存"],["all","全部缓存"]]);
    const advanced=el("div",undefined,"form-grid full"),exact=field("精确域名","name",initial.name||""),zone=field("域名区域（含子域名）","zone");
    advanced.append(exact,zone);
    const read=filters(advanced,initial,names.flatMap(x=>nodeInfo(x,false).peers.map(p=>p.name)));
    mode.onchange=()=>{advanced.hidden=$("select",mode).value!=="filter";};
    box.append(mode,advanced);
    const footer=el("div",undefined,"dialog-actions");
    footer.append(button("取消",()=>d.close()),button("预览清理范围",()=>{
      const scope=$("select",mode).value,f=scope==="filter"?read():scope==="expired"?{state:"expired"}:{all:true};
      if(scope==="filter"){
        const name=$("input",exact).value.trim(),suffix=$("input",zone).value.trim();
        if(name)f.name=name;if(suffix)f.zone=suffix;
        if(!Object.keys(f).length)throw Error("请指定清理条件，或明确选择全部缓存");
      }
      return nodeCommands.preview("clear",names,{filter:f},d);
    },"primary"));
    d.append(el("p","目标网关 · "+names.join("、"),"help"),box,el("p","多项条件同时生效。已过期条目仍可用于故障缓存，清理后无法恢复。","zone-warning"),footer);
  }
  function open(name,initial={}){
    const dialog=recordModal(name+" · 缓存管理"),host=el("div",undefined,"nm-cache");
    const prefix="hmengine-dns.node-cache.";
    const list={key:"node-cache",prefix,page:1,size:readRecordPageSize(prefix)},pager=recordPager(()=>load(),list);
    const cards=el("div",undefined,"nm-cache-cards"),bar=el("div",undefined,"nm-toolbar"),advanced=el("details"),grid=el("div",undefined,"form-grid nm-cache-form"),area=el("div",undefined,"nm-data");
    advanced.append(el("summary","筛选条件"),grid);
    pager.element.setAttribute("aria-label","缓存分页");
    const info=nodeInfo(name,false),read=filters(grid,initial,info.peers.map(x=>x.name));
    let revision=0,delay;
    const restart=()=>{list.page=1;clearTimeout(delay);delay=setTimeout(load,310);};
    const search=searchBox("搜索域名、应答地址或来源 IP","",restart);
    if(initial.name){advanced.open=true;const exact=field("精确域名","name",initial.name);grid.prepend(exact);}
    grid.oninput=restart;
    bar.append(search,button("刷新缓存列表",load));
    if(control())bar.append(button("清理缓存",()=>clear([name],{...read(),name:$("input[name=name]",grid)?.value.trim()||""})));
    const note=el("p",undefined,"help");host.append(cards,bar,advanced,note,area,pager.element);dialog.append(host);
    dialog.addEventListener("close",()=>{revision++;clearTimeout(delay);},{once:true});
    async function load(){
      if(!host.isConnected)return;
      const seq=++revision;
      const f={...read(),name:$("input[name=name]",grid)?.value.trim()||"",search:$("input",search).value.trim()};
      try{
        const result=await nodeOp("cache",{node:name,filter:f,page:list.page,size:list.size});
        if(!host.isConnected||seq!==revision)return;
        const pages=Math.max(1,Math.ceil(result.matched/list.size));
        if(list.page>pages){list.page=pages;return load();}
        const node=nodeInfo(name,false),percent=node.sample?.hit_percent;
        cards.replaceChildren();
        for(const [k,v] of [["缓存条数",result.entries],["有效",result.total],["已过期",result.expired],["缓存用量",nodeCapacity(result.used)+" / "+nodeCapacity(result.budget)],["最近采样命中率",Number.isFinite(percent)?percent.toFixed(1)+"%":"—"]]){
          const item=el("div");item.append(el("small",k),el("strong",String(v)));cards.append(item);
        }
        note.textContent="匹配 "+result.matched+" 条 · "+nodeTime(new Date())+" · 按查询上下文分别计数，搜索词不作为清理条件";
        const rows=(result.items||[]).map(x=>{
          const nameBox=el("div"),ttl=el("div"),source=el("div"),hit=el("div");
          nameBox.append(el("strong",x.name),el("small",x.type+" · "+x.backend));
          source.append(el("span",x.source),el("small",x.view||"默认视图"));
          ttl.append(nodeFlag(x.expired?"已过期":x.ttl+" 秒",x.expired?"warn":"good"));
          if(x.negative)ttl.append(nodeFlag("负缓存","neutral"));
          hit.append(el("span",x.hits+" 次"),el("small","过期使用 "+x.stale_hits+" 次"));
          const more=el("details");
          more.append(el("summary","时间"),el("div","写入 "+recordTime(x.created)),el("div","到期 "+recordTime(x.expires)),el("div","最近使用 "+(x.hits?recordTime(x.last):"—")));
          const actions=el("div",undefined,"nm-actions");
          if(control())actions.append(button("清理",()=>nodeCommands.preview("clear",[name],{filter:{id:x.id,name:x.name,type:x.type,backend:x.backend}},dialog),"danger"));
          return [nameBox,x.answer,source,ttl,hit,more,actions];
        });
        area.replaceChildren(table(["域名 / 来源后端","解析结果","客户端 / 视图","剩余 TTL","命中","时间信息","操作"],rows));pager.update(pages);
      }catch(e){if(host.isConnected&&seq===revision){area.replaceChildren();notice(e.message);}}
    }
    load();
  }
  return {clear,open,describe};
})();