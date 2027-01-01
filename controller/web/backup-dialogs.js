// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

"use strict";

function backupDialogs(optionsAPI){
  const {call,active,load,write,flag,bytes,kinds,integrity,drop,get}=optionsAPI;
  const modules={records:"域名与记录",common:"常用记录",blocks:"域名屏蔽",routing:"上游与转发",zones:"解析区域",views:"解析视图",policies:"访问策略",bins:"回收站"};
  const fields={...modules,common_records:"常用记录",block_batches:"导入批次",block_categories:"屏蔽分类",block_sources:"屏蔽来源",groups:"上游服务器组",forwards:"条件转发",bootstrap_dns:"引导 DNS",source_rules:"来源规则",source_default:"默认访问动作",sources:"来源规则",recycle_bin:"域名回收站",block_recycle_bin:"屏蔽回收站",common_recycle_bin:"常用记录回收站",domains:"域名资料",tag_types:"分类",record_retention_days:"记录保留天数",common_retention_days:"常用记录保留天数",block_retention_days:"屏蔽保留天数"};
  const ops={create:"新增",edit:"修改",delete:"删除"};
  const description=x=>fields[x.label]||x.label||fields[x.field]||x.field;
  const modal=(title,layout="drawer",review=false)=>{
    const d=recordModal(title,review,layout);
    const ctrl=new AbortController(),body=el("div",undefined,"bk-content");
    d.classList.add("bk-dialog");
    d.append(body);
    d.addEventListener("close",()=>{ctrl.abort();d.classList.remove("bk-dialog");},{once:true});
    return {d,body,signal:ctrl.signal,alive:()=>d.open&&body.isConnected&&active()};
  };
  function tick(text,checked=false){
    const l=el("label",undefined,"bk-tick"),box=el("input",undefined,"record-selection");
    box.type="checkbox";box.checked=checked;l.append(box,el("span",text));return l;
  }
  function bar(...actions){const b=el("div",undefined,"dialog-actions");b.append(...actions);return b;}
  function titleLine(msg){return el("p",msg,"zone-subtitle");}
  function manual(){
    const {d,body}=modal("立即备份","center");
    const note=field("备注（可选）","note","","textarea"),protect=tick("保护此备份");
    $("textarea",note).rows=2;
    const g=managementGroups.find(v=>v.key===optionsAPI.group);
    const ok=button("确认备份",async()=>{
      if(ok.disabled)return;
      ok.disabled=true;
      try{
        await write("/run",{note:$("textarea",note).value.trim(),protected:$("input",protect).checked});
        if(body.isConnected)d.close();
      }finally{ok.disabled=false;}
    },"primary");
    const scroll=el("div",undefined,"bk-manual-body");
    scroll.append(detailFacts([["管理对象",g?.label],["当前主节点",g?.master]]),note,protect);
    body.append(scroll,bar(button("取消",()=>d.close()),ok));
  }
  async function operate(op,names,extra={},d){
    const content=d?.firstElementChild;
    const res=await call(op,{names,token:extra.token??get().job.catalog,...extra});
    if(!active())return;
    if(content?.isConnected)d.close();
    const result=op==="verify"?"校验完成 · "+res.count+" 份，异常 "+res.invalid+" 份":"已处理 "+res.count+" 份备份";
    notice(result,!res.invalid);await load();
  }
  function editNote(f){
    const {body,d}=modal("修改备注","center"),note=field("备份备注","note",f.note||"","textarea");
    body.append(titleLine(f.name),note,bar(button("取消",()=>d.close()),button("保存",()=>operate("note",[f.name],{note:$("textarea",note).value.trim()},d),"primary")));
  }
  async function remove(names){
    const {d,body,signal,alive}=modal("删除备份",names.length>1?"drawer":"center");
    let timer,id="",submitting=false;
    function discard(){
      clearTimeout(timer);
      if(id)call("discard",{id}).catch(()=>{});
      id="";
    }
    d.addEventListener("close",discard,{once:true});
    d.addEventListener("cancel",e=>{if(submitting)e.preventDefault();},{signal});
    function invalid(message,unknown=false){
      if(!alive())return;
      discard();
      const actions=bar(button("返回文件列表",()=>{d.close();return load();}));
      if(!unknown)actions.append(button("刷新清单并重新预览",()=>plan(true),"primary"));
      body.replaceChildren(el("p",message+(unknown?"。请先核对文件列表和操作审计，避免重复删除。":""),"zone-warning"),actions);
    }
    async function plan(refresh){
      body.replaceChildren(el("div",undefined,"dx-shimmer"));
      try{
        if(refresh)await load();
        if(!alive())return;
        const token=get()?.job.catalog;
        if(!token)throw Error("无法读取文件清单");
        const preview=await call("delete_plan",{names,token});
        id=preview.id;
        if(!alive()){discard();return;}
        const list=el("ul",undefined,"bk-removed");
        for(const f of preview.files)list.append(el("li",f.name+" · "+bytes(f.size)+(f.note?" · "+f.note:"")));
        const b=recordHoldButton("长按 3 秒删除 "+names.length+" 份备份",async()=>{
          if(!alive()||!id)return;
          // 服务端每次尝试删除后都会作废预览。后续只能重新核对清单。
          submitting=true;b.disabled=true;clearTimeout(timer);id="";
          const close=$(".dialog-heading button",d);
          close.disabled=true;
          body.replaceChildren(el("p","正在删除 "+names.length+" 份备份，请稍候。","help"));
          try{await operate("delete",names,{token,id:preview.id},d);}
          catch(e){invalid(e.message,!e.status||e.status>=500);}
          finally{submitting=false;close.disabled=false;}
        },signal,names.length>1?"需要长按3秒执行批量命令":"");b.classList.add("danger");
        body.replaceChildren(el("p","将永久删除 "+names.length+" 份备份，预计释放 "+bytes(preview.size)+"。预览有效期为 2 分钟。","zone-warning"),list,bar(button("取消",()=>d.close()),b));
        timer=setTimeout(()=>invalid("删除预览已过期，请重新核对文件清单。"),120000);
      }catch(e){invalid(e.message);}
    }
    await plan(false);
  }
  function menu(title,names,f){
    const {d,body}=modal(title,"center");
    body.classList.add("bk-menu");
    if(f)body.append(titleLine(f.name));
    const next=fn=>{d.close();return new Promise((resolve,reject)=>d.addEventListener("close",()=>Promise.resolve().then(fn).then(resolve,reject),{once:true}));};
    if(f)body.append(button("修改备注",()=>next(()=>editNote(f))));
    else body.append(DNSForms.action("批量下载 ZIP",async live=>{
      const file=await call("zip",{names,token:get().job.catalog},true);
      if(!live())return;
      DNSForms.file(DNSForms.filename("backups","zip","selected",names.length),file);
      d.close();notice("已发起备份下载 · "+names.length+" 份",true);
    }));
    if(!f||!f.protected)body.append(button("保护备份",()=>operate("protect",names,{protected:true},d)));
    if(!f||f.protected)body.append(button("解除保护",()=>operate("protect",names,{protected:false},d)));
    body.append(button(f?"校验完整性":"批量校验",()=>operate("verify",names,{},d)));
    if(f){
      body.append(button("与当前配置对比",()=>next(()=>compare(f.name,""))),button("与其他备份对比",()=>next(()=>chooseOther(f))));
    }
    const del=button(f?"删除":"批量删除",()=>next(()=>remove(names)),"danger");del.disabled=!!f?.protected;
    body.append(del);
    if(!f)ui.batchMenu(d,body);
  }
  function chooseOther(f){
    const {body}=modal("选择目标备份","wide");
    body.append(titleLine("基准备份 · "+f.name));
    browse(body,"list",{},null,(items,area,result)=>{
      area.append(table(["目标文件","备份时间","操作"],(result.files||[]).filter(x=>x.name!==f.name).map(x=>[x.name,recordTime(x.created),button("对比",()=>compare(f.name,x.name,true))])));
    });
  }
  function browse(host,op,args,module,paint){
    const list={key:"backup-detail",page:1,prefix:"hmengine-dns.backup-detail.",size:readRecordPageSize("hmengine-dns.backup-detail.")};
    const tools=el("div",undefined,"bk-tools"),area=el("div",undefined,"bk-results"),pager=recordPager(render,list,area,"备份变更明细");
    let timer,serial=0,search="",action="",pending;
    const error=el("div",undefined,"list-read-error");
    const stop=()=>{clearTimeout(timer);pending?.abort();serial++;};
    const hold=()=>{
      stop();area.inert=true;pager.busy(true);
      area.setAttribute("aria-busy","true");
    };
    const reset=()=>{list.page=1;render();};
    tools.append(searchBox("搜索名称、记录值或备注","",v=>{search=v;list.page=1;hold();timer=setTimeout(render,260);}));
    if(module!==null)tools.append(drop("全部模块",modules,module,v=>{module=v;reset();}));
    if(op==="diff")tools.append(drop("全部动作",ops,"",v=>{action=v;reset();}));
    host.append(tools,error,area,pager.element);
    host.closest("dialog")?.addEventListener("close",stop,{once:true});
    async function render(){
      if(!area.isConnected)return;
      hold();const id=serial;pending=new AbortController();
      if(!area.firstChild){ui.detailLoading(area);pager.element.hidden=true;}
      try{
        const result=await call(op,{...args,search,module:module||"",action,page:list.page,size:list.size},false,pending.signal);
        if(!area.isConnected||id!==serial)return;
        const total=result.matched??result.total,content=document.createDocumentFragment();
        const open=new Set([...area.querySelectorAll("details[open][data-key]")].map(x=>x.dataset.key));
        if(!total)content.append(el("p","没有匹配的内容","empty"));
        else paint(result.items||[],content,result);
        for(const item of content.querySelectorAll("details[data-key]"))item.open=open.has(item.dataset.key);
        error.replaceChildren();area.replaceChildren(content);area.inert=false;
        const pages=Math.max(1,Math.ceil(total/list.size));list.page=Math.min(list.page,pages);
        pager.element.hidden=false;pager.update(pages);
      }catch(e){
        if(!area.isConnected||id!==serial)return;
        if(pager.element.hidden||e.status===403){
          area.inert=false;pager.element.hidden=true;ui.detailError(area,e.message,render);
        }else listReadError(error,e.message,render);
      }finally{if(id===serial)area.removeAttribute("aria-busy");}
    }
    render();
    return {stop,resume:()=>{if(area.getAttribute("aria-busy")==="true")render();}};
  }
  function itemRows(items,area,selected,refresh){
    for(const x of items){
      const d=el("details",undefined,"au-change"),title=el("summary");
      if(x.key)d.dataset.key=x.key;
      if(selected){
        const box=el("input",undefined,"record-selection");box.type="checkbox";box.checked=selected.has(x.key);
        box.onclick=e=>e.stopPropagation();box.onchange=()=>{box.checked?selected.add(x.key):selected.delete(x.key);refresh();};
        title.append(box);
      }
      title.append(badge(fields[x.field]||x.module),el("strong",description(x)));
      if(x.rank)title.append(el("small","顺序 "+x.rank));
      d.append(title);d.ontoggle=()=>{if(d.open&&d.childElementCount===1){
        if(x.field==="block_batches"){d.append(el("pre",JSON.stringify(x.data,null,2)));return;}
        d.append(auditDetails.diff(null,x.data,true,["备份内容"]));
      }};area.append(d);
    }
  }
  function inspect(f){
    const {d,body,alive,signal}=modal("备份详情","wide");
    body.append(titleLine(f.name));
    const nav=el("div",undefined,"record-tabs zone-tabs ui-segments"),area=el("div",undefined,"bk-inspect");
    body.append(nav,area);
    const positions=new Map(),panes=new Map();
    let tab,request,browser,checking=false;
    const current=task=>alive()&&task===request&&!task.signal.aborted;
    signal.addEventListener("abort",()=>request?.abort(),{once:true});
    function load(i,module){
      if(i===tab)return;
      if(tab!==undefined)positions.set(tab,{top:d.scrollTop,restore:ui.rememberPane(area)});
      request?.abort();
      if(tab===2)browser?.stop();
      tab=i;
      [...nav.children].forEach((b,k)=>b.setAttribute("aria-current",k===i?"page":"false"));
      // 点概览里的数量代表新查询。切换页签则保留原模块、搜索、分页和展开项。
      if(module!==undefined){
        positions.delete(i);panes.delete(i);
      }
      const pane=panes.get(i)||el("div");
      panes.set(i,pane);
      area.replaceChildren(pane);
      if(i===2){
        if(!pane.firstChild)browser=browse(pane,"inspect",{name:f.name},module||"",(rows,host)=>itemRows(rows,host));
        else browser.resume();
      }else read(i,pane);
      d.scrollTop=positions.get(i)?.top||0;positions.get(i)?.restore();
    }
    async function read(i,pane){
      request?.abort();
      const task=request=new AbortController();
      pane.setAttribute("aria-busy","true");
      pane.inert=true;
      if(!pane.firstChild||pane.querySelector(".detail-retry"))ui.detailLoading(pane);
      const holder=document.createDocumentFragment();
      try{
        const v=await call("inspect",{name:f.name,size:1},false,task.signal);
        if(!current(task))return;
        const meta=v.meta||{};
        const entry=get()?.files?.find(x=>x.name===f.name)||f;
        if(i===0)holder.append(detailFacts([["类型",kinds[entry.kind]],["时间",recordTime(entry.created)],["大小",bytes(entry.size)],["操作人",entry.actor],["来源管理对象",meta.label||"来源未知"],["来源节点",meta.backend],["后端版本",meta.backend_version],["控制器版本",meta.controller_version],["业务版本",String(v.revision)],["解析版本",String(v.dns_revision)],["保护状态",entry.protected?"受保护":"未保护"],["最近登记校验",recordTime(entry.verified)],["文件 SHA-256",v.sha256,true],["备注",entry.note,true]]));
        if(i===1)holder.append(table(["数据类别","数量"],Object.entries(v.counts).map(([key,n])=>[fields[key]||key,nodeLink(String(n),()=>load(2,({groups:"routing",forwards:"routing",sources:"policies"})[key]||key))])));
        if(i===3)holder.append(detailFacts([["文件与登记摘要",flag("ok")],["数据格式",v.format],["数据校验",flag("ok")],["来源",meta.label||"历史格式，来源未知"],["内容摘要",v.content,true]]),el("p","当前文件已通过完整性与业务格式校验。目标关联、权限和容量在恢复预览时再次核验。","help"));
        pane.replaceChildren(holder);
      }catch(e){
        if(!current(task))return;
        const error=ui.detailError(pane,e.message,()=>read(i,pane));
        const verify=button("重新校验",async()=>{
          if(checking||!current(task))return;
          checking=verify.disabled=true;
          try{
            error.inert=true;
            await operate("verify",[f.name]);
            if(current(task))await read(i,pane);
          }finally{error.inert=checking=verify.disabled=false;}
        });
        error.append(verify);
      }finally{
        if(current(task)){
          pane.inert=false;
          pane.removeAttribute("aria-busy");
        }
      }
    }
    for(const [i,t] of ["基本信息","数据概览","数据内容","校验信息"].entries())nav.append(button(t,()=>load(i)));
    load(0);
  }
  function diffView(host,id,info){
    const stats=info.summary.stats||{};
    host.append(table(["模块","新增","修改","删除"],Object.entries(stats).map(([k,v])=>[modules[k]||k,v.create||0,v.edit||0,v.delete||0])));
    browse(host,"diff",{id},"",(rows,area)=>{
      for(const x of rows){
        const d=el("details",undefined,"au-change"),heading=el("summary");
        if(x.key)d.dataset.key=x.key;
        heading.append(nodeFlag(ops[x.op],x.op==="delete"?"bad":x.op==="create"?"good":"normal"),el("span",fields[x.field]||x.field),el("strong",description(x)));
        if(x.old_rank!==x.new_rank)heading.append(el("span","顺序 "+(x.old_rank||"—")+" → "+(x.new_rank||"—")));
        d.append(heading);
        d.ontoggle=()=>{if(d.open&&d.childElementCount===1)d.append(auditDetails.diff(x.before,x.after));};
        area.append(d);
      }
    });
  }
  async function compare(name,other,nested=false){
    const {d,body,alive}=modal("对比备份","wide",nested);
    body.append(titleLine("基准 · "+name),titleLine("目标 · "+(other||"当前主节点配置")));
    const wait=el("div",undefined,"dx-shimmer");body.append(wait);
    try{
      const info=await call("compare",{name,other});wait.remove();
      if(!alive()){call("discard",{id:info.id}).catch(()=>{});return;}
      d.addEventListener("close",()=>call("discard",{id:info.id}).catch(()=>{}),{once:true});
      if(!info.total)return body.append(el("p","两份配置内容一致。","help"));
      const out=DNSForms.action("导出对比报告 · 全部 "+info.total+" 项",async live=>{
        const blob=await call("report",{id:info.id},true);
        if(live())return DNSForms.file(DNSForms.filename("backup-comparison","json","all",info.total),blob);
      });
      body.append(el("p",info.summary.dns_changed?"包含解析数据变更":"仅管理信息或回收站变更","help"));
      diffView(body,info.id,info);
      body.append(bar(out));
    }catch(e){wait.replaceWith(el("p",e.message,"zone-warning"));}
  }

  function resultView(body,r,summary){
    const d=body.closest("dialog");
    if(d){ui.drawerDraft(d,null);$("h2",d).textContent="恢复结果";}
    body.replaceChildren();
    const success=r.result==="success";
    body.append(nodeFlag(success?"恢复提交成功":r.result==="partial"?"恢复已提交，解析发布待核对":r.result==="failed"?"未提交":"结果待核对",success?"good":"warn"));
    const c=summary?.counts;
    body.append(detailFacts([["操作 ID",r.id,true],["目标节点",r.target],["新业务版本",r.revision?String(r.revision):"—"],["恢复前备份",r.pre,true],
      ...(c?[["变更范围","新增 "+(c.create||0)+" · 修改 "+(c.edit||0)+" · 删除 "+(c.delete||0),true]]:[])]));
    if(!success){
      if(r.result==="failed"){
        body.append(el("p",r.message||"恢复没有提交。请查看审计记录，核对原因后重新选择恢复范围。","zone-warning"),
          button("查看操作审计",()=>auditPage.go(r.target,r.id,false,optionsAPI.group)));return;
      }
      body.append(el("p",r.result==="partial"?"业务数据已恢复，请先核对节点解析状态，勿重复提交。":"请先按原操作 ID 核对主节点回执，未能确认前请勿重复提交。","zone-warning"),button("核对结果",async()=>resultView(body,await call("result",{id:r.id}),summary)));
      if(r.result==="partial"&&r.target)body.append(nodeLink("查看解析状态",()=>workspace.jump({page:"nodes",id:r.target,tab:"dns"})));return;
    }
    const state=el("div"),actions=bar(button("查看操作审计",()=>auditPage.go(r.target,r.id,false,optionsAPI.group)));
    body.append(state,actions);
    async function status(){
      const res=await api("/api/node-status?fresh=1",{signal:apiSignal()}),live=res.live||{};
      if(!body.isConnected)return;
      const g=managementGroups.find(x=>x.key===optionsAPI.group),master=live[r.target];
      const rows=(g?.members||[]).map(name=>{
        const x=live[name];return [name,x?.revision??"—",x?.dns_version?.split(":")[0]||"—",x?x.revision===master?.revision&&x.data_hash===master?.data_hash?"一致":"同步中":"不可达"];
      });
      for(const n of nodes.gateways){
        const peers=live[n.name]?.backends?.filter(x=>g?.members?.includes(x.name));
        const ok=peers?.length&&peers.every(x=>x.healthy&&x.ready&&x.version===master?.dns_version&&x.policy_applied===master?.policy_version&&x.block_applied===master?.resolution?.block_version);
        rows.push([n.name,"—",peers?.map(x=>x.version?.split(":")[0]||"—").join(" / ")||"—",ok?"解析、策略和屏蔽一致":peers?.length?"同步中或需核对":"无匹配状态"]);
      }
      state.replaceChildren(el("p","以下为当前节点状态，提交完成后副本与网关按各自周期更新。","help"),table(["节点","业务版本","解析版本","数据状态"],rows));
    }
    function apiSignal(){return pageController.signal;}
    actions.prepend(button("刷新同步状态",status));
    status().catch(e=>state.replaceChildren(el("p",e.message,"help")));
    updateSynchronization();$(".backup-clear")?.click();load();
  }
  async function receipt(id){
    const r=await call("result",{id});if(!active())return;
    const {body}=modal("恢复回执");resultView(body,r);
  }
  async function restore(name,label){
    const view=modal("选择恢复范围","wide"),{body,alive,d,signal}=view;
    const chosen=new Set(),picked=new Set();
    let id="",busy=false,mode="",selectItems=false,previewTimer;
    d.addEventListener("close",()=>{
      clearInterval(previewTimer);
      if(id)call("discard",{id}).catch(()=>{});
      if(name.startsWith("local:"))call("discard",{id:name.slice(6)}).catch(()=>{});
    },{once:true});
    const origin=el("p",label,"zone-subtitle");
    body.append(origin,el("div",undefined,"dx-shimmer"));
    let source;
    try{source=await call("inspect",{name,size:1});}
    catch(e){body.replaceChildren(origin,el("p",e.message,"zone-warning"));return;}
    if(!alive())return;
    function options(){
      if(id){call("discard",{id}).catch(()=>{});id="";}
      clearInterval(previewTimer);
      $("h2",d).textContent="选择恢复范围";
      const scope=recordSelect("恢复范围","scope",[["","选择恢复方式"],["merge","选择性恢复 · 合并"],["replace","选择性恢复 · 覆盖模块"],["full","全量覆盖"]],mode);
      const choose=el("div",undefined,"bk-modules"),items=el("div"),choices=el("div"),hint=el("p",undefined,"help");
      items.append(choices);
      const summary=el("div",undefined,"bk-tools");
      const selected=el("small");
      const explain=()=>{
        selected.textContent="已选完整模块 "+chosen.size+" 个，单独条目 "+picked.size+" 条";
        choose.hidden=summary.hidden=items.hidden=!mode||mode==="full";
        check.disabled=!mode||busy;
        hint.className=mode==="full"||mode==="replace"?"zone-warning":"help";
        if(!mode){hint.textContent="选择恢复范围后可预览变更，此步骤不会写入配置。";return;}
        hint.textContent=mode==="full"?"使用备份覆盖全部业务数据和回收站。":mode==="merge"?"选择完整模块或指定条目。合并保留其他数据和现有条目顺序。":"完整勾选的模块将被替换，备份中没有的项将删除。单独条目只更新或新增。";
      };
      $("select",scope).onchange=e=>{mode=e.target.value;explain();};
      for(const [k,title] of Object.entries(modules)){
        const l=tick(title,chosen.has(k));$("input",l).onchange=e=>{e.target.checked?chosen.add(k):chosen.delete(k);explain();};choose.append(l);
      }
      const select=button("选择具体条目",()=>{
        selectItems=!selectItems;
        select.setAttribute("aria-expanded",String(selectItems));
        select.textContent=selectItems?"收起条目":"选择具体条目";
        if(!selectItems)return interactions.bar(choices);
        const content=el("div");
        browse(content,"inspect",{name},"",(rows,host)=>itemRows(rows,host,picked,explain));
        interactions.bar(choices,content);
      });
      selectItems=false;summary.append(select,selected);
      const check=button("预览变更",async()=>{
        if(busy||!mode||!alive())return;
        if(mode!=="full"&&!picked.size&&!chosen.size)throw Error("请先勾选恢复范围");
        busy=check.disabled=true;
        const args={mode,modules:mode==="full"?[]:[...chosen],keys:mode==="full"?[]:[...picked]};
        const fields=[...body.querySelectorAll("input:not(:disabled),select:not(:disabled),button:not(:disabled)")];
        for(const f of fields)f.disabled=true;
        const feedback=el("div",undefined,"dx-shimmer");error.before(feedback);
        try{
          const info=await call("preview",{name,scope:args});
          if(!alive()){if(info.id)call("discard",{id:info.id}).catch(()=>{});return;}
          if(info.same){notice("备份与当前选择范围内的数据一致，无需恢复。",true);return;}
          busy=false;id=info.id;preview(info);
        }catch(e){if(alive())error.textContent=e.message;}
        finally{feedback.remove();busy=check.disabled=false;for(const f of fields)f.disabled=false;}
      },"primary");
      const error=el("p",undefined,"bk-error");
      body.replaceChildren(origin,detailFacts([["来源",source.meta?.label||"旧版备份 · 来源未知"],["备份业务版本",String(source.revision)]]),scope,hint,choose,summary,items,error,bar(button("取消",()=>d.close()),check));
      explain();
    }
    function preview(info){
      $("h2",d).textContent="预览变更并确认恢复";
      const v=info.summary,c=v.counts;
      const note=el("p","提交之前会保存并回读当前版本的安全备份。","help"),left=el("span");
      const confirm=field("输入目标管理对象名称「"+info.target+"」","confirm");
      const input=$("input",confirm);input.autocomplete="off";confirm.hidden=v.risk!=="high";
      const error=el("p",undefined,"bk-error");
      const preflight=el("details",undefined,"bk-tests");
      preflight.append(el("summary","文件完整性、目标及容量预检查已通过"));
      for(const x of ["备份格式及 SHA-256","节点身份、写入资格和同步状态","记录、视图、策略及关联关系","提交容量与审计存储","安全备份磁盘空间"])preflight.append(el("p","✓ "+x));
      let arm;
      const hold=recordHoldButton("长按 3 秒确认恢复",async()=>{
        if(busy||!alive())return;
        busy=hold.disabled=true;
        try{
          const res=await arm;
          if(!res?.ok)throw Error(res?.message||"请重新长按确认");
          if(res.time)await new Promise(resolve=>setTimeout(resolve,Math.max(0,res.time+3020-performance.now())));
          if(!alive())return;
          const r=await call("apply",{id,confirm:input.value});
          clearInterval(previewTimer);if(alive())resultView(body,r,v);
        }catch(e){
          error.textContent=e.message;
          try{const result=await call("result",{id});if(alive()){clearInterval(previewTimer);resultView(body,result,v);}}
          catch{if(alive())error.append(el("p","操作 ID · "+id),button("核对回执",async()=>resultView(body,await call("result",{id}),v)));}
        }finally{busy=false;}
      },signal);
      hold.classList.add("danger");
      const armStart=e=>{
        if(hold.disabled||e.repeat||e.type==="keydown"&&!["Enter"," "].includes(e.key))return;
        arm=call("arm",{id,confirm:input.value}).then(v=>({...v,time:performance.now()})).catch(e=>({message:e.message}));
      };
      hold.addEventListener("pointerdown",armStart);hold.addEventListener("keydown",armStart);
      const refresh=()=>{
        const remaining=Math.max(0,info.expires-Math.floor(Date.now()/1000));
        ui.hint(left,remaining?"预览有效期 "+remaining+" 秒":"预览已过期");
        hold.disabled=busy||!remaining||!businessEditable()||!confirm.hidden&&input.value!==info.target;
      };
      input.oninput=refresh;refresh();previewTimer=setInterval(refresh,1000);
      const footer=bar(button("重新选择",()=>{if(!busy)options();}),left,hold);
      const diff=el("div");
      body.replaceChildren(origin,detailFacts([["恢复方式",({full:"全量覆盖",merge:"选择性合并",replace:"选择性覆盖模块"})[mode]],["恢复目标",info.target],["执行节点",info.node],["当前业务版本",String(info.expected)],["备份业务版本",String(info.backup_revision)]]),
        preflight,el("p","新增 "+(c.create||0)+" · 修改 "+(c.edit||0)+" · 删除 "+(c.delete||0)+" · "+(v.dns_changed?"影响解析":"管理信息变化"),"au-counts"));
      body.append(nodeFlag(({high:"高风险",important:"重要",normal:"普通"})[v.risk],v.risk==="high"?"bad":v.risk==="important"?"warn":"normal"));
      for(const text of v.warnings||[])body.append(el("p",text,"zone-warning"));
      body.append(diff,note,confirm,error,footer);diffView(diff,id,info);d.scrollTop=0;
    }
    options();
    // 预览沿用当前抽屉。初始跨页选择均为空，直接检查集合大小，避免遍历所有备份条目。
    ui.drawerDraft(d,()=>[mode,chosen.size,picked.size,$("[name=confirm]",body)?.value||""]);
    ui.drawerBusy(d,()=>busy);
  }
  async function verifyAll(){
    const data=get();
    if(!data.total)throw Error("没有可校验的文件");
    const result=await call("verify_all",{token:data.job.catalog});
    notice("校验 "+result.count+" 份，异常 "+result.invalid+" 份",!result.invalid);await load();
  }
  async function scan(){
    const {d,body,alive,signal}=modal("目录扫描","wide");
    body.append(el("div",undefined,"dx-shimmer dx-wait"));
    try{
      const result=await call("scan");if(!alive())return;
      const picked=new Set(),rows=result.items||[],host=el("div"),tools=el("div",undefined,"bk-tools");
      const list={key:"backup-scan",prefix:"hmengine-dns.backup-scan.",page:1,size:readRecordPageSize("hmengine-dns.backup-scan.")},pager=recordPager(draw,list,host,"扫描备份目录");
      let status="";
      const b=recordHoldButton("长按 3 秒确认修复",async()=>{
        b.disabled=true;
        try{await call("repair",{names:[...picked],token:result.token});d.close();notice("清单修复完成，请核对定时计划",true);await load();}
        catch(e){notice(e.message);b.disabled=false;}
      },signal);
      const count=el("span",undefined,"help");
      function controls(){b.disabled=!result.problem&&!picked.size;count.textContent="扫描 "+rows.length+" 项 · 已选 "+picked.size+" 份";}
      function draw(){
        const filtered=rows.filter(x=>!status||status==="duplicate"&&x.duplicate||x.status===status);
        host.replaceChildren(table(["","文件","状态","相同内容"],filtered.slice((list.page-1)*list.size,list.page*list.size).map(x=>{
          const c=el("input",undefined,"record-selection");c.type="checkbox";c.disabled=!x.can_add;c.checked=picked.has(x.name);
          c.onchange=()=>{c.checked?picked.add(x.name):picked.delete(x.name);controls();};
          return [c,x.name,flag(x.status),x.duplicate];
        })));
        pager.update(Math.max(1,Math.ceil(filtered.length/list.size)));controls();
      }
      tools.append(count,drop("全部状态",{...integrity,duplicate:"重复内容"},"",v=>{status=v;list.page=1;draw();}));
      body.replaceChildren(tools,host,pager.element,el("p","仅重新登记经校验且归属明确的选中文件。重新登记后默认保护。临时文件、旧版来源未知文件及异常文件保留在原处。","help"));
      if(result.problem)body.append(el("p",result.problem+"。修复将重建索引并暂停定时计划，请核对后再开启。","zone-warning"));
      body.append(bar(button("关闭",()=>d.close()),b));draw();
      ui.drawerDraft(d,()=>picked.size);
      d.addEventListener("close",()=>load(),{once:true});
    }catch(e){body.replaceChildren(el("p",e.message,"zone-warning"));}
  }
  return {inspect,compare,manual,more:f=>menu("更多操作",[f.name],f),batch:names=>menu("批量操作 "+names.length+" 份备份",names),restore,receipt,verifyAll,scan};
}
