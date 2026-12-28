// Copyright (c) 2026 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

"use strict";

const viewPage=(()=>{
  const {link,pageRows}=zonePage;
  const columns=[
    ["priority","优先级",true],["name","视图名称",true],["cidrs","来源网段",true],
    ["records","关联记录"],["zones","关联区域"],["owner","负责人",false,false],
    ["project","项目",false,false],["remark","备注"],["created_by","操作员",false,false],
    ["disabled","状态",true],["created_at","创建时间",false,false],["updated_at","修改时间",false,false],
  ].map(([key,label,required=false,initial=true])=>({key,label,required,initial}));
  let list,scope,account,pending,policyFocus;
  const nameOf=name=>name||"默认视图";
  const defaultRow=()=>({...state.default,id:"@default",name:"",cidrs:[]});
  const call=(op,body,signal=pageController.signal)=>nodeAPI("/api/views/"+op,{method:"POST",body:JSON.stringify(body),signal});
  const query=(mode,fields={},signal)=>call("query",{mode,expected:state.revision,...fields},signal);
  const lines=s=>s.split(/\r?\n/).map(l=>l.trim()).filter(Boolean);
  const status=v=>el("span",v.disabled?"已停用":"启用","badge "+(v.disabled?"neutral":"good"));
  const parts=(v,full=true)=>!v?"—":["第 "+v.priority+" 位",v.name,(v.cidrs||[]).join("、"),v.disabled?"已停用":"启用",
    ...(full?[v.owner,v.project,v.remark]:[])].filter(Boolean).join(" · ");
  function backup(host,changes){
    const rows=changes.filter(c=>c.kind==="view");
    if(!rows.length)return;
    const item=el("details",undefined,"zone-preview"),area=el("div");
    item.append(el("summary","解析视图及优先级变更 · "+rows.length+" 项"),
      el("p","来源网段按顺序首次命中，顺序改变也可能改变解析结果。","zone-warning"),area);
    pageRows(area,["恢复前","恢复后"],rows,c=>[parts(c.before),parts(c.after)],"viewrestore");
    host.append(item);
  }
  function review(p,hold,title,signal){
    const dialog=recordModal(title||"确认视图变更",true);
    const box=el("div",undefined,"zone-preview view-summary");
    const changes=p.changes.filter(c=>c.kind==="view"),other=[];
    const pairs=new Map();
    for(const entry of p.changes){
      if(entry.kind==="view")continue;
      const id=(entry.before||entry.after)?.id;
      if(!id){other.push(entry);continue;}
      const key=entry.kind+"/"+id;
      if(!pairs.has(key)){const row={kind:entry.kind};pairs.set(key,row);other.push(row);}
      const row=pairs.get(key);
      if(entry.before)row.before=entry.before;
      if(entry.after)row.after=entry.after;
    }
    box.append(el("p","视图变更 "+changes.length+" 项 · 关联变更 "+other.length+" 项 · "+(p.dns_changed?"更新解析版本":"不影响解析版本"),"help"));
    if (p.warnings?.length){
      const warn=el("div",undefined,"zone-warning");for(const s of p.warnings)warn.append(el("div",s));box.append(warn);
    }
    if(changes.length){
      const body=el("div");
      pageRows(body,["操作","变更前","变更后"],changes,c=>[!c.before?"新增":!c.after?"删除":"调整",parts(c.before),parts(c.after)],"view-diff");
      box.append(body);
    }
    if(other.length){
      const details=el("details"),area=el("div");
      const types={zone:"区域",forward:"条件转发",record:"域名记录",block:"屏蔽规则",policy:"访问策略",recycle_bin:"记录回收站",block_recycle_bin:"屏蔽回收站"};
      function describe(v,k){
        if(!v)return "—";
        return [v.name||v.suffix||v.id,v.type,v.value||v.group||v.action,v.view||(k==="record"?"默认":"所有视图")].filter(Boolean).join(" · ");
      }
      details.append(el("summary","查看 "+other.length+" 项关联变更"),area);
      pageRows(area,["类型","变更前","变更后"],other,c=>[types[c.kind]||c.kind,describe(c.before,c.kind),describe(c.after,c.kind)],"view-links");
      box.append(details);
    }
    const ranges=p.ranges||[];
    if (ranges.length) {
      const group=el("div");
      box.append(el("h3","匹配范围变化 · "+ranges.length+" 段"),group);
      pageRows(group,["起始地址","结束地址","调整前","调整后"],ranges,r=>[r.start,r.end,nameOf(r.before),nameOf(r.after)],"ranges");
    }
    const tabs=el("div",undefined,"zone-buttons"),body=el("div");
    const groups=new Map();
    for(const row of p.impact||[]){
      if(!groups.has(row.kind))groups.set(row.kind,[]);
      groups.get(row.kind).push(row);
    }
    if(groups.size)box.append(el("h3","涉及的配置"),tabs,body);
    for(const [kind,items] of groups){
      const ctrl=button(kind+" "+items.length,()=>{
        const show=ctrl.getAttribute("aria-expanded")!=="true";
        for(const c of tabs.children)c.setAttribute("aria-expanded","false");
        ctrl.setAttribute("aria-expanded",String(show));body.replaceChildren();
        if(show)pageRows(body,["视图","名称","内容"],items,v=>[v.view||(["域名记录","本地记录差异"].includes(v.kind)?"默认":"所有视图"),v.name,v.detail],"view-impact");
      });
      tabs.append(ctrl);
    }
    const guard=new AbortController();
    return new Promise(resolve=>{
      const bar=el("div",undefined,"dialog-actions");
      const accept=()=>dialog.close("ok");
      const apply=hold||p.high_risk?recordHoldButton("长按 3 秒确认",accept,guard.signal):button("确认保存",accept);
      apply.classList.add("primary");
      bar.append(button("取消",()=>dialog.close()),apply);
      dialog.returnValue="";
      dialog.append(box,bar);
      signal.addEventListener("abort",()=>dialog.close(),{signal:guard.signal,once:true});
      dialog.addEventListener("close",()=>{guard.abort();resolve(dialog.returnValue==="ok");},{once:true});
    });
  }
  async function save(change,hold=false,title){
    requireBusinessWrite();
    const signal=pageController.signal,login=user,group=managementKey,original=state;
    const parent=$("dialog[open]"),origin=parent?.querySelector("#edit-fields>*")||parent?.firstElementChild;
    if(pending&&!pending.aborted)throw Error("请等待当前视图操作完成");
    const valid=()=>!signal.aborted&&user===login&&group===managementKey&&state===original&&page==="views";
    const cmd={...structuredClone(change),id:newID(),expected:state.revision};
    pending=signal;
    try{
      const p=await call("preview",cmd,signal);
      if(!valid()||(parent?!parent.open||!origin?.isConnected:$("dialog[open]")))return;
      if(!p.changes?.length)return notice("视图配置没有变化");
      if(!await review(p,hold,title,signal)||!valid())return;
      requireBusinessWrite();
      const result=await submitRecordCommand({...cmd,token:p.token},p,signal,call,query);
      if(!valid())return;
      parent?.close();notice("视图配置已保存 · 业务版本 "+result.revision,true);
      await refresh();
    }catch(err){
      if(!signal.aborted)notice(err.status===409?"配置或影响范围已变化，草稿已保留，请核对最新配置。":err.message);
    }finally{if(pending===signal)pending=null;}
  }
  function editor(row,copy=false){
    requireBusinessWrite();
    const v=row||{},dialog=$("#editor"),form=$("#edit-form"),submit=$("button[type=submit]",form);
    const grid=el("div",undefined,"form-grid vp-editor");
    const existing=row&&!copy;
    const name=field("视图名称","name",copy?v.name+"-副本":v.name||"");
    const input=$("input",name);input.required=true;
    const enabled=recordSelect("状态","status",[["on","启用"],["off","停用"]],v.disabled?"off":"on");
    const options=state.views.filter(x=>!existing||x.id!==v.id).map((x,j)=>[j+1,"第 "+(j+1)+" 位 · 在「"+x.name+"」之前"]);
    options.push([options.length+1,"排在最后"]);
    const priority=recordSelect("匹配优先级","priority",options,String(existing?v.priority:options.length));
    priority.classList.add("full");
    const rows=el("div",undefined,"vp-prefixes full"),controls=el("div",undefined,"vp-tools full");
    const notes=el("div",undefined,"full vp-notes");
    function add(value="",focus=false){
      notes.replaceChildren();
      const item=el("div",undefined,"vp-prefix");
      const ip=el("input");ip.name="cidr";ip.placeholder="IPv4 / IPv6 地址或网段";ip.value=value;
      ip.setAttribute("aria-label","来源网段");
      const type=el("span",undefined,"badge"),detail=el("small");
      const update=()=>{
        type.textContent=ip.value.trim()?(ip.value.includes(":")?"IPv6":"IPv4"):"IP";
        detail.textContent="";
        const text=ip.value.trim();
        if(text&&!text.includes("/"))detail.textContent="单个地址将保存为 "+text+(text.includes(":")?"/128":"/32");
        if(text.includes("/"))detail.textContent=addressRange(text);
      };
      ip.oninput=update;
      ip.onpaste=e=>{
        const values=lines(e.clipboardData.getData("text/plain"));if(values.length<2)return;
        e.preventDefault();ip.value=values.shift();update();values.forEach(x=>add(x));
      };
      item.append(ip,type,button("移除",()=>{item.remove();notes.replaceChildren();},"danger"),detail);rows.append(item);update();if(focus)ip.focus();
    }
    const paste=()=> {
      const d=recordModal("批量粘贴网段"),field=el("textarea");
      field.rows=7;field.placeholder="每行一个 IP 或 CIDR";
      const actions=el("div",undefined,"dialog-actions");
      actions.append(button("取消",()=>d.close()),button("添加到列表",()=>{
        const values=lines(field.value);if(!values.length)throw Error("请填写来源网段");
        for(const ip of rows.querySelectorAll("input"))if(!ip.value.trim())ip.parentElement.remove();
        values.forEach(x=>add(x));d.close();
      },"primary"));d.append(field,actions);
    };
    for(const raw of v.cidrs?.length?v.cidrs:[""])add(raw);
    function read(){
      const data=new FormData(form);
      const view={name:data.get("name").trim(),cidrs:data.getAll("cidr").map(x=>x.trim()).filter(Boolean),
        disabled:data.get("status")==="off",priority:Number(data.get("priority")),
        owner:data.get("owner"),project:data.get("project"),remark:data.get("remark")};
      if(!view.name)throw Error("请输入视图名称");
      if(!view.disabled&&!view.cidrs.length)throw Error("启用视图至少需要一个网段");
      if(existing)view.id=v.id;
      return {action:"save",views:[view]};
    }
    controls.append(el("strong","来源网段"),button("批量粘贴",paste,"plain"),button("+ 添加",()=>add("",true)));
    const explain=el("p","按照优先级首次命中。没有命中的客户端进入默认视图。","full help");
    grid.append(name,enabled,priority,explain,controls,rows,notes);
    appendRecordMetadata(grid,v);
    $("#edit-fields").replaceChildren(grid);
    $("#edit-title").textContent=copy?"复制视图":row?"编辑视图":"添加视图";
    const check=button("网段检查",async()=>{
      const draft=read();
      const data=await call("check",{expected:state.revision,draft});
      if(!grid.isConnected||!dialog.open||JSON.stringify(read())!==JSON.stringify(draft))return;
      notes.replaceChildren();
      for(const msg of data.warnings||[])if(msg.includes("实际覆盖"))notes.append(el("p",msg,"zone-warning"));
      for(const msg of data.issues.filter(x=>x.view===draft.views[0].name))notes.append(el("p",[msg.cidr,msg.kind,msg.text].filter(Boolean).join(" · "),msg.level==="info"?"help":"zone-warning"));
      if(!notes.children.length)notes.append(el("p","网段检查通过","help"));
    });
    const test=button("匹配预览",()=>viewTools.match(read()),"vp-space");
    $(".dialog-actions",form).prepend(check,test);
    dialog.addEventListener("close",()=>{check.remove();test.remove();},{once:true});
    grid.oninput=()=>notes.replaceChildren();
    form.onsubmit=async event=>{
      event.preventDefault();
      try{const draft=read();grid.inert=submit.disabled=test.disabled=check.disabled=true;await save(draft);}
      catch(e){notice(e.message);}
      finally{grid.inert=test.disabled=check.disabled=false;submit.disabled=!businessEditable();}
    };
    openEditor(true);input.focus();if(copy)input.select();
  }

  function addressRange(text){
    const [addr,bits]=text.split("/");
    if(!/^\d+$/.test(bits))return "";
    const v6=addr.includes(":"),n=Number(bits),width=v6?128:32;
    if(n>width)return "";
    try{
      let words;
      if(v6){
        const ip=new URL("http://["+addr+"]/").hostname.slice(1,-1);
        const [l,r]=ip.split("::"),a=l?l.split(":"):[],b=r?r.split(":"):[];
        words=[...a,...Array(8-a.length-b.length).fill("0"),...b].map(x=>parseInt(x,16));
      }else{
        if(!/^\d+\.\d+\.\d+\.\d+$/.test(addr))return "";
        words=addr.split(".").map(Number);if(words.some(x=>x>255))return "";
      }
      const shift=v6?16n:8n;
      const ip=words.reduce((acc,x)=>(acc<<shift)|BigInt(x),0n);
      const size=1n<<BigInt(width-n),lo=ip/size*size;
      const format=x=>{
        const v=words.map((_,i)=>Number(x>>(BigInt(words.length-1-i)*shift)&((1n<<shift)-1n)).toString(v6?16:10));
        return v6?new URL("http://["+v.join(":")+"]/").hostname.slice(1,-1):v.join(".");
      };
      return (ip!==lo?"规范化为 "+format(lo)+"/"+n+" · ":"")+format(lo)+" – "+format(lo+size-1n)+(v6?"":" · "+size.toLocaleString()+" 个地址");
    }catch{return "";}
  }

  function order(){
    const d=recordModal("调整匹配优先级");
    const rows=el("div",undefined,"vp-order"),original=state.views.map(v=>v.id);
    let ids=[...original],drag="";
    const draft=()=>({action:"reorder",ids:[...ids]});
    const note=el("p","先匹配上方的启用视图。拖动左侧手柄或输入目标序号调整位置。","help");
    function move(i,j){
      if(i<0||j<0||i===j||j>=ids.length)return;
      const [v]=ids.splice(i,1);ids.splice(j,0,v);draw();
    }
    const byID=new Map(state.views.map(v=>[v.id,v]));
    function draw(){
      rows.replaceChildren();
      ids.forEach((id,i)=>{
        const v=byID.get(id),row=el("div",undefined,"vp-priority");
        const grip=el("span","⠿","vp-grip");grip.draggable=true;grip.title="拖动调整优先级";
        grip.ondragstart=e=>{drag=id;e.dataTransfer.setData("text/plain",id);};
        grip.ondragend=()=>{drag="";};
        row.ondragover=e=>{if(drag){e.preventDefault();row.classList.add("vp-over");}};
        row.ondragleave=()=>row.classList.remove("vp-over");
        row.ondrop=e=>{e.preventDefault();row.classList.remove("vp-over");move(ids.indexOf(drag),i);drag="";};
        const seq=el("input");seq.type="number";seq.min=1;seq.max=ids.length;seq.value=i+1;seq.setAttribute("aria-label",v.name+" 目标优先级");
        seq.onchange=()=>{const pos=Number(seq.value);if(!Number.isInteger(pos)||pos<1||pos>ids.length){seq.value=i+1;notice("请输入有效优先级");return;}move(i,pos-1);};
        seq.onkeydown=e=>{if(e.key==="Enter")seq.blur();};
        const title=el("div");title.append(el("strong",v.name),el("small",(v.cidrs||[]).join("、")||"未配置网段"));
        const actions=el("div",undefined,"record-row-actions");
        for(const [text,to] of [["置顶",0],["上移",i-1],["下移",i+1],["置底",ids.length-1]]){
          const control=button(text,()=>move(i,to));control.disabled=to<0||to>=ids.length||to===i;actions.append(control);
        }
        row.append(grip,seq,title,status(v),actions);rows.append(row);
      });
    }
    const actions=el("div",undefined,"dialog-actions vp-actions");
    actions.append(button("恢复原顺序",()=>{ids=[...original];draw();}),button("建议排序",async()=>{
      const data=await query("suggest");if(rows.isConnected){ids=data.ids;draw();note.textContent="已生成建议顺序。核对网段并预览调整后才会保存。";}
    }),button("匹配预览",()=>viewTools.match(draft(),true),"vp-space"),button("取消",()=>d.close()),button("预览调整",()=>save(draft(),true),"primary"));
    d.append(note,rows,el("p","默认视图 · 固定在所有自定义视图之后","zone-note"),actions);draw();
  }
  function migrate(row,remove=false){
    const d=recordModal("迁移关联 · "+row.name);
    const target=recordSelect("迁移至","destination",[["","请选择目标视图"],...state.views.filter(v=>v.id!==row.id&&!v.disabled).map(v=>[v.id,v.name]),["@default","默认范围（全局策略）"]],"");
    const label=el("label",undefined,"vp-flag"),check=el("input",undefined,"record-selection");
    check.type="checkbox";check.checked=remove;label.append(check,"迁移后删除原视图");
    const counts=el("div",undefined,"vp-note");
    d.append(el("p","仅迁移关联配置，不迁移来源网段。保留手动记录、常用记录和 PTR 关系。","help"),counts,target,label,
      el("p","迁至默认范围时，屏蔽、区域、转发和访问策略可能影响所有视图。","zone-warning"));
    query("links",{target:row.id}).then(data=>{
      if(!counts.isConnected)return;
      const map={"域名记录":row.records};
      for(const v of data.items)if(v.view===row.name)map[v.kind]=(map[v.kind]||0)+1;
      counts.textContent=Object.entries(map).map(([k,v])=>k+" "+v).join(" · ");
    }).catch(e=>notice(e.message));
    const bar=el("div",undefined,"dialog-actions");
    bar.append(button("取消",()=>d.close()),button("预览迁移",()=>{
      const destination=$("select",target).value;
      if(!destination)throw Error("请选择目标视图");
      return save({action:"migrate",target:row.id,destination,remove:check.checked},true,"确认迁移关联");
    },"primary"));d.append(bar);
  }
  function batch(ids){
    const d=recordModal("批量操作 "+ids.length+" 个视图"),bar=el("div",undefined,"zone-buttons");
    d.append(bar);
    for(const [action,text] of [["enable","启用"],["disable","停用"],["modify","修改信息"],["delete","删除"]]){
      bar.append(button(text,()=>{
        if(action!=="modify")return save({action,ids},true);
        const form=el("form",undefined,"form-grid");
        for(const [k,label] of [["owner","负责人"],["project","项目"],["remark","备注"]]){
          const box=el("div",undefined,"full zone-patch"),f=field(label,k,"","textarea"),input=$("textarea",f);
          const c=el("input",undefined,"record-selection");c.type="checkbox";input.rows=1;input.disabled=true;
          c.onchange=()=>input.disabled=!c.checked;box.append(c,f);form.append(box);
        }
        form.append(el("p","只修改勾选的项目，留空会清除内容。","full help"),button("预览修改",()=>{
          const values=Object.fromEntries(new FormData(form));
          if(!Object.keys(values).length)throw Error("请勾选要修改的字段");
          return save({action,ids,...values},true);
        },"primary"));bar.replaceWith(form);
      },action==="delete"?"danger":""));
    }
  }
  function importViews(fileMode){
    const d=recordModal(fileMode?"导入视图":"批量新增视图");
    const input=el(fileMode?"input":"textarea");
    if(fileMode){input.type="file";input.accept=".json,application/json";}
    else{input.rows=7;input.placeholder="研发中心 192.168.10.0/24 2001:db8::/48\n办公网 192.168.0.0/16";}
    const label=el("label",undefined,"vp-flag"),check=el("input",undefined,"record-selection");check.type="checkbox";
    label.append(check,"同时调整优先级，将导入项按文件顺序排在最前");
    const actions=el("div",undefined,"dialog-actions");
    actions.append(button("取消",()=>d.close()),button("预览变更",async()=>{
      let views;
      if(fileMode){
        const file=input.files?.[0];if(!file||file.size>8*1024*1024)throw Error("请选择不超过 8 MB 的 JSON 文件");
        const payload=JSON.parse(await file.text());if(!input.isConnected||!d.open)return;
        if(payload.format!=="hmengine-dns-views/1"||!Array.isArray(payload.views))throw Error("视图文件格式无效");
        views=payload.views;
      }else{
        views=lines(input.value).map(s=>{const [name,...cidrs]=s.split(/[，,\s]+/);return {name,cidrs};});
      }
      if(!views.length)throw Error("请提供视图配置");
      return save({action:fileMode?"import":"save",views,replace_order:check.checked},true);
    },"primary"));
    d.append(el("p",fileMode?"按名称合并，覆盖匹配项的设置。默认保留已有优先级，新视图追加到末尾。":"每行一个视图，名称与网段用空格分隔。多个网段用空格或逗号分隔。","help"),input);
    if(fileMode)d.append(label);
    d.append(actions);
  }
  function showPolicy(){
    const ref=policyFocus;policyFocus=undefined;
    if(!ref)return;
    const index=state.policies?.findIndex(p=>p.suffix===ref.name&&(p.view||"")===ref.view);
    if(index>=0){const row=document.querySelectorAll("#content .settings-panel tbody tr")[index];row?.classList.add("zone-highlight");row?.scrollIntoView({block:"center"});}
  }
  function show(){
    if(state?.queryError){
      const box=panel("视图读取失败",[button("重新读取",()=>refresh())]);
      box.append(el("p",state.queryError,"zone-warning"));$("#content").append(box);return;
    }
    if(!list||scope!==managementKey||account!==user){
      list=createList("views",columns);scope=managementKey;account=user;
      try{if(!localStorage.getItem(list.prefix+"sort"))list.sort={key:"priority",direction:"asc"};}
      catch{list.sort={key:"priority",direction:"asc"};}
    }
    if(list.revision!==state.revision){list.revision=state.revision;list.selected.clear();}
    const rows=state.views,can=businessEditable(),box=panel("解析视图"),counts=el("div",undefined,"domain-counts");
    box.classList.add("records-panel","zone-panel","vp-panel");
    const head=el("div",undefined,"domain-heading"),bar=$(".toolbar",box),tools=$(".actions",bar);
    head.append($("h2",bar),counts);bar.prepend(head);
    const search=searchBox("搜索视图、网段、负责人、项目或备注",list.search,text=>{list.search=text;reset();});
    const filter=button("筛选",()=>{
      const d=recordModal("筛选视图");
      const fields=el("div",undefined,"form-grid");
      const flags=recordSelect("状态","status",[["","全部"],["on","启用"],["off","停用"],["issue","需核对"]],list.status||"");
      const family=recordSelect("网段类型","family",[["","全部"],["4","IPv4"],["6","IPv6"]],list.family||"");
      fields.append(flags,family,button("重置",()=>{list.status=list.family="";d.close();reset();}),button("应用筛选",()=>{
        list.status=$("select",flags).value;list.family=$("select",family).value;d.close();reset();
      },"primary"));d.append(fields);
    });
    tools.append(search,filter);
    if(can)tools.append(button("添加视图",()=>editor(),"primary"));
    tools.append(button("选择列",()=>chooseRecordColumns(draw,list)),button("视图检查",()=>viewTools.check()));
    const more=el("div",undefined,"zone-more"),menu=el("details"),entries=el("div",undefined,"zone-menu");
    const option=(text,fn)=>entries.append(button(text,()=>{menu.open=false;return fn();},"plain"));
    if(can){option("批量新增",()=>importViews(false));option("导入视图",()=>importViews(true));}
    if(editable())option("导出视图",async()=>{
      const ids=list.selected.size?[...list.selected]:matched.map(v=>v.id);
      if(!ids.length)throw Error("没有可导出的视图");
      DNSForms.download("hmengine-dns-views.json",await query("export",{ids}));
    });
    option("已删除视图",()=>viewTools.history());
    menu.append(el("summary","更多操作"),entries);more.append(menu);tools.append(more);
    document.addEventListener("pointerdown",e=>{if(!menu.contains(e.target))menu.open=false;},{signal:pageController.signal});
    const lead=el("div",undefined,"vp-tools vp-lead");
    lead.append(el("span","按优先级从小到大匹配，首次命中生效。表头排序只改变显示。","help"));
    if(can){const change=button("调整优先级",order);change.disabled=rows.length<2;lead.append(change);}
    lead.append(button("匹配预览",()=>viewTools.match()),button("视图对比",()=>viewTools.compare()));
    const bulk=el("div",undefined,"zone-bulk"),area=el("div",undefined,"record-table");
    const pager=recordPager(draw,list);
    pager.element.setAttribute("aria-label","视图分页");
    const fallback=el("section",undefined,"panel vp-default");
    const system=defaultRow(),title=el("h2","默认视图");
    title.append(el("span","系统内置","badge neutral"));
    const description=el("div");description.append(title,el("p","未命中任何启用视图的允许来源会进入此视图。","help"));
    fallback.append(description,link("记录 "+system.records,()=>viewTools.details(system,2)),
      link("区域 "+system.zones,()=>viewTools.details(system,3)),button("查看详情",()=>viewTools.details(system)));
    const compact=el("div",undefined,"zone-compact");
    const orderBy=recordSelect("排序","sort",columns.map(c=>[c.key,c.label]),list.sort.key);
    const dir=button("",()=>sort(list.sort.key));
    orderBy.onchange=()=>sort($("select",orderBy).value);compact.append(orderBy,dir);
    box.append(lead,bulk,compact,area,pager.element);
    $("#content").append(box,fallback);
    let matched=[],visible=[];
    const collator=new Intl.Collator("zh-CN",{numeric:true,sensitivity:"base"});
    function value(v,k){return k==="disabled"?Number(!!v.disabled):k==="cidrs"?(v.cidrs||[]).join("、"):v[k]??"";}
    function sort(key){
      list.sort={key,direction:list.sort.key===key&&list.sort.direction==="asc"?"desc":"asc"};
      try{localStorage.setItem(list.prefix+"sort",JSON.stringify(list.sort));}catch{}
      reset();
    }
    function reset(){list.page=1;draw();}
    function update(){
      const n=visible.filter(v=>list.selected.has(v.id)).length;
      pager.selectAll.disabled=!visible.length;pager.selectAll.checked=n>0&&n===visible.length;pager.selectAll.indeterminate=n>0&&n<visible.length;
      bulk.hidden=!list.selected.size;bulk.replaceChildren();
      if(!list.selected.size)return;
      const outside=list.selected.size-matched.filter(v=>list.selected.has(v.id)).length;
      bulk.append(el("span","已选 "+list.selected.size+" 个视图"+(outside?" · 含筛选外 "+outside+" 个":"")),button("取消选择",()=>{list.selected.clear();draw();},"plain"));
      if(can)bulk.append(button("批量操作",()=>batch([...list.selected])));
    }
    pager.selectAll.onchange=()=>{for(const v of visible){if(pager.selectAll.checked)list.selected.add(v.id);else list.selected.delete(v.id);}draw();};
    function cell(v,key){
      if(key==="name")return link(v.name,()=>viewTools.details(v));
      if(key==="priority")return el("span",v.priority,"vp-rank");
      if(key==="cidrs"){
        const item=el("div",undefined,"vp-address");
        for(const address of (v.cidrs||[]).slice(0,2))item.append(el("span",address));
        if(!v.cidrs?.length)item.textContent="—";
        if(v.cidrs?.length>2)item.append(link("共 "+v.cidrs.length+" 个网段",()=>viewTools.details(v,1)));
        return item;
      }
      if(key==="records"||key==="zones")return link(String(v[key]),()=>viewTools.details(v,key==="records"?2:3));
      if(key==="disabled"){
        const line=el("div",undefined,"record-status");line.append(status(v));
        if(v.conflicts)line.append(link("需核对 "+v.conflicts,()=>viewTools.details(v,1)));
        return line;
      }
      return key.endsWith("_at")?recordTime(v[key]):v[key]||"—";
    }
    function draw(){
      const term=list.search.trim().toLowerCase(),{key,direction}=list.sort;
      matched=rows.filter(v=>(!term||[v.name,v.owner,v.project,v.remark,v.created_by,...(v.cidrs||[])].some(x=>x?.toLowerCase().includes(term)))&&
        (!list.family||(v.cidrs||[]).some(s=>s.includes(":")===(list.family==="6")))&&
        (!list.status||(list.status==="issue"?v.conflicts:(list.status==="off")===!!v.disabled)));
      matched.sort((a,b)=>{
        const x=value(a,key),y=value(b,key);
        if((x==="")!==(y===""))return x===""?1:-1;
        return (direction==="asc"?1:-1)*(typeof x==="number"?x-y:collator.compare(x,y))||a.priority-b.priority;
      });
      filter.textContent=list.family||list.status?"已筛选":"筛选";
      const off=rows.filter(v=>v.disabled).length,issues=rows.filter(v=>v.conflicts).length;
      counts.replaceChildren(el("span","共 "+rows.length+" 个"));
      for(const [label,flag] of [["启用 "+(rows.length-off),"on"],["停用 "+off,"off"],["需核对 "+issues,"issue"]]){
        counts.append(link(label,()=>{list.status=flag;reset();}));
      }
      if(list.status||list.family||term)counts.append(link("匹配 "+matched.length+" · 重置",()=>{
        list.status=list.family=list.search=$("input",search).value="";reset();
      }));
      const pages=Math.max(1,Math.ceil(matched.length/list.size));
      list.page=Math.min(list.page,pages);
      visible=matched.slice((list.page-1)*list.size,list.page*list.size);
      dir.textContent=direction==="asc"?"升序 ↑":"降序 ↓";$("select",orderBy).value=key;
      const fields=columns.filter(c=>list.visible.has(c.key));
      const grid=table(["",...fields.map(c=>recordSortHeader(c,sort,list.sort)),"操作"],visible.map(v=>{
        const input=el("input",undefined,"record-selection");input.type="checkbox";input.checked=list.selected.has(v.id);input.setAttribute("aria-label","选择 "+v.name);
        input.onchange=()=>{if(input.checked)list.selected.add(v.id);else list.selected.delete(v.id);update();};
        const actions=el("div",undefined,"record-row-actions");
        if(can)actions.append(button("编辑",()=>editor(v)),button("复制",()=>editor(v,true)),
          button(v.disabled?"启用":"停用",()=>save({action:v.disabled?"enable":"disable",ids:[v.id]})),
          button("删除",()=>v.references?migrate(v,true):save({action:"delete",ids:[v.id]}),"danger"));
        else actions.append(button("详情",()=>viewTools.details(v)));
        return [input,...fields.map(c=>cell(v,c.key)),actions];
      }));
      for(const th of grid.querySelectorAll("th:has(.record-sort-button)"))th.classList.add("record-sort-header");
      for(const tr of grid.querySelectorAll("tbody tr"))fields.forEach((c,i)=>tr.cells[i+1].dataset.label=c.label);
      area.replaceChildren(grid);pager.update(pages);update();
    }
    draw();
  }
  return {show,editor,migrate,query,call,save,parts,defaultRow,nameOf,lines,status,backup,showPolicy,focusPolicy(ref){policyFocus=ref;}};
})();
