// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

"use strict";

// 只筛选预览展示，不改变已签名的提交范围。
function libraryImpactTable(host,key,rows,headings,render,{categories,placeholder,scoped=false}={}) {
  const prefix = "hmengine-dns.library-" + key + ".";
  const list = {key,prefix,page:1,size:readRecordPageSize(prefix)};
  const box = el("section",undefined,"common-impact-table");
  const controls = el("div",undefined,"common-impact-tools");
  const tabs = el("div",undefined,"insight-kinds");
  const count = el("span","","insight-total");
  const view = el("div",undefined,"change-preview");
  const pager = recordPager(draw,list,view,"常用记录变更");
  const conditions = [];
  let selected="",query="",filtered=rows;
  function draw() {
    const index=(list.page-1)*list.size;
    const filters=[selected,...Array.from(controls.querySelectorAll("select"),choice=>choice.value)];
    listMotion.replace(view,table(headings,filtered.slice(index,index+list.size).map(render)),{...list,search:query,filters});
    view.scrollTop=0;
    count.textContent="显示 "+filtered.length.toLocaleString()+" 条";
    pager.update(Math.max(1,Math.ceil(filtered.length/list.size)));
    pager.element.hidden=filtered.length<=25;
  }
  function update() {
    list.page=1;
    filtered=rows.filter(row=>{
      if (selected && row.kind!==selected) return false;
      if (conditions.some(test=>!test(row)))return false;
      return !query||row.search.toLowerCase().includes(query);
    });
    draw();
  }
  function facet(key,label,empty) {
    const select=el("select");
    select.setAttribute("aria-label",label);
    select.add(new Option("全部"+label,""));
    const values=[...new Set(rows.map(r=>r[key]||""))].sort((a,b)=>a.localeCompare(b,"zh-CN"));
    values.forEach((value,i)=>select.add(new Option(value||empty,String(i))));
    select.onchange=update;
    conditions.push(row=>!select.value||(row[key]||"")===values[Number(select.value)]);
    controls.append(select);
  }
  for (const [kind,label] of Object.entries(categories)) {
    const total=kind?rows.filter(r=>r.kind===kind).length:rows.length;
    const tab=button(label+" "+total.toLocaleString(),()=>{
      selected=kind;
      for (const item of tabs.children)item.setAttribute("aria-pressed",String(item===tab));
      update();
    });
    tab.disabled=!total;
    tab.setAttribute("aria-pressed",String(kind===""));
    tabs.append(tab);
  }
  controls.append(searchBox(placeholder,"",v=>{query=v.trim().toLowerCase();update();}));
  if(scoped){
    facet("project","项目","未填写");
    facet("view","视图","默认");
    facet("state","状态","—");
  }
  controls.append(count);
  box.append(tabs,controls,view,pager.element);
  host.append(box);
  draw();
}

function showLibraryRelations(host,relations) {
  const dialog=$("#common-window");
  const groups={"":"全部",direct:"直接关联",indirect:"间接引用"};
  const rows=[];
  for(const kind of ["direct","indirect"]){
    for(const r of relations[kind]||[]){
      const state=r.state || (r.soon ? "即将到期":"启用");
      const description=kind==="direct" ?
        [r.result,r.force?"强制解析":"",r.rule,r.wildcard].filter(Boolean).join(" · ") :
        "第 "+r.depth+" 层 · 引用 "+r.via;
      const search=[r.name,r.type,r.project,r.view||"默认",r.value,description].join(" ");
      rows.push({...r,description,kind,state,search});
    }
  }
  host.replaceChildren();
  host.classList.add("common-relation-pane");
  host.append(el("p","按当前本地配置分析。间接引用按域名记录去重，包含有效的 CNAME、MX 和 SRV 引用。","help"));
  libraryImpactTable(host,"relations",rows,["关系","域名","类型","视图","项目","状态","解析说明","操作"],r=>{
    const name=button(r.name,()=>libraryJump(r,dialog),"plain library-link");
    name.title="定位域名记录 "+r.name;
    return [groups[r.kind],name,badge(r.type),r.view||"默认",r.project||"—",r.state,r.description,
      button("诊断",()=>libraryDiagnose(r,dialog))];
  },{categories:groups,placeholder:"搜索域名、类型或解析说明",scoped:true});
}

function showLibraryImpact(parent,preview,command,sourceItem,targetItem) {
  const outside=new Set(preview.outside_ids||[]);
  const onlyLink=preview.linked_only===preview.affected;
  if (command.action==="relink"){
    const source=sourceItem||{id:command.source,value:preview.rows[0]?.before};
    const target=targetItem||{id:command.target,value:preview.rows[0]?.after};
    const id=item=>{
      const full=item.id||"";
      const text=el("code",full.length>12?full.slice(0,12)+"…":full);
      text.title=full;return text;
    };
    const compare=table(["属性","原常用记录","目标常用记录"],[
      ["名称",source.name||"—",target.name||"—"],
      ["类型",source.type,target.type],
      ["记录值",source.value,target.value],
      ["负责人",source.owner||"—",target.owner||"—"],
      ["项目",source.project||"—",target.project||"—"],
      ["关联数量",source.references,target.references],
      ["记录 ID",id(source),id(target)],
    ]);
    compare.classList.add("common-move");
    parent.append(compare,el("p",onlyLink?"仅变更关联，当前解析值不变。迁移后将跟随目标常用记录更新。":
      "目标值不同，迁移后将更新所选域名的记录值，后续跟随目标常用记录更新。",onlyLink?"library-info":"domain-warnings"));
  }else if(command.action==="bind" || (command.action==="create"&&command.ids?.length)){
    const dest=targetItem||command.record;
    const target=[dest?.name,dest?.value,dest?.project,dest?.owner,dest?.id?.slice(0,12)].filter(Boolean).join(" · ");
    parent.append(el("p","建立关联后将跟随目标更新，当前解析值保持不变。目标 "+(target||command.target),"library-info"));
  }else if(command.action==="unlink"){
    parent.append(el("p","解除后保留当前记录值，不再跟随常用记录更新。","library-info"));
  }else if(onlyLink && preview.affected){
    parent.append(el("p","本次仅变更管理信息或关联关系，当前解析值不变。","library-info"));
  }
  if(preview.disabled_expired?.length){
    parent.append(el("h3","将同时停用的已到期记录"),libraryTable(["域名","视图","类型","记录值","到期时间"],preview.disabled_expired,
      r=>[r.name,r.view||"默认",r.type,r.value,recordTime(r.expires_at)]));
  }
  if(!preview.affected)return;
  const indirect=preview.indirect||[];
  const stats=el("dl",undefined,"library-impact");
  for(const [title,n] of [["直接关联变更",preview.affected],["启用项改值",preview.immediate],["仅管理调整",preview.linked_only],
    ["间接引用",indirect.length],["视图",preview.views],["项目",preview.projects]]){
    const cell=el("div");
    cell.append(el("dt",title),el("dd",(n||0).toLocaleString()));stats.append(cell);
  }
  parent.append(stats,el("p","直接关联中启用 "+preview.enabled+" 条，停用 "+preview.disabled+" 条，已到期 "+preview.expired+" 条。"+
    (preview.delayed?"其中 "+preview.delayed+" 条仅在重新启用或续期后使用新值。":"")+
    "间接引用按记录去重，未直接改写。","help"));
  const groups={"":"全部",immediate:"启用项改值",delayed:"停用或过期改值",linked:"仅管理调整",indirect:"间接引用"};
  const rows=[];
  for(const r of [...preview.rows,...indirect]){
    const kind=r.effect||"indirect";
    const state=({enabled:"启用",disabled:"停用",expired:"已到期"})[r.status]||(r.soon?"即将到期":"启用");
    const excluded=outside.has(r.id)||outside.has(r.source)||outside.has(r.target);
    rows.push({...r,kind,state,excluded,search:[r.name,r.type,r.project,r.view||"默认",r.value,r.via,r.before,r.after,excluded?"筛选外":""].join(" ")});
  }
  const details=el("details",undefined,"library-breakdown");
  details.open=true;
  details.append(el("summary","受影响的域名记录"));
  libraryImpactTable(details,"impact",rows,["影响","域名","视图","项目","类型","原值","新值 / 引用路径","状态"],r=>{
    const name=el("span",r.name);
    if(r.excluded)name.append(el("span","筛选外","badge warn"));
    return [groups[r.kind],name,r.view||"默认",r.project||"—",badge(r.type),r.before??r.value,
      r.kind==="indirect"?"第 "+r.depth+" 层 · 引用 "+r.via:r.after,r.state];
  },{categories:groups,placeholder:"搜索域名、类型或记录值",scoped:true});
  parent.append(details,el("p","筛选只影响预览，确认将提交全部变更。","help"));
}

function showLibraryImport(parent,preview,command={}) {
  const fields=[["name","名称"],["type","类型"],["value","记录值"],["owner","负责人"],["project","项目"],["remark","备注"],["disabled","状态"]];
  const text=(r,key)=>!r?"—":key==="disabled"?(r.disabled?"停用":"启用"):r[key]||"—";
  const outside=new Set(preview.outside_ids||[]);
  const rows=preview.items.map(({before,after,references})=>{
    const changes=fields.filter(([k])=>!before || (before[k]??"")!==(after[k]??""));
    const kind=!before?"added":changes.length?"updated":"unchanged";
    const search=[before,after].flatMap(v=>fields.map(([key])=>text(v,key))).join(" ");
    return {before,after,kind,changes,search,references};
  });
  const replacing=command.action==="replace";
  const groups=replacing?{"":"全部",updated:"替换"}:{"":"全部",added:"新增",updated:"覆盖",unchanged:"无变化"};
  if(replacing){
    parent.append(el("p",(command.all?"全部匹配记录（忽略列表筛选）":"所选记录中的匹配项")+" · "+
      command.type+" · "+command.from+" → "+command.to,"library-info"));
  }
  libraryImpactTable(parent,"import",rows,["处理","名称","类型","原值","新值","关联数量","字段差异"],r=>{
    const {before,after,kind,changes,references}=r;
    const name=el("span",after.name||"—");
    if(outside.has(after.id))name.append(el("span","筛选外","badge warn"));
    let info="—";
    if(changes.length) {
      info=el("details");
      info.append(el("summary",changes.map(([,label])=>label).join("、")));
      for(const [key,label] of changes){
        const line=el("div",undefined,"import-field-change");
        line.append(el("strong",label),el("span",text(before,key)),el("span","→"),el("span",text(after,key)));
        info.append(line);
      }
    }
    return [el("span",groups[kind],"badge "+({added:"good",updated:"warn",unchanged:"neutral"}[kind])),name,
      badge(after.type),text(before,"value"),after.value,references,info];
  },{categories:groups,placeholder:"搜索名称、类型、原值、新值或管理信息"});
  if(preview.changed)parent.append(el("p","搜索和分类仅影响当前预览，确认后将提交全部变更。","help"));
}

function libraryReplace(ids,revision,outsideIDs=[]){
  requireBusinessWrite();
  const dialog=recordModal("查找与替换 · 常用记录");
  const form=el("form",undefined,"form-grid common-replace");
  const mode=recordSelect("替换方式","mode",[["exact","精确替换"],["subnet","网段迁移"]],"exact");
  const scope=replacementScope(commonList,state.matched);
  const type=recordSelect("记录类型","type",recordTypes.map(v=>[v,v+" 记录"]),"A");
  const from=field("原记录值","from",""),to=field("新记录值","to","");
  const old=$("input",from),value=$("input",to);
  old.required=value.required=true;
  const note=el("p","","help full");
  function update(){
    const subnet=$("select",mode).value==="subnet";
    const kind=$("select",type);
    for(const t of kind.options)t.disabled=subnet&&!["A","AAAA"].includes(t.value);
    if(kind.selectedOptions[0]?.disabled)kind.value="A";
    from.firstChild.textContent=subnet?"原网段（CIDR）":"原记录值";
    to.firstChild.textContent=subnet?"目标网段（CIDR）":"新记录值";
    old.placeholder=subnet?(kind.value==="A"?"192.0.2.0/24":"2001:db8:1::/64"):"填写完整记录值";
    value.placeholder=subnet?(kind.value==="A"?"198.51.100.0/24":"2001:db8:2::/64"):"填写完整记录值";
    note.textContent=subnet?"同一地址族、前缀长度相同。填写网络地址，迁移后保留主机位。":"按类型和完整 DNS 记录值匹配，等价写法视为相同。";
    const all=$("select",scope).value==="all";
    note.classList.toggle("domain-warnings",all);
    if(all)note.textContent+=" 将跨全部常用记录查找，包含已停用的记录，忽略搜索和筛选。";
  }
  form.addEventListener("change",update);
  const actions=el("div",undefined,"dialog-actions full");
  const submit=el("button","预览替换","primary");submit.type="submit";
  actions.append(button("取消",()=>dialog.close()),submit);
  form.append(mode,scope,type,el("div"),from,to,note,actions);
  dialog.append(ui.drawerForm(form));
  update();
  ui.drawerDraft(dialog);
  form.onsubmit=async e=>{
    e.preventDefault();
    if(submit.disabled)return;
    const data=Object.fromEntries(new FormData(form));
    submit.disabled=true;
    try{
      const targets=await replacementIDs(data.scope,commonList,revision,ids,libraryQuery);
      if(!dialog.open||!form.isConnected)return;
      const change={action:"replace",type:data.type,from:data.from,to:data.to,subnet:data.mode==="subnet",...targets};
      await libraryChange(change,{parent:dialog,hold:true,revision,outsideIDs:data.scope==="selected"?outsideIDs:[]});
    }
    catch(err){notice(err.message);}finally{submit.disabled=false;}
  };
}
