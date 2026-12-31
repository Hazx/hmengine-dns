// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

"use strict";

const nodeCache=(()=>{
  const states={active:"TTL 有效",expired:"TTL 已过期",negative:"负缓存",positive:"正缓存",stale:"普通过期",business:"业务已到期",changed:"版本或策略变化",denied:"规则拦截"};
  const origins={local:"内网记录",upstream:"上游解析"};
  const usable={yes:"可用",no:"不可用"};
  const labels={name:"精确域名",zone:"域名区域",type:"记录类型",backend:"后端",view:"视图",state:"状态",source:"客户端",id:"单条缓存",origin:"缓存来源",usable:"故障时",include_aliases:"包含关联别名"};
  const fmt=n=>Number.isFinite(n)?n.toLocaleString("zh-CN"):"—";
  const bytes=n=>!Number.isFinite(n)?"—":n>0&&n<1024?"< 0.001 MB":nodeCapacity(n);
  const percent=(a,b)=>overviewPercent(a,b);
  const q=(d,k)=>Number.isFinite(d?.[k+"_ms"])?"≤ "+d[k+"_ms"]+" ms":Number.isFinite(d?.[k+"_over_ms"])?"> "+d[k+"_over_ms"]+" ms":"—";
  const v2=name=>nodeInfo(name,false).status?.cache_schema>=2;
  const selected=(key,value)=>({state:states,origin:origins,usable})[key]?.[value]??(value==="@default"?"默认":value);
  let current;
  function describe(filter={}){
    if(filter.all)return "清理所选网关的全部缓存";
    return Object.entries(filter).filter(([,v])=>v).map(([k,v])=>k==="include_aliases"?labels[k]:(labels[k]||k)+" "+selected(k,v)).join(" · ");
  }
  function previewLabel(x){
    if(x.result==="skipped")return "—";
    const label=el("div",fmt(x.count)+" 条"+(x.bytes==null?"":" · "+bytes(x.bytes)));
    if(x.usable!=null)label.append(el("small","故障时可用 "+fmt(x.usable)+" 条"));
    return label;
  }
  function filters(grid,initial,backendNames,modern,clean){
    const fields={};
    function add(key,control){
      grid.append(control);fields[key]=$("input,select",control);
      if(initial[key])fields[key].value=initial[key];
    }
    add("name",field("精确域名","name"));
    add("zone",field("域名区域（含子域名）","zone"));
    add("backend",recordSelect("来源后端","backend",[["","全部"],...[...new Set([...backendNames,...nodes.backends.map(v=>v.name)])].map(n=>[n,n])]));
    add("type",recordSelect("记录类型","type",[["","全部"],...[...new Set([...recordTypes,"HTTPS","SVCB","CAA","DS","DNSKEY","NAPTR","TLSA","ANY",initial.type].filter(Boolean))].map(n=>[n,n])]));
    add("state",recordSelect("缓存状态","state",[["","全部"],...Object.entries(states).slice(0,modern?Object.keys(states).length:3)]));
    add("view",field("解析视图","view"));fields.view.placeholder="默认视图填 @default";
    add("source",field("客户端 IP 或 CIDR","source"));
    if(modern){
      add("origin",recordSelect("缓存来源","origin",[["","全部"],...Object.entries(origins)]));
      add("usable",recordSelect("故障时可用性","usable",[["","全部"],...Object.entries(usable)]));
      const aliases=el("label",undefined,"nm-cache-alias"),check=el("input",undefined,"record-selection");
      check.type="checkbox";check.name="include_aliases";check.checked=!clean&&!!initial.include_aliases;
      aliases.append(check,el("span",clean?"同时清理关联别名":"包含关联别名"));grid.append(aliases);
      if(clean&&initial.include_aliases)grid.append(el("small","清理范围默认不包含查询时勾选的关联别名。","help full"));
      fields.include_aliases=check;
      function sync(){
        check.disabled=!fields.name.value.trim()&&!fields.zone.value.trim();
        if(check.disabled)check.checked=false;
        aliases.title=check.disabled?"填写精确域名或域名区域后可选":"将指向目标的 CNAME 纳入名称匹配范围";
      }
      fields.name.oninput=fields.zone.oninput=sync;sync();
    }
    return ()=>Object.fromEntries(Object.entries(fields).map(([k,x])=>[k,x.type==="checkbox"?x.checked:x.value.trim()]).filter(([,v])=>v));
  }
  function clear(names,initial={},source=null){
    const d=recordModal("清理网关缓存"),box=el("div",undefined,"form-grid nm-cache-form");
    const modern=names.every(v2),panel=el("div",undefined,"nm-clear-panel");
    const mode=recordSelect("清理范围","scope",[["filter","按条件清理"],["expired","所有 TTL 过期缓存"],["all","全部缓存"]]);
    const advanced=el("div",undefined,"form-grid full");
    const read=filters(advanced,initial,names.flatMap(x=>nodeInfo(x,false).peers.map(p=>p.name)),modern,true);
    mode.onchange=()=>{
      advanced.hidden=$("select",mode).value!=="filter";
      if(modern)$("[name=include_aliases]",advanced).checked=false;
    };
    box.append(mode,advanced);
    const footer=el("div",undefined,"dialog-actions");
    footer.append(button("取消",()=>finishPreview(d)),button("预览清理范围",()=>{
      const scope=$("select",mode).value,f=scope==="filter"?read():scope==="expired"?{state:"expired"}:{all:true};
      if(!Object.keys(f).length)throw Error("请指定清理条件，或明确选择全部缓存");
      return nodeCommands.preview("clear",names,{filter:f},d);
    },"primary"));
    if(source?.search.value.trim())panel.append(el("p","列表中的搜索词不参与清理，请确认下方条件。","zone-warning"));
    panel.append(el("p","目标网关 · "+names.join("、"),"help"),box,el("p","多项条件同时生效。普通过期缓存可用于故障响应，清理后无法恢复。","zone-warning"));
    if(!modern)panel.append(el("p","部分目标不支持扩展条件，仅提供通用清理选项。","help"));
    panel.append(footer);
    d.append(panel);
    ui.drawerDraft(d);
  }
  function finishPreview(d){
    // 单条清理直接从列表进入预览，按条件清理另开表单。只关闭后者，保留列表现场。
    if($(".nm-clear-panel",d))d.close();
  }
  function afterClear(report){
    const view=current;
    if(!view?.host.isConnected||!view.dialog.open)return;
    const row=report.rows.find(x=>x.name===view.name);
    if(!row)return;
    view.feedback.textContent=(nodeResults[row.result]||"")+" · "+(row.message||"请核对操作历史")+(row.freed_bytes!=null?" · 释放 "+bytes(row.freed_bytes):"");
    view.feedback.hidden=false;
    if(["success","partial"].includes(row.result))view.load();
  }
  function badgeFor(x){
    if(x.eligibility==="fresh"||!x.expired&&!x.eligibility)return nodeFlag(x.ttl+" 秒","good");
    const key=x.eligibility||"expired";
    return nodeFlag(states[key]||"不可用",key==="stale"||key==="expired"?"warn":"bad");
  }
  async function details(name,x){
    const d=recordModal("缓存详情 · "+name,true),body=el("div",undefined,"nm-data");
    d.append(body);
    const request=new AbortController();
    d.addEventListener("close",()=>request.abort(),{once:true});
    async function load(){
     if(!d.open||!body.isConnected||request.signal.aborted)return;
     ui.detailLoading(body,"读取缓存详情");
     try{
      const result=await nodeOp("cache",{node:name,filter:{id:x.id},size:1,page:1},request.signal);
      if(!d.open||!body.isConnected||request.signal.aborted)return;
      body.replaceChildren();
      const row=result.items?.find(v=>v.id===x.id);
      if(!row){body.append(el("p","该缓存已被替换或清除，请刷新列表。","help"));return}
      const group=row.group==="*"?"多个上游组":row.group;
      const section=detailFacts(
        [["域名",row.name,true],["记录类型",row.type],["响应",row.negative?"负缓存":"正缓存"],["应答内容",row.answer,true],["关联域名",row.aliases?.join(" → "),true]],
        [["来源后端",row.backend],["缓存来源",origins[row.origin]],["上游组",group],["视图",row.view||"默认视图"],["客户端 IP",row.source],["计费用量",bytes(row.bytes)],["写入解析版本",row.version,true]],
        [["原始 TTL",row.original_ttl==null?"—":row.original_ttl+" 秒"],["剩余 TTL",row.ttl+" 秒"],["写入时间",recordTime(row.created)],["到期时间",recordTime(row.expires)],["业务截止时间",row.hard_until===0?"无":recordTime(row.hard_until)],["故障时可用",row.usable==null?"—":row.usable?"是":"否"],["实际命中",fmt(row.hits)+" 次"],["过期命中",fmt(row.stale_hits)+" 次"],["最近命中",row.hits?recordTime(row.last):"—"],["当前状态",badgeFor(row)]]);
      body.append(section);
      if(result.schema!==2)body.append(el("p","当前网关仅提供摘要及基础字段。","help"));
      interactions.fade(body);
     }catch(e){if(!request.signal.aborted&&body.isConnected&&d.open)ui.detailError(body,e.message,load)}
    }
    await load();
  }
  function open(name,initial={}){
    const dialog=recordModal(name+" · 缓存管理",false,"wide"),host=el("div",undefined,"nm-cache");
    const prefix="hmengine-dns.node-cache.";
    const list={key:"node-cache",prefix,page:1,size:readRecordPageSize(prefix)},pager=recordPager(()=>load(),list);
    const cards=el("div",undefined,"nm-cache-cards"),bar=el("div",undefined,"nm-toolbar"),advanced=el("details"),grid=el("div",undefined,"form-grid nm-cache-form"),area=el("div",undefined,"nm-data");
    advanced.append(el("summary","筛选条件"),grid);
    advanced.open=!!Object.keys(initial).length;
    pager.element.setAttribute("aria-label","缓存分页");
    const info=nodeInfo(name,false),modern=v2(name),read=filters(grid,initial,info.peers.map(x=>x.name),modern,false);
    let revision=0,delay,request,criteriaKey="";
    const clearEntries=button("清理缓存",()=>clear([name],read(),view));
    function pending(){
      area.inert=clearEntries.disabled=true;
      area.setAttribute("aria-busy","true");
      pager.busy(true);
    }
    const restart=()=>{revision++;pending();request?.abort();list.page=1;clearTimeout(delay);delay=setTimeout(load,310);};
    const search=searchBox("搜索域名、应答地址或来源 IP","",restart);
    grid.oninput=restart;
    const sort=el("select");sort.setAttribute("aria-label","缓存排序");sort.name="sort";
    sort.add(new Option("默认排序",""));
    for(const [k,t] of [["hits","命中次数"],["last","最近使用"],["ttl","剩余 TTL"],["bytes","占用空间"]]){
      sort.add(new Option(t+" ↓",k+"-desc"));sort.add(new Option(t+" ↑",k+"-asc"));
    }
    sort.onchange=()=>{list.page=1;load()};
    const feedback=el("p",undefined,"help");feedback.hidden=true;
    const view={name,dialog,host,search:$("input",search),load,feedback};current=view;
    bar.append(search);
    if(modern)bar.append(sort);
    bar.append(button("刷新缓存列表",load));
    if(control())bar.append(clearEntries);
    const note=el("p",undefined,"help"),chips=el("div");
    function removeFilter(key){
      for(const field of grid.querySelectorAll("input,select")){
        if(key&&field.name!==key)continue;
        if(field.type==="checkbox")field.checked=false;else field.value="";
      }
      if(!key){view.search.value="";view.search.dispatchEvent(new Event("input"));}
      $("input[name=name]",grid)?.dispatchEvent(new Event("input",{bubbles:true}));
    }
    host.append(cards,bar,advanced,chips,note,feedback,area,pager.element);dialog.append(host);
    dialog.addEventListener("close",()=>{revision++;request?.abort();clearTimeout(delay);if(current===view)current=null},{once:true});
    async function load(){
      if(!host.isConnected)return;
      const seq=++revision;
      request?.abort();request=new AbortController();clearTimeout(delay);
      const criteria=read(),f={...criteria,search:view.search.value.trim()};
      if(criteriaKey!==JSON.stringify(criteria)){
        criteriaKey=JSON.stringify(criteria);
        interactions.bar(chips,ui.chips(null,Object.entries(criteria).map(([k,v])=>({label:describe({[k]:v}),remove:()=>removeFilter(k)})),()=>removeFilter()));
      }
      const [key,order]=sort.value.split("-");
      pending();
      try{
        const result=await nodeOp("cache",{node:name,filter:f,page:list.page,size:list.size,sort:key,desc:order==="desc"},request.signal);
        if(!host.isConnected||seq!==revision)return;
        const pages=Math.max(1,Math.ceil(result.matched/list.size));
        if(list.page>pages){list.page=pages;return load();}
        const node=nodeInfo(name,false),percent=node.sample?.hit_percent;
        const fields=result.schema===2?
          [["缓存总条数",fmt(result.entries)],["有效",fmt(result.fresh)],["普通过期",fmt(result.stale)],["业务已到期",fmt(result.hard_expired)],["负缓存",fmt(result.negative)],["故障时可用",fmt(result.usable)]]:
          [["缓存总条数",fmt(result.entries)],["TTL 有效",fmt(result.total)],["TTL 已过期",fmt(result.expired)]];
        fields.push(["缓存用量 / 预算",nodeCapacity(result.used)+" / "+nodeCapacity(result.budget)],["最近采样命中率",node.error||node.expired||!Number.isFinite(percent)?"—":percent.toFixed(1)+"%"]);
        const fragment=document.createDocumentFragment();
        for(const [k,v] of fields){
          const item=el("div");item.append(el("small",k),el("strong",String(v)));fragment.append(item);
        }
        if(cards.textContent!==fragment.textContent)cards.replaceChildren(fragment);
        note.className="help";
        note.textContent="匹配 "+fmt(result.matched)+" 条 · "+nodeTime(new Date())+" · 按查询上下文分别计数，搜索词不作为清理条件"+(result.schema===2?"":" · 当前网关仅支持基础字段");
        const rows=(result.items||[]).map(x=>{
          const nameBox=el("div"),ttl=el("div"),source=el("div"),hit=el("div"),time=el("div"),answer=el("div",undefined,"nm-cache-answer");
          nameBox.append(el("strong",x.name),el("small",[x.type,x.backend,origins[x.origin]].filter(Boolean).join(" · ")));
          source.append(el("span",x.source),el("small",x.view||"默认视图"));
          ttl.append(badgeFor(x));
          if(x.negative)ttl.append(nodeFlag("负缓存","neutral"));
          hit.append(el("span",fmt(x.hits)+" 次"),el("small","过期使用 "+fmt(x.stale_hits)+" 次"));
          time.append(el("span",x.hits?nodeTime(x.last,true):"—"));
          if(x.bytes!=null)time.append(el("small",bytes(x.bytes)));
          time.title="写入 "+recordTime(x.created)+"\n到期 "+recordTime(x.expires);
          answer.append(el("span",x.answer));if(x.truncated)answer.append(el("small","摘要 · 详情查看完整应答"));
          const actions=el("div",undefined,"nm-actions");
          actions.append(button("缓存详情",()=>details(name,x)));
          if(control())actions.append(button("清理此条",()=>nodeCommands.preview("clear",[name],{filter:{id:x.id,name:x.name,type:x.type,backend:x.backend}},dialog),"danger"));
          return [nameBox,answer,source,ttl,hit,time,actions];
        });
        const columns=["域名 / 来源","解析结果","客户端 / 视图","剩余 TTL","命中","最近命中 / 占用","操作"];
        const wrap=overviewTable(columns,rows);
        if(!rows.length)ui.empty(wrap,result.entries?"没有符合条件的缓存":"该网关暂无缓存",view.search.value||Object.keys(criteria).length?button("清空筛选",()=>removeFilter()):null);
        // 新缓存条目的显示内容可能相同，详情和清理操作仍必须绑定本次查询返回的条目 ID。
        listMotion.replace(area,wrap,{...list,search:f.search,filters:criteria,sort:sort.value});
        area.inert=clearEntries.disabled=false;
        pager.update(pages);
      }catch(e){
        if(host.isConnected&&seq===revision&&e.name!=="AbortError"){
          note.className="help nm-cache-error";
          note.textContent="缓存读取失败，"+(area.firstChild?"当前显示的是上次读取结果，已暂停操作。":"")+"请点击「刷新缓存列表」重试。";
          notice(e.message);
        }
      }finally{if(seq===revision)area.removeAttribute("aria-busy");}
    }
    load();
  }
  function statsRows(x){
    const num=key=>fmt(x?.[key]);
    return [
      ["可缓存请求",num("eligible")],["可缓存请求命中率",percent(x?.hits,x?.eligible)],
      ["正常命中率",percent(x?.fresh_hits,x?.eligible)],["正常 / 过期命中",num("fresh_hits")+" / "+num("stale_hits")],
      ["负缓存命中",num("negative_hits")],["故障未命中",num("stale_misses")],
      ["请求合并",num("merged")],["绕过缓存",num("bypassed")],
      ["未命中总数",num("misses")],["无缓存 / TTL 过期",num("miss_absent")+" / "+num("miss_ttl")],
      ["业务到期 / 版本变化",num("miss_business")+" / "+num("miss_changed")],["并发拒绝",num("overload")],
      ["预刷新成功率",percent(x?.prefetch_success,x?.prefetch_success+x?.prefetch_failed)],["启动 / 成功",num("prefetch_started")+" / "+num("prefetch_success")],
      ["失败 / 跳过 / 丢弃",num("prefetch_failed")+" / "+num("prefetch_skipped")+" / "+num("prefetch_discarded")],
      ["淘汰速率",x?.seconds>0?fmt(x.evictions/x.seconds)+" 条/秒":"—"],
      ["增量 / 整代失效",num("delta")+" / "+num("full")],["失效条数",num("invalidated")],
      ["单条超预算",num("oversized")],["容量淘汰",num("evictions")],
      ["命中延迟 P95",q(x,"p95")],["命中延迟 P99",q(x,"p99")]
    ];
  }
  function stats(name,x,ms){
    const d=recordModal(name+" · 缓存运行详情",true),box=el("div",undefined,"nm-data");
    const valid=x?.seconds>0;
    const coverage=valid?overviewRangeLabel(ms)+" · 有效采样 "+uptime(Math.round(x.seconds))+(x.partial||x.seconds*1000+(summary.interval_ms||10000)<ms?" · 覆盖不完整":""):"此时段没有可用的缓存明细，请核对网关版本及采集状态。";
    box.append(el("p",coverage,"help"));
    if(valid)box.append(detailFacts(statsRows(x)),el("p","正常命中不含过期响应。预刷新成功率按成功和失败次数计算，跳过及丢弃单独统计。","help"));
    d.append(box);
  }
  return {clear,open,describe,previewLabel,afterClear,finishPreview,stats,statsRows,q,bytes};
})();
