// Copyright (c) 2026 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

"use strict";

// 区域列表只使用管理摘要。记录、关联、历史和检查结果按需读取。
const zonePage = (() => {
  const columns = [
    ["name","区域名称",true],["kind","区域类型",true],["view","解析视图"],
    ["direct","直属记录"],["children","子区域"],["owner","负责人",false,false],
    ["project","项目",false,false],["remark","备注"],["created_by","操作员",false,false],
    ["disabled","状态",true],["created_at","创建时间",false,false],["updated_at","修改时间",false,false],
  ].map(([key,label,required=false,initial=true])=>({key,label,required,initial}));
  const types={forward:"正向区域",ipv4:"IPv4 反向",ipv6:"IPv6 反向"};
  let list, scope, account, pending, jump;
  const views=()=>[["","所有视图"],...(state.views||[]).map(v=>[v.name,v.name+(v.disabled?"（已停用）":"")])];
  const link=(text,action)=>button(text,action,"plain zone-link");
  function clean({kind,network,direct,children,...z}) {return z;}
  function call(action,data,signal=pageController.signal) {
    return nodeAPI("/api/zones/"+action,{method:"POST",body:JSON.stringify(data),signal});
  }
  function query(mode,options={},signal) {
    return call("query",{mode,expected:state.revision,...options},signal);
  }
  function pick(entries,title) {
    const label=el("label",title),select=el("select");
    for (const [v,text] of entries) select.add(new Option(text,v));
    label.append(select);
    return [label,select];
  }
  function pagerFor(key,draw) {
    const prefix="hmengine-dns.zone."+key+".";
    const pages={key,page:1,prefix,size:readRecordPageSize(prefix)};
    const pager=recordPager(draw,pages);
    pager.element.setAttribute("aria-label","区域明细分页");
    return [pages,pager];
  }
  function pageRows(host,headers,items,render,key="detail") {
    const [pages,pager]=pagerFor(key,draw);
    const content=el("div");
    function draw(){
      const offset=(pages.page-1)*pages.size;
      content.replaceChildren(table(headers,items.slice(offset,offset+pages.size).map(render)));
      pager.update(Math.max(1,Math.ceil(items.length/pages.size)));
    }
    draw();host.replaceChildren(content);
    if(items.length>25)host.append(pager.element);
  }
  function represent(z) {
    if (!z) return "—";
    const cfg = z.soa;
    return [z.name,z.view||"所有视图",z.disabled?"已停用":"启用",z.owner,z.project,z.remark,
      cfg && ["SOA", cfg.server||"自动", cfg.mailbox||"自动", cfg.refresh, cfg.retry, cfg.expire, cfg.negative].join(" "),
      z.ns?.length && "NS "+z.ns.join("、")].filter(Boolean).join(" · ");
  }
  function impactPanel(impact) {
    const root=el("div",undefined,"zone-impact"),controls=el("div",undefined,"zone-buttons"),body=el("div");
    const sections=new Map();
    for (const row of impact||[]) {
      if (!sections.has(row.kind)) sections.set(row.kind,[]);
      sections.get(row.kind).push(row);
    }
    for (const [title,rows] of sections) {
      const toggle=button(title+" "+rows.length,()=>{
        const show=toggle.getAttribute("aria-expanded")!=="true";
        for(const b of controls.children)b.setAttribute("aria-expanded","false");
        toggle.setAttribute("aria-expanded",String(show));
        body.replaceChildren();
        if(show)pageRows(body,["名称","视图","说明"],rows,r=>[r.name,r.view||"所有视图",r.detail]);
      });
      toggle.setAttribute("aria-expanded","false");
      controls.append(toggle);
    }
    root.append(controls,body);
    for(const b of controls.children)if(b.textContent.startsWith("未命中去向"))b.click();
    return root;
  }
  async function save(change,hold=false) {
    requireBusinessWrite();
    const signal=pageController.signal, owner=user, group=managementKey, old=state;
    if (pending&&!pending.aborted) return notice("请等待当前区域操作完成");
    const parent=$("dialog[open]"),origin=parent?.querySelector("#edit-fields>*")||parent?.firstElementChild;
    const valid=()=>!signal.aborted && group===managementKey && owner===user && old===state && page==="zones";
    pending=signal;
    try{
      const cmd={...change,id:newID(),expected:old.revision};
      const p=await collaboration.preview(call,cmd,signal,state);
      if(!valid()||(parent?!parent.open||!origin?.isConnected:$("dialog[open]")))return;
      if(!p.changes?.length)return notice("区域配置没有变化");
      const dialog=recordModal("确认区域变更",true);
      const content=el("div",undefined,"zone-preview"),actions=el("div",undefined,"dialog-actions");
      const added=p.changes.some(c=>c.after&&!c.after.disabled&&(!c.before||c.before.disabled||c.before.name!==c.after.name||c.before.view!==c.after.view));
      const removed=p.changes.some(c=>c.before&&!c.before.disabled&&(!c.after||c.after.disabled||c.before.name!==c.after.name||c.before.view!==c.after.view));
      content.append(el("p","共 "+p.changes.length+" 项变更 · "+(p.dns_changed?"将更新解析版本":"解析版本保持不变"),"help"));
      if (p.dns_changed) {
        if(removed)content.append(el("p","原区域中的记录不会删除或迁移。未命中的查询可能改由父区域回答，或重新发往上游。请核对内部名称的转发范围。","zone-warning"));
        if(added)content.append(el("p","启用权威区域后，该范围内的缺失名称将由本地返回不存在，不再查询上游。","zone-warning"));
        if(!added&&!removed)content.append(el("p","请核对权威应答及缓存时限。","zone-note"));
        content.append(impactPanel(p.impact));
      }
      const diff=el("div");
      pageRows(diff,["操作","变更前","变更后"],p.changes,c=>[!c.before?"新增":!c.after?"删除":"修改",represent(c.before),represent(c.after)]);
      content.append(diff);
      const guard=new AbortController();
      let saving=false;
      const accepted=await new Promise(resolve=>{
        const submit=async()=>{
          if(!valid()||saving)return;
          saving=true;
          const buttons=[...dialog.querySelectorAll("button")];
          buttons.forEach(b=>b.disabled=true);
          try{
            requireBusinessWrite();
            const result=await submitRecordCommand({...cmd,token:p.token},p,signal,call,query);
            if(valid()){notice("区域配置已保存 · 业务版本 "+result.revision,true);dialog.close("ok");}
          }catch(err){
            if(!signal.aborted)notice(err.status===409?"配置已变更，请重新核对。编辑内容已保留。":err.message);
          }finally{saving=false;buttons.forEach(b=>b.disabled=false);}
        };
        const apply=hold?recordHoldButton("长按 3 秒确认",submit,guard.signal):button("确认保存",submit);
        apply.classList.add(change.action==="delete"?"danger":"primary");
        actions.append(button("取消",()=>dialog.close()),apply);dialog.append(content,actions);
        dialog.returnValue="";
        dialog.oncancel=e=>{if(saving)e.preventDefault();};
        dialog.addEventListener("close",()=>{guard.abort();resolve(dialog.returnValue==="ok");},{once:true});
        signal.addEventListener("abort",()=>dialog.close(),{signal:guard.signal,once:true});
      });
      if(!accepted||!valid())return;
      parent?.close();
      await refresh();
    } finally { if(pending===signal)pending=undefined; }
  }

  function filter(draw){
    const dialog=recordModal("筛选区域"),form=el("form",undefined,"form-grid");
    for(const [key,title,options] of [
      ["kind","区域类型",[...Object.entries(types),["reverse","全部反向区域"]]],["view","解析视图",views().map(([v,t])=>["v:"+v,t])],
      ["status","状态",[["on","启用"],["off","停用"]]],["project","项目",[...new Set(state.zones.map(z=>z.project).filter(Boolean))].sort().map(v=>[v,v])],
    ])form.append(recordSelect(title,key,[["","全部"],...options],list.filters[key]||""));
    const actions=el("div",undefined,"dialog-actions full");
    const submit=el("button","应用筛选","primary");submit.type="submit";
    actions.append(button("清除筛选",()=>{list.filters={};dialog.close();draw();}),submit);
    form.append(actions);dialog.append(form);
    form.onsubmit=e=>{e.preventDefault();list.filters=Object.fromEntries([...new FormData(form)].filter(([,v])=>v));dialog.close();draw();};
  }
  function bulk(ids){
    const dialog=recordModal("批量操作 "+ids.length+" 个区域"),body=el("div",undefined,"zone-buttons");
    for (const [key,label] of [["enable","启用"],["disable","停用"],["modify","修改信息"],["delete","删除"]]){
      body.append(button(label,()=>{
        if(key!=="modify")return save({action:key,ids},true);
        const form=el("form",undefined,"form-grid");
        for(const [k,text] of [["owner","负责人"],["project","项目"],["remark","备注"]]){
          const l=field(text,k,"","textarea",true),box=el("input",undefined,"record-selection");
          box.type="checkbox";box.name=k+"_set";
          const input=$("textarea",l);input.disabled=true;input.rows=1;
          box.onchange=()=>input.disabled=!box.checked;
          const line=el("div",undefined,"full zone-patch");
          line.append(box,l);form.append(line);
        }
        form.append(el("p","只修改勾选的字段，勾选后留空表示清除。","full help"),button("预览修改",()=>{
          const data=Object.fromEntries([...new FormData(form)].filter(([k])=>!k.endsWith("_set")));
          if(!Object.keys(data).length)throw Error("请选择要修改的字段");
          return save({action:key,ids,...data},true);
        },"primary"));
        body.replaceWith(form);
      },key==="delete"?"danger":""));
    }
    dialog.append(body);
  }
  function massInput(importing){
    const dialog=recordModal(importing?"导入区域":"批量新增区域");
    const input=el(importing?"input":"textarea");
    if(importing){input.type="file";input.accept=".json,application/json";}
    else{input.rows=8;input.placeholder="example.com\ndev.example.com\n192.168.10.0/24";}
    const view=recordSelect("解析视图","view",views(),"");
    dialog.append(el("p",importing?"按区域名称和视图合并，匹配时覆盖区域设置，保留区域以外的数据。":"每行一个正向区域名称或反向 CIDR，全部使用下方视图。","help"),input);
    if(!importing)dialog.append(view);
    const actions=el("div",undefined,"dialog-actions");
    actions.append(button("取消",()=>dialog.close()),button("预览变更",async()=>{
      let zones;
      if(importing){
        const f=input.files?.[0];if(!f||f.size>8*1024*1024)throw Error("请选择不超过 8 MB 的 JSON 文件");
        const data=JSON.parse(await f.text());
        if(!input.isConnected||!dialog.open)return;
        if(data.format!=="hmengine-dns-zones/1"||!Array.isArray(data.zones))throw Error("区域文件格式无效");
        zones=data.zones;
      }else{
        const names=input.value.split(/\r?\n/).map(n=>n.trim()).filter(Boolean);
        zones=names.map(name=>({name,view:$("select",view).value}));
      }
      if(!zones.length)throw Error("请提供区域");
      return save({action:importing?"import":"save",zones},true);
    },"primary"));
    dialog.append(actions);
  }

  function show(){
    if(state?.queryError){
      const error=panel("区域读取失败",[button("重新读取",()=>refresh())]);
      error.append(el("p",state.queryError,"zone-warning"));$("#content").append(error);return;
    }
    if(scope!==managementKey||account!==user||!list){
      scope=managementKey;account=user;list=desk.scopedList("zones",()=>createList("zones",columns));list.filters??={};
    }
    if(list.revision!==state.revision){list.selected.clear();list.revision=state.revision;}
    const can=businessEditable(),rows=state.zones||[],selected=list.selected;
    const box=panel("解析区域"),bar=$(".toolbar",box),controls=$(".actions",bar);
    box.classList.add("zone-panel","records-panel");
    const counts=el("div",undefined,"domain-counts"),heading=el("div",undefined,"domain-heading");
    heading.append($("h2",bar),counts);bar.prepend(heading);
    const search=searchBox("搜索区域、网段、负责人、项目或备注",list.search,v=>{list.search=v;resetPage();});
    const filterButton=button("筛选",()=>filter(resetPage));
    controls.append(search,filterButton);
    if(can)controls.append(button("添加区域",()=>zoneDialogs.editor(),"primary"));
    controls.append(button("选择列",()=>chooseRecordColumns(draw,list)),button("区域检查",()=>zoneDialogs.check()));
    const more=el("div",undefined,"zone-more");
    const menus=el("details"),summary=el("summary","更多操作");
    const menu=el("div",undefined,"zone-menu");
    const option=(text,fn)=>menu.append(button(text,()=>{menus.open=false;return fn();},"plain"));
    if(can){
      option("批量新增",()=>massInput(false));
      option("导入区域",()=>massInput(true));
    }
    let filtered=[],current=[];
    if(editable())option("导出区域",async()=>{
      const ids=selected.size?[...selected]:filtered.map(z=>z.id);
      if(!ids.length)throw Error("没有可导出的区域");
      DNSForms.download("hmengine-dns-zones.json",await query("export",{ids}));
    });
    option("已删除区域",()=>zoneDialogs.history());
    menus.append(summary,menu);more.append(menus);controls.append(more);
    document.addEventListener("pointerdown",e=>{if(!menus.contains(e.target)) menus.open=false;},{signal:pageController.signal});
    const hint=el("div",undefined,"zone-hint"),intro=el("details");
    intro.append(el("summary","何时需要创建解析区域？"),el("p","仅覆盖少数内网地址时，在「域名与记录」添加记录即可。完全接管一个域名及其子域名时，再创建权威区域。未配置的名称会返回不存在，不再向上游查询。"));
    const bulkBar=el("div",undefined,"zone-bulk"),area=el("div",undefined,"record-table");
    const pager=recordPager(draw,list);
    hint.append(intro);
    pager.element.setAttribute("aria-label","区域分页");
    const compact=el("div",undefined,"zone-compact");
    const order=recordSelect("排序","zone_sort",columns.map(c=>[c.key,c.label]),list.sort.key);
    const dir=button("",()=>sort(list.sort.key));
    order.onchange=()=>sort($("select",order).value);
    compact.append(order,dir);
    box.append(hint,bulkBar,compact,area,pager.element);$("#content").append(box);
    const collator=new Intl.Collator("zh-CN",{numeric:true,sensitivity:"base"});
    function resetPage(){list.page=1;draw();}
    function sort(key){
      list.sort={key,direction:list.sort.key===key&&list.sort.direction==="asc"?"desc":"asc"};
      try{desk.prefs.setItem(list.prefix+"sort",JSON.stringify(list.sort));}catch{}
      resetPage();
    }
    function value(z,k){
      if(k==="kind")return types[z.kind];
      if(k==="view")return z.view||"所有视图";
      if(k==="disabled")return z.disabled?1:0;
      return z[k]??"";
    }
    function cell(z,key){
      if(key==="name"){
        const div=el("div",undefined,"zone-name");
        div.append(link(z.name,()=>zoneDialogs.details(z)));
        if(z.network)div.append(el("small",z.network));return div;
      }
      if(key==="disabled")return el("span",z.disabled?"已停用":"启用","badge "+(z.disabled?"neutral":"good"));
      if(key==="kind")return el("span",types[z.kind],"badge "+(z.kind==="forward"?"":"zone-reverse"));
      if(key==="direct"||key==="children") return link(String(z[key]),()=>zoneDialogs.details(z,key==="direct"?1:2));
      if(key.endsWith("_at"))return recordTime(z[key]);
      return value(z,key)||"—";
    }
    function update(){
      const n=current.filter(z=>selected.has(z.id)).length;
      pager.selectAll.indeterminate=n>0&&n<current.length;
      pager.selectAll.checked=!!n&&n===current.length;
      pager.selectAll.disabled=!current.length;
      bulkBar.hidden=!selected.size;bulkBar.replaceChildren();
      if(!selected.size)return;
      const outside=selected.size-filtered.filter(z=>selected.has(z.id)).length;
      bulkBar.append(el("span","已选 "+selected.size+" 个区域"+(outside?" · 含筛选外 "+outside+" 个":"")),button("取消选择",()=>{selected.clear();draw();},"plain"));
      if(can)bulkBar.append(button("批量操作",()=>bulk([...selected])));
    }
    pager.selectAll.onchange=()=>{
      for(const z of current)if(pager.selectAll.checked)selected.add(z.id);else selected.delete(z.id);
      draw();
    };
    function draw(){
      const f=list.filters,term=list.search.trim().toLowerCase();
      filtered=rows.filter(z=>(!term||[z.name,z.network,z.owner,z.project,z.remark,z.created_by,z.view].some(v=>v?.toLowerCase().includes(term)))&&
        (!f.kind||f.kind===z.kind||f.kind==="reverse"&&z.kind!=="forward")&&(!f.view||f.view==="v:"+(z.view||""))&&(!f.project||z.project===f.project)&&(!f.status||(f.status==="off")===!!z.disabled));
      const {key,direction}=list.sort;
      dir.textContent=direction==="asc"?"升序 ↑":"降序 ↓"; $("select",order).value=key;
      filtered.sort((a,b)=>{
        const x=value(a,key),y=value(b,key);
        if((x==="")!==(y===""))return x===""?1:-1;
        return (direction==="asc"?1:-1)*(typeof x==="number"?x-y:collator.compare(x,y))||collator.compare(a.name,b.name);
      });
      const forward=rows.filter(z=>z.kind==="forward").length;
      counts.replaceChildren(el("span","共 "+rows.length+" 个"));
      for(const [label,n,criteria] of [["正向",forward,{kind:"forward"}],["反向",rows.length-forward,{kind:"reverse"}],["停用",rows.filter(z=>z.disabled).length,{status:"off"}]]){
        counts.append(link(label+" "+n,()=>{list.filters=criteria;resetPage();}));
      }
      if(term||Object.keys(f).length)counts.append(link("匹配 "+filtered.length+" · 重置",()=>{list.filters={};list.search=$("input",search).value="";resetPage();}));
      filterButton.textContent=Object.keys(f).length?"已筛选":"筛选";
      const total=Math.max(1,Math.ceil(filtered.length/list.size));
      list.page=Math.min(list.page,total);
      current=filtered.slice((list.page-1)*list.size,list.page*list.size);
      const fields=columns.filter(c=>list.visible.has(c.key));
      const grid=table(["",...fields.map(c=>recordSortHeader(c,sort,list.sort)),"操作"],current.map(z=>{
        const input=el("input",undefined,"record-selection");
        input.type="checkbox";input.checked=selected.has(z.id);input.setAttribute("aria-label","选择 "+z.name);
        input.onchange=()=>{if(input.checked)selected.add(z.id);else selected.delete(z.id);update();};
        const actions=el("div",undefined,"record-row-actions");
        if(can)actions.append(button("编辑",()=>zoneDialogs.editor(z)),button("复制",()=>zoneDialogs.editor(z,true)),
          button(z.disabled?"启用":"停用",()=>save({action:z.disabled?"enable":"disable",ids:[z.id]})),
          button("删除",()=>save({action:"delete",ids:[z.id]}),"danger"));
        else actions.append(button("详情",()=>zoneDialogs.details(z)));
        return [input,...fields.map(c=>cell(z,c.key)),actions];
      }));
      for(const th of grid.querySelectorAll("th:has(.record-sort-button)"))th.classList.add("record-sort-header");
      for(const row of grid.querySelectorAll("tbody tr")){
        fields.forEach((c,i)=>row.cells[i+1].dataset.label=c.label);
      }
      area.replaceChildren(grid);pager.update(total);update();
    }
    draw();
    const requested=jump;jump=null;
    if(requested&&requested.key===managementKey){
      const z=rows.find(z=>requested.id?z.id===requested.id:z.name===requested.name&&z.view===requested.view)
        || rows.find(z=>z.name===requested.name&&!z.view);
      if(z)zoneDialogs.details(z,requested.tab||0);
    }
  }
  function open(args){jump={...args,key:managementKey};navigate("zones");}
  return {show,open,types,clean,save,query,call,views,pagerFor,pageRows,link,represent};
})();
