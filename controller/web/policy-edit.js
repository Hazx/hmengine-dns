// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

"use strict";

const policyEdit=(()=>{
  const {actions,modes,types,query,save,call,label,link,now}=policyPage;
  const lines=s=>s.split(/\r?\n/).map(x=>x.trim()).filter(Boolean);
  const viewOptions=()=>[["","所有视图"],...state.views.map(v=>[v.name,v.name+(v.disabled?"（停用）":"")])];
  function expiration(grid,prev){
    const duration=recordSelect("有效期","duration",[[0,"永久"],[1,"1 小时"],[6,"6 小时"],[12,"12 小时"],[24,"1 天"],[168,"7 天"],[720,"30 天"],["custom","自定义"]],prev?"custom":"0");
    const time=field("到期时间（北京时间）","expires",expiryInput(prev),"datetime-local");
    const input=$("input",time),select=$("select",duration);
    function update(){time.hidden=select.value!=="custom";input.required=!time.hidden;}
    select.onchange=update;update();grid.append(duration,time);
    return ()=>{
      if(select.value==="custom"){
        if(!input.value)throw Error("请选择到期时间");
        return expirySeconds(input.value,prev);
      }
      return Number(select.value)?now()+Number(select.value)*3600:0;
    };
  }
  function sourceDefault(){
    const d=recordModal("来源默认动作"),select=recordSelect("未匹配来源","default",[["allow","允许"],["refuse","拒绝"]],state.source_default);
    const actions=el("div",undefined,"dialog-actions");
    d.append(select,el("p","拒绝后，只有匹配允许规则的来源可以查询 DNS。管理 API 的允许网段不受影响。","zone-warning"),actions);
    actions.append(button("取消",()=>d.close()),button("预览变更",()=>save({action:"source_default",kind:"source",default:$("select",select).value}),"primary"));
    ui.drawerDraft(d);
  }
  function defaults(){
    const d=recordModal("域名默认策略"),rows=state.rules.filter(r=>r.match==="default"),can=businessEditable();
    const info=el("p","来源检查、域名屏蔽和具体域名规则优先。无专属默认动作的视图沿用全局设置，全局未配置时允许正常解析。","help");
    d.append(info,el("p","选择拒绝或域名不存在后，未明确放行的内部记录和外部名称均会受限。","zone-warning"));
    if(!rows.some(r=>!r.view))d.append(el("p","全局 · 允许（内置）","help"));
    if(rows.length)d.append(table(["范围","动作","操作"],rows.map(r=>{
      const bar=el("div",undefined,"zone-buttons");bar.append(link("详情",()=>policyTools.details(r)));
      if(can)bar.append(button("编辑",()=>editor("domain",r)),button("删除",()=>save({action:"delete",kind:"domain",ids:[r.id]}),"danger"));
      return [r.view||"所有视图",policyPage.badgeFor(r),bar];
    })));
    if(can){
      const bar=el("div",undefined,"dialog-actions");
      bar.append(button("添加默认策略",()=>editor("domain",null,false,false,true),"primary"));d.append(bar);
    }
  }
  function editor(kind,row,copy=false,batch=false,defaultRule=false){
    requireBusinessWrite();
    const v=row||{},src=kind==="source",existing=row&&!copy,isDefault=defaultRule||v.match==="default";
    const dialog=$("#editor"),form=$("#edit-form"),submit=$("button[type=submit]",form);
    const grid=el("div",undefined,"form-grid ap-edit"),notes=el("div",undefined,"full vp-notes");
    const name=field(batch?(src?"来源 IP 或 CIDR，每行一个":"匹配域名，每行一个"):src?"来源 IP 或 CIDR":"匹配域名","scope",v.cidr||v.suffix||"",batch?"textarea":"text",batch||src);
    const input=$("textarea,input",name);input.required=true;
    input.placeholder=src?"192.0.2.0/24": "example.com";
    ui.group(grid,src?"来源与动作":"匹配范围");
    if(!isDefault)grid.append(name);
    const mode=recordSelect("匹配方式","match",Object.entries(modes).filter(([m])=>m!=="default"),v.match||(v.legacy_order?"suffix":"exact"));
    const view=recordSelect("解析视图","view",viewOptions(),v.view||"");
    if(src){
      const hint=el("small",undefined,"full help ap-source-hint");
      viewPage.addressHint(input,hint,batch?"每行填写一个 IP 或 CIDR 网段，下方仅提示首个非空行的范围。":"支持 IPv4 和 IPv6，可通过批量新增每行填写一个 IP 或 CIDR 网段。");
      grid.append(hint);
    }else{
      if(!isDefault){
        grid.append(mode,el("small","*.example.com 仅匹配子域名，**.example.com 同时匹配自身与子域名。粘贴通配符时以表达式为准。","full help"));
        input.oninput=()=>{if(!batch&&input.value.startsWith("*"))$("select",mode).value=input.value.startsWith("**.")?"suffix":"sub";};
      }
      grid.append(view);
    }
    if(!src)ui.group(grid,"解析动作");
    const options=Object.entries(actions).filter(([k])=>!src&&!isDefault||k==="allow"||k==="refuse"||isDefault&&k==="nxdomain");
    const action=recordSelect("匹配动作","action",options,v.action||(src?"allow":"refuse")),select=$("select",action);
    const descriptions={allow:src?"允许来源继续匹配视图及域名规则。":"继续正常解析，域名屏蔽仍然优先。",refuse:"返回 REFUSED，客户端可能改用其他 DNS。",nxdomain:"返回 NXDOMAIN，表示整个名称不存在，仅适用于全部类型。",nodata:"返回 NOERROR 空答案，仅影响匹配的查询类型。",address:"用指定地址应答。其他类型按下方选项处理。",forward:"仅在需要转发时使用指定组，保留本地记录、权威区域和强制解析。"};
    const help=fieldHelp(grid,select,"policy-action-help","动作说明",descriptions[select.value]);
    const caption=el("span",undefined,"ap-caption");caption.append(action.firstChild,help);action.insertBefore(caption,select);grid.append(action);
    const choices=el("div",undefined,"vp-choices full ap-types"),checks=[];
    choices.append(el("span","查询类型（不选为全部）"));
    for(const t of types){const l=el("label",undefined,"vp-flag"),x=el("input",undefined,"record-selection");x.type="checkbox";x.value=t;x.checked=!!v.types?.includes(t);checks.push(x);l.append(x,t);choices.append(l);}
    const addr=field("IPv4 / IPv6 地址，每行一个","addresses",(v.addresses||(v.action==="address"?[v.value]:[])).join("\n"),"textarea",true);
    const other=recordSelect("无对应地址的类型","other",[["nodata","返回空答案"],["allow","正常解析"],["refuse","拒绝"]],v.other||"nodata");
    const ttlDefaults={address:60,nodata:30,nxdomain:30};
    let currentAction=select.value;
    const drafts=new Map();
    const ttl=field("TTL / 秒","ttl",v.ttl??ttlDefaults[currentAction]??"","number");
    const num=$("input",ttl);num.min=0;num.max=86400;
    const group=recordSelect("上游组","group",state.groups.filter(g=>!g.disabled||g.name===v.value).map(g=>[g.name,g.name+(g.disabled?"（停用）":"")]),v.action==="forward"?v.value:"default");
    grid.append(choices,addr,other,ttl,group);
    function dynamic(){
      const a=select.value;
      $(".record-force-hint",action).textContent=descriptions[a];
      choices.hidden=src||isDefault||a==="nxdomain";
      addr.hidden=other.hidden=a!=="address";group.hidden=a!=="forward";
      ttl.hidden=!Object.hasOwn(ttlDefaults,a);
      num.disabled=ttl.hidden;num.required=!ttl.hidden;
    }
    select.onchange=()=>{
      // 每个动作独立保留原始输入，包括 0 和等待填写的空值。
      if(!ttl.hidden)drafts.set(currentAction,num.value);
      currentAction=select.value;
      num.value=drafts.get(currentAction)??ttlDefaults[currentAction]??"";
      dynamic();
    };
    dynamic();
    const enabled=recordSelect("状态","status",[["on","启用"],["off","停用"]],v.disabled?"off":"on");
    if(!isDefault)grid.append(enabled);
    const expiry=isDefault?()=>0:expiration(grid,v.expires_at);
    ui.group(grid,"归属与备注");appendRecordMetadata(grid,v);grid.append(notes);
    function read(){
      const val=name=>grid.querySelector('[name="'+name+'"]').value.trim(),a=select.value;
      const items=isDefault?["."]:batch?lines(input.value):[input.value.trim()];
      if(!items.length||!items[0]){
        const msg=src?"请填写来源":"请填写匹配域名";
        ui.invalid(input,msg);throw Error(msg);
      }
      if(a==="address"&&!lines(val("addresses")).length){
        const msg="请填写至少一个 IPv4 或 IPv6 地址";
        ui.invalid($("textarea",addr),msg);throw Error(msg);
      }
      const expires_at=expiry();
      if(!ttl.hidden&&!num.checkValidity())throw Error("TTL 必须是 0 至 86400 之间的整数");
      const rules=items.map(s=>({id:existing?v.id:"",action:a,owner:val("owner"),project:val("project"),remark:val("remark"),disabled:!isDefault&&val("status")==="off",expires_at,
        ...(src?{cidr:s}:{suffix:s,match:isDefault?"default":val("match"),view:val("view"),types:choices.hidden?[]:checks.filter(x=>x.checked).map(x=>x.value)}),
        ...(!ttl.hidden?{ttl:Number(num.value)}:{}),...(a==="address"?{addresses:lines(val("addresses")),other:val("other")} :a==="forward"?{value:val("group")}:{})}));
      return {action:"save",kind,rules};
    }
    $("#edit-fields").replaceChildren(grid);
    $("#edit-title").textContent=(batch?"批量新增":copy?"复制为新":existing?"编辑":"添加")+(src?"来源规则":isDefault?"域名默认策略":"域名策略");
    const check=button("检查草稿",()=>policyTools.check(read()));
    const test=button("推演草稿",()=>policyTools.match(null,read()),"vp-space");
    $(".dialog-actions",form).prepend(check,test);
    dialog.addEventListener("close",()=>{check.remove();test.remove();},{once:true});
    form.onsubmit=async e=>{
      e.preventDefault();
      try{const draft=read();grid.inert=submit.disabled=test.disabled=check.disabled=true;await save(draft,batch);}
      catch(err){notice(err.message);}
      finally{grid.inert=test.disabled=check.disabled=false;submit.disabled=!businessEditable();}
    };
    openEditor(true,existing?v.id:"","预览变更");if(!isDefault)input.focus();if(copy)input.select();
  }
  function validity(kind,ids,outside=0){
    requireBusinessWrite();
    const d=recordModal("调整有效期 · "+ids.length+" 条规则");
    const grid=el("div",undefined,"form-grid ap-edit"),actions=el("div",undefined,"dialog-actions");
    const selected=new Set(ids),rules=policyPage.all().filter(v=>selected.has(v.id));
    const permanent=rules.filter(r=>!r.expires_at).length;
    d.append(el("p","已选 "+ids.length+" 条，其中永久 "+permanent+" 条，临时 "+(rules.length-permanent)+" 条。","help"),grid,actions);
    const read=batchExpiryFields(grid,now,"policy");
    actions.append(button("取消",()=>d.close()),button("预览变更",()=>{
      const options=read();
      if(options.extend_seconds&&permanent===ids.length)return notice("已选规则均为永久规则，无需延长。");
      return save({action:"expire",kind,ids,...options},true,"预览有效期变更",outside);
    },"primary"));
    ui.drawerDraft(d);
  }
  function batch(kind,ids,outside){
    const d=recordModal("批量操作 "+ids.length+" 条策略",false,"center"),bar=el("div",undefined,"zone-buttons"),grid=el("div",undefined,"form-grid ap-edit");
    for(const [key,name] of [["enable","启用"],["disable","停用"],["modify","修改管理信息"],["delete","删除"]])
      bar.append(button(name,()=>{
        grid.replaceChildren();
        const cmd={kind,ids,action:key};
        if(key!=="modify")return save(cmd,true,"",outside);
        const select=recordSelect("字段","key",[["owner","负责人"],["project","项目"],["remark","备注"]]);
        const text=field("内容（留空清除）","content");
        grid.append(select,text,button("预览变更",()=>save({...cmd,[$("select",select).value]:$("input",text).value},true,"",outside),"primary"));
      },key==="delete"?"danger":""));
    d.append(bar,grid);
  }
  function importFile(kind){
    const d=recordModal("导入"+(kind==="source"?"来源":"域名")+"规则"),input=el("input");input.type="file";input.accept=".json";
    const hint=el("p","按规范化范围合并，域名规则同时核对视图、匹配方式和类型。未包含的规则保留。来源默认动作单独设置。","help");
    const actions=el("div",undefined,"dialog-actions");
    d.append(hint,input,actions);
    actions.append(button("取消",()=>d.close()),button("校验并预览",async()=>{
      const file=input.files[0];if(!file||file.size>7*1024*1024)throw Error("请选择不超过 7 MB 的 JSON 规则文件");
      const data=JSON.parse(await file.text());if(!input.isConnected||!d.open)return;
      if(data.kind!==kind||data.format!=="hmengine-dns-policies/1"||!Array.isArray(data.rules))throw Error("规则文件格式或类别不符");
      await save({action:"import",kind,rules:data.rules},true,"确认合并导入");
    },"primary"));
    ui.drawerDraft(d);
  }
  return {editor,defaults,batch,validity,importFile,sourceDefault,viewOptions};
})();
