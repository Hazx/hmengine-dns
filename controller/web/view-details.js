// Copyright (c) 2026 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

"use strict";

const viewTools=(()=>{
  const {link,pageRows,pagerFor}=zonePage;
  const {call,query,save,nameOf,status}=viewPage;
  const names=()=>[viewPage.defaultRow(),...state.views];
  const label=v=>nameOf(v.name)+(v.disabled?"（已停用）":"");
  const pageMap={"域名记录":"records","解析区域":"zones","域名屏蔽":"blocks","条件转发":"routing","访问策略":"policies"};
  const typeOptions=()=>recordTypes.map(t=>[t,t]);
  const base=()=>({expected:state.revision});
  function flag(text,checked=false){
    const wrap=el("label",undefined,"vp-flag"),input=el("input",undefined,"record-selection");
    input.type="checkbox";input.checked=checked;wrap.append(input,text);return [wrap,input];
  }
  function close(){
    for(const dialog of [$("#record-review"),$("#record-tools")])if(dialog.open)dialog.close();
  }
  function jump(r){
    close();
    const target=pageMap[r.kind];
    if(target==="records"){
      recordList.filters=r.target?{id:r.target}:{view:r.view};
      recordList.page=1;recordList.search="";recordList.selected.clear();
    }
    if(target==="zones")return zonePage.open({id:r.target});
    if(target==="routing"){routingView="forwards";routingFocus={group:r.target};}
    if(target==="blocks"){blockList.filters={view:r.view||"@default"};blockList.search=r.name;blockList.page=1;blockList.selected.clear();}
    if(target==="policies")policyPage.focus(r);
    navigate(target);
  }
  function traceBox(trace){
    const panel=el("div",undefined,"vp-trace"),steps=el("ol");
    for(const s of trace.steps||[])steps.append(el("li",s));
    panel.append(steps,el("strong",trace.result));
    for(const answer of trace.answers||[])panel.append(el("code",answer));
    if(trace.group)panel.append(el("small","只显示预计使用的上游组，未向上游发包。"));
    return panel;
  }
  function match(draft,review=false){
    const d=recordModal(draft?"推演视图草稿":"推演视图匹配",review),body=el("div",undefined,"view-details");
    d.append(body);matchBody(body,draft);
  }
  function matchBody(body,draft,v){
    const form=el("form",undefined,"form-grid vp-match");
    const sample=state.samples?.[v?.name]||"";
    const ips=field("客户端 IP / 可批量粘贴，每行一个","ips",sample,"textarea",true);
    const input=$("textarea",ips);input.required=true;input.placeholder="192.168.10.2";input.rows=2;
    const domain=field("域名 / 可选，限单个客户端","name"),name=$("input",domain);
    name.placeholder="git.example.com";
    const type=recordSelect("记录类型","type",typeOptions(),"A");
    const bar=el("div",undefined,"dialog-actions full"),check=el("button","推演匹配","primary");
    const out=el("div",undefined,"vp-results");
    let ticket=0,results=[];
    const download=button("导出推演结果",()=>DNSForms.download("hmengine-dns-ip-matches.json",{items:results}));
    download.hidden=true;
    bar.append(download,check);form.append(ips,domain,type,bar);
    body.append(el("p","按"+(draft?"编辑草稿":"当前配置")+"检查来源限制和匹配顺序。不会发出 DNS 查询。","help"),form,out);
    form.oninput=()=>{ticket++;check.disabled=false;download.hidden=true;out.replaceChildren();};
    if(v?.name&&!sample)body.prepend(el("p","此视图没有可用的模拟来源。请检查网段、优先级及来源限制。","zone-warning"));
    form.onsubmit=async e=>{
      e.preventDefault();
      const current=++ticket;
      const values=viewPage.lines(input.value);
      if(values.length>1&&name.value.trim()){notice("请清空域名后批量检查 IP，或只保留一个客户端地址。");return;}
      check.disabled=true;
      try{
        const info=await call("match",{...base(),draft,ips:values,name:name.value.trim(),type:$("select",type).value});
        if(current!==ticket||!body.isConnected)return;
        results=info.items;download.textContent="导出推演结果 · "+results.length+" 条";download.hidden=!editable();out.replaceChildren();
        if(results.length===1){
          const x=results[0];
          out.append(el("p",x.allowed?x.ip+" · 允许查询 · 最终命中「"+nameOf(x.view)+"」":x.ip+" · 来源被拒绝（REFUSED）",x.allowed?"vp-note":"zone-warning"));
          const candidates=el("div");
          pageRows(candidates,["优先级","视图名称","匹配网段","结果"],x.candidates||[],c=>[c.priority,c.name,c.cidrs?.join("、")||"—",el("span",c.result,"badge "+(c.result==="最终命中"?"good":"neutral"))]);
          out.append(candidates);
          if(info.trace)out.append(traceBox(info.trace));
        }else pageRows(out,["客户端 IP","来源权限","命中视图","匹配网段"],results,x=>[x.ip,x.allowed?"允许":"拒绝",x.allowed?nameOf(x.view):"—",x.network||"—"],"ipmatches");
      }catch(err){if(body.isConnected&&ticket===current)notice(err.message);}
      finally{if(current===ticket)check.disabled=false;}
    };
  }

  function compare(preset=""){
    const d=ui.drawer(recordModal("视图对比")),form=el("form",undefined,"form-grid vp-match");
    const name=field("域名","name",preset);$("input",name).required=true;
    const type=recordSelect("记录类型","type",[["addresses","A 和 AAAA"],...typeOptions()],"addresses");
    const pick=el("details",undefined,"full zone-advanced");
    const summary=el("summary","选择对比视图"),choices=el("div",undefined,"vp-choices");
    const views=names();
    for(const v of views){
      const [wrap,x]=flag(label(v),!v.disabled);x.name="selected";x.value=v.id;choices.append(wrap);
    }
    const tools=el("div",undefined,"zone-buttons");
    for(const [text,checked] of [["全选",true],["全不选",false]])tools.append(button(text,()=>{
      choices.querySelectorAll("input").forEach(c=>c.checked=checked);invalidate();
    }));
    pick.append(summary,tools,choices);
    const [differences,toggle]=flag("仅显示与基准有差异的视图");
    const bar=el("div",undefined,"dialog-actions full vp-actions"),submit=el("button","开始对比","primary");
    bar.append(differences,submit);form.append(name,type,pick,bar);
    const body=el("div",undefined,"view-details"),out=el("div"),trace=el("div");body.append(out,trace);
    d.append(el("p","第一项为基准，默认比较所有启用视图。仅模拟配置，不执行客户端来源校验或上游查询。","help"),form,body);
    let data,ticket=0;
    const key=t=>JSON.stringify([t.result,t.origin,t.zone,t.force,t.policy,t.group,t.blocked,(t.answers||[]).slice().sort()]);
    function draw(){
      if(!data)return;
      const first=data.results[data.types[0]];
      const compareRow=i=>data.types.map(k=>data.results[k][i]);
      const baseline=compareRow(0).map(key);
      const rows=first.map((t,i)=>({name:t.view,info:compareRow(i),i})).filter(v=>!toggle.checked||!v.i||v.info.some((x,n)=>key(x)!==baseline[n]));
      const results=el("div");
      trace.replaceChildren();
      out.replaceChildren(el("p","基准 · "+nameOf(first[0].view)+"　对比 "+first.length+" 个视图"+(toggle.checked?" · 差异 "+(rows.length-1)+" 个":""),"vp-note"),results);
      function inspect(v){
        trace.replaceChildren(el("h3",nameOf(v.name)+" · 匹配过程"));
        const actions=el("div",undefined,"zone-buttons");
        actions.append(button("查看关联配置",()=>details(views.find(x=>(x.name||"")===v.name),3)),
          button("查看域名记录",()=>{close();recordList.search="domain:"+$("input",name).value.trim();recordList.filters={};recordList.selected.clear();recordList.page=1;navigate("records");}));
        trace.append(actions);
        for(const t of v.info)trace.append(el("h3",t.type),traceBox(t));
      }
      pageRows(results,["视图",...data.types.map(k=>k+" 记录"),"记录来源","操作"],rows,v=>[
        label(views.find(x=>(x.name||"")===v.name)),...v.info.map(t=>t.answers?.join("、")||t.result),
        [...new Set(v.info.map(t=>t.blocked?"已屏蔽":t.group?"转发至 "+t.group:t.policy||[t.origin,t.force?"强制解析":"",t.zone?"权威 "+t.zone:""].filter(Boolean).join(" · ")||"本地响应"))].join(" / "),
        button("查看匹配过程",()=>inspect(v))],"compare");
    }
    function invalidate(){ticket++;submit.disabled=false;data=null;out.replaceChildren();trace.replaceChildren();}
    form.oninput=e=>{if(e.target!==toggle)invalidate();};toggle.onchange=draw;
    form.onsubmit=async e=>{
      e.preventDefault();const n=++ticket;
      const ids=new FormData(form).getAll("selected");if(!ids.length)return notice("请至少选择一个视图");
      submit.disabled=true;
      try{
        const res=await call("compare",{...base(),ids,name:$("input",name).value.trim(),type:$("select",type).value});
        if(n===ticket&&body.isConnected){data=res;draw();}
      }catch(err){if(n===ticket&&body.isConnected)notice(err.message);}
      finally{if(n===ticket)submit.disabled=false;}
    };
    if(preset)form.requestSubmit();
  }
  async function check(){
    const source=state,report=await call("check",base());
    if(source!==state||page!=="views"||$("dialog[open]"))return;
    const d=ui.drawer(recordModal("视图检查")),body=el("div",undefined,"view-details");
    const items=report.issues||[],bar=el("div",undefined,"zone-buttons");
    const levels={error:"错误",high:"高风险",warn:"提醒",info:"信息"};
    let term="",level="",current=[];
    const search=searchBox("搜索视图、网段或检查内容","",s=>{term=s.trim().toLowerCase();draw();});
    for(const [k,title] of Object.entries({"":"全部",...levels})){
      const b=button(title+" "+items.filter(x=>!k||x.level===k).length,()=>{level=k;draw();});
      b.dataset.level=k;bar.append(b);
    }
    bar.append(search);
    if(editable())bar.append(button("导出结果",()=>DNSForms.download("hmengine-dns-view-checks.json",{issues:current})));
    function draw(){
      current=items.filter(x=>(!level||x.level===level)&&[x.view,x.cidr,x.kind,x.text].some(v=>v?.toLowerCase().includes(term)));
      for(const c of bar.querySelectorAll("[data-level]"))c.classList.toggle("primary",c.dataset.level===level);
      pageRows(body,["级别","视图","检查项","网段","结果","定位"],current,r=>{
        const v=names().find(x=>x.name===r.view);
        return [el("span",levels[r.level],"badge "+(["error","high"].includes(r.level)?"bad":r.level==="warn"?"warn":"neutral")),
          nameOf(r.view),r.kind,r.cidr||"—",r.text,r.target?button("对比",()=>compare(r.target)):v?button("详情",()=>details(v,r.cidr?1:3)):"—"];
      },"checks");
      if(!items.length)body.replaceChildren(el("p","未发现视图配置问题。","vp-note"));
    }
    d.append(el("p","按当前配置检查覆盖范围、来源限制及引用关系。不同视图返回不同结果本身不属于故障。","help"),bar,body);draw();
  }

  function history(v) {
    const d=ui.drawer(recordModal(v?"视图变更历史":"已删除视图")),body=el("div",undefined,"view-details");
    d.append(body);historyBody(body,v);
  }
  function historyBody(body,v){
    let ticket=0;
    async function load(page){
      const n=++ticket;
      const result=await query("history",{target:v?.id||"@deleted",page});
      if(n!==ticket||!body.isConnected)return;
      body.replaceChildren();body.classList.add("zone-history");
      if(!result.items.length)body.append(el("p","审计保留期内没有相关历史","help"));
      for(const ev of result.items){
        const row=el("section");
        row.append(el("strong",recordTime(ev.time)+" · "+ev.actor+" · 业务版本 "+ev.revision));
        for(const [before,value] of (v?[[true,ev.before],[false,ev.after]]:(ev.deleted||[]).map(x=>[true,x]))){
          if(!value)continue;
          const line=el("div");
          line.append(el("small",v?(before?"变更前":"变更后"):"已删除"),el("span",viewPage.parts(value)));
          if(businessEditable())line.append(button("恢复此版本",()=>save({action:"restore",event:ev.id,target:value.id,before},true,"预览恢复视图")));
          row.append(line);
        }
        body.append(row);
      }
      const bar=el("div",undefined,"dialog-actions"),prev=button("上一页",()=>load(page-1)),next=button("下一页",()=>load(page+1));
      prev.disabled=page===1;next.disabled=!result.more;bar.append(prev,el("span","第 "+page+" 页"),next);body.append(bar);
    }
    load(1).catch(err=>{if(body.isConnected)notice(err.message);});
  }
  async function networks(body,v) {
    if(!v.name){body.append(el("p","默认视图仅在查询来源被允许、且没有命中任何已启用的自定义视图时生效。","vp-note"));return;}
    const data=await query("networks",{target:v.id});
    if(!body.isConnected)return;
    const area=el("div"),selected=el("div");
    function inspect(n){
      const details=el("div");selected.replaceChildren(el("h3",n.cidr+" · 实际分配"),details);
      pageRows(details,["起始地址","结束地址","地址数","生效结果"],n.ranges||[],r=>[r.start,r.end,r.count?.toLocaleString()||"—",r.allowed?nameOf(r.after):"拒绝查询"],"ranges");
    }
    body.append(el("p","地址数量按网段范围计算。IPv6 仅显示起止地址。点击网段查看实际分配。","help"),area,selected);
    pageRows(area,["来源网段","起始地址","结束地址","地址数","状态"],data.items||[],r=>[
      link(r.cidr,()=>inspect(r)),r.start,r.end,r.count?.toLocaleString()||"—",
      el("span",r.status,"badge "+(r.status==="生效"?"good":r.status==="停用"?"neutral":"warn")),
    ]);
    if(data.items?.length)inspect(data.items[0]);
    for(const issue of data.issues||[])body.append(el("p",[issue.cidr,issue.kind,issue.text].filter(Boolean).join(" · "),"zone-warning"));
  }

  function records(body,v){
    const bar=el("div",undefined,"zone-buttons"),stats=el("div",undefined,"zone-buttons"),area=el("div");
    const options=v.name?["专属记录","继承默认","被专属记录覆盖","默认未生效"]:["默认记录"];
    const origin=recordSelect("","origin",[["","全部来源"],...options.map(k=>[k,k])],"");
    const type=recordSelect("","type",[["","全部类型"],...typeOptions()],"");
    const search=searchBox("搜索域名、记录值或备注","",changed);
    const [pages,pager]=pagerFor("view-records",load);
    let timer,ticket=0;
    function changed(){pages.page=1;clearTimeout(timer);timer=setTimeout(load,180);}
    origin.onchange=type.onchange=changed;
    bar.append(search,origin,type,button("域名与记录",()=>jump({kind:"域名记录",view:v.name})));
    body.append(el("p","按名称选择有效记录集合。存在同名专属记录时，不再按类型补入默认记录。通配及别名的最终结果请用匹配诊断核对。","help"),bar,stats,area,pager.element);
    async function load(){
      if(!body.isConnected)return;
      const n=++ticket;
      try{
        const data=await query("records",{target:v.id,page:pages.page,size:pages.size,search:$("input",search).value,
          scope:$("select",origin).value,type:$("select",type).value});
        if(n!==ticket||!body.isConnected)return;
        stats.replaceChildren(...options.map(k=>link(k+" "+(data.counts[k]||0),()=>{$("select",origin).value=k;changed();})));
        area.replaceChildren(table(["域名","类型","记录","来源","状态","操作"],data.items.map(r=>[
          link(r.name,()=>jump({kind:"域名记录",target:r.id})),r.type,r.value,r.origin+(r.force_resolve?" · 强制解析":""),recordStatusCell(r),
          button("对比",()=>compare(r.name)),
        ])));
        pager.update(Math.max(1,Math.ceil(data.total/pages.size)));
      }catch(err){if(body.isConnected)notice(err.message);}
    }
    load();
  }
  async function links(body,v){
    const data=await query("links",{target:v.id});
    if(!body.isConnected)return;
    const tabs=el("div",undefined,"zone-buttons"),area=el("div");
    body.append(el("p","单独列出关联配置与所有视图共用的配置。点击名称定位到对应栏目。","help"),tabs,area);
    const rows=data.items||[];
    for(const key of ["全部","解析区域","域名屏蔽","条件转发","访问策略"]){
      const subset=rows.filter(r=>key==="全部"||r.kind===key);
      const b=button(key+" "+subset.length,()=>{
        for(const c of tabs.children)c.classList.toggle("primary",b===c);
        pageRows(area,["类型","名称","范围","说明"],subset,r=>[r.kind,link(r.name,()=>jump(r)),r.view||"所有视图",r.detail],"view-links");
      });
      tabs.append(b);
    }
    tabs.firstElementChild.click();
  }
  function details(v,initial=0){
    const system=v.id==="@default";
    const d=ui.drawer(recordModal("视图详情")),tabs=el("div",undefined,"ui-segments zone-tabs"),panel=el("div",undefined,"view-details");
    workspace.addLinks(d,"views",system?"":v.id);
    d.append(el("p",label(v)+(system?" · 系统内置":" · 优先级 "+v.priority),"zone-subtitle"),tabs,panel);
    function show(i){
      [...tabs.children].forEach((b,n)=>b.setAttribute("aria-pressed",String(n===i)));
      const body=el("div");panel.replaceChildren(body);
      const error=e=>{if(body.isConnected)notice(e.message);};
      if(i===0){
        const facts=[["视图名称",nameOf(v.name)],["优先级",system?"最后回退":v.priority],["状态",system?"系统内置":status(v)],["网段数量",system?"无需配置":v.cidrs?.length||0]];
        body.append(detailFacts(facts,[
          ["域名记录",link(String(v.records),()=>show(2))],["解析区域",link(String(v.zones),()=>show(3))],
          ["负责人",v.owner],["项目",v.project],["备注",v.remark,true]
        ],[["操作员",v.created_by],["创建时间",recordTime(v.created_at)],["修改时间",recordTime(v.updated_at)]]));
        const actions=el("div",undefined,"dialog-actions");
        actions.append(dnsDiagnostic.buttonTo(d,{view:v.name,mode:"preview"}),button("视图对比",()=>compare()));
        if(businessEditable()&&!system)actions.append(button("迁移关联",()=>viewPage.migrate(v)),button("编辑",()=>{d.close();viewPage.editor(v);},"primary"));
        body.append(actions);
      }else if(i===1)networks(body,v).catch(error);
      else if(i===2)records(body,v);
      else if(i===3)links(body,v).catch(error);
      else if(i===4)matchBody(body,null,v);
      else historyBody(body,v);
    }
    const labels=["基本信息","来源网段","域名记录","关联配置","匹配推演"];
    if(!system)labels.push("变更历史");
    labels.forEach((name,i)=>tabs.append(button(name,()=>show(i))));show(initial);
  }
  return {match,compare,check,details,history};
})();
