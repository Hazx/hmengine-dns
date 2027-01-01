// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

"use strict";

// 文件选择、读取、预览和提交绑定到同一次访问。业务匹配仍以服务端预览为准。
const DNSImport=(()=>{
  const defs={
    records:{
      title:"导入记录",name:"域名记录",key:"records",format:"hmengine-dns-records/2",
      example:{name:"portal.example.com",type:"A",value:"192.0.2.10",ttl:300,remark:"办公入口"},
      fields:"name 域名、type 记录类型、value 记录值、ttl 秒数。view 留空使用默认视图，disabled 为 true 表示停用。",
      rule:"按域名、视图、类型和记录值合并。CNAME 冲突可能停用原记录，同一记录集的 TTL 会联动。清单不建立常用记录关联。"
    },
    common:{
      title:"导入常用记录",name:"常用记录",key:"common_records",format:"hmengine-dns-common-records/1",
      example:{name:"办公入口",type:"A",value:"192.0.2.10",owner:"张三",project:"办公系统"},
      fields:"type 记录类型、value 记录值。name 名称、owner 负责人、project 项目和 remark 备注可选。",
      rule:"按 ID 合并。未填 ID 时新增独立条目，重复导入可能生成同值项。更新已有记录可能改变关联域名的值。"
    },
    blocks:{
      title:"导入屏蔽规则",name:"屏蔽规则",key:"blocks",format:"hmengine-dns-blocks/2",
      example:{name:"blocked.example.com",action:"block",disabled:false,remark:"示例规则"},
      fields:"name 填域名，action 填 block（屏蔽）或 allow（例外放行）。view 留空适用所有视图。CSV 首行须含域名列。",
      rule:"按视图和域名模式匹配。纯域名、Hosts 按原名匹配，dnsmasq address 条目包含根域与子域名。"
    },
    forwards:{
      title:"导入条件转发",name:"条件转发规则",key:"forwards",format:"hmengine-dns-forwards/1",
      example:{suffix:"example.com",group:"default",view:"",remark:"办公域名"},
      fields:"suffix 填域名后缀，group 填已有的上游组名称，view 留空适用所有视图。",
      rule:"按视图和域名后缀合并，匹配时更新原规则。请先配置文件引用的上游组和视图。"
    },
    zones:{
      title:"导入区域",name:"解析区域",key:"zones",format:"hmengine-dns-zones/1",
      example:{name:"office.example.com",remark:"办公区域"},
      fields:"name 填区域名称或反向网段。view 填已有视图，remark 填备注。权威区域还需核对 SOA、NS 和未命中行为。",
      rule:"按规范化区域名称和视图合并，同键覆盖区域设置。未列出的区域和域名记录保留。"
    },
    views:{
      title:"导入视图",name:"解析视图",key:"views",format:"hmengine-dns-views/1",
      example:{name:"办公区",cidrs:["192.0.2.0/24"],remark:"示例网段"},
      fields:"name 填视图名称，cidrs 为来源网段数组，每项一个 CIDR。disabled 为 true 表示停用。",
      rule:"按名称合并，同名视图覆盖设置。默认保留已有优先级，新视图追加到末尾。"
    },
    source:{
      title:"导入来源规则",name:"来源访问规则",key:"rules",format:"hmengine-dns-policies/1",limit:7,
      example:{cidr:"192.0.2.0/24",match:"source",action:"allow",remark:"示例网段"},
      fields:"cidr 填来源网段，match 使用 source，action 使用 allow（允许）或 refuse（拒绝）。",
      rule:"按规范化的来源范围合并，未列出的规则保留。文件中的来源默认动作不会通过此处修改。"
    },
    domain:{
      title:"导入域名规则",name:"域名访问规则",key:"rules",format:"hmengine-dns-policies/1",limit:7,
      example:{suffix:"blocked.example.com",match:"exact",action:"refuse",remark:"示例规则"},
      fields:"suffix 填域名，match 使用 exact 表示精确匹配，action 使用 refuse 表示拒绝。可另填 view 和 types。",
      rule:"按规范化范围合并，同时核对视图、查询类型和匹配方式。未列出的规则保留。"
    }
  };
  const sessions=new WeakMap();
  const isCurrent=ctx=>ctx.dialog.open&&ctx.surface.isConnected&&!ctx.signal.aborted&&
    ctx.group===managementKey&&ctx.owner===user&&ctx.route===page&&sessions.get(ctx.dialog)===ctx;
  const targetName=()=>managementGroups.find(g=>g.key===managementKey)?.label||current;
  function example(kind){
    const def=defs[kind];
    return {format:def.format,...(def.key==="rules"?{kind}:{}),[def.key]:[def.example]};
  }
  function size(bytes){
    return bytes<1024?bytes+" B":bytes<1048576?(bytes/1024).toFixed(1)+" KB":(bytes/1048576).toFixed(2)+" MB";
  }
  async function readText(file,limit){
    if(!file?.size)throw Error("文件为空，请选择有内容的文件。");
    if(file.size>limit*1024*1024)throw Error("文件超过 "+limit+" MB，请按视图或业务范围拆分后逐份导入。");
    let raw;
    try{raw=await file.arrayBuffer();}catch{throw Error("读取文件失败，请检查文件是否仍可访问。");}
    try{return new TextDecoder("utf-8",{fatal:true}).decode(raw);}
    catch{throw Error("文件编码无效，请另存为 UTF-8 后重新选择。");}
  }
  function parse(text){
    if(!text.trim())throw Error("文件中没有内容，请检查后重新选择。");
    try{return JSON.parse(text);}
    catch(e){
      const pos=e.message.match(/position (\d+)/i);
      const cursor=pos?Number(pos[1]):/end of JSON/i.test(e.message)?text.length:null;
      const head=cursor==null?null:text.slice(0,cursor);
      const where=head==null?"":"（第 "+head.split("\n").length+" 行，第 "+(cursor-head.lastIndexOf("\n"))+" 列）";
      throw Error("JSON 语法有误"+where+"，请检查引号、逗号和括号。");
    }
  }
  function explain(e){
    const msg=String(e?.message||"");
    if(e instanceof SyntaxError||/Unexpected token|Unexpected end of JSON|not valid JSON/i.test(msg))return "JSON 格式错误，请参考模板检查文件。";
    if(e.status===403)return "没有权限导入，请核对账号和管理对象。";
    if(e.status===413)return "请求过大，请减少条目数量后分批导入。";
    if(e.status===409&&!/[\u4e00-\u9fff]/.test(msg))return "配置版本已变化或存在冲突，请核对当前配置，重新预览。";
    if(e.status>=500||/failed to fetch/i.test(msg))return "暂时无法完成请求，请核对服务状态。提交后如未收到结果，请先查看操作进度。";
    const field=msg.match(/unknown field "([^"]{1,64})"/i);
    if(field)return "无法识别字段「"+field[1]+"」，请对照本栏目的模板检查拼写。";
    if(/json:|cannot unmarshal/i.test(msg))return "文件中的字段类型不正确，请对照模板检查数字、文本、数组及布尔值。";
    return /[\u4e00-\u9fff]/.test(msg)?msg:"无法处理文件，请检查格式和内容后重试。";
  }
  // 文件结构错误可以一次列出多项，跨条目的语义冲突仍由后端判定。
  function check(kind,data){
    const def=defs[kind],rows=data?.[def.key];
    const legacy=kind==="records"&&data?.format==="hmengine-dns-records/1";
    if(!data||!Array.isArray(rows)||(!legacy&&data.format!==def.format)||(def.key==="rules"&&data.kind!==kind)){
      throw Error("请选择「"+def.name+"」清单，文件类型与当前栏目不符。全局备份请从【备份与恢复】上传。");
    }
    if(!rows.length)throw Error("清单没有条目，请先填写模板或选择其他文件。");
    if(rows.length>100000)throw Error("单次最多导入 10 万条，请拆分文件。");
    const issues=[];
    rows.forEach((row,i)=>{
      const add=detail=>issues.push({row:i+1,detail});
      if(!row||Array.isArray(row)||typeof row!=="object")return add("应为一条 JSON 对象。");
      for(const field of ["disabled","force_resolve"]){
        if(field in row&&typeof row[field]!=="boolean")add(field+" 应为 true 或 false。");
      }
      if(kind==="records"&&"ttl" in row&&(!Number.isInteger(row.ttl)||row.ttl<0))add("ttl 应为非负整数。");
      if(kind==="views"&&"cidrs" in row&&!Array.isArray(row.cidrs))add("cidrs 应为网段数组。");
      if(kind==="zones"||kind==="views"){
        if(typeof row.name!=="string"||!row.name.trim())add("name 缺失，请填写"+(kind==="zones"?"区域名称或反向网段。":"视图名称。"));
      }
      if(["records","common"].includes(kind)){
        for(const key of kind==="records"?["name","type","value"]:["type","value"]){
          if(typeof row[key]!=="string"||(!row[key].trim()&&key!=="value"))add(key+" 缺失或不是有效文本。");
        }
      }
    });
    if(issues.length)throw Object.assign(Error("请修正以下字段后重新导入。"),{issues});
    return rows;
  }
  function problems(box,kind,issues){
    box.classList.remove("no-change");
    const errors=issues.map(item=>{
      const detail=item.detail,match=detail.match(/第\s*(\d+)\s*(?:条|项|行)/);
      const type=/重复|冲突|TTL 不一致/.test(detail)?"冲突":
        /编码|UTF-8/.test(detail)?"文件编码":/缺失|字段/.test(detail)?"字段缺失或未知":
        /应为|记录值|类型/.test(detail)?"字段类型或值":"文件或校验";
      return {type,...item,...(!item.row&&match?{row:Number(match[1])}:{})};
    });
    const list=el("ul"),type=el("select"),count=el("span");
    type.setAttribute("aria-label","按错误类型筛选");
    type.add(new Option("全部错误",""));
    for(const label of new Set(errors.map(e=>e.type)))type.add(new Option(label,label));
    const tools=el("div",undefined,"transfer-filters");
    let filtered=errors,index=0;
    const download=DNSForms.action("下载错误清单",()=>DNSForms.download(kind+"-errors",{errors:filtered},
      type.value?"filtered":"all",filtered.length),"plain ui-link");
    const previous=button("上一页",()=>{index--;render();});
    const next=button("下一页",()=>{index++;render();});
    function render(){
      const from=index*6,total=filtered.length;
      const rows=filtered.slice(from,from+6);
      list.replaceChildren(...rows.map(e=>el("li",(e.row&&!/^第\s*\d+/.test(e.detail)?"第 "+e.row+" 条 · ":"")+e.detail)));
      count.textContent=total>6?(from+1)+"–"+(from+rows.length)+" / "+total+" 项":"共 "+total+" 项";
      previous.hidden=next.hidden=total<=6;
      previous.disabled=index===0;next.disabled=from+rows.length>=total;
      download.disabled=!total;
      download.title="下载当前错误范围的全部 "+total+" 项";
    }
    type.onchange=()=>{
      filtered=type.value?errors.filter(x=>x.type===type.value):errors;
      index=0;render();
    };
    tools.append(type,count,previous,next);
    tools.hidden=errors.length<2;
    box.replaceChildren(el("strong","校验未通过 · "+errors.length+" 项"),download,tools,list);
    render();
    box.hidden=false;
    box.scrollIntoView({block:"nearest"});
  }
  function drop(area,input,select){
    area.addEventListener("dragover",e=>{
      e.preventDefault();
      if(!input.disabled)area.classList.add("drag-over");
    });
    area.addEventListener("dragleave",e=>{if(!area.contains(e.relatedTarget))area.classList.remove("drag-over");});
    area.addEventListener("drop",e=>{
      e.preventDefault();area.classList.remove("drag-over");
      if(input.disabled)return;
      const files=e.dataTransfer?.files;
      if(files?.length!==1)return notice("请一次拖入一个文件。");
      select(files[0]);
    });
    input.onchange=()=>{
      const file=input.files[0];
      input.value="";
      if(file)select(file);
    };
  }

  function dismissDownload(){
    if(messagePopup.classList.contains("success")&&messageText.textContent.startsWith("已发起下载 · "))closeMessage();
  }
  function open(kind,{title,setup,preview}){
    requireBusinessWrite();
    const def=defs[kind],limit=def.limit||8;
    dismissDownload();
    const dialog=recordModal(title||def.title);
    const ctx={kind,dialog,signal:pageController.signal,route:page,owner:user,group:managementKey,
      target:targetName(),surface:dialog.firstElementChild,revision:state.revision,seq:0};
    sessions.set(dialog,ctx);
    const form=el("form",undefined,"drawer-form transfer-form");
    const area=el("div",undefined,"transfer-body");
    const lead=el("div",undefined,"transfer-head");
    const template=DNSForms.action("下载模板",()=>DNSForms.download(kind+"-template",example(kind)));
    lead.append(el("strong","管理对象 · "+ctx.target),template);
    const zone=el("div",undefined,"transfer-drop"),file=el("input");
    file.type="file";file.hidden=true;
    file.accept=kind==="blocks"?".json,.csv,.txt,.hosts,.conf,text/plain":".json,application/json";
    file.setAttribute("aria-label","选择"+def.name+"文件");
    const desc=el("div"),filename=el("strong"),hint=el("span",undefined,"help");
    const pick=button("选择文件",()=>file.click()),remove=button("移除",clearFile,"plain ui-link");
    const limits=(kind==="blocks"?"JSON、CSV、纯文本、Hosts、dnsmasq":"JSON")+" · UTF-8 · 不超过 "+limit+" MB";
    let source=null,raw="",reading=false,working=false,staged=null,edited=false;
    const instructions=el("details",undefined,"transfer-example");
    instructions.append(el("summary","字段说明与填写示例"),el("p",def.fields),el("pre",JSON.stringify(example(kind),null,2)));
    const message=el("div",undefined,"transfer-problems");
    message.hidden=true;message.setAttribute("role","alert");
    const pending=el("div",undefined,"transfer-pending");pending.hidden=true;
    const options=el("div",undefined,"form-grid transfer-options");
    const paste=setup?.(options,dialog);
    const submit=el("button","校验并预览","primary");submit.type="submit";
    const footer=el("div",undefined,"dialog-actions");
    footer.append(button("取消",()=>dialog.close()),submit);
    desc.append(filename,hint);zone.append(file,desc,pick,remove);
    area.append(lead,zone,pending,message,el("p",def.rule,"transfer-rule"),instructions,options);
    form.append(area,footer);dialog.append(form);
    const text=()=>paste?paste.value:raw;
    const valid=seq=>isCurrent(ctx)&&ctx.seq===seq;
    function sync(){
      const busy=reading||working;
      filename.textContent=reading?"正在读取文件":source?source.name+(edited?"（内容已编辑）":""):"拖入文件或点击选择";
      filename.title=source?.name||"";
      hint.textContent=(source?size(source.size)+" · ":"")+limits;
      pick.textContent=source?"重新选择":"选择文件";
      remove.hidden=!source;
      file.disabled=pick.disabled=remove.disabled=busy||!!staged;
      options.inert=busy||!!staged;
      submit.disabled=busy||!!staged||!text().trim();
      submit.textContent=working?"正在校验":"校验并预览";
      zone.classList.toggle("has-file",!!source);
      zone.setAttribute("aria-busy",String(busy));
      ui.drawerBusy(dialog,busy);
    }
    function commitFile(next){
      source=next.file;raw=next.raw;edited=false;staged=null;
      if(paste)paste.value=raw;
      pending.hidden=true;pending.replaceChildren();message.hidden=true;
      sync();
    }
    function clearFile(){
      if(working||reading)return;
      ctx.seq++;
      if(paste&&edited){
        source=null;raw="";edited=false;message.hidden=true;sync();
      }else commitFile({file:null,raw:""});
      pick.focus({preventScroll:true});
    }
    async function read(file){
      if(working||reading||staged||!isCurrent(ctx))return;
      dismissDownload();
      const ticket=++ctx.seq;
      reading=true;message.hidden=true;sync();
      try{
        const data=await readText(file,limit);
        if(!valid(ticket))return;
        if(!data.trim())throw Error("文件中没有内容，请重新选择。");
        const next={file,raw:data};
        if(paste&&paste.value.trim()){
          staged=next;pending.hidden=false;
          pending.replaceChildren(el("span","名单已有内容，是否用「"+file.name+"」替换？"),
            button("保留原内容",()=>{staged=null;pending.hidden=true;pending.replaceChildren();sync();}),
            button("替换名单",()=>commitFile(next),"primary"));
        }else commitFile(next);
      }catch(e){
        if(valid(ticket)){
          if(!paste)commitFile({file:null,raw:""});
          problems(message,kind,[{detail:explain(e)+(text().trim()?" 已保留原内容。":"")}]);
        }
      }finally{if(valid(ticket)){reading=false;sync();}}
    }
    drop(zone,file,read);
    options.addEventListener("input",e=>{
      if(e.target===paste)edited=true;
      ctx.seq++;message.hidden=true;sync();
    });
    form.onsubmit=async e=>{
      e.preventDefault();
      if(submit.disabled||!isCurrent(ctx)||working||reading||staged)return;
      const ticket=++ctx.seq;
      working=true;message.hidden=true;sync();
      try{
        requireBusinessWrite();
        if(state.revision!==ctx.revision)throw Error("配置版本已变化，请关闭窗口、刷新并重新选择文件。");
        const content=text();
        const data=paste?content:parse(content);
        const rows=paste?null:check(kind,data);
        ctx.count=rows?.length;
        ctx.name=source?source.name+(edited?"（内容已编辑）":""):"粘贴名单";
        ctx.size=size(paste?new Blob([content]).size:source.size);
        await preview(data,ctx,new FormData(form));
      }catch(err){
        if(valid(ticket)&&err.name!=="AbortError"){
          const issues=err.issues||[{detail:explain(err)}];
          problems(message,kind,issues);
        }
      }finally{
        if(valid(ticket)){working=false;sync();}
      }
    };
    dialog.addEventListener("close",()=>{
      if(sessions.get(dialog)===ctx)sessions.delete(dialog);
      ctx.seq++;staged=null;raw="";source=null;
    },{once:true});
    ui.drawerDraft(dialog,()=>[source?.name||"",!!staged,ui.drawerValues(options)]);
    sync();
    return dialog;
  }
  function noChange(parent){
    const ctx=sessions.get(parent);
    if(!ctx||!isCurrent(ctx))return false;
    const message=$(".transfer-problems",parent);
    message.replaceChildren(el("strong","校验通过 · 没有需要提交的变更"),
      el("span",ctx.name+" · "+ctx.count+" 条，与当前配置一致。"));
    message.classList.add("no-change");message.hidden=false;
    message.scrollIntoView({block:"nearest"});
    return true;
  }
  // 预览始终标明文件和目标。计数来自业务预览，关联变更不混入原文件条数。
  function summary(dialog,parent,stats){
    const ctx=sessions.get(parent);
    if(!ctx||!isCurrent(ctx))return;
    dismissDownload();
    const seq=ctx.seq;
    const banner=el("div",undefined,"transfer-summary");
    const who=el("strong",ctx.name+" · "+ctx.size+" · "+ctx.target);
    who.title=who.textContent;
    const counts=el("div");
    for(const [label,value] of Object.entries(stats)){
      if(Number.isFinite(value))counts.append(el("span",label+" "+value));
    }
    banner.append(who,counts);
    $(".dialog-heading",dialog).after(banner);
    banner.valid=()=>isCurrent(ctx)&&ctx.seq===seq&&businessEditable()&&ctx.revision===state.revision;
  }
  function changes(dialog,parent,rows){
    const ctx=sessions.get(parent);
    if(!ctx)return;
    const added=rows.filter(v=>!v.before&&v.after).length;
    const changed=rows.filter(v=>v.before&&v.after).length;
    const removed=rows.filter(v=>v.before&&!v.after).length;
    summary(dialog,parent,{"清单":ctx.count,"新增":added,"覆盖":changed,"移除":removed||undefined,
      "无变化":Math.max(0,ctx.count-added-changed)});
  }
  function warnings(host,items){
    if(!items?.length)return;
    const area=el("div",undefined,"domain-warnings");
    area.setAttribute("role","alert");
    const groups=new Map();
    for(const note of new Set(items)){
      const key=note.replace(/ 在.+?视图命中屏蔽规则 /," 在多个视图命中屏蔽规则 ");
      if(!groups.has(key))groups.set(key,[]);
      groups.get(key).push(note);
    }
    for(const [key,notes]of groups){
      if(notes.length===1){area.append(el("p",notes[0]));continue;}
      const detail=el("details");
      detail.append(el("summary",key+"（"+notes.length+" 个范围，展开查看）"));
      detail.addEventListener("toggle",()=>{
        if(detail.open&&detail.childElementCount===1)for(const note of notes)detail.append(el("p",note));
      });
      area.append(detail);
    }
    area.classList.add("transfer-warnings");host.append(area);
  }
  function canSubmit(control){
    const info=control.closest("dialog")?.querySelector(".transfer-summary");
    if(!info||info.valid())return true;
    notice("文件或管理对象已改变，请返回重新预览。");
    return false;
  }
  return {open,readText,parse,drop,explain,problems,summary,changes,noChange,canSubmit,warnings};
})();
