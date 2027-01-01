// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

"use strict";

const diagnosticReport=(()=>{
  const ms=v=>Number.isFinite(v)?(v<0.005?"< 0.01":v.toFixed(2))+" ms":"—";
  const ttl=v=>Number.isFinite(v)?v+" 秒":"—";
  const modes={query:"真实查询",gateway:"网关诊断",preview:"配置推演"};
  const typeName=t=>t==="both"?"A 和 AAAA":t;
  const answers=r=>(r.records||[]).filter(x=>x.section==="answer");
  const question=r=>r.name.toLowerCase()+"/"+r.type;
  function comparable(item,other){
    if(!item?.rows?.length||!other?.rows?.length)return false;
    const keys=new Set(item.rows.map(question));
    return other.rows.some(r=>keys.has(question(r)));
  }

  // 一次诊断可能得到明确的负应答、被规则终止，或根本没有执行。
  function kind(r){
    if(r.skipped)return ["未执行","warn","skip"];
    if(r.reason)return [r.reason.includes("超时")?"查询超时":"解析失败","bad","fail"];
    if(r.origin==="待转发")return ["待转发","neutral","other"];
    if(r.origin==="域名屏蔽")return ["域名已屏蔽","bad","other"];
    if(r.rcode==="REFUSED")return ["访问被拒绝","bad","other"];
    if(r.rcode==="NXDOMAIN")return ["域名不存在","warn","other"];
    if(r.truncated)return ["应答被截断","warn","other"];
    if(r.nodata)return ["无此类型记录","warn","other"];
    if(r.rcode==="NOERROR")return ["解析成功","good","ok"];
    return ["解析失败","bad","fail"];
  }
  const flag=r=>nodeFlag(...kind(r));
  const viewOf=r=>r.skipped||r.origin==="来源拒绝"||(!r.response&&r.reason)||
    (r.legacy&&!r.block_supported)||r.view==null?null:r.view;
  const viewName=r=>viewOf(r)===null?"—":r.view||"默认";
  const sourceOf=r=>r.skipped||(!r.response&&r.reason&&!r.steps?.length)?null:r.source||null;
  const nodeDuration=r=>r.skipped||r.legacy||r.reason&&!r.response&&!r.steps?.length?null:r.duration_us;
  const elapsed=r=>r.skipped?null:r.elapsed_ms;
  const ttlOf=r=>r.ttl??r.negative_ttl??r.gateway?.remaining;
  function value(r){
    if(r.reason)return r.reason;
    if(r.skipped)return "未发起查询";
    const result=answers(r).map(x=>x.type+" "+x.value).join(" · ");
    if(result)return result;
    if(r.block?.name)return "命中 "+r.block.name;
    if(r.nodata)return "未返回 "+r.type+" 记录";
    if(r.origin==="待转发")return r.group?"上游组 "+r.group:r.gateway?.candidates?.join(" → ")||"等待转发";
    return kind(r)[0];
  }
  const facts=pairs=>{
    const box=el("div",undefined,"dx-facts");
    for(const [name,v] of pairs){
      const item=el("div");
      item.append(el("small",name),v instanceof Node?v:el("strong",String(v??"—")));box.append(item);
    }
    return box;
  };
  function summary(r){
    return [r.node,r.name,r.type,"客户端 "+(sourceOf(r)||"—"),"视图 "+viewName(r),kind(r)[0],r.rcode,r.origin,value(r),
      "TTL "+ttl(ttlOf(r)),r.skipped?"耗时 —":ms(elapsed(r))].filter(Boolean).join(" · ");
  }
  function conditions(f){
    const compact=values=>values.length>2?values[0]+" 等 "+values.length+" 项":values.join("、");
    const source={remote:"连接来源",ip:"客户端 "+compact(f.source?.trim().split(/\s+/)||[]),
      sample:"示例 IP "+(f.sampleIP||f.views?.[0]||"—"),view:"指定视图 "+compact((f.views||[]).map(v=>v||"默认"))};
    const names=f.input.trim().split(/\s+/);
    return [names[0]+(names.length>1?" 等 "+names.length+" 个名称":""),typeName(f.type),source[f.sourceMode],compact(f.nodes)].join(" · ");
  }
  function options(f){
    return [f.rd?"RD 开启":"RD 关闭",f.edns?"EDNS "+f.size+" B":"EDNS 关闭",f.edns&&f.do?"DO 开启":"DO 关闭"].join(" · ");
  }
  function download(content){
    return DNSForms.file(DNSForms.filename("response","txt"),new Blob([content],{type:"text/plain;charset=UTF-8"}));
  }
  function reportFile(item,masked){
    const {form}=item;
    const parameters={rd:form.rd,edns:form.edns,do:!!(form.edns&&form.do),size:form.edns?form.size:null};
    const observed=r=>({result:kind(r)[0],source:sourceOf(r),view:viewOf(r),elapsed_ms:elapsed(r),
      duration_us:nodeDuration(r)});
    if(!masked)return DNSForms.download("diagnostics",{time:item.time,form:{...form,...parameters},
      rows:item.rows.map(r=>({...r,...observed(r)}))},"all",item.rows.length);
    const aliases=new Map(),labels={node:"节点",domain:"域名",ip:"地址",view:"视图",value:"记录"};
    const alias=(v,k)=>{
      if(!v)return v;
      const id=k+":"+v;
      if(!aliases.has(id))aliases.set(id,"【"+labels[k]+" "+(aliases.size+1)+"】");
      return aliases.get(id);
    };
    const rows=item.rows.map(r=>({
      ...observed(r),node:alias(r.node,"node"),name:alias(r.name,"domain"),source:alias(sourceOf(r),"ip"),view:alias(viewOf(r),"view"),
      type:r.type,origin:r.origin,rcode:r.rcode,ttl:r.ttl,negative_ttl:r.negative_ttl,
      records:r.records?.map(x=>({type:x.type,section:x.section,ttl:x.ttl,value:alias(x.value,"value")})),
      attempts:r.attempts?.map(x=>({tier:x.tier,duration_us:x.duration_us,rcode:x.rcode,tcp_retry:x.tcp_retry}))
    }));
    return DNSForms.download("diagnostics-masked",{mode:form.mode,time:item.time,parameters,rows},"all",rows.length);
  }

  // 记录身份含所有者、类型、区段和规范化值。TTL 只与对应记录比较，忽略应答顺序。
  function signatures(r){
    const byRecord=new Map(),answer=new Set();
    for(const x of r.records||[]){
      if(x.section==="additional")continue;
      const val=["NS","PTR","CNAME","MX","SRV","DNAME","SOA"].includes(x.type)?x.value.toLowerCase():x.value;
      const id=JSON.stringify([x.section,x.name.toLowerCase(),x.type,val]);
      if(!byRecord.has(id))byRecord.set(id,new Set());
      byRecord.get(id).add(x.ttl);
      if(x.section==="answer")answer.add(id);
    }
    const records=new Map([...byRecord].map(([key,set])=>[key,[...set].sort((a,b)=>a-b).join(",")]));
    return {answer:JSON.stringify([r.rcode,!!r.nodata,!!r.truncated,[...answer].sort()]),records};
  }
  function analyze(item,baseline){
    const groups=new Map(),notes=new Set(),entries=[];
    for(const run of baseline?[item,baseline]:[item]){
      for(const r of run.rows){
        const entry={r,index:entries.length,run,changes:new Set(),state:kind(r)[2]};
        entries.push(entry);
        const key=question(r);
        if(!groups.has(key))groups.set(key,[]);
        groups.get(key).push(entry);
      }
    }
    let common=0;
    for(const rows of groups.values()){
      if(baseline&&(!rows.some(x=>x.run===item)||!rows.some(x=>x.run===baseline)))continue;
      common++;
      const valid=rows.filter(x=>!x.r.skipped&&!x.r.reason);
      const mark=(set,msg)=>set.forEach(x=>x.changes.add(msg));
      const differs=(set,fn)=>new Set(set.map(fn).filter(v=>v!=null)).size>1;
      if(differs(rows,x=>x.state)&&valid.length!==rows.length)mark(rows,"执行结果");
      if(valid.length<2)continue;
      // 指定不同视图或来源是主动设置的比较条件，不能当作同步故障。
      const scopes=new Map();
      for(const x of valid){
        const f=x.run.form;
        const scope=JSON.stringify([f.mode,f.sourceMode==="view"?"view":"ip",f.sourceMode==="view"?viewOf(x.r):sourceOf(x.r),
          f.rd,f.edns,f.edns&&f.do,f.edns&&f.size]);
        if(!scopes.has(scope))scopes.set(scope,[]);
        scopes.get(scope).push(x);
        x.signatures=signatures(x.r);
      }
      if(scopes.size>1){
        notes.add("查询条件不同，按来源、指定视图和请求参数分别比较。");
        if(differs(valid,x=>x.signatures.answer))mark(valid,"不同条件下的应答");
      }
      if(differs(valid,x=>x.r.cluster||x.r.gateway?.cluster)){
        notes.add("节点所属集群不同，请分别核对配置。");
        mark(valid,"所属集群");
      }
      for(const set of scopes.values()){
        for(const [key,select] of [
          ["匹配视图",x=>viewOf(x.r)],["应答来源",x=>x.r.origin],["上游组",x=>x.r.group||""],
          ["解析版本",x=>x.r.version],["访问策略",x=>x.r.policy_version],["屏蔽快照",x=>x.r.block_version]
        ]){
          if(differs(set,select))mark(set,key);
        }
        if(differs(set,x=>x.signatures.answer)){
          mark(set,"应答或响应码");
          if(set.some(x=>x.r.origin==="上游解析"))notes.add("上游轮询或 CDN 调度可能返回不同地址。");
          if(set.some(x=>x.r.gateway))notes.add("请核对网关缓存时间和来源后端。");
        }
        const ttls=new Map();
        for(const x of set)for(const [id,v] of x.signatures.records){
          if(!ttls.has(id))ttls.set(id,new Set());
          ttls.get(id).add(v);
        }
        for(const x of set){
          if([...x.signatures.records.keys()].some(id=>ttls.get(id).size>1))x.changes.add("TTL");
          delete x.signatures;
        }
        if(differs(set,x=>x.r.negative_ttl))mark(set,"负缓存 TTL");
      }
    }
    return {entries,common,notes:[...notes]};
  }

  const sessions=new WeakMap(),sections=new WeakMap();
  const collate=new Intl.Collator("zh-CN",{numeric:true,sensitivity:"base"});
  const columns=[
    ["name","域名 / 类型",r=>r.name+" "+r.type],
    ["node","节点",r=>r.node],
    ["source","来源 / 视图",r=>[sourceOf(r),viewOf(r)].join(" ")],
    ["result","结果",r=>kind(r)[0]],
    ["origin","解析来源",r=>r.origin],
    ["answer","应答 / 说明",value],
    ["ttl","TTL",ttlOf],
    ["elapsed","耗时",elapsed]
  ].map(([key,label,get])=>({key,label,get}));
  function stack(top,bottom,cls=""){
    const line=el("div",undefined,cls);
    line.append(top instanceof Node?top:el("span",top||"—"));
    if(bottom)line.append(el("small",bottom));
    return line;
  }
  function matrix(box,item,baseline){
    const {entries,common,notes}=analyze(item,baseline);
    const fields=baseline?[{key:"time",label:"时间",get:(_,entry)=>entry.run.time},...columns]:columns;
    const prefix="hmengine-dns.diagnose.";
    const list=(!baseline&&sessions.get(item))||{key:"diagnose",columns:fields,prefix,page:1,size:readRecordPageSize(prefix),
      search:"",filters:{state:"",diff:false},sort:{key:"name",direction:"asc"}};
    if(!baseline)sessions.set(item,list);
    const count=state=>entries.filter(x=>x.state===state).length;
    const difference=entries.filter(x=>x.changes.size).length;
    const area=el("div",undefined,"dx-results"),stats=el("div",undefined,"dx-stats");
    const other=count("other");
    const hit=el("span",undefined,"dx-matched");
    hit.setAttribute("role","status");
    hit.style.minWidth="calc(4em + "+(String(entries.length).length*2)+"ch)";
    stats.append(hit);
    for(const [label,n,cls] of [["成功",count("ok"),"good"],["失败",count("fail"),"bad"],
      ["未执行",count("skip"),""],["其他",other,""],["有差异",difference,"change"]]){
      if(!n&&label==="其他")continue;
      const stat=el("span",label+" ");
      stat.append(el("b",String(n),n?cls:""));
      stats.append(stat);
    }
    if(other)stats.append(el("small","（"+[...new Set(entries.filter(x=>x.state==="other").map(x=>kind(x.r)[0]))].join("、")+"）"));
    if(baseline){
      const label=common?"共同查询项 "+common+" 组，按相同域名和类型对照。":"没有相同域名和类型的查询项，仅并排核对条件，不判定结果差异。";
      area.append(el("p",label,"help"));
    }
    area.append(stats);
    if(notes.length)area.append(el("p",notes.join(" "),"help dx-notes"));
    const toolbar=el("div",undefined,"dx-filters");
    const search=searchBox("搜索域名、节点、来源或应答",list.search,v=>{list.search=v;reset();});
    const state=el("select");
    state.setAttribute("aria-label","筛选诊断结果");
    for(const [k,title] of [["","全部结果"],["fail","仅看失败"],["skip","仅看未执行"],["ok","仅看成功"],["other","其他结果"]])
      state.add(new Option(title,k));
    state.value=list.filters.state;
    state.onchange=()=>{list.filters.state=state.value;reset();};
    const diff=button("仅看差异",()=>{list.filters.diff=!list.filters.diff;reset();});
    toolbar.append(search,state,diff);
    const card=ui.cardSort("诊断结果",list,sort),host=el("div",undefined,"dx-matrix");
    const pager=recordPager(draw,list,host,"诊断结果");
    area.append(toolbar,card.element,host,pager.element);
    box.append(area);
    function reset(){list.page=1;draw();}
    function sort(key){list.sort=nextRecordSort(list.sort,key);reset();}
    function open(entry,trigger){
      list.active=entry.index;
      for(const row of host.querySelectorAll("tr[data-index]"))row.classList.toggle("dx-active",Number(row.dataset.index)===list.active);
      trigger.focus({preventScroll:true});
      const d=recordModal("诊断详情",!!baseline);
      const body=el("div",undefined,"dx-detail");
      d.append(body);
      detail(body,entry.r,entry.run.form);
    }
    function cells(entry){
      const {r,run,changes}=entry;
      const trigger=button("详情",()=>open(entry,trigger));
      trigger.setAttribute("aria-label","详情 · "+r.node+" · "+r.name+" "+r.type);
      const origin=stack(r.origin,[r.group&&"组 "+r.group,r.version&&"版本 "+r.version.split(":")[0]].filter(Boolean).join(" · "));
      const answer=value(r);
      const brief=stack(answer.length>104?answer.slice(0,100)+"…":answer,changes.size?"差异 · "+[...changes].join("、"):"","dx-brief");
      if(answer.length>104)brief.title=answer;
      const source=stack(sourceOf(r),viewName(r));
      return [...(baseline?[stack(run===item?"所选":"对照",nodeTime(run.time))]:[]),
        stack(r.name,r.type),stack(r.node,r.role),source,stack(flag(r),r.rcode),origin,brief,ttl(ttlOf(r)),ms(elapsed(r)),trigger];
    }
    function draw(){
      const query=list.search.trim().toLowerCase();
      const filtered=entries.filter(({r,state,changes})=>
        (!list.filters.state||state===list.filters.state)&&(!list.filters.diff||changes.size)&&
        (!query||[r.node,r.name,r.role,r.type,sourceOf(r),viewName(r),r.origin,r.group,r.rcode,kind(r)[0],value(r),...changes]
          .some(x=>x?.toLowerCase().includes(query))));
      const {key,direction}=list.sort,get=fields.find(f=>f.key===key).get;
      filtered.sort((a,b)=>{
        const x=get(a.r,a),y=get(b.r,b);
        if(x==null||y==null)return Number(x==null)-Number(y==null);
        const order=typeof x==="number"?x-y:collate.compare(x,y);
        return direction==="asc"?order:-order;
      });
      pager.update(Math.ceil(filtered.length/list.size));
      card.update();
      diff.setAttribute("aria-pressed",String(list.filters.diff));
      hit.textContent="匹配 "+filtered.length+" / "+entries.length;
      const first=(list.page-1)*list.size,visible=filtered.slice(first,first+list.size);
      const grid=table([...fields.map(f=>recordSortHeader(f,sort,list.sort)),"操作"],visible.map(cells));
      const labels=[...fields.map(f=>f.label),"操作"];
      for(const [i,tr] of [...grid.querySelectorAll("tbody tr")].entries()){
        const entry=visible[i];
        tr.dataset.index=entry.index;
        tr.classList.toggle("dx-active",Number(tr.dataset.index)===list.active);
        for(const cell of tr.cells)cell.dataset.label=labels[cell.cellIndex];
        tr.onclick=e=>{
          if(!e.target.closest("button")&&window.getSelection()?.isCollapsed!==false)tr.querySelector("button").click();
        };
      }
      if(!visible.length)ui.empty(grid,"没有符合条件的诊断结果",button("清空搜索和筛选",()=>{
        $("input",search).value=list.search=state.value=list.filters.state="";list.filters.diff=false;reset();
      }));
      listMotion.replace(host,grid,list);
    }
    draw();
  }
  function compare(item,old,nested=false){
    const dialog=recordModal("诊断结果对比",nested,"wide");
    const header=el("div",undefined,"dx-baselines");
    for(const run of [item,old]){
      const info=stack((run===item?"所选":"对照")+" · "+nodeTime(run.time)+" · "+modes[run.form.mode],conditions(run.form));
      if(options(item.form)!==options(old.form))info.append(el("small",options(run.form)));
      header.append(info);
    }
    dialog.append(header);
    matrix(dialog,item,old);
  }
  function records(host,r){
    for(const [key,label] of [["answer","应答记录"],["authority","权威记录"],["additional","附加记录"]]){
      const part=(r.records||[]).filter(x=>x.section===key);
      if(!part.length)continue;
      const section=el("details",undefined,"dx-part");section.open=key==="answer";
      section.append(el("summary",label+" · "+part.length),table(["域名","类型","记录值","TTL","来源"],part.map(x=>{
        const b=el("div",undefined,"dx-value"),v=el("span",x.value);
        b.append(v,nodeLink("复制",()=>copyNodeField(v)));
        return [x.name,badge(x.type),b,ttl(x.ttl),x.origin||"—"];
      })));
      host.append(section);
    }
  }
  function detail(host,r,form){
    const {mode}=form;
    const preview=mode==="preview";
    const title=el("div",undefined,"dx-title");
    title.append(el("strong",r.name+" · "+r.type),el("span",r.node+" "+(r.role||"")));
    if(r.rcode)title.append(badge(r.rcode));
    if(r.authoritative)title.append(badge("权威应答"));
    host.replaceChildren(title);
    if(!r.reason&&!r.skipped){
      const answer=value(r);
      host.append(el("p",answer.length>200?answer.slice(0,196)+"…":answer,"dx-answer"));
    }
    if(r.reason)host.append(el("p",r.reason,"zone-warning"));
    if(r.legacy)host.append(el("p","旧版节点仅展示已有应答信息，查询路径、未提供的视图或连接来源不可推断。","help"));
    const pairs=[["查询结果",flag(r)],["解析来源",r.origin],["总耗时"+(preview?"（整批）":""),ms(elapsed(r))],
      ["节点处理",nodeDuration(r)==null?"—":ms(nodeDuration(r)/1000)],["应答 TTL",ttl(r.ttl)],["匹配视图",viewName(r)]];
    if(r.negative_ttl!=null)pairs.push(["负缓存 TTL",ttl(r.negative_ttl)]);
    const upstream=r.skipped?"未执行":mode!=="query"?"未访问（只读推演）":r.attempts?.length?"有 "+r.attempts.length+" 次尝试":r.legacy||r.reason?"无可核实信息":r.origin==="上游解析"?"已访问":"未访问";
    pairs.push(["实际使用的来源 IP",sourceOf(r)],["上游请求",upstream]);
    if(r.group)pairs.push(["上游组",r.group]);
    if(r.version)pairs.push(["解析版本",r.version.split(":")[0].slice(0,12)]);
    if(r.gateway){
      const g=r.gateway;
      pairs.push(["后端心跳",g.healthy+" / "+g.total],["故障缓存模式",g.outage?"是":"否"],["对应后端",g.backend]);
      if(g.remaining!=null)pairs.push(["缓存剩余",ttl(g.remaining)],["缓存类型",g.negative?"负缓存":"普通缓存"],["缓存版本",g.cache_version?.split(":")[0]]);
    }
    host.append(facts(pairs));
    if(r.block)host.append(el("p","命中屏蔽规则 "+r.block.name+" · "+(r.block.view||"所有视图")+(r.block.matched?" · 别名目标 "+r.block.matched:""),"zone-warning"));
    if(r.nodata)host.append(el("p","名称未返回所查询类型的记录，请检查强制解析、权威区域和访问策略。","help"));
    if(r.gateway?.candidates?.length&&r.origin==="待转发")host.append(el("p","预计后端顺序 · "+r.gateway.candidates.join(" → "),"help"));
    records(host,r);
    if((r.links||[]).length||r.node){
      const links=el("div",undefined,"dx-actions dx-links");
      const entries=[...(r.links||[]),{page:"nodes",label:r.node}];
      if(r.gateway)entries.push({page:"nodes",cache:true,label:"查看相关缓存"});
      for(const ref of entries){
        const label=pages.find(x=>x[0]===ref.page)?.[2];
        if(label)links.append(button((ref.cache?"":label+" · ")+ref.label,()=>{ui.closeDrawers();dnsDiagnostic.visit(r,ref);}));
      }
      host.append(links);
    }
    function disclosure(name,content){
      const part=el("details",undefined,"dx-part");
      part.append(el("summary",name),content);host.append(part);
    }
    if(r.steps?.length){
      const path=el("ol",undefined,"dx-path");
      for(const step of r.steps)path.append(el("li",step));
      if(upstream==="未访问")path.append(el("li","跳过上游请求","dx-skip"));
      disclosure("解析过程",path);
    }
    if(r.attempts?.length){
      const body=upstreamTestResult({ok:!r.attempts.at(-1).reason,rcode:r.attempts.at(-1).rcode,
        duration_us:r.attempts.reduce((n,a)=>n+a.duration_us,0),attempts:r.attempts});
      disclosure("上游请求追踪",body);
    }
    disclosure("版本与查询上下文",detailFacts([
      ["提交条件",conditions(form)],["请求参数",options(form)],
      ["业务版本",r.revision!=null?String(r.revision):"—"],["解析版本",r.version,true],
      ["访问策略版本",r.policy_version,true],["屏蔽快照版本",r.block_version,true],
      ...(r.gateway?.cache_version?[["缓存写入版本",r.gateway.cache_version,true]]:[])
    ]));
    if(r.response){
      const raw=el("details",undefined,"dx-part"),pre=el("pre",r.response),tools=el("div",undefined,"dx-actions");
      tools.append(button("复制报文",()=>copyNodeField(pre)),DNSForms.action("下载文本",()=>download(r.response)));
      raw.append(el("summary","原始 DNS 报文"),tools,pre);host.append(raw);
    }
    const saved=sections.get(r)||new Map();
    sections.set(r,saved);
    for(const part of host.querySelectorAll(".dx-part")){
      const key=$("summary",part).textContent;
      if(saved.has(key))part.open=saved.get(key);
      part.addEventListener("toggle",()=>saved.set(key,part.open));
    }
  }

  function show(out,item,prev){
    const {form,rows}=item;
    const tools=[button("复制摘要",()=>copyNodeField(el("span",rows.map(summary).join("\n")))),
      button("导出报告 · 全部 "+rows.length+" 条",()=>{
        const d=recordModal("导出诊断报告",false,"center"),bar=el("div",undefined,"dialog-actions");
        const exportAs=masked=>{reportFile(item,masked);d.close();};
        bar.append(button("导出完整报告",()=>exportAs(false)),button("脱敏导出",()=>exportAs(true),"primary"));
        d.append(el("p","导出本次全部 "+rows.length+" 条结果，不受当前筛选和分页影响。完整报告包含域名、地址、应答报文及处理路径。脱敏报告使用代号，省略原始报文、规则、连接详情和自由文本。","help"),bar);
      })];
    if(comparable(item,prev)){
      const compareLast=button("对比上一次",()=>compare(item,prev));
      compareLast.title="与 "+nodeTime(prev.time)+" 的同模式结果对比";
      tools.unshift(compareLast);
    }
    const box=panel(modes[form.mode]+"结果 · "+nodeTime(item.time),tools);
    const scope={gateway:"只读检查，未转发",preview:"配置推演，未访问上游",query:"后端直查，未经过网关"}[form.mode];
    const applied=el("p",conditions(form)+" · "+scope,"help dx-applied");
    applied.title=applied.textContent;
    if(rows.length>1)box.append(applied);
    const checked=rows.filter(r=>viewOf(r)!==null);
    if(form.sourceMode==="sample"&&checked.some(r=>r.view!==form.views[0])){
      box.append(el("p","示例 IP 与部分节点的实际视图不符，请核对当前策略和同步状态。","zone-warning"));
    }else if(form.sourceMode!=="view"&&form.expected!==undefined&&checked.some(r=>r.view!==form.expected)){
      box.append(el("p","实际视图与预期视图不同，请检查客户端来源和视图优先级。","zone-warning"));
    }
    if(form.expectGroup&&rows.some(r=>!r.skipped&&!r.reason&&r.group!==form.expectGroup))
      box.append(el("p","本次未使用预期的上游组，请核对解析过程。","zone-warning"));
    if(rows.length>1)matrix(box,item);
    else if(rows.length){
      const host=el("div",undefined,"dx-detail");
      detail(host,rows[0],form);
      $(".dx-title",host).append(el("small",scope));box.append(host);
    }else box.append(el("p","未收到诊断结果","zone-warning"));
    out.replaceChildren(box);
  }
  return {show,compare,comparable};
})();
