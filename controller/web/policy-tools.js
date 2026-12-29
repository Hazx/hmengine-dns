// Copyright (c) 2026 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

"use strict";

const policyTools=(()=>{
  const {call,query,save,actions,modes,types,label,parts,status,find,pageRows,link,badgeFor,kind}=policyPage;
  const lines=s=>s.split(/\r?\n/).map(x=>x.trim()).filter(Boolean);
  const error=e=>{if(e.name!=="AbortError")notice(e.message);};
  function filter(list,src,draw){
    const d=recordModal("筛选策略"),grid=el("div",undefined,"form-grid"),filters={};
    const add=(label,key,options)=>{
      const control=recordSelect(label,key,[["","全部"],...options],list.filters?.[key]||"");
      filters[key]=$("select",control);grid.append(control);
    };
    add("状态","disabled",["启用","停用","即将到期","已到期"].map(x=>[x,x]));
    add("动作","action",Object.entries(actions).filter(([k])=>!src||["allow","refuse"].includes(k)));
    if(src)add("地址族","family",[["IPv4","IPv4"],["IPv6","IPv6"]]);
    else{
      add("视图","view",[["*","所有视图规则"],...policyEdit.viewOptions().slice(1)]);
      add("查询类型","types",types.map(t=>[t,t]));
      add("匹配方式","match",Object.entries(modes).slice(0,3));
    }
    const bar=el("div",undefined,"dialog-actions");
    bar.append(button("重置",()=>{list.filters={};d.close();draw();}),button("应用筛选",()=>{
      list.filters=Object.fromEntries(Object.entries(filters).map(([k,x])=>[k,x.value]));d.close();draw();
    },"primary"));d.append(grid,bar);
  }
  function match(host,draft){
    const box=host?panel("匹配推演"):recordModal("推演策略草稿");
    const sample=draft?.rules?.[0],area=el("div",undefined,"form-grid ap-edit"),control=el("div",undefined,"vp-tools ap-tools"),body=el("div",undefined,"ap-results");
    const ips=field("客户端 IP · 每行一个","ips",sample?.cidr?.split("/")[0]||"","textarea");
    const names=field("查询域名 · 每行一个","names",sample?.suffix&&sample.suffix!=="."?(sample.match==="sub"&&!sample.suffix.startsWith("*")?"test.":"")+sample.suffix.replace(/^\*{1,2}\./,"test."):"","textarea");
    const typ=recordSelect("查询类型","type",[["both","A 和 AAAA"],...types.map(t=>[t,t])],sample?.types?.[0]||"A");
    const compare=recordSelect("视图","view",[["auto","按来源匹配"],["all","对比所有启用视图"],["default","默认视图"],...state.views.filter(x=>!x.disabled).map(v=>["v:"+v.name,v.name])],"auto");
    area.append(ips,names,typ,compare);
    for(const v of area.querySelectorAll("textarea"))v.rows=3;
    const download=button("导出结果",()=>DNSForms.download("policy-match.json",data));download.disabled=true;
    let data,serial=0;
    area.oninput=()=>{serial++;body.replaceChildren();download.disabled=true;};
    const run=button("推演匹配",async()=>{
      const id=++serial,v=$("select",compare).value,t=$("select",typ).value;
      const args={draft,expected:state.revision,ips:lines($("textarea",ips).value),names:lines($("textarea",names).value),types:t==="both"?["A","AAAA"]:[t],views:v==="default"?[""]:v.startsWith("v:")?[v.slice(2)]:[]};
      const result=await call(v==="auto"?"match":"compare",args);
      if(id!==serial||!area.isConnected)return;
      data=result;download.textContent="导出推演结果 · "+result.items.length+" 条";download.disabled=false;body.replaceChildren();
      function describe(r){
        if(!r.allowed)return "来源拒绝 · REFUSED";
        if(!r.trace)return "来源允许";
        const z=r.trace;
        return [z.result,z.group&&"上游组 "+z.group,z.ttl!=null&&"TTL "+z.ttl,...(z.answers||[])].filter(Boolean).join(" · ");
      }
      const rows=result.items.map((v,i)=>({v,old:result.previous?.[i]})),list=el("div");body.append(list);
      pageRows(list,["来源","域名 / 类型","视图",...(draft?["当前结果"]:[]),draft?"草稿结果":"推演结果","匹配依据"],rows,({v,old})=>{
        const details=el("details"),steps=el("ol"),candidates=el("div");
        details.append(el("summary","查看路径"),steps,candidates);
        const src=draft?null:find(v.source_id);
        steps.append(el("li",!v.source?"未指定来源，跳过来源限制":(src?src.cidr:v.source_id?v.candidates?.find(c=>c.target===v.source_id)?.name||"来源规则":"默认动作")+" · "+(v.allowed?"允许":"拒绝")));
        for(const s of v.trace?.steps||[])steps.append(el("li",s));
        if(v.candidates?.length)pageRows(candidates,["候选","视图","判定"],v.candidates,c=>[c.name,c.view||"—",c.detail],"policy-candidates");
        return [v.source||"—",v.name?v.name+" / "+v.type:"—",v.allowed?v.view||"默认":"—",...(draft?[describe(old)]:[]),describe(v),details];
      },"policy-match");
    },"primary");
    control.append(el("span",(draft?"对比已保存配置和当前草稿":"按已保存配置推演")+"，不发送上游查询，不计入命中统计。最多 100 个组合。","help"),download,run);
    box.append(area,control,body);if(host)host.append(box);
  }
  async function check(draft){
    const d=ui.drawer(recordModal(draft?"检查策略草稿":"检查策略冲突")),bar=el("div",undefined,"vp-tools"),body=el("div",undefined,"ap-results");d.append(bar,body);
    bar.before(el("p",draft?"按当前草稿检查规则范围及冲突，不提交变更。":"按已保存配置检查范围及冲突。仅统计覆盖完整时提示未命中规则。","help"));
    const result=await call("check",{expected:state.revision,draft});if(!body.isConnected)return;
    const rows=result.issues||[],report=policyPage.report();
    if(!draft&&policyStats.complete(report,policyPage.minutes())){
      for(const r of policyPage.all())if(!r.disabled&&(!r.expires_at||r.expires_at>policyPage.now())&&r.updated_at&&r.updated_at<policyPage.now()-policyPage.minutes()*60&&!policyStats.hits(report,r).hits)
        rows.push({id:r.id,name:label(r),level:"info",kind:"未命中",detail:"所选统计时段内未观察到命中"});
    }
    const level=recordSelect("级别","level",[["","全部"],["error","错误"],["warning","提醒"],["info","提示"]]);
    const type=recordSelect("分类","type",[["","全部"],...Array.from(new Set(rows.map(r=>r.kind)),x=>[x,x])]);
    const search=searchBox("搜索规则或说明","",draw);
    let items=[];
    bar.append(search,level,type,button("导出检查结果",()=>DNSForms.download("policy-check.json",items)));
    level.onchange=type.onchange=draw;
    function draw(){
      const q=$("input",search).value.trim().toLowerCase(),l=$("select",level).value,k=$("select",type).value;
      items=rows.filter(r=>(!l||r.level===l)&&(!k||r.kind===k)&&(r.name+" "+r.detail).toLowerCase().includes(q));
      if(!items.length){body.replaceChildren(el("p",rows.length?"无匹配检查项":"未发现配置问题","help"));return;}
      pageRows(body,["级别","分类","名称","说明"],items,r=>[el("span",({info:"提示",warning:"提醒",error:"错误"})[r.level],"badge "+({info:"neutral",warning:"warn",error:"bad"})[r.level]),r.kind,
        !draft&&r.id==="source-default"?link(r.name,()=>{d.close();history({id:r.id});}):!draft&&find(r.id)?link(r.name,()=>{d.close();details(find(r.id));}):r.name,r.detail],"policy-check");
    }
    draw();
  }
  function history(row){
    const d=ui.drawer(recordModal(row?"默认动作历史":"已删除规则")),body=el("div");d.append(body);historyBody(body,row);
  }
  function historyBody(host,row){
    let page=1;
    async function load(){
      const n=page;
      const result=await query("history",{target:row?.id||"@deleted",page});
      if(!host.isConnected||n!==page)return;
      const rows=[];
      for(const event of result.items||[]){
        const restore=(r,before)=>button("恢复",()=>save({kind:r.cidr||r.id==="source-default"?"source":"domain",action:"restore",target:r.id,event:event.id,before},true,"确认恢复策略"));
        for(const [side,r] of row?[["变更前",event.before],["变更后",event.after]]:(event.deleted||[]).map(r=>["已删除",r])){
          if(!r)continue;
          rows.push([recordTime(event.time),event.actor,side,parts(r),businessEditable()?restore(r,side!=="变更后"):"—"]);
        }
      }
      const controls=el("div",undefined,"dialog-actions"),prev=button("上一页",()=>{page--;return load();}),next=button("下一页",()=>{page++;return load();});
      prev.disabled=page===1;next.disabled=!result.more;controls.append(prev,el("span","第 "+page+" 页"),next);
      host.replaceChildren(rows.length?table(["时间","操作员","版本","内容","操作"],rows):el("p","审计保留期内没有相关记录","help"),controls);
    }
    load().catch(error);
  }
  function jump(r){
    $("#record-tools").close();
    if(r.kind==="域名记录"){recordList.filters={id:r.target};recordList.search="";recordList.page=1;recordList.selected.clear();navigate("records");}
    if(r.kind==="解析区域")zonePage.open({id:r.target});
    if(r.kind==="解析视图")navigate("views");
    if(r.kind==="域名屏蔽"){blockList.filters={};blockList.search=r.name;blockList.selected.clear();blockList.page=1;navigate("blocks");}
    if(["条件转发","上游组"].includes(r.kind)){routingView=r.kind==="条件转发"?"forwards":"groups";routingFocus={group:r.target};navigate("routing");}
  }
  function details(r,initial=0){
    const d=ui.drawer(recordModal("策略详情")),tabs=el("div",undefined,"ui-segments zone-tabs"),panel=el("div",undefined,"ap-results");
    workspace.addLinks(d,r.cidr?"source_rules":"policies",r.id);
    d.append(el("p",label(r),"zone-subtitle"),tabs,panel);
    async function show(i){
      [...tabs.children].forEach((b,n)=>b.setAttribute("aria-pressed",String(n===i)));
      const body=el("div");panel.replaceChildren(body);
      if(i===0){
        const facts=[[r.cidr?"来源网段":"匹配域名",label(r)],["动作",badgeFor(r)],["状态",status(r)],["到期时间",r.expires_at?recordTime(r.expires_at):"永久"]];
        if(!r.cidr)facts.push(["视图",r.view||"所有视图"],["查询类型",r.types?.join(" / ")||"全部"]);
        if(policyPage.target(r))facts.push([r.action==="forward"?"上游组":"返回地址",policyPage.target(r),true]);
        if(r.action==="address")facts.push(["其他类型",actions[r.other||"nodata"]]);
        if(["address","nxdomain","nodata"].includes(r.action))facts.push(["TTL（秒）",String(r.ttl??(r.action==="address"?60:30))]);
        body.append(detailFacts(facts,[["负责人",r.owner],["项目",r.project],["备注",r.remark,true]],[["操作员",r.created_by],["创建时间",recordTime(r.created_at)],["修改时间",recordTime(r.updated_at)]]));
        body.append(dnsDiagnostic.buttonTo(d,{source:r.cidr?.split("/")[0],name:r.match==="sub"?"test."+r.suffix:r.suffix,view:r.view||undefined,type:r.types?.[0]}));
        if(businessEditable()){
          const bar=el("div",undefined,"dialog-actions");
          if(r.match!=="default")bar.append(button("调整有效期",()=>{d.close();policyEdit.validity(kind(r),[r.id]);}));
          bar.append(button("编辑",()=>{d.close();policyEdit.editor(kind(r),r);},"primary"));body.append(bar);
        }
      }else if(i===1){
        const range=state.ranges[r.id];
        body.append(el("p",range?viewPage.addressRange(r.cidr):(modes[r.match||"suffix"]+" · "+(r.view||"所有视图")+" · "+(r.types?.join(" / ")||"全部查询类型")),"help"));
        if(r.legacy_order)body.append(el("p","相同范围的旧策略保持原顺序。","zone-warning"));
        body.append(el("p",r.cidr?"更长的来源前缀优先，未匹配时"+actions[state.source_default]+"。":"优先执行域名屏蔽。匹配时依次比较域名长度、匹配方式、视图和类型。","help"));
      }else if(i===2){
        const data=await query("detail",{target:r.id});if(!body.isConnected)return;
        pageRows(body,["类型","名称","视图","关联内容"],data.links||[],x=>[x.kind,link(x.name,()=>jump(x)),x.view||"—",x.detail],"policy-related");
        if(data.links?.length===500)body.append(el("p","显示前 500 项关联。","help"));
      }else if(i===3)await policyStats.detail(body,r);
      else historyBody(body,r);
    }
    ["基本信息","生效范围","关联配置","命中统计","变更历史"].forEach((name,i)=>tabs.append(button(name,()=>show(i))));
    show(initial).catch(error);
  }
  return {match,filter,check,details,history};
})();