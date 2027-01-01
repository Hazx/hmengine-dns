// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

"use strict";

// 只在本地解析文本，绝不请求名单中的地址。保留未提供字段与显式空值的区别。
function parseBlockCSV(text) {
  const matrix=[];
  let row=[],value="",quote=false,end=false;
  for (let i=0;i<=text.length;i++) {
    const ch=i===text.length?"\n":text[i];
    if (quote) {
      if (ch!=='"') value+=ch;
      else if (text[i+1]==='"') {value+='"';i++;}
      else {quote=false;end=true;}
    } else if (ch==='"' && !value && !end) quote=true;
    else if ([",","\r","\n"].includes(ch)) {
      row.push(value);value="";end=false;
      if(ch!==",") {
        if (row.some(s=>s.trim())) matrix.push(row);
        row=[];
        if(ch==="\r" && text[i+1]==="\n")i++;
      }
    } else if (ch==='"' || end) throw Error("CSV 引号格式有误，请检查第 "+(matrix.length+1)+" 行。");
    else value+=ch;
  }
  if(quote)throw Error("CSV 有未闭合的双引号。");
  const aliases={域名:"name",domain:"name",视图:"view",负责人:"owner",分类:"category",备注:"remark",来源:"source",来源编号:"source_id",状态:"disabled",status:"disabled",动作:"action",到期时间:"expires_at",匹配方式:"match"};
  const columns=(matrix.shift()||[]).map(s=>{const k=s.trim().toLowerCase();return Object.hasOwn(aliases,k)?aliases[k]:k;});
  const keys=new Set(["name","view","source","source_id","category","owner","remark","disabled","action","expires_at","match","other_sources"]);
  if (!columns.includes("name") || columns.some(c=>!keys.has(c)) || new Set(columns).size!==columns.length)
    throw Error("请使用含「域名」或 name 的 CSV 表头，移除未知或重复列。");
  return matrix.map(row=>{
    const r=Object.fromEntries(columns.map((k,i)=>[k,row[i]?.trim()||""]));
    if (row.length!==columns.length) return {name:r.name,view:r.view,error:"数据列数与 CSV 表头不符"};
    if (r.view==="所有视图") r.view="";
    if (r.match) {
      const prefix={"精确匹配":"",exact:"","仅子域名":"*.",sub:"*.","域名及子域名":"**.",tree:"**."};
      if(!Object.hasOwn(prefix,r.match))r.error="匹配方式无效";
      else if(r.name.includes("*")&&({tree:"**.",sub:"*.",exact:""})[blockMode(r.name)]!==prefix[r.match]) r.error="域名与匹配方式不一致";
      else if(!r.name.includes("*"))r.name=prefix[r.match]+r.name;
    }
    delete r.match;
    if ("disabled" in r) {
      if (/^(true|1|停用|已停用)$/i.test(r.disabled))r.disabled=true;
      else if (/^(false|0|启用|已启用)$/i.test(r.disabled))r.disabled=false;
      else if(!r.disabled)delete r.disabled;
      else r.error="状态应为启用、停用或布尔值";
    }
    if (r.action==="屏蔽")r.action="block";
    if (r.action==="放行"||r.action==="例外放行")r.action="allow";
    if ("expires_at" in r) {
      if (!r.expires_at)delete r.expires_at;
      else if (r.expires_at==="永久") r.expires_at=0;
      else if (/^\d{1,10}$/.test(r.expires_at))r.expires_at=Number(r.expires_at);
      else {
        const date=r.expires_at.replace(" ","T");
        if(!/^\d{4}-\d\d-\d\dT\d\d:\d\d(:\d\d)?$/.test(date)||!Number.isFinite(Date.parse(date+"+08:00"))) r.error="请指定北京时间或 Unix 秒";
        else r.expires_at=Date.parse(date+"+08:00")/1000;
      }
    }
    return r;
  });
}
function parseBlockList(raw,format="auto") {
  const text=raw.replace(/^\uFEFF/,"").trim();
  if(!text)throw Error("请选择文件或粘贴名单。");
  if(format==="auto")format=/^[[{]/.test(text)?"json":text.split(/\r?\n/,1)[0].includes(",")?"csv":"text";
  let rows=[];
  if(format==="json"){
    let data;
    try{data=JSON.parse(text);}catch{throw Error("JSON 语法有误，请检查文件。");}
    if(Array.isArray(data)) rows=data;
    else if(["hmengine-dns-blocks/1","hmengine-dns-blocks/2"].includes(data?.format)&&Array.isArray(data.blocks))rows=data.blocks;
    else throw Error("请选择域名屏蔽 JSON 文件，支持版本 1 和 2。");
    rows=rows.map(item=>typeof item==="string"?{name:item}:item&&typeof item==="object"&&!Array.isArray(item)?item:{error:"不是有效的规则对象"});
  }else if(format==="csv") rows=parseBlockCSV(text);
  else for(const line of text.split(/\r\n|\r|\n/)){
    const [entry,...comment]=line.split("#");
    const input=entry.trim();
    if(!input||input.startsWith(";"))continue;
    const remark=comment.join("#").trim();
    const add=name=>rows.push(remark?{name,remark}:{name});
    const addr=input.match(/^address=\/([^=\s]+)\/(?:127\.0\.0\.1|0\.0\.0\.0)$/i);
    if(addr){
      for(const n of addr[1].split("/")) {
        const name=n.replace(/^\./,"");
        if(name&&!name.includes("*"))add("**."+name);
        else rows.push({name,error:"dnsmasq 条目需要明确域名"});
      }
    }else {
      const parts=input.split(/\s+/);
      if(["0.0.0.0","127.0.0.1"].includes(parts[0])&&parts.length>1)parts.slice(1).forEach(add);
      else if(parts.length===1&&!input.includes("=")&&!/^\d+\.\d+\.\d+\.\d+$/.test(input))add(input);
      else rows.push({name:input,error:"仅支持域名或指向 127.0.0.1、0.0.0.0 的 Hosts 和 dnsmasq 条目"});
    }
  }
  if(!rows.length||rows.length>100000)throw Error("请提供 1 至 100000 条规则。");
  return rows;
}

function blockTools(action) {
  if(action==="import"||action==="update")return blockFileForm(action==="update");
  if(action==="categories"||action==="sources")return blockOptionsModal(action==="categories");
  return blockArchive(action);
}

function blockFileForm(update) {
  requireBusinessWrite();
  const dialog=recordModal(update?"更新来源名单":"导入屏蔽规则");
  const revision=state.revision;
  const form=el("form",undefined,"form-grid block-import");
  const source=recordSelect("名单来源","source",[[ "",update?"请选择来源":"沿用文件来源" ],...state.sources.filter(v=>!v.disabled).map(v=>[v.name,v.name])]);
  $("select",source).required=update;
  const format=recordSelect("文件格式","format",[["auto","自动识别"],["json","JSON"],["csv","CSV"],["text","域名 / Hosts / dnsmasq"]]);
  const mode=recordSelect("相同视图和域名模式","mode",[["preserve","保留本地设置"],["add","仅新增"],["explicit","更新明确字段"],["replace","完整覆盖同键"]]);
  const removed=recordSelect("新版移除的规则","removed",[["keep","保留原规则"],["disable","停用"],["delete","移入回收站"]]);
  const file=el("input");file.type="file";file.accept=".txt,.hosts,.conf,.csv,.json,text/plain";file.className="full";file.setAttribute("aria-label","选择名单文件");
  const input=field("名单内容","text","","textarea",true);
  const text=$("textarea",input);text.rows=7;text.spellcheck=false;
  text.placeholder="example.test\n*.example.test\n127.0.0.1 host.example.test\naddress=/example.test/0.0.0.0";
  let reading=0;
  const submit=button("校验并预览",()=>form.requestSubmit(),"primary");
  file.onchange=async()=>{
    const id=++reading,item=file.files[0];if(!item)return;
    text.value="";submit.disabled=text.disabled=true;
    try {
      if(item.size>8*1024*1024)throw Error("名单超过 8 MB，请分批导入。");
      const raw=new TextDecoder("utf-8",{fatal:true}).decode(await item.arrayBuffer());
      if(id===reading)text.value=raw;
    }catch(err){if(dialog.open&&id===reading) notice("无法读取 UTF-8 名单。"+err.message);}
    finally{if(id===reading)submit.disabled=text.disabled=false;}
  };
  const help=el("p","","help full");
  function explain(){
    const {mode:m,removed:r}=Object.fromEntries(new FormData(form));
    help.textContent=({preserve:"已有规则保留本地启停、备注等设置。",add:"只导入不存在的规则。",explicit:"只覆盖名单中明确提供的字段。",replace:"缺少的字段恢复默认值，可能重新启用规则或清空备注。"}[m]||"")+
      (update&&r!=="keep"?"保留手工停用状态。多来源规则仅移除当前来源，请提供完整名单。":"");
  }
  const actions=el("div",undefined,"dialog-actions full");
  actions.append(button("取消",()=>dialog.close()),submit);
  form.append(format,source,mode);
  if(update)form.append(removed);else mode.classList.add("full");
  form.append(help,file,input,el("p","可粘贴或载入 UTF-8 文件。纯域名和 Hosts 按原名匹配，dnsmasq address 条目包含根域与子域名。CSV 首行须包含域名列。","help full"),actions);
  form.onchange=explain;
  explain();
  dialog.append(ui.drawerForm(form));
  ui.drawerDraft(dialog);
  form.onsubmit=async e=>{
    e.preventDefault();
    if(submit.disabled)return;
    submit.disabled=true;
    try {
      const f=Object.fromEntries(new FormData(form));
      const rows=parseBlockList(f.text,f.format);
      const data={source:f.source,mode:f.mode,removed:f.removed||"keep",rows};
      if(new Blob([JSON.stringify(data)]).size>8*1024*1024-2048)throw Error("解析后的名单超过 8 MB，请缩小导入范围。");
      await review(data,revision);
    }catch(err){notice(err.message);}
    finally{submit.disabled=false;}
  };
  function review(data,expected) {
    return blockChange({action:update?"update_source":"import",import:data},{parent:dialog,revision:expected,hold:true,render(host,p,cmd){
      const items=p.items||[];
      const invalid=items.filter(v=>!v.excluded&&["duplicate","invalid"].includes(v.kind));
      if(invalid.length) {
        host.append(button("排除重复和无效的 "+invalid.length+" 行并重新预览",()=>{
          host.closest("dialog").close();
          return review({...data,exclude:[...(data.exclude||[]),...invalid.map(v=>v.line)]},cmd.expected);
        }));
      }
      blockDifference(host,items,p,update);
    }});
  }
}

function blockDifference(host,items,preview={},update=false) {
  const labels={add:"新增",update:"更新",unchanged:"无变化",removed:"新版移除",duplicate:"重复",invalid:"无效",conflict:"冲突",excluded:"已排除",existing:"仍存在",enable:"重新启用",disable:"停用",remark:"备注变更",affected:"内网影响",coverage:"覆盖关系"};
  const impacts=new Set((preview.impact||[]).flatMap(x=>[x.rule_id,x.previous_id]));
  const covered=new Set((preview.coverage||[]).flatMap(x=>[x.id,x.related_id]));
  const columns=[["disabled","状态"],["action","动作"],["expires_at","到期时间"],["category","分类"],
    ["owner","负责人"],["remark","备注"],["source","来源"],["source_id","来源编号"],["other_sources","其他来源"]];
  const entries=items.map(item=>{
    const a=item.before,b=item.after,rule=b||a||{};
    const kind=item.excluded?"excluded":item.kind||(!a?"add":!b?"removed":"update");
    const flags=[kind];
    const changes=[];
    if(a&&b){
      if(update&&kind!=="removed")flags.push("existing");
      if(!!a.disabled!==!!b.disabled)flags.push(b.disabled?"disable":"enable");
      if((a.remark||"")!==(b.remark||""))flags.push("remark");
      for(const [k,label] of columns){
        const old=blockText(a,k),value=blockText(b,k);
        if(old!==value)changes.push(label+" "+old+" → "+value);
      }
    }else if(b && kind==="add"){
      for(const [k,label] of columns){
        const value=blockText(b,k);
        if(value!=="—")changes.push(label+" "+value);
      }
    }
    if(impacts.has(rule.id))flags.push("affected");
    if(covered.has(rule.id))flags.push("coverage");
    const detail=[item.message,...changes].filter(Boolean).join("\n")||[blockText(rule,"action"),blockText(rule,"disabled"),rule.category,rule.source,rule.remark].filter(Boolean).join(" · ");
    return {kind,flags,rule,detail,line:item.line||"—",text:[rule.name,rule.view,rule.owner,rule.source,detail].join(" ").toLowerCase()};
  });
  const prefix="hmengine-dns.block-diff.",list={key:"block-diff",prefix,size:readRecordPageSize(prefix),page:1};
  const body=el("div",undefined,"insight-rows"),pager=recordPager(draw,list,body,"屏蔽规则变更");
  const bar=el("div",undefined,"insight-toolbar"),wrap=el("div",undefined,"insight-list block-diff");
  let filtered=entries;
  const select=el("select");select.setAttribute("aria-label","差异分类");select.add(new Option("全部 "+entries.length,""));
  for(const [key,label] of Object.entries(labels)){
    const count=entries.reduce((n,v)=>n+Number(v.flags.includes(key)),0);
    if(count)select.add(new Option(label+" "+count,key));
  }
  let query="";
  const total=el("span","","help");
  function filter(){
    filtered=entries.filter(v=>(!select.value||v.flags.includes(select.value))&&v.text.includes(query));
    list.page=1;draw();
  }
  select.onchange=filter;
  bar.append(select,searchBox("搜索域名、视图、来源或差异","",v=>{query=v.trim().toLowerCase();filter();}),total);
  wrap.append(bar,body,pager.element);host.append(wrap);
  function draw(){
    total.textContent=filtered.length+" 条";
    const start=(list.page-1)*list.size;
    const grid=table(["序号","域名 / 视图","结果","变更明细"],filtered.slice(start,start+list.size).map(({line,rule,kind,detail})=>[line,[rule.name,rule.view||"所有视图"].join("\n"),labels[kind]||kind,detail]));
    listMotion.replace(body,grid,{...list,search:query,filters:select.value});
    pager.update(Math.max(1,Math.ceil(filtered.length/list.size)));
    pager.element.hidden=filtered.length<=25;
  }
  draw();
}

async function blockOptionsModal(category) {
  const title=category?"分类":"来源",key=category?"category":"source";
  const dialog=recordModal(title+"管理",false,category?"drawer":"wide"),host=el("div",undefined,"block-options");
  dialog.append(host);
  let data;
  try { data=await blockQuery("options"); }
  catch(err) {
    if(host.isConnected && dialog.open)host.append(el("p",err.message,"domain-warnings"),button("重试",()=>{dialog.close();return blockOptionsModal(category);}));
    return;
  }
  if(!host.isConnected||!dialog.open)return;
  const writable=businessEditable(), stats=data[key+"_stats"];
  const options=data[category?"categories":"sources"];
  function modify(mode,name,value){
    return blockChange({action:key,mode,name,value},{parent:dialog,revision:data.revision});
  }
  const input=field("名称","value"),text=$("input",input);
  text.maxLength=80;text.required=true;
  let current="";
  const edit=el("form",undefined,"block-tool-bar"),save=button("新增"+title,()=>edit.requestSubmit(),"primary");
  const reset=button("取消修改",()=>set(""));reset.hidden=true;
  function set(name) {
    current=text.value=name;
    save.textContent=name?"保存名称":"新增"+title;
    reset.hidden=!name;
    text.focus();
  }
  edit.append(input,save,reset);
  edit.onsubmit=e=>{
    e.preventDefault();
    modify(current?"rename":"add",current,text.value.trim()).catch(err=>notice(err.message));
  };
  if(writable){
    host.append(edit);
    ui.drawerDraft(dialog,()=>text.value!==current);
  }
  host.append(el("p","停用后保留现有归属。重命名会同步更新对应规则。","help"));
  const columns=[title,"启用","停用","到期","状态"];
  if(!category)columns.push("上次导入");
  if(writable)columns.push("操作");
  host.append(table(columns,options.map(({name,disabled})=>{
    const c=Object.hasOwn(stats,name)?stats[name]:{};
    const row=[name,c.enabled||0,c.disabled||0,c.expired||0,disabled?"停用":"启用"];
    if(!category)row.push(recordTime(c.last));
    if(writable){
      const actions=el("div",undefined,"block-tool-buttons");
      actions.append(button("重命名",()=>set(name)),button(disabled?"启用":"停用",()=>modify(disabled?"enable":"disable",name,"")));
      row.push(actions);
    }
    return row;
  })));
}
function blockArchive(mode) {
  const recycle=mode==="recycle",writable=businessEditable();
  const dialog=recordModal(recycle?"屏蔽规则回收站":"导入批次",false,"wide");
  const pane=el("div",undefined,"block-archive"),bar=el("div",undefined,"block-tool-bar");
  const prefix="hmengine-dns.blocks."+mode+".";
  const list={key:mode,prefix,page:1,size:readRecordPageSize(prefix)};
  const area=el("div",undefined,"block-archive-body"),total=el("p","","help");
  const pager=recordPager(()=>load(),list,area,recycle?"屏蔽规则回收站":"导入批次");
  const restoreViews=new Map();
  let query="",timer,ticket=0,data;
  const valid=()=>pane.isConnected&&dialog.open;
  const search=searchBox(recycle?"搜索域名、分类、来源或删除人":"搜索批次、来源或操作员","",v=>{query=v;list.page=1;load(300);});
  bar.append(search);
  const days=field("保留天数","retention_days",30,"number"),input=$("input",days);
  input.required=true;input.min=1;input.max=3650;input.disabled=true;
  const save=button("修改期限",()=>input.reportValidity()&&change("retention",{retention_days:Number(input.value)}));
  if(recycle&&writable)bar.append(days,save);
  pane.append(bar,total,area,pager.element);
  dialog.append(pane);
  dialog.addEventListener("close",()=>{ticket++;clearTimeout(timer);},{once:true});
  load();
  function change(action,fields={}){
    return blockChange({action,...fields},{parent:dialog,revision:data.revision});
  }
  function load(delay=0){
    const id=++ticket;
    area.inert=save.disabled=true;pager.busy(true);
    clearTimeout(timer);
    timer=setTimeout(async()=>{
      try {
        const result=await blockQuery(mode,{search:query,page:list.page,size:list.size});
        if(!valid()||id!==ticket)return;
        if (!data && recycle && writable) {
          input.value=result.retention_days||30;
          input.disabled=false;
          // 搜索和翻页只替换列表，不把已改的保留天数当成新初值。
          ui.drawerDraft(dialog,()=>[input.value,restoreViews.size]);
        }
        data=result;list.page=data.page;
        total.textContent=(recycle?"删除后保留 "+data.retention_days+" 天，恢复时会重新校验。":"仅列出产生变更的导入批次。")+" 共 "+data.total+" 项";
        const rows=data.rows||[];
        const titles=recycle?["域名 / 视图","动作","删除人","删除时间","清理时间","操作"]:["来源 / 批次","导入时间 / 操作员","新增 / 更新","不变 / 移除 / 跳过","状态","操作"];
        listMotion.replace(area,table(titles,rows.map(recycle?recycleRow:batchRow)),{...list,search:query});
        pager.update(Math.max(1,Math.ceil(data.total/list.size)));
        pager.element.hidden=false;
        area.inert=save.disabled=false;
      } catch(err){
        if(!valid()||id!==ticket)return;
        area.inert=false;pager.element.hidden=true;total.textContent=err.message;
        area.replaceChildren(button("重试",()=>load()));
      }
    },delay);
  }
  function recycleRow(d){
    const r=d.rule,actions=el("div",undefined,"block-tool-buttons");
    if(writable){
      const missing=r.view && !(data.views||[]).some(v=>v.name===r.view&&(!d.view_id||v.id===d.view_id));
      let target;
      if(missing){
        target=el("select");
        target.setAttribute("aria-label","选择恢复视图");
        target.add(new Option("原视图已删除，请选择",""));target.options[0].disabled=true;
        target.add(new Option("所有视图","v:"));
        for(const v of data.views||[])target.add(new Option(v.name,"v:"+v.name));
        target.value=restoreViews.get(r.id)||"";
        if(!target.value)restoreViews.delete(r.id);
        target.onchange=()=>restoreViews.set(r.id,target.value);
        actions.append(target);
      }
      actions.append(button("恢复",()=>{
        if(missing&&!target.value)throw Error("请选择恢复视图");
        return change("undelete",{ids:[r.id],...(missing?{restore_view:target.value.slice(2)}:{})});
      }),button("彻底删除",()=>change("purge",{ids:[r.id]}),"danger"));
    }
    return [[r.name,blockText(r,"view")].join("\n"),blockText(r,"action"),d.deleted_by,recordTime(d.deleted_at),recordTime(d.deleted_at+data.retention_days*86400),actions];
  }
  function batchRow(bt){
    const name=bt.id;
    const view=el("div",undefined,"block-batch-id");
    view.append(el("strong",bt.source||"文件导入"),el("code",name));
    return [view,[recordTime(bt.time),bt.actor].join("\n"),[bt.added,bt.updated].join(" / "),[bt.unchanged,bt.removed,bt.skipped].join(" / "),bt.undone_at?"已撤销":"已导入",button("详情",()=>details(bt))];
  }
  async function details(bt){
    const result=await blockQuery("batch_export",{id:bt.id});
    if(!valid()||motion.top()!==dialog)return;
    const detail=recordModal("导入批次详情",false,"wide");
    const tools=el("section",undefined,"block-archive");
    const actions=el("div",undefined,"dialog-actions block-tool-buttons");
    const items=result.rows||[];
    actions.append(button("返回",()=>detail.close()));
    const archive=button("导出批次",()=>DNSForms.download("hmengine-dns-batch-"+bt.id+".json",{format:"hmengine-dns-batch/1",batch:bt,items}));
    const active=items.flatMap(v=>v.after?[v.after]:[]);
    if(editable()){
      actions.append(archive);
      if(active.length)actions.append(button("导出规则",()=>blockDownload(active)));
    }
    if(writable) {
      for (const [action,label] of [["batch_enable","启用"],["batch_disable","停用"],["batch_undo","撤销导入"],["batch_purge","删除批次档案"]]){
        if(bt.undone_at&&action!=="batch_purge")continue;
        actions.append(button(label,()=>review(action),action==="batch_purge"?"danger":""));
      }
    }
    function review(action,mode=""){
      return blockChange({action,target:bt.id,mode},{parent:detail,parents:[dialog],revision:result.revision,hold:true,
        render(host,p){
          host.append(el("p",action==="batch_purge"?"仅删除批次档案，保留现有规则。此后无法按该批次撤销。":"只处理本批次产生的变更，后续被修改的规则受冲突保护。","help"));
          if(p.items?.length){
            if(p.blocked&&mode!=="skip")host.append(button("跳过冲突并重新预览",()=>{host.closest("dialog").close();return review(action,"skip");}));
            blockDifference(host,p.items,p);
          }
          if(p.changes?.length)blockDifference(host,p.changes,p);
        }});
    }
    tools.append(el("p",[bt.source||"文件导入",bt.actor,recordTime(bt.time),bt.id].join(" · "),"help"));
    blockDifference(tools,items);
    detail.append(tools,actions);
  }
}
