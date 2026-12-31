// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

"use strict";

const diagnosticReport=(()=>{
  const text=v=>String(v??"—"),ms=v=>Number.isFinite(v)?(v<0.005?"< 0.01":v.toFixed(2))+" ms":"—";
  const ttl=v=>Number.isFinite(v)?v+" 秒":"—";
  function kind(r){
    if(r.skipped)return ["未执行","warn"];
    if(r.origin==="待转发")return ["待转发","neutral"];
    if(r.origin==="域名屏蔽")return ["域名已屏蔽","bad"];
    if(r.rcode==="REFUSED")return ["访问被拒绝","bad"];
    if(r.rcode==="NXDOMAIN")return ["域名不存在","warn"];
    if(r.truncated)return ["应答被截断","warn"];
    if(r.nodata)return ["无此类型记录","warn"];
    if(r.rcode==="NOERROR")return ["解析成功","good"];
    if(r.reason?.includes("超时"))return ["查询超时","bad"];
    return ["解析失败","bad"];
  }
  const flag=r=>nodeFlag(...kind(r));
  const answers=r=>(r.records||[]).filter(x=>x.section==="answer");
  const value=r=>answers(r).map(x=>x.type+" "+x.value).join(" · ")||r.group||r.reason||r.rcode||"—";
  const facts=(pairs)=>{
    const box=el("div",undefined,"dx-facts");
    for(const [name,v] of pairs){
      const item=el("div");
      item.append(el("small",name),v instanceof Node?v:el("strong",text(v)));box.append(item);
    }
    return box;
  };
  function summary(r){
    return [r.node,r.name,r.type,"客户端 "+(r.source||"—"),"视图 "+(r.view||"默认"),kind(r)[0],r.rcode,r.origin,value(r),
      "TTL "+ttl(r.ttl??r.negative_ttl),ms(r.elapsed_ms)].filter(Boolean).join(" · ");
  }
  function download(content){
    const a=el("a");a.href=URL.createObjectURL(new Blob([content],{type:"text/plain;charset=UTF-8"}));
    a.download="dns-response.txt";a.click();setTimeout(()=>URL.revokeObjectURL(a.href),1000);
  }
  function reportFile(item,masked){
    if(!masked)return DNSForms.download("dns-diagnostics.json",item);
    const aliases=new Map();
    const names={node:"节点",domain:"域名",ip:"地址",view:"视图",value:"记录"};
    const alias=(v,k)=>{
      if(!v)return undefined;
      const id=k+":"+v;
      if(!aliases.has(id))aliases.set(id,"【"+names[k]+" "+(aliases.size+1)+"】");
      return aliases.get(id);
    };
    const rows=item.rows.map(r=>({
      node:alias(r.node,"node"),name:alias(r.name,"domain"),source:alias(r.source,"ip"),view:alias(r.view,"view"),
      type:r.type,origin:r.origin,rcode:r.rcode,result:kind(r)[0],ttl:r.ttl,negative_ttl:r.negative_ttl,
      duration_us:r.duration_us,elapsed_ms:r.elapsed_ms,
      records:r.records?.map(x=>({type:x.type,section:x.section,ttl:x.ttl,value:alias(x.value,"value")})),
      attempts:r.attempts?.map(x=>({tier:x.tier,duration_us:x.duration_us,rcode:x.rcode,tcp_retry:x.tcp_retry}))
    }));
    DNSForms.download("dns-diagnostics-masked.json",{mode:item.form.mode,time:item.time,rows});
  }
  function normalized(r){
    const vals=answers(r).map(x=>{
      const val=["NS","PTR","CNAME","MX","SRV","DNAME","SOA"].includes(x.type)?x.value.toLowerCase():x.value;
      return [x.name.toLowerCase(),x.type,val].join(" ");
    });
    return JSON.stringify([r.rcode,r.nodata,r.truncated,r.origin==="待转发"?r.group:"",[...new Set(vals)].sort()]);
  }
  function differences(rows){
    const info=new Set(),groups=new Map();
    for(const r of rows){
      if(r.reason||r.skipped)info.add("部分诊断未完成，请核对节点状态及错误原因");
      const id=r.name+"/"+r.type;
      if(!groups.has(id))groups.set(id,[]);
      groups.get(id).push(r);
    }
    for(const set of groups.values()){
      const valid=set.filter(r=>!r.skipped&&!r.reason);
      if(valid.length<2)continue;
      const diff=fn=>new Set(valid.map(fn).filter(v=>v!=null)).size>1;
      if(diff(r=>r.source))info.add("客户端来源不同");
      if(diff(r=>r.view))info.add("匹配视图不同");
      if(diff(r=>r.cluster||r.gateway?.cluster))info.add("所属集群不同");
      if(diff(r=>r.version))info.add("解析版本不同，请核对同步进度");
      if(diff(r=>r.block_version)||diff(r=>r.policy_version))info.add("屏蔽或访问策略快照不同");
      if(diff(r=>r.origin))info.add("应答来源不同，请检查网关缓存、规则或转发路径");
      if(diff(normalized)){
        info.add("应答集合或响应码存在差异");
        if(valid.some(r=>r.origin==="上游解析"))info.add("上游可能按 CDN 或负载均衡返回不同地址");
        if(valid.some(r=>r.gateway))info.add("请核对各网关的缓存时间和来源后端");
      }
      if(diff(r=>JSON.stringify((r.records||[]).filter(x=>x.section!=="additional").map(x=>x.ttl).sort())))info.add("TTL 存在差异");
    }
    return [...info];
  }
  function matrix(rows,choose,times){
    const body=el("div",undefined,"dx-matrix");
    const notes=differences(rows);
    if(notes.length)body.append(el("p",notes.join(" · "),"zone-warning"));
    const grid=table([...(times?["时间"]:[]),"节点","域名 / 类型","来源 / 视图","结果","解析来源","应答 / 说明","TTL","总耗时","解析版本"],rows.map((r,j)=>{
      const label=r.node+" "+(r.role||"");
      const title=el("div");title.append(el("span",r.name),el("small",r.type));
      const src=el("div");src.append(el("span",r.source||"—"),el("small",r.view||"默认"));
      const ver=el("span",r.version?.split(":")[0]?.slice(0,12)||"—");ver.title=r.version||"";
      const brief=value(r);
      return [...(times?[nodeTime(times[j])]:[]),choose?nodeLink(label,()=>choose(j)):label,title,src,flag(r),r.origin,brief.length>104?brief.slice(0,100)+"…":brief,ttl(r.ttl??r.negative_ttl),r.skipped?"—":ms(r.elapsed_ms),ver];
    }));
    const headings=[...grid.querySelectorAll("th")].map(th=>th.textContent);
    for(const tr of grid.querySelectorAll("tbody tr"))[...tr.cells].forEach((cell,index)=>cell.dataset.label=headings[index]);
    body.append(grid);return body;
  }
  function compare(item,old,nested=false){
    const dialog=recordModal("诊断结果对比",nested,"wide");
    const rows=[...item.rows,...old.rows];
    dialog.append(el("p","按相同域名和类型比较应答，忽略应答顺序，TTL 单独比较。","help"),
      matrix(rows,null,rows.map((_,i)=>i<item.rows.length?item.time:old.time)));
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
  function detail(host,r,mode){
    const preview=mode==="preview";
    const title=el("div",undefined,"dx-title");
    title.append(el("strong",r.name+" · "+r.type),el("span",r.node+" "+(r.role||"")));
    if(r.rcode)title.append(badge(r.rcode));
    if(r.authoritative)title.append(badge("权威应答"));
    host.replaceChildren(title);
    if(r.reason)host.append(el("p",r.reason,"zone-warning"));
    if(r.legacy)host.append(el("p","旧版节点仅展示已有应答信息，查询路径、未提供的视图或连接来源不可推断。","help"));
    const pairs=[["查询结果",flag(r)],["解析来源",r.origin],["总耗时"+(preview?"（整批）":""),r.skipped?"—":ms(r.elapsed_ms)],
      ["节点处理",r.legacy||r.skipped||r.duration_us==null?"—":r.duration_us===0?"< 0.01 ms":ms(r.duration_us/1000)],["应答 TTL",ttl(r.ttl)],["匹配视图",r.skipped||(!r.response&&r.reason)||r.origin==="来源拒绝"||r.legacy&&!r.block_supported?"—":r.view||"默认"]];
    if(r.negative_ttl!=null)pairs.push(["负缓存 TTL",ttl(r.negative_ttl)]);
    const upstream=mode!=="query"?"未访问（只读推演）":r.skipped?"未执行":r.attempts?.length?"有 "+r.attempts.length+" 次尝试":r.legacy||r.reason?"无可核实信息":r.origin==="上游解析"?"已访问":"未访问";
    pairs.push(["实际使用的来源 IP",r.source||"—"],["上游请求",upstream]);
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
    if((r.links||[]).length||r.node){
      const links=el("div",undefined,"dx-actions dx-links");
      const entries=[...(r.links||[]),{page:"nodes",label:r.node}];
      if(r.gateway)entries.push({page:"nodes",cache:true,label:"查看相关缓存"});
      for(const ref of entries){
        const label=pages.find(x=>x[0]===ref.page)?.[2];
        if(label)links.append(button((ref.cache?"":label+" · ")+ref.label,()=>dnsDiagnostic.visit(r,ref)));
      }
      host.append(links);
    }
    records(host,r);
    if(r.steps?.length){
      const path=el("ol",undefined,"dx-path");
      for(const step of r.steps)path.append(el("li",step));
      if(upstream==="未访问")path.append(el("li","跳过上游请求","dx-skip"));
      host.append(el("h3","解析过程"),path);
    }
    if(r.attempts?.length){
      const body=upstreamTestResult({ok:!r.attempts.at(-1).reason,rcode:r.attempts.at(-1).rcode,
        duration_us:r.attempts.reduce((n,a)=>n+a.duration_us,0),attempts:r.attempts});
      host.append(el("h3","上游请求追踪"),body);
    }
    if(r.version||r.policy_version||r.block_version){
      const detail=el("details",undefined,"dx-part");
      detail.append(el("summary","版本与查询上下文"),detailFacts([
        ["业务版本",r.revision!=null?String(r.revision):"—"],["解析版本",r.version,true],
        ["访问策略版本",r.policy_version,true],["屏蔽快照版本",r.block_version,true],
        ...(r.gateway?.cache_version?[["缓存写入版本",r.gateway.cache_version,true]]:[])
      ]));
      host.append(detail);
    }
    if(r.response){
      const raw=el("details",undefined,"dx-part"),pre=el("pre",r.response),tools=el("div",undefined,"dx-actions");
      tools.append(button("复制报文",()=>copyNodeField(pre)),button("下载文本",()=>download(r.response)));
      raw.append(el("summary","原始 DNS 报文"),tools,pre);host.append(raw);
    }
  }
  // 只记住本份诊断结果各条目的展开选择，不把报文内容复制进偏好设置。
  const sections=new WeakMap();
  function show(out,item,prev){
    const {form,rows}=item;
    const tools=[button("复制摘要",()=>copyNodeField(el("span",rows.map(summary).join("\n")))),
      button("导出报告",()=>{
        const d=recordModal("导出诊断报告",false,"center"),bar=el("div",undefined,"dialog-actions");
        const exportAs=masked=>{reportFile(item,masked);d.close();};
        bar.append(button("导出完整报告",()=>exportAs(false)),button("脱敏导出",()=>exportAs(true),"primary"));
        d.append(el("p","完整报告包含查询名称、地址、应答报文及处理路径。脱敏报告使用代号，省略原始报文、规则、连接详情和自由文本。","help"),bar);
      })];
    if(prev?.rows?.length)tools.unshift(button("对比上一次",()=>compare(item,prev)));
    const title={query:"真实查询结果",gateway:"网关诊断结果",preview:"配置推演结果"}[form.mode];
    const box=panel(title+" · "+nodeTime(item.time),tools),host=el("div",undefined,"dx-detail");
    let active=-1;
    const pick=i=>{
      if(active===i)return;
      if(active>=0)sections.set(rows[active],[...host.querySelectorAll(".dx-part")].map(part=>part.open));
      active=item.index=i;
      box.querySelectorAll(".dx-matrix tbody tr").forEach((tr,j)=>tr.classList.toggle("dx-active",i===j));
      detail(host,rows[i],form.mode);
      const saved=sections.get(rows[i]);
      if(saved)host.querySelectorAll(".dx-part").forEach((part,n)=>part.open=saved[n]);
      interactions.fade(host);
    };
    const source={remote:"控制器连接 IP",ip:"指定客户端 IP",view:"指定视图",sample:"视图示例 IP"}[form.sourceMode];
    const scope=form.mode==="gateway"?"仅检查当前网关规则和缓存，未转发请求。":form.mode==="preview"?"根据后端配置推演，未访问上游。":"由所选后端直接查询，未经过网关。";
    box.append(el("p","来源方式 · "+(source||"未记录")+"。"+scope,"help"));
    if(form.sourceMode==="sample"&&rows.some(r=>r.view!==form.views[0]&&!r.skipped)){
      box.append(el("p","示例 IP 与部分节点的实际视图不符，请核对当前策略和同步状态。","zone-warning"));
    }
    if(rows.some(r=>r.view!==form.expected&&form.expected!==undefined&&!r.skipped))box.append(el("p","实际视图与预期视图不同，请检查客户端来源和视图优先级。","zone-warning"));
    if(form.expectGroup&&rows.some(r=>r.group!==form.expectGroup))box.append(el("p","本次未使用预期的上游组，请核对解析过程。","zone-warning"));
    if(rows.length>1)box.append(matrix(rows,pick));
    box.append(host);out.replaceChildren(box);pick(item.index||0);
  }
  return {show,compare};
})();
