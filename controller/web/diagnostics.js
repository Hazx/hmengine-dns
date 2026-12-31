// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

"use strict";

// 仅由用户明确提交触发诊断，历史和查询状态按当前登录会话隔离。
const dnsDiagnostic=(()=>{
  const modes={query:"真实查询",gateway:"网关诊断",preview:"配置推演"};
  const hints={query:"直接向后端发起查询，不经过网关缓存。诊断使用独立连接，耗时可能高于业务请求。",
    gateway:"只读检查网关当前规则和缓存。推演不会转发请求，不能证明过去某次请求的命中情况。",
    preview:"使用目标后端已加载的数据，推演到上游组选择为止。多个域名和 IP 每行一个，最多 100 个组合。"};
  const sessionKey="hm.diagnostics.history", modeKey="hm.diagnostics.mode";
  let history=[], owner, model, last, status={}, from, jump, dispose, scope;
  // 每个模式只保留本会话的一份条件和对应结果；切换不会自动发起查询。
  const modesState=new Map();
  function remember(){
    if(model&&scope===managementKey)modesState.set(model.mode,{model,last});
  }
  function use(form,result=null){
    remember();model=form;last=result;
    try{desk.prefs.setItem(modeKey,model.mode);}catch{}
  }
  const lines=s=>[...new Set(s.split(/\r?\n/).map(x=>x.trim()).filter(Boolean))];
  function clear(){
    dispose?.();dispose=null;
    history=[];modesState.clear();scope=undefined;owner=undefined;model=last=from=jump=undefined;status={};
    diagnosisDraft=undefined;
    try{sessionStorage.removeItem(sessionKey);}catch{}
  }
  function save(){
    if(!owner)return;
    try{
      const stored=history.map(x=>({form:x.form,time:x.time}));
      // 保留最近的完整结果。超长响应仅保存查询条件。
      let remaining=900000;
      for(let i=0;i<history.length;i++){
        const cost=JSON.stringify(history[i].rows||[]).length;
        if(cost<=remaining){stored[i].rows=history[i].rows;remaining-=cost;}
      }
      sessionStorage.setItem(sessionKey,JSON.stringify({owner,items:stored}));
    }catch{try{sessionStorage.removeItem(sessionKey);}catch{}}
  }
  function init(){
    if(owner===user.diagnostic_session&&model&&scope===managementKey)return;
    modesState.clear();scope=managementKey;last=null;
    owner=user.diagnostic_session;history=[];
    let mode="query";
    try{
      const saved=JSON.parse(sessionStorage.getItem(sessionKey));
      if(owner&&saved?.owner===owner&&Array.isArray(saved.items))history=saved.items.slice(0,20);
      const choice=desk.prefs.getItem(modeKey);
      if(Object.hasOwn(modes,choice))mode=choice;
    }catch{}
    model=blank(mode);
  }
  function targets(mode){return mode==="gateway"?nodes.gateways:nodes.backends;}
  function blank(mode){
    const names=targets(mode).map(x=>x.name);
    return {mode,nodes:names.length?[names.includes(current)?current:names[0]]:[],input:"",type:"A",
      sourceMode:"remote",source:"",views:[],rd:true,edns:true,do:true,size:1232};
  }
  function prefill(v){
    use(blank(v.mode||"query"));
    const m=model;
    if(v.node)m.nodes=[v.node];
    m.type=v.type||"A";
    m.input=(v.name||"").replace(/^\*{1,2}\./,"test.");
    if(v.name!==m.input&&v.name)m.note="通配符已替换为示例子域名，请按实际情况调整。";
    if(v.source){m.sourceMode="ip";m.source=v.source;}
    if(v.mode==="preview"&&v.view!==undefined){m.sourceMode="view";m.views=[v.view];}
    else if(v.view&&!v.source){m.sourceMode="sample";m.views=[v.view];}
    m.expected=v.view;
    m.expectGroup=v.group;
    last=null;
  }
  function buttonTo(d,values){
    return button("解析诊断",()=>{
      diagnosisDraft={node:managementGroups.find(g=>g.key===managementKey)?.read_node||current,...values};
      d.close();navigate("diagnose");
    });
  }
  function historyWindow(){
    const d=recordModal("诊断历史"),box=el("div",undefined,"dx-history");
    d.append(el("p","当前标签页最近 20 次诊断，退出登录后清除。","help"),box);
    const now=last;
    for(const item of history){
      const f=item.form,b=el("div"),info=el("div"),actions=el("div",undefined,"dx-actions");
      info.append(el("strong",f.input+" · "+f.type),el("small",nodeTime(item.time)+" · "+modes[f.mode]+" · "+f.nodes.join("、")));
      const restore=(run=false)=>{
        const saved=structuredClone(f);
        if(saved.sourceMode==="sample")saved.sampleIP??=item.rows?.find(x=>x.source)?.source;
        use(saved);d.close();render();
        if(run)$("#dx-form").requestSubmit();
      };
      actions.append(button("填入条件",()=>restore()),button("重新执行",()=>restore(true)));
      if(item.rows?.length){
        actions.append(button("查看结果",()=>{use(structuredClone(f),item);d.close();render();}));
        if(now&&now!==item)actions.append(button("对比",()=>diagnosticReport.compare(now,item,true)));
      }
      b.append(info,actions);box.append(b);
    }
    if(!history.length)box.append(el("p","当前会话没有诊断记录","help"));
    else{
      const footer=el("div",undefined,"dialog-actions");
      footer.append(button("清空历史",()=>{history=[];last=null;for(const state of modesState.values())state.last=null;save();d.close();render();},"plain danger"));
      d.append(footer);
    }
  }
  function show(){
    dispose?.();init();
    if(diagnosisDraft){prefill(diagnosisDraft);diagnosisDraft=undefined;}
    const m=model,mode=m.mode,preview=mode==="preview",gateway=mode==="gateway";
    const signal=pageController.signal;
    const active=()=>page==="diagnose"&&box.isConnected&&!signal.aborted;
    const box=el("div",undefined,"dx"),nav=el("nav",undefined,"routing-nav ui-tabs"),out=el("div",undefined,"dx-output");
    const tabs=el("div",undefined,"dx-tabs");
    const p=panel("查询条件",[button("诊断历史"+(history.length?" · "+history.length:""),historyWindow)]);
    appendLibraryReturn(p);
    if(from&&from.key===managementKey&&from.page!=="diagnose"&&!$(".library-return",p)){
      p.prepend(button("← 返回"+pages.find(x=>x[0]===from.page)?.[2],()=>{const to=from.page;from=null;navigate(to);},"plain library-return"));
    }
    for(const [key,text] of Object.entries(modes)){
      const b=button(text,()=>{
        if(key===mode)return;
        const saved=modesState.get(key);
        if(saved&&(saved.last||saved.model.input||saved.model.source||saved.model.views?.length||saved.model.changed))use(saved.model,saved.last);
        else{
          const next=blank(key),domains=lines(m.input),sources=lines(m.source);
          next.input=domains.slice(0,key==="preview"?100:1).join("\n");next.type=m.type;
          if(!gateway&&key!=="gateway")next.nodes=[...m.nodes];
          if(m.sourceMode==="ip"){next.sourceMode="ip";next.source=sources.slice(0,key==="preview"?100:1).join("\n");}
          for(const field of ["rd","edns","do","size"])next[field]=m[field];
          if(key!=="preview"&&(domains.length>1||m.sourceMode==="ip"&&sources.length>1))
            next.note="此模式仅带入首项，返回「"+modes[mode]+"」可继续使用完整条件。";
          use(next);
        }
        interactions.renderTab(".dx > .panel", ".dx-output");
      },"plain");
      if(mode===key)b.setAttribute("aria-current","page");nav.append(b);
    }
    tabs.append(nav);box.append(tabs,p,out);$("#content").append(box);
    const form=el("form"),grid=el("div",undefined,"dx-grid"),foot=el("div",undefined,"dx-foot"),actions=el("div",undefined,"dx-actions");
    form.id="dx-form";
    const submit=el("button",preview?"开始推演":gateway?"检查网关":"执行真实查询","primary");
    submit.type="submit";
    let request,seq=0,viewTicket=0,viewLookup,vs;
    function abort(){
      seq++;request?.abort();request=null;submit.disabled=false;stop.hidden=true;out.removeAttribute("aria-busy");
    }
    const stop=button("取消",()=>{abort();out.replaceChildren(el("p","本次诊断已取消","help"));});
    stop.hidden=true;
    dispose=()=>{abort();closePicker();};
    signal.addEventListener("abort",dispose,{once:true});
    function invalidate(){m.changed=true;abort();last=null;out.replaceChildren();}
    const nodeField=el("div",undefined,"dx-node"),picker=el("details"),summary=el("summary"),menu=el("div",undefined,"dx-menu");
    nodeField.append(el("span","目标节点"),picker);
    picker.append(summary,menu);
    const labels=new Map();
    function nodeStatus(){
      for(const [name,label] of labels){
        const st=status[name];
        const role=gateway?"网关":st?.mode==="standalone"?"单节点":st?.master===name?"主节点":st?.master?(st.mode==="pair"?"备节点":"副本"):"后端";
        const state=st===null?"不可达":!st?"状态未知":st.paused?"已暂停":st.storage_healthy===false?"存储异常":"在线";
        ui.hint(label,role+" · "+state);
      }
    }
    function nodeList(){
      const choices=targets(mode);
      summary.append(el("span"));
      function syncSelection(){
        const selected=m.nodes.length>1?"已选 "+m.nodes.length+" 个节点":m.nodes[0]||"请选择节点";
        ui.hint(summary.firstChild,selected);
        summary.title=selected;
        for(const check of menu.querySelectorAll("input"))check.checked=m.nodes.includes(check.value);
      }
      const set=names=>{
        if(names.length>8){syncSelection();return notice("最多选择 8 个节点");}
        invalidate();m.nodes=names;syncSelection();sources();
      };
      const batch=el("div",undefined,"dx-actions");
      if(gateway)batch.append(button("全部网关",()=>set(choices.map(x=>x.name))));
      else for(const g of managementGroups)if(g.members.length>1)batch.append(button(managementGroups.length===1?"同组全部":g.label+" 全部",()=>set([...g.members])));
      batch.append(button("清空",()=>set([]),"plain"));menu.append(batch);
      for(const {name} of choices){
        const line=el("label"),c=el("input"),info=el("small");
        c.type="checkbox";c.checked=m.nodes.includes(name);c.value=name;
        c.onchange=()=>set(c.checked?[...m.nodes,name]:m.nodes.filter(n=>n!==name));
        labels.set(name,info);
        line.append(c,el("strong",name),info);menu.append(line);
      }
      if(!choices.length)menu.append(el("p","没有纳管节点","help"));
      menu.append(button("完成",()=>closePicker(true),"primary"));
      syncSelection();nodeStatus();
    }
    // 只在展开期间监听页面。Tab 正常离开，只有主动收起时才把焦点交回触发器。
    let pickerEvents,opensUp;
    function closePicker(restore=false){
      pickerEvents?.abort();
      picker.open=false;
      summary.setAttribute("aria-expanded","false");
      if(restore)summary.focus({preventScroll:true});
    }
    function positionPicker(){
      const rect=summary.getBoundingClientRect(),view=window.visualViewport;
      const top=view?.offsetTop||0,bottom=top+(view?.height||innerHeight);
      if(rect.bottom<=top||rect.top>=bottom)return closePicker();
      const above=rect.top-top-12,below=bottom-rect.bottom-12;
      if(opensUp===undefined)opensUp=above>below&&below<Math.min(menu.scrollHeight+2,380);
      else if((opensUp?above:below)<80)opensUp=above>below;
      menu.style.maxHeight=Math.max(0,Math.min(380,opensUp?above:below))+"px";
      menu.style.top=opensUp?"auto":"calc(100% + 4px)";
      menu.style.bottom=opensUp?rect.height+4+"px":"auto";
    }
    picker.ontoggle=()=>{
      if(!picker.open||!active())return closePicker();
      pickerEvents?.abort();
      pickerEvents=new AbortController();
      const options={signal:pickerEvents.signal,capture:true};
      opensUp=undefined;
      positionPicker();
      if(!picker.open)return;
      summary.setAttribute("aria-expanded","true");
      const outside=e=>{if(!e.composedPath().includes(picker))closePicker();};
      document.addEventListener("pointerdown",outside,options);
      document.addEventListener("click",outside,options);
      document.addEventListener("focusin",outside,options);
      window.addEventListener("resize",positionPicker,options);
      window.addEventListener("scroll",positionPicker,{signal:pickerEvents.signal});
      window.visualViewport?.addEventListener("resize",positionPicker,options);
      window.visualViewport?.addEventListener("scroll",positionPicker,options);
    };
    picker.onkeydown=e=>{
      if(e.key==="Escape"&&picker.open){
        e.preventDefault();e.stopPropagation();closePicker(true);
      }
    };
    const domain=field(preview?"查询域名 · 每行一个":"查询域名","name",m.input,preview?"textarea":"text");
    const input=$("input,textarea",domain);
    input.required=true;input.autocomplete="off";input.spellcheck=false;
    input.placeholder="域名或 PTR 地址";if(preview)input.rows=3;
    input.oninput=()=>{m.input=input.value;invalidate();};
    const types=[...new Set(["A","AAAA","both",...recordTypes,"CAA","HTTPS","SVCB","DS","DNSKEY","NAPTR","TLSA","SSHFP","DNAME","RRSIG","NSEC","NSEC3","HINFO","RP","SPF","URI","LOC","CERT","SMIMEA","OPENPGPKEY","ANY",m.type])];
    const type=recordSelect("记录类型","type",types.map(t=>[t,t==="both"?"A 和 AAAA":t]),m.type);
    $("select",type).onchange=e=>{m.type=e.target.value;invalidate();};
    const sourceArea=el("div",undefined,"dx-source"),sourceBox=el("div");
    const options=[["remote","使用连接来源"],["ip","指定客户端 IP"]];
    options.push(["sample","使用视图示例 IP"]);
    if(preview)options.push(["view","指定视图推演"]);
    const source=recordSelect("客户端来源","sourceMode",options,m.sourceMode);
    $("select",source).onchange=e=>{m.sourceMode=e.target.value;m.views=[];delete m.sampleIP;invalidate();sources();};
    sourceArea.append(source,sourceBox);
    function sources(){viewLookup=loadSources();}
    async function loadSources(){
      const ticket=++viewTicket;
      vs=null;sourceBox.replaceChildren();
      sourceBox.classList.toggle("dx-view-list",m.sourceMode==="view"&&m.nodes.length>0);
      if(m.sourceMode==="remote"){sourceBox.append(el("small","采用目标节点看到的控制器连接 IP"));return;}
      if(m.sourceMode==="ip"){
        const ip=el(preview?"textarea":"input");ip.name="source";ip.value=m.source;ip.required=true;
        ip.setAttribute("aria-label","模拟客户端 IP");ip.placeholder=preview?"每行一个 IP":"IPv4 或 IPv6";
        if(preview)ip.rows=3;
        ip.oninput=()=>{m.source=ip.value;invalidate();};sourceBox.append(ip);return;
      }
      if(!m.nodes.length)return;
      const sample=m.sourceMode==="sample";
      const loading=el("div",undefined,"dx-shimmer");
      const origin=m.nodes.length>1||gateway?el("small",gateway?"正在读取关联后端的视图":"视图列表取自 "+m.nodes[0]):null;
      sourceBox.append(loading);
      if(origin)sourceBox.append(origin);
      try{
        let target=m.nodes[0];
        if(gateway){
          const snapshot=(await api("/api/node-status?fresh=1",{signal})).live?.[target];
          const peer=snapshot?.backends?.find(x=>x.healthy&&nodes.backends.some(b=>b.name===x.name));
          if(!peer)throw Error("无法取得关联后端的视图，请直接填写客户端 IP。");
          target=peer.name;
        }
        const data=await api("/api/diagnostics/views?node="+encodeURIComponent(target),{signal});
        if(ticket!==viewTicket||!active())return;
        vs=data.views;sourceBox.replaceChildren();
        if(sample){
          const drop=el("select");drop.name="sample";drop.setAttribute("aria-label","选择示例来源");
          drop.add(new Option("选择视图",""));
          for(const v of vs){
            if(!v.name&&!v.sample)continue;
            const opt=new Option((v.name||"默认")+" · "+(v.sample||"无可用来源"),v.name);
            opt.disabled=!v.sample;drop.add(opt);
          }
          drop.value=m.views[0]||"";
          const unavailable=el("small","该视图无可用示例 IP，请核对来源限制及视图优先级。");
          drop.onchange=()=>{unavailable.remove();m.views=drop.value?[drop.value]:[];delete m.sampleIP;invalidate();};sourceBox.append(drop);
          if(m.views.length&&!vs.find(v=>v.name===m.views[0])?.sample)sourceBox.append(unavailable);
        }else{
          const group=el("div",undefined,"dx-views");
          for(const v of vs){
            const c=el("input"),l=el("label");c.type="checkbox";c.checked=m.views.includes(v.name);
            c.onchange=()=>{m.views=c.checked?[...m.views,v.name]:m.views.filter(n=>n!==v.name);invalidate();};
            l.append(c,el("span",v.name||"默认视图"));group.append(l);
          }
          sourceBox.append(group);
        }
        if(origin){origin.textContent="视图列表取自 "+target;sourceBox.append(origin);}
      }catch(e){if(ticket===viewTicket&&active())sourceBox.replaceChildren(el("small",e.message),button("重新读取视图",sources));}
    }
    nodeList();sources();
    // 刷新节点采样不重复诊断，也不重建报告或收起已展开的应答。
    let statusTicket=0;
    async function refreshStatus(){
      const ticket=++statusTicket;
      const data=await api("/api/node-status?fresh=1",{signal});
      if(!active()||ticket!==statusTicket)return;
      status=data.live||{};
      nodeStatus();
    }
    box.dataset.listRefresh="";
    box.listRefresh=refreshStatus;
    refreshStatus().catch(()=>{});
    grid.append(nodeField,domain,type,sourceArea);
    if(m.note)p.append(el("p",m.note,"zone-warning"));
    if(m.expected!==undefined)p.append(el("p","预期视图 · "+(m.expected||"默认")+"，实际视图由来源决定。","help"));
    if(m.expectGroup)p.append(el("p","核对上游组 · "+m.expectGroup+"，实际走向由解析规则决定。","help"));
    const advanced=el("details",undefined,"dx-advanced"),settings=el("div",undefined,"dx-actions");
    advanced.open=!!m.advanced;advanced.ontoggle=()=>{m.advanced=advanced.open};
    advanced.append(el("summary","高级选项"),settings,el("p","DO 表示请求携带 DNSSEC 记录，不代表已完成签名验证。","help"));
    const size=recordSelect("UDP 大小","size",[512,1232,1400,1472,4096].map(x=>[x,x+" B"]),m.size);
    const check={};
    function sync(){check.do.disabled=!m.edns;$("select",size).disabled=!m.edns;}
    for(const [key,title] of [["rd","请求递归 RD"],["edns","EDNS"],["do","DNSSEC DO"]]){
      const l=el("label"),i=check[key]=el("input");i.type="checkbox";i.checked=m[key];i.name=key;
      i.onchange=()=>{m[key]=i.checked;invalidate();sync();};
      l.append(i,el("span",title));settings.append(l);
    }
    $("select",size).onchange=e=>{m.size=Number(e.target.value);invalidate();};settings.append(size);sync();
    actions.append(stop,button("重置本页条件",()=>{model=blank(mode);last=null;render();}),submit);
    foot.append(el("span",preview?"仅推演，不访问上游":gateway?"只读检查，不转发请求":"可能访问上游","help"),actions);
    form.append(el("p",hints[mode],"help dx-mode-help"),grid,advanced,foot);
    p.append(form);
    if(last)diagnosticReport.show(out,last,history.find(x=>x!==last&&x.form.mode===mode));
    form.onsubmit=async e=>{
      e.preventDefault();
      if(request||submit.disabled)return;
      picker.open=false;
      const names=lines(m.input);
      if(!names.length||names.some(n=>n.includes("*")))return ui.invalid(input,"请输入具体的查询域名，不能留空或使用通配符");
      if(!m.nodes.length){picker.open=true;summary.focus();return notice("请至少选择一个目标节点");}
      if(m.sourceMode==="sample"||m.sourceMode==="view"){
        // 历史重查也要等到当前节点的视图可用。修改条件、取消或离页会作废本次提交。
        const waiting=++seq;
        submit.disabled=true;stop.hidden=false;
        await viewLookup;
        if(!active()||waiting!==seq)return;
        submit.disabled=false;stop.hidden=true;
        if(!vs)return notice("无法核对视图，请重新读取后再执行");
      }
      const sources=m.sourceMode==="ip"?lines(m.source):[],views=m.sourceMode==="view"?m.views:[];
      if(m.sourceMode==="sample"){
        const v=vs?.find(x=>x.name===m.views[0]);
        if(!v?.sample)return notice("请选择有可用来源的视图");
        if(m.sampleIP&&m.sampleIP!==v.sample){
          const old=m.sampleIP;
          delete m.sampleIP;m.views=[];invalidate();
          const drop=$("select",sourceBox);drop.value="";drop.focus();
          return notice("示例 IP 已从 "+old+" 变为 "+v.sample+"，请重新选择视图后再执行");
        }
        m.sampleIP=v.sample;sources.push(v.sample);
      }
      if(m.sourceMode==="ip"&&!sources.length)return ui.invalid($("[name=source]",sourceBox),"请填写客户端 IP");
      if(m.sourceMode==="view"&&!views.length)return notice("请选择推演视图");
      if(views.some(name=>!vs.some(v=>v.name===name))){
        m.views=views.filter(name=>vs.some(v=>v.name===name));invalidate();
        return notice("部分推演视图已不可用，请核对所选视图后再执行");
      }
      const payload={mode,nodes:m.nodes,names,types:m.type==="both"?["A","AAAA"]:[m.type],sources,views,rd:m.rd,edns:m.edns,do:m.edns&&m.do,size:m.size};
      const ticket=++seq;
      request=new AbortController();
      const pending=request;
      signal.addEventListener("abort",()=>pending.abort(),{once:true,signal:pending.signal});
      submit.disabled=true;stop.hidden=false;last=null;
      out.setAttribute("aria-busy","true");out.replaceChildren(el("div",undefined,"dx-shimmer dx-wait"));
      try{
        const result=await api("/api/diagnostics",{method:"POST",body:JSON.stringify(payload),signal:pending.signal});
        if(!active()||ticket!==seq)return;
        const prev=history.find(x=>x.form.mode===mode);
        last={...result,form:structuredClone(m)};
        history.unshift(last);history.length=Math.min(20,history.length);
        save();markUpdated();
        $(".toolbar button",p).textContent="诊断历史 · "+history.length;
        diagnosticReport.show(out,last,prev);
      }catch(err){
        if(active()&&ticket===seq){out.replaceChildren(el("p",err.message,"zone-warning"));notice(err.message);}
      }finally{if(seq===ticket)abort();}
    };
  }

  function navigating(next){
    if(next==="diagnose"&&page!=="diagnose"&&diagnosisDraft)from={page,key:managementKey};
    if(jump&&next!==jump.page)jump=null;
  }
  function visit(row,ref){
    if(![...managementPages,"nodes"].includes(ref.page))return;
    const name=row.gateway?.backend||row.node,cluster=row.gateway?.cluster||row.cluster;
    if(ref.page!=="nodes"){
      const group=managementGroups.find(g=>g.members.includes(name)&&(!cluster||!g.cluster_id||g.cluster_id===cluster));
      if(!group)throw Error("无法确认诊断节点对应的管理对象");
      if(group.key!==managementKey){
        desk.select(group);
      }
    }
    jump={...ref,row,key:managementKey,once:true};
    if(ref.page==="routing"){
      routingView=ref.id?"forwards":"groups";
      routingFocus={diagnosis:ref};
    }
    navigate(ref.page);
  }
  function after(){
    if(!jump||jump.page!==page||jump.key!==managementKey)return;
    const ref=jump,r=ref.row;
    $("#content").prepend(button("← 返回解析诊断",()=>navigate("diagnose"),"plain library-return"));
    if(!ref.once||state?.queryError&&page!=="nodes")return;
    ref.once=false;
    queueMicrotask(async()=>{
      if(jump!==ref||page!==ref.page||managementKey!==ref.key)return;
      try{
        if(page==="records")await domainDetails(ref.id);
        if(page==="common_records")await libraryDetails(ref.id);
        if(page==="blocks")blockDetails(ref.id);
        if(page==="nodes"){
          if(ref.cache)nodeCache.open(r.node,{name:r.name,type:r.type,source:r.source});
          else nodeTools.open(r.node,nodes.backends.some(n=>n.name===r.node));
        }
        if(page==="views"||page==="policies"||page==="zones"){
          const item=page==="views"?(!r.view?viewPage.defaultRow():state.views.find(v=>ref.id?v.id===ref.id:v.name===r.view))
             :page==="policies"?policyPage.find(ref.id):state.zones?.find(z=>z.id===ref.id);
          if(!item)throw Error("配置已变化，未找到对应条目");
          (page==="views"?viewTools:page==="policies"?policyTools:zoneDialogs).details(item);
        }
      }catch(e){notice(e.message);}
    });
  }
  return {show,clear,buttonTo,visit,after,navigating};
})();
