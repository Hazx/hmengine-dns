// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

"use strict";

const zoneDialogs=(()=>{
  const defaults={refresh:3600,retry:600,expire:86400,negative:30};
  const editorTitle=z=>z?"编辑区域":"添加区域";
  const {link,types,views,query,call,save,represent,pageRows}=zonePage;
  function editor(z,copy=false){
    requireBusinessWrite();
    const base=z||{}, modal=$("#editor"),form=$("#edit-form");
    const grid=el("div",undefined,"form-grid zone-editor");
    const kind=recordSelect("区域类型","kind",[["forward","正向解析区域"],["reverse","反向解析区域"]],base.network?"reverse":"forward");
    const view=recordSelect("解析视图","view",views(),base.view||"");
    const name=field("区域名称","name",base.network?"":base.name||"");
    const network=field("IP 地址段 / CIDR","network",base.network||"");
    const info=el("div",undefined,"full zone-note");
    const enabled=recordSelect("状态","status",[["on","启用"],["off","停用"]],base.disabled?"off":"on");
    const output=el("p",undefined,"full zone-note zone-network-name"),address=$("input",network);
    output.setAttribute("role","status");
    address.placeholder="192.168.10.0/24";
    const raw=$("input",name);
    raw.placeholder="example.com";
    const advanced=el("details",undefined,"full zone-advanced");
    const opts=el("div",undefined,"form-grid");
    const mode=recordSelect("SOA 管理方式","mode",[["auto","自动生成 / 沿用已有手动 SOA"],["custom","指定参数"]],base.soa?"custom":"auto");
    const server=field("主名称服务器","server",base.soa?.server||"");
    const mailbox=field("管理员邮箱","mailbox",base.soa?.mailbox||"");
    const ns=field("NS 名称服务器 / 每行一个域名，可留空","ns",(base.ns||[]).join("\n"),"textarea",true);
    $("textarea",ns).rows=2;
    opts.append(mode,el("p","序列号跟随解析版本。已在记录中手动配置的 SOA 或 NS 请在原处维护。","help"),server,mailbox);
    const custom=[server,mailbox];
    for(const [k,title] of [["refresh","刷新间隔"],["retry","重试间隔"],["expire","过期时间"],["negative","负缓存 TTL"]]){
      const c=field(title+" / 秒",k,base.soa?.[k]??defaults[k],"number");
      Object.assign($("input",c),{required:true,min:k==="negative"?0:1,max:k==="negative"?86400:4294967295});
      opts.append(c);custom.push(c);
    }
    const def=el("p","自动参数 · 刷新 3600 秒，重试 600 秒，过期 86400 秒，负缓存 30 秒。","help full");
    opts.append(def,ns);advanced.append(el("summary","高级设置 · SOA 与 NS"),opts);
    function updateSOA(){
      const auto=$("select",mode).value==="auto";
      for(const c of custom){ c.hidden=auto; $("input",c).disabled=auto; }
      def.hidden=!auto;
    }
    $("select",mode).onchange=updateSOA;updateSOA();
    const lookup=ui.previewTask(grid,350);
    const reverse=()=>$("select",kind).value==="reverse";
    const original=state;
    const active=()=>grid.isConnected&&modal.open&&state===original;
    let checked=base.network&&base.name?{network:base.network,name:base.name}:null;
    function networkHint(message,previous=false){
      output.classList.toggle("zone-previous",previous);
      ui.hint(output,message);
    }
    function checkNetwork(){
      const text=address.value.trim();
      if(text===checked?.network){
        lookup.cancel();
        networkHint(text+" 的区域名称 · "+checked.name);
        return;
      }
      const complete=/^.+\/\d+$/.test(text);
      if(checked&&text)networkHint("上次核对 · "+checked.network+" 的区域名称 · "+checked.name,true);
      else networkHint(complete?"正在核对反向区域名称":"填写完整网段后显示反向区域名称");
      if(!complete){
        lookup.cancel();
        return;
      }
      lookup.schedule(text,async(signal,current)=>{
        if(!active())return;
        try{
          const value=await query("network",{network:text},signal);
          if(current()&&active()){
            checked={network:text,name:value.name};
            networkHint(text+" 的区域名称 · "+value.name);
          }
        }catch(e){
          if(current()&&active()){
            lookup.cancel();
            networkHint(e.message);
          }
        }
      });
    }
    function update(){
      const back=reverse();
      name.hidden=raw.disabled=back;raw.required=!back;
      network.hidden=address.disabled=output.hidden=!back;address.required=back;
      info.textContent=back?"反向区域接管指定网段的 PTR 查询。IPv4 前缀长度须为 8 的倍数，IPv6 须为 4 的倍数。":
        "启用后，本系统完整接管该域名及子域。未配置的名称将返回不存在，不再向上游查询。只需覆盖个别地址时，请使用「域名与记录」。";
      if(back)checkNetwork();else lookup.cancel();
    }
    $("select",kind).onchange=update;
    address.oninput=checkNetwork;
    address.onblur=()=>{
      if(reverse()&&address.value.trim()&&!/^.+\/\d+$/.test(address.value.trim()))
        networkHint("请填写完整的 IP 地址段和前缀长度，例如 192.168.10.0/24。");
    };
    ui.group(grid,"权威范围");grid.append(kind,view,name,network,enabled,output,info);
    ui.group(grid,"归属与备注");
    appendRecordMetadata(grid,base);
    grid.append(advanced);
    const title=copy?"复制为新区域":editorTitle(z);
    $("#edit-title").textContent=title;$("#edit-fields").replaceChildren(grid);
    function read(){
      const data=Object.fromEntries(new FormData(form));
      const item={name:(data.name||data.network||"").trim(),view:data.view,disabled:data.status==="off",
        owner:data.owner,project:data.project,remark:data.remark,ns:data.ns.split(/\r?\n/).map(x=>x.trim()).filter(Boolean)};
      if(!item.name){ui.invalid(reverse()?address:raw,"请输入区域名称或网段");throw Error("请输入区域名称或网段");}
      if(reverse()&&!item.name.includes("/")){ui.invalid(address,"请填写完整 CIDR 网段");throw Error("请填写完整 CIDR 网段");}
      if(!reverse()&&(item.name.includes("/")||/(^|\.)(in-addr|ip6)\.arpa\.?$/i.test(item.name)))throw Error("请切换到反向解析区域并填写网段");
      if(z&&!copy)item.id=z.id;
      if(data.mode==="custom"){
        item.soa={server:data.server.trim(),mailbox:data.mailbox.trim()};
        for(const k of Object.keys(defaults))item.soa[k]=Number(data[k]);
      }
      return {action:"save",zones:[item]};
    }
    const preview=button("推演草稿",()=>{if(active()&&form.reportValidity())matchPopup(read());},"zone-match-btn");
    $(".dialog-actions",form).prepend(preview);
    modal.addEventListener("close",()=>{lookup.cancel();preview.remove();},{once:true});
    grid.addEventListener("invalid",ev=>{if(advanced.contains(ev.target))advanced.open=true;},true);
    const submit=$("button[type=submit]",form);
    let busy=false;
    form.onsubmit=async e=>{
      e.preventDefault();if(!active()||busy)return;
      try{
        const cmd=read();
        busy=grid.inert=preview.disabled=submit.disabled=true;
        await save(cmd);
      }catch(err){if(active())notice(err.message);}
      finally{busy=grid.inert=preview.disabled=false;if(active())submit.disabled=!businessEditable();}
    };
    openEditor(true,copy?"":z?.id,"预览变更");update();
    if(copy)(base.network?address:raw).select();
  }
  function matchPopup(change){
    const d=recordModal("推演区域草稿");
    const body=el("div");d.append(body);
    matcher(body,change);
  }
  function matcher(body,change,z){
    const form=el("form",undefined,"form-grid zone-match");
    const name=field("查询域名","name",z?.name||change?.zones[0]?.name||"");
    if($("input",name).value.includes("/"))$("input",name).value="";
    $("input",name).required=true;
    const type=recordSelect("记录类型","type",recordTypes.map(k=>[k,k]),z?.network||change?.zones?.[0]?.name?.includes("/")?"PTR":"A");
    const source=field("模拟客户端 IP / 可选","source");
    const action=el("button","推演匹配","primary");action.type="submit";
    const result=el("div",undefined,"zone-route");
    form.append(name,type,source,action);
    body.append(el("p",(change?"使用编辑草稿":"使用已保存配置")+"，不发送实际查询。留空 IP 时使用默认视图，指定视图请填写对应客户端 IP。","help"),form,result);
    let seq=0;
    form.oninput=()=>{seq++;zonePage.invalidateResult(result);action.disabled=false;};
    form.onsubmit=async e=>{
      e.preventDefault();
      const n=++seq,data=Object.fromEntries(new FormData(form));
      action.disabled=true;
      try{
        const info=await call("match",{expected:state.revision,...change,...data});
        if(!form.isConnected||seq!==n)return;
        const steps=el("ol");
        for(const text of info.steps||[])steps.append(el("li",text));
        result.replaceChildren(el("strong",info.result),el("p",info.group?"预计转发至上游组 "+info.group:"无需转发至上游","help"),steps);
      }catch(err){if(form.isConnected&&!form.closest("[hidden]")&&n===seq)notice(err.message);}
      finally{if(seq===n)action.disabled=false;}
    };
  }
  function history(z){
    if(!z)return recoveryUI.history({
      title:"已删除区域",describe:represent,current:id=>state.zones.find(x=>x.id===id),openHistory:history,
      read:(mode,page,signal)=>query(mode,{page},signal),
      restore:item=>save({action:"restore_deleted",event:item.event,target:item.id},true)
    });
    const dialog=recordModal("区域变更历史");
    const body=el("div",undefined,"zone-history");
    dialog.append(body);historyBody(body,z);
  }
  function historyBody(body,z){
    zonePage.historyPager(body,(page,signal)=>query("history",{target:z.id,page},signal),(body,data)=>{
      body.className="zone-history";
      if(!data.items.length)body.append(el("p","审计保留期内没有相关记录","help"));
      for(const ev of data.items){
        const row=el("section");
        row.append(el("strong",recordTime(ev.time)+" · "+ev.actor+" · 版本 "+ev.revision));
        const items=[[true,ev.before],[false,ev.after]];
        for(const [before,item] of items){
          if(!item)continue;
          const entry=el("div");
          entry.append(el("small",before?"变更前":"变更后"),el("span",represent(item)));
          if(businessEditable())entry.append(button("恢复此版本",()=>save({action:"restore",event:ev.id,target:item.id,before})));
          row.append(entry);
        }
        body.append(row);
      }
    });
  }
  function jumpRecords(z,id="",add=false){
    ui.closeDrawers();
    recordList.filters=id?{id}:{zone:z.id};recordList.page=1;recordList.search="";recordList.selected.clear();
    const group=managementKey;
    navigate("records");
    if(!add&&!id)return;
    const signal=pageController.signal;
    (async()=>{
      const data=await recordQuery("editor",{id,latest:true},signal);
      if(signal.aborted||group!==managementKey||page!=="records"||$("#editor").open)return;
      if(!id)data.seed={name:z.network?"":z.name,type:z.network?"PTR":"A",ttl:300,value:"",view:z.view||""};
      if(businessEditable())recordEditor(data,false);
      else if(id)await domainDetails(id);
    })().catch(e=>{if(!signal.aborted)notice(e.message);});
  }
  async function relations(body,z,signal){
    const result=await query("relations",{target:z.id},signal);
    if(!body.isConnected)return;
    const rows=result.items||[],tree=el("div",undefined,"zone-tree");
    const showLink=ref=>zonePage.related(ref,{page:"zones",id:z.id,title:z.name,detailTab:2});
    const nodes=rows.filter(v=>["父区域","同名区域","子区域"].includes(v.kind));
    const unique=new Set([z.name,...nodes.map(r=>r.name)]);
    function depth(name){
      let count=0;
      for(const labels=name.split(".").slice(1);labels.length>1;labels.shift())if(unique.has(labels.join(".")))count++;
      return count;
    }
    for(const ref of [...nodes,{name:z.name,view:z.view||"",kind:"当前区域"}].sort((a,b)=>a.name.split(".").reverse().join(".").localeCompare(b.name.split(".").reverse().join(".")))){
      const line=el("div");
      line.style.paddingLeft=Math.min(8,depth(ref.name))*18+"px";
      line.append(ref.id?link(ref.name,()=>showLink(ref)):el("strong",ref.name),el("small",ref.kind+" · "+(ref.view||"所有视图")+" "+(ref.detail||"")));
      tree.append(line);
    }
    const list=el("div"),nodeSet=new Set(nodes),others=rows.filter(v=>!nodeSet.has(v));
    body.append(tree,el("h3","关联配置 · "+others.length),list);
    pageRows(list,["类型","名称","视图","说明"],others,v=>[v.kind,link(v.name,()=>showLink(v)),v.view||(["条件转发","域名屏蔽","访问策略"].includes(v.kind)?"所有视图":"默认"),relatedConfigDetail(v)],"links");
  }
  function records(body,z){
    const controls=el("div",undefined,"zone-buttons"),counts=el("p",undefined,"help");
    const search=searchBox("搜索域名、记录值、负责人或备注","",()=>reset());
    const type=recordSelect("","type",[["","全部类型"],...recordTypes.map(x=>[x,x])],"");
    const scope=recordSelect("","scope",[["","全部范围"],...["直属","子区域","继承","被覆盖","其他视图","范围内"].map(x=>[x,x])],"");
    controls.append(search,type,scope,button("域名与记录",()=>jumpRecords(z)));
    if(businessEditable())controls.append(button("添加记录",()=>jumpRecords(z,"",true),"primary"));
    body.append(counts,controls);
    const reset=zonePage.detailList(body,"records",()=>({
      target:z.id,type:$("select",type).value,scope:$("select",scope).value,search:$("input",search).value
    }),query,r=>{
      const s=r.stats;
      counts.textContent=["全部 "+s.total,...recordTypes.filter(k=>s[k]).map(k=>k+" "+s[k]),"停用 "+(s.disabled||0),"匹配 "+r.total].join(" · ");
      const grid=table(["域名","视图","类型","记录","范围","状态","操作"],r.items.map(v=>[
        v.name,v.view||"默认",v.type,v.value,v.zone_scope,recordStatusCell(v),button(businessEditable()?"编辑":"查看",()=>jumpRecords(z,v.id)),
      ]));
      return zonePage.layout(grid,[0,84,66,0,82,124,76]);
    });
    type.onchange=scope.onchange=reset;
  }
  function details(z,initial=0){
    const d=recordModal("区域详情"),tabs=el("div",undefined,"ui-segments zone-tabs"),area=el("div",undefined,"zone-details");
    workspace.addLinks(d,"zones",z.id);
    d.append(el("p",z.name+" · "+(z.view||"所有视图"),"zone-subtitle"),tabs,area);
    zonePage.detailTabs(d,tabs,area,["基本信息","区域记录","区域关系","匹配推演","变更历史"],initial,(index,body,actions)=>{
      if(index===0){
        const authority=el("div");
        body.append(detailFacts([["区域名称",z.name],["类型",types[z.kind]],["解析视图",z.view||"所有视图"],["状态",z.disabled?"停用":"启用"],["生效范围",z.disabled?"区域停用，域名记录仍保留":(z.network||z.name)+" · 本域及子域，优先匹配更具体的区域",true]],
          [["负责人",z.owner],["项目",z.project],["备注",z.remark,true],["操作员",z.created_by],["直属记录",z.direct],["创建时间",recordTime(z.created_at)],["修改时间",recordTime(z.updated_at)]]),authority);
        authority.classList.add("zone-authority");
        zonePage.detailBlock(authority,async(content,signal)=>{
          const v=await query("authority",{target:z.id},signal);
          if(!content.isConnected||signal.aborted)return;
          content.append(detailFacts([
            ["SOA",v.manual?"沿用手动记录":z.soa?"指定参数":"自动生成"],["负缓存",v.negative+" 秒"],
            ["主服务器",v.server],["序列号",v.serial],["管理员邮箱",v.mailbox],["刷新 / 重试 / 过期",[v.refresh,v.retry,v.expire].join(" / ")+" 秒"],
            ["NS 记录",v.ns?.join("、")||"未配置",true]
          ]));
        });
        actions.append(dnsDiagnostic.buttonTo(d,{name:z.name,view:z.view||undefined,type:"SOA"}),button("查看域名记录",()=>jumpRecords(z)));
        if(businessEditable())actions.append(button("编辑",()=>editor(z),"primary"));
      }else if(index===1)records(body,z);
      else if(index===2)zonePage.detailBlock(body,(content,signal)=>relations(content,z,signal));
      else if(index===3)matcher(body,null,z);
      else historyBody(body,z);
    });
  }
  async function check(){
    const s=state,report=await call("check",{expected:s.revision});
    if(s!==state||page!=="zones")return;
    const d=recordModal("区域检查",false,"wide"),area=el("div",undefined,"zone-details"),bar=el("div",undefined,"zone-buttons");
    const groups=report.issues||[];
    const levels={error:"错误",high:"高风险",warn:"提醒",info:"信息"};
    function draw(level){
      for(const b of bar.children)b.setAttribute("aria-pressed",String(b.dataset.level===level));
      const filtered=groups.filter(v=>!level||v.level===level);
      if(!filtered.length){area.replaceChildren(el("p",groups.length?"该级别没有检查项":"未发现区域配置问题","help"));return;}
      pageRows(area,["级别","项目","名称","视图","检查结果"],filtered,r=>[
        el("span",levels[r.level],"badge "+(["error","high"].includes(r.level)?"bad":r.level==="warn"?"warn":"neutral")),r.kind,
        link(r.target,()=>zonePage.related({page:r.record?"records":"zones",id:r.record||r.zone})),r.view||"所有视图",r.text,
      ],"checks");
    }
    for(const [k,title] of Object.entries({"":"全部",...levels})){
      const b=button(title+" "+groups.filter(r=>!k||r.level===k).length,()=>draw(k));b.dataset.level=k;bar.append(b);
    }
    d.append(el("p","根据已保存配置离线检查，不更改记录或发出 DNS 查询。","help"),bar,area);
    draw("");
  }
  return {editor,details,check,history};
})();
