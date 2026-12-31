// Copyright (c) 2026-2027 Hazx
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
  const views=()=>[["","所有视图"],...(state.views||[]).map(v=>[v.name,v.name+(v.disabled?"（停用）":"")])];
  const link=(text,action)=>button(text,action,"plain zone-link");
  // 关联查询中的条件转发目标是组名。带齐后缀和视图，在目标配置快照中核对唯一规则。
  function related(ref,from){
    const target=ref.target||ref.id;
    const page=ref.page||({"域名记录":"records","解析区域":"zones","解析视图":"views","域名屏蔽":"blocks",
      "条件转发":"routing","上游组":"routing","访问策略":"policies"})[ref.kind];
    if(!page||!target)return notice("缺少关联目标，请重新核对配置");
    const item={page,id:target,title:ref.name,from};
    if(page==="routing"){
      item.kind=ref.kind==="上游组"?"groups":"forwards";
      if(item.kind==="forwards")item.forward={suffix:ref.name,view:ref.view||"",group:target};
    }
    if(page==="policies")item.tab="domain";
    workspace.jump(item);
  }
  function selectionWarning(host,outside){
    if(outside)host.append(el("p","已选项目中有 "+outside+" 条在当前筛选范围外。请核对变更明细。","zone-warning"));
  }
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
  function pagerFor(key,draw,remember=false) {
    const prefix="hmengine-dns.zone."+key+".";
    const init=()=>({key:"detail-"+key,page:1,prefix,size:readRecordPageSize(prefix)});
    const pages=remember?desk.scopedList("detail-"+key,init):init();
    const pager=recordPager(draw,pages);
    pager.element.setAttribute("aria-label","明细分页");
    return [pages,pager];
  }
  // 固定窄列宽度，未指定宽度的文本列平分余量。列配置不变时翻页不重算。
  function layout(grid,widths,minText=104){
    const table=$("table",grid),group=el("colgroup");
    let min=0;
    for(const width of widths){
      const col=el("col");
      if(width)col.style.width=width+"px";
      group.append(col);min+=width||minText;
    }
    table.classList.add("rule-grid");
    table.style.setProperty("--rule-min",min+"px");
    table.prepend(group);
    return grid;
  }
  function totalLabel(total,matched,active,unit="个"){
    const label=el("span",active?"匹配 "+matched+"/"+total:"共 "+total+" "+unit,"rule-total");
    // 将命中数放在原总数位置，按最大位数留宽，避免窄屏多出一行统计。
    label.style.minWidth="calc(3em + "+(2*String(total).length)+"ch)";
    return label;
  }
  function listLayout(grid,fields,edit){
    const widths={kind:84,view:80,direct:80,children:72,priority:68,records:80,zones:80,group:106,
      owner:96,project:100,created_by:80,disabled:76,created_at:146,updated_at:146,expires_at:146,
      family:70,action:102,types:80,hits:82,last:146,target:132};
    return layout(grid,[36,...fields.map(f=>widths[f.key]),edit?248:74]);
  }
  // 区域与视图共用记录明细。输入立即作废旧请求，延迟只用于合并新条件。
  // 每个详情抽屉独立持有已访问页签，保留筛选、分页、展开项和推演输入。
  function detailTabs(dialog,tabs,host,labels,initial,draw){
    const panes=new Map(),heading=$(".dialog-heading",dialog);
    const resize=new ResizeObserver(()=>{
      if(dialog.open&&heading.isConnected)tabs.style.setProperty("--detail-heading",heading.offsetHeight+"px");
    });
    resize.observe(heading);
    dialog.addEventListener("close",()=>resize.disconnect(),{once:true});
    host.classList.add("rule-tabs-content");
    let current;
    function show(index){
      if(!tabs.isConnected||!dialog.open||current?.index===index)return;
      if(current){
        current.top=dialog.scrollTop;
        current.body.hidden=true;
        if(current.footer)current.footer.hidden=true;
      }
      [...tabs.children].forEach((b,i)=>b.setAttribute("aria-pressed",String(i===index)));
      if(!panes.has(index)){
        const body=el("div",undefined,"rule-tab-pane");
        host.append(body);
        const footer=el("div",undefined,"dialog-actions drawer-footer");
        draw(index,body,footer,show);
        if(footer.childElementCount)dialog.append(footer);
        panes.set(index,{index,body,footer,top:0});
      }
      current=panes.get(index);
      current.body.hidden=false;current.footer.hidden=false;
      dialog.scrollTop=current.top;
      if(panes.size>1)interactions.fade(current.body);
    }
    labels.forEach((text,i)=>tabs.append(button(text,()=>show(i))));
    show(labels[initial]?initial:0);
  }
  function leaveRetry(dialog,host){
    if(host.contains(document.activeElement)&&document.activeElement.closest(".detail-retry")){
      const target=$('.zone-tabs button[aria-pressed="true"]',dialog)||$(".dialog-close",dialog);
      target?.focus({preventScroll:true});
    }
  }
  // 慢请求的等待和失败只占用所属页签，不能在用户切走后弹出旧错误。
  function detailBlock(host,render){
    const dialog=host.closest("dialog"),owner=managementKey,scope=new AbortController();
    const stop=()=>scope.abort(),life=pageController.signal;
    dialog.addEventListener("close",stop,{once:true,signal:scope.signal});
    life.addEventListener("abort",stop,{once:true,signal:scope.signal});
    function current(){return !scope.signal.aborted&&managementKey===owner&&dialog.open&&host.isConnected;}
    async function load(){
      if(!current())return;
      leaveRetry(dialog,host);
      const content=el("div"),skeleton=el("div");
      ui.detailLoading(skeleton);
      host.replaceChildren(skeleton,content);
      host.setAttribute("aria-busy","true");
      try{
        await render(content,scope.signal);
        if(!current())return;
        skeleton.remove();
        if(content.getClientRects().length)interactions.fade(content);
      }catch(e){
        if(current()&&e.name!=="AbortError")ui.detailError(host,e.message,load);
      }finally{if(current())host.removeAttribute("aria-busy");}
    }
    load();
  }
  // 历史接口按 more 指示下一页。翻页只在成功后前进，当前页的恢复操作在等待期间冻结。
  function historyPager(host,readPage,drawPage){
    const dialog=host.closest("dialog"),owner=managementKey,life=pageController.signal;
    const area=el("div"),status=el("div"),bar=el("div",undefined,"dialog-actions");
    const previous=button("上一页",()=>load(page-1)),next=button("下一页",()=>load(page+1)),label=el("span");
    let page=0,more=false,pending=false;
    const scope=new AbortController(),stop=()=>scope.abort();
    life.addEventListener("abort",stop,{once:true,signal:scope.signal});
    dialog.addEventListener("close",stop,{once:true,signal:scope.signal});
    const current=()=>!scope.signal.aborted&&managementKey===owner&&host.isConnected&&dialog.open;
    function lock(value){
      pending=area.inert=value;
      previous.disabled=value||page<=1;next.disabled=value||!more;
      area.setAttribute("aria-busy",String(value));
    }
    async function load(target){
      if(!current()||pending||target<1||(page&&target>page&&!more))return;
      leaveRetry(dialog,status);
      const origin=bar.contains(document.activeElement)?document.activeElement:null;
      lock(true);status.replaceChildren();
      if(!page)ui.detailLoading(area);
      try{
        const info=await readPage(target,scope.signal);
        if(!current())return;
        if(page&&target>page&&!info.items.length){more=false;return;}
        const visible=el("div");
        drawPage(visible,info);
        area.replaceChildren(visible);
        if(page&&!host.closest("[hidden]"))dialog.scrollTop=0;
        page=target;more=!!info.more;
        label.textContent="第 "+page+" 页";
        bar.hidden=false;
        if(area.getClientRects().length)interactions.fade(visible);
      }catch(e){
        if(!current()||e.name==="AbortError")return;
        if(!page)area.replaceChildren();
        ui.detailError(status,e.message,()=>load(target));
      }finally{
        if(current()){
          lock(false);
          if(origin&&document.activeElement===document.body&&!host.closest("[hidden]")){
            const focus=origin.disabled?(origin===next?previous:next):origin;
            if(!focus.disabled)focus.focus({preventScroll:true});
          }
        }
      }
    }
    bar.hidden=true;
    bar.append(previous,label,next);host.append(status,area,bar);
    load(1);
  }
  function detailList(body,key,criteria,query,paint){
    const area=el("div",undefined,"rule-detail-list"),message=el("div",undefined,"rule-result-message");
    const [pages,pager]=pagerFor(key,()=>request());
    const owner=managementKey,dialog=body.closest("dialog"),life=pageController.signal;
    const error=el("span"),retry=button("重新读取",()=>request());
    message.setAttribute("role","status");message.hidden=true;
    message.append(error,retry);body.append(message,area,pager.element);
    let task,timer;
    function cancel(){clearTimeout(timer);task?.abort();}
    dialog.addEventListener("close",cancel,{once:true});
    function request(wait=0){
      cancel();
      const ctrl=task=new AbortController();
      const current=()=>ctrl===task&&!ctrl.signal.aborted&&!life.aborted&&managementKey===owner&&body.isConnected&&dialog.open;
      const args={...criteria(),page:pages.page,size:pages.size};
      if(message.contains(document.activeElement))$(".zone-tabs button[aria-pressed=true]",dialog)?.focus({preventScroll:true});
      message.hidden=true;
      area.inert=true;area.setAttribute("aria-busy","true");
      pager.busy(true);
      timer=setTimeout(async()=>{
        if(!current())return;
        try{
          const data=await query("records",args,ctrl.signal);
          if(!current())return;
          const n=Math.max(1,Math.ceil(data.total/pages.size));
          if(pages.page>n){pages.page=n;request();return;}
          const grid=paint(data);
          listMotion.replace(area,grid,pages,undefined,args);
          pager.element.hidden=false;pager.update(n);area.inert=false;
        }catch(e){
          if(!current())return;
          if(!$("table",area))area.replaceChildren();
          error.textContent="读取失败，以下内容不可操作。"+e.message;
          message.hidden=false;pager.element.hidden=true;
        }finally{
          if(current())area.removeAttribute("aria-busy");
        }
      },wait);
    }
    ui.detailLoading(area);
    request();
    return ()=>{pager.busy(false);pages.page=1;request(200);};
  }
  function pageRows(host,headers,items,render,key="detail") {
    const [pages,pager]=pagerFor(key,draw);
    const content=el("div");
    function draw(){
      const offset=(pages.page-1)*pages.size;
      listMotion.replace(content,table(headers,items.slice(offset,offset+pages.size).map(render)),pages);
      pager.update(Math.max(1,Math.ceil(items.length/pages.size)));
    }
    draw();host.replaceChildren(content);
    if(items.length>25)host.append(pager.element);
  }
  // 四类配置列表共用全量匹配结果。分页、筛选和已选集合的范围彼此独立。
  function listControls({list,rows,pager,search,filter,draw,criteria,clear,subject,describe,batchActions,download,defaults=[]}){
    const chips=el("div",undefined,"zone-filters"),bulk=el("div");
    const {selected}=list;
    let matched=[],visible=[],inside=new Set(),active=false;
    const reset=()=>{list.page=1;draw();};
    function clearSearch(){
      list.search="";
      $("input",search).value="";
    }
    function clearAll(){clearSearch();clear();reset();}
    function exportItems(items){
      if(!items.length)throw Error("没有可导出的"+subject);
      return download(items);
    }
    const exportButton=editable()?button("",()=>exportItems(active?matched:rows.concat(defaults))):null;
    // 勾选时只有选择栏提供导出，取消选择后再把全量或筛选导出放回原位。
    const exportSlot=document.createComment("导出");
    function review(){
      const dialog=recordModal("已选"+subject),body=el("div",undefined,"zone-details");
      const [view,controls]=pagerFor("selected-"+list.key,render);
      const content=el("div"),caption=el("p",undefined,"help");
      controls.element.setAttribute("aria-label","已选"+subject+"分页");
      body.append(caption,content,controls.element);dialog.append(body);
      function render(){
        const picked=rows.filter(v=>selected.has(v.id));
        if(!picked.length){dialog.close();return;}
        const pages=Math.max(1,Math.ceil(picked.length/view.size));
        view.page=Math.min(view.page,pages);
        const offset=(view.page-1)*view.size;
        caption.textContent="已选 "+picked.length+" 条 · 移除选择不会删除配置";
        const pageIDs=new Set(visible.map(v=>v.id));
        const items=picked.slice(offset,offset+view.size).map(v=>[
          describe(v),!inside.has(v.id)?"筛选外":pageIDs.has(v.id)?"当前页":"其他页",
          button("移除选择",()=>{selected.delete(v.id);draw();render();},"plain")
        ]);
        listMotion.replace(content,table([subject,"范围","操作"],items),view);controls.update(pages);
      }
      render();
    }
    function update(){
      const here=visible.filter(v=>selected.has(v.id)).length;
      pager.selectAll.indeterminate=here>0&&here<visible.length;
      pager.selectAll.disabled=!visible.length;
      pager.selectAll.checked=here>0&&here===visible.length;
      const count=selected.size;
      if(exportButton){
        if(count)exportButton.replaceWith(exportSlot);
        else exportSlot.replaceWith(exportButton);
        const total=active?matched.length:rows.length+defaults.length;
        exportButton.textContent="导出"+(active?"筛选结果":"全部")+" · "+total+" 条"+
          (!active&&defaults.length?"（含 "+defaults.length+" 条默认策略）":"");
        exportButton.disabled=!total;
      }
      if(!count)return interactions.bar(bulk);
      const beyond=[...selected].filter(id=>!inside.has(id));
      const actions=batchActions([...selected],beyond.length),choices=[];
      const extra=inside.size-(count-beyond.length);
      if(inside.size&&(beyond.length||extra)){
        const matchActions=recordMatchActions(inside.size,beyond.length,append=>{
          if(!append)selected.clear();
          for(const id of inside)selected.add(id);
          draw();
        });
        // 匹配项已经全部勾选时，只需提供移除筛选外项目的选项。
        choices.push(...(extra?matchActions:matchActions.slice(0,1)));
      }
      if(editable())actions.push(button("导出已选 · "+count+" 条",()=>exportItems(rows.filter(v=>selected.has(v.id)))));
      interactions.bar(bulk,ui.batch({count,noun:subject,offPage:count-here,outside:beyond.length,actions,choices,view:review,
        removeOutside:()=>{for(const id of beyond)selected.delete(id);draw();},
        clear:()=>{selected.clear();draw();}
      }));
    }
    function display(grid,filtered,current){
      matched=filtered;visible=current;inside=new Set(filtered.map(v=>v.id));
      const conditions=criteria().filter(item=>item.value).map(item=>({label:item.label,remove:()=>{item.remove();reset();}}));
      if(list.search.trim())conditions.unshift({label:"搜索 · "+list.search.trim(),remove:()=>{clearSearch();reset();}});
      active=conditions.length>0;
      interactions.bar(chips,ui.chips(filter,conditions,clearAll));
      if(!matched.length)ui.empty(grid,active?"没有符合条件的"+subject:"尚未配置"+subject,active?button("清除筛选",clearAll):undefined);
      update();
    }
    pager.selectAll.onchange=()=>{
      for(const v of visible)if(pager.selectAll.checked)selected.add(v.id);else selected.delete(v.id);
      draw();
    };
    return {bulk,chips,display,update,exportButton};
  }
  function filterItems(filters,labels,format){
    return Object.entries(filters||{}).filter(([,v])=>v).map(([key,value])=>({
      value,label:labels[key]+" · "+format(key,value),remove:()=>{delete filters[key];}
    }));
  }
  function represent(z) {
    if (!z) return "—";
    const cfg = z.soa;
    return [z.name,z.view||"所有视图",z.disabled?"停用":"启用",z.owner,z.project,z.remark,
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
        if(!show)return interactions.bar(body);
        const content=el("div");
        pageRows(content,["名称","视图","说明"],rows,r=>[r.name,r.view||"所有视图",r.detail]);
        interactions.bar(body,content);
      });
      toggle.setAttribute("aria-expanded","false");
      controls.append(toggle);
    }
    root.append(controls,body);
    for(const b of controls.children)if(b.textContent.startsWith("未命中去向"))b.click();
    return root;
  }
  async function save(change,hold=false,outside=0) {
    requireBusinessWrite();
    const signal=pageController.signal, owner=user, group=managementKey, old=state;
    if (pending&&!pending.aborted) return notice("请等待当前区域操作完成");
    const parent=motion.top(),origin=parent?.querySelector("#edit-fields>*")||parent?.firstElementChild;
    const valid=()=>!signal.aborted && group===managementKey && owner===user && old===state && page==="zones";
    pending=signal;
    try{
      const cmd={...change,id:newID(),expected:old.revision};
      const p=await collaboration.preview(call,cmd,signal,state);
      if(!valid()||motion.top()!==parent||(parent&&!origin?.isConnected))return;
      if(!p.changes?.length)return notice("区域配置没有变化");
      const dialog=recordModal("区域变更预览",true,"wide");
      const content=el("div",undefined,"zone-preview"),actions=el("div",undefined,"dialog-actions");
      const added=p.changes.some(c=>c.after&&!c.after.disabled&&(!c.before||c.before.disabled||c.before.name!==c.after.name||c.before.view!==c.after.view));
      const removed=p.changes.some(c=>c.before&&!c.before.disabled&&(!c.after||c.after.disabled||c.before.name!==c.after.name||c.before.view!==c.after.view));
      content.append(el("p","共 "+p.changes.length+" 项变更 · "+(p.dns_changed?"将更新解析版本":"解析版本保持不变"),"help"));
      selectionWarning(content,outside);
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
        const verb=({delete:"删除区域",enable:"启用区域",disable:"停用区域",import:"导入区域",restore:"恢复区域",modify:"修改区域信息",save:hold?"批量新增区域":"保存区域"})[change.action]||"应用区域变更";
        const apply=hold||p.high_risk?recordHoldButton("长按 3 秒"+verb,submit,guard.signal):button("确认"+verb,submit);
        apply.classList.add(change.action==="delete"?"danger":"primary");
        actions.append(button("取消",()=>dialog.close()),apply);dialog.append(content,actions);
        dialog.returnValue="";
        dialog.oncancel=e=>{if(saving)e.preventDefault();};
        dialog.addEventListener("close",()=>{guard.abort();resolve(dialog.returnValue==="ok");},{once:true});
        signal.addEventListener("abort",()=>dialog.close(),{signal:guard.signal,once:true});
      });
      if(!accepted||!valid())return;
      if(parent && motion.top()===parent && origin?.isConnected){
        parent.close();ui.closeDrawers();
      }
      await listMotion.commit(p.changes);
    } finally { if(pending===signal)pending=undefined; }
  }

  function filter(draw,trigger){
    const dialog=recordModal("筛选区域"),form=el("form",undefined,"form-grid");
    ui.filterSummary(dialog,trigger);
    for(const [key,title,options] of [
      ["kind","区域类型",[...Object.entries(types),["reverse","全部反向区域"]]],["view","解析视图",views().map(([v,t])=>["v:"+v,t])],
      ["status","状态",[["on","启用"],["off","停用"]]],["project","项目",[...new Set(state.zones.map(z=>z.project).filter(Boolean))].sort().map(v=>[v,v])],
    ])form.append(recordSelect(title,key,[["","全部"],...options],list.filters[key]||""));
    const actions=el("div",undefined,"dialog-actions full");
    const submit=el("button","应用筛选","primary");submit.type="submit";
    actions.append(button("清除筛选",()=>{list.filters={};dialog.close();draw();}),submit);
    form.append(actions);dialog.append(ui.drawerForm(form));
    form.onsubmit=e=>{e.preventDefault();list.filters=Object.fromEntries([...new FormData(form)].filter(([,v])=>v));dialog.close();draw();};
  }
  function bulk(ids,outside){
    const dialog=recordModal("批量操作 "+ids.length+" 个区域",false,"center"),body=el("div",undefined,"zone-buttons");
    for (const [key,label] of [["enable","启用"],["disable","停用"],["modify","修改信息"],["delete","删除"]]){
      body.append(button(label,()=>{
        if(key!=="modify")return save({action:key,ids},true,outside);
        const edit=recordModal("批量修改区域信息"),form=el("form",undefined,"form-grid");
        for(const [k,text] of [["owner","负责人"],["project","项目"],["remark","备注"]]){
          const l=field(text,k,"","textarea",true),box=el("input",undefined,"record-selection");
          box.type="checkbox";box.name=k+"_set";
          const input=$("textarea",l);input.disabled=true;input.rows=1;
          box.onchange=()=>input.disabled=!box.checked;
          const line=el("div",undefined,"full zone-patch");
          line.append(box,l);form.append(line);
        }
        form.append(el("p","只修改勾选的字段，勾选后留空表示清除。","full help"));
        const actions=el("div",undefined,"dialog-actions");
        actions.append(button("取消",()=>edit.close()),button("预览修改",()=>{
          const data=Object.fromEntries([...new FormData(form)].filter(([k])=>!k.endsWith("_set")));
          if(!Object.keys(data).length)throw Error("请选择要修改的字段");
          return save({action:key,ids,...data},true,outside);
        },"primary"));
        edit.append(form,actions);
        ui.drawerDraft(edit);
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
    ui.drawerDraft(dialog);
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
    const filterButton=button("筛选",()=>filter(resetPage,filterButton));
    controls.append(search,filterButton);
    if(can)controls.append(button("添加区域",()=>zoneDialogs.editor(),"primary"));
    controls.append(columnButton(draw,list),button("区域检查",()=>zoneDialogs.check()));
    let filtered=[],current=[];
    const pager=recordPager(draw,list);
    const shared=listControls({
      list,rows,pager,search,filter:filterButton,draw,subject:"区域",
      describe:z=>[z.name,z.network,z.view||"所有视图"].filter(Boolean).join(" · "),
      criteria:()=>filterItems(list.filters,{kind:"区域类型",view:"视图",status:"状态",project:"项目"},(k,x)=>
        k==="view"?x.slice(2)||"所有视图":k==="status"?(x==="on"?"启用":"停用"):k==="kind"?(types[x]||"全部反向区域"):x),
      clear:()=>{list.filters={};},
      batchActions:(ids,outside)=>can?[button("批量操作",()=>bulk(ids,outside))]:[],
      download:async items=>DNSForms.download("hmengine-dns-zones.json",await query("export",{ids:items.map(v=>v.id)}))
    });
    const menu=[];
    if(can)menu.push(button("批量新增区域",()=>massInput(false)),button("导入区域",()=>massInput(true)));
    if(shared.exportButton)menu.push(shared.exportButton);
    menu.push(button("已删除区域",()=>zoneDialogs.history()));
    controls.append(ui.more(menu));
    const hint=el("div",undefined,"zone-hint"),intro=el("details");
    intro.append(el("summary","何时需要创建解析区域？"),el("p","仅覆盖少数内网地址时，在「域名与记录」添加记录即可。完全接管一个域名及其子域名时，再创建权威区域。未配置的名称会返回不存在，不再向上游查询。"));
    const area=el("div",undefined,"record-table");
    hint.append(el("strong","权威区域内未命中的名称由本地回答，不再向上游查询。"),intro);
    pager.element.setAttribute("aria-label","区域分页");
    const compact=el("div",undefined,"zone-compact");
    const order=recordSelect("排序","zone_sort",columns.map(c=>[c.key,c.label]),list.sort.key);
    const dir=button("",()=>sort(list.sort.key));
    order.onchange=()=>sort($("select",order).value);
    compact.append(order,dir);
    box.append(hint,shared.chips,compact,area,pager.element);
    $("#content").append(ui.batchRegion(box,shared.bulk));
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
      if(key==="disabled")return el("span",z.disabled?"停用":"启用","badge "+(z.disabled?"neutral":"good"));
      if(key==="kind")return el("span",types[z.kind],"badge "+(z.kind==="forward"?"":"zone-reverse"));
      if(key==="direct"||key==="children") return link(String(z[key]),()=>zoneDialogs.details(z,key==="direct"?1:2));
      if(key.endsWith("_at"))return recordTime(z[key]);
      return value(z,key)||"—";
    }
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
      counts.replaceChildren(totalLabel(rows.length,filtered.length,term||Object.keys(f).length),el("span","全部区域","rule-scope"));
      for(const [label,n,criteria] of [["正向",forward,{kind:"forward"}],["反向",rows.length-forward,{kind:"reverse"}],["停用",rows.filter(z=>z.disabled).length,{status:"off"}]]){
        counts.append(link(label+" "+n.toLocaleString(),()=>{list.filters={...list.filters,...criteria};resetPage();}));
      }
      const total=Math.max(1,Math.ceil(filtered.length/list.size));
      list.page=Math.min(list.page,total);
      current=filtered.slice((list.page-1)*list.size,list.page*list.size);
      const fields=columns.filter(c=>list.visible.has(c.key));
      const grid=table(["",...fields.map(c=>recordSortHeader(c,sort,list.sort)),"操作"],current.map(z=>{
        const input=el("input",undefined,"record-selection");
        input.type="checkbox";input.checked=selected.has(z.id);input.setAttribute("aria-label","选择 "+z.name+" · "+(z.view||"所有视图"));
        input.onchange=()=>{if(input.checked)selected.add(z.id);else selected.delete(z.id);shared.update();};
        const actions=el("div",undefined,"record-row-actions");
        if(can)actions.append(button("编辑",()=>zoneDialogs.editor(z)),button("复制为新区域",()=>zoneDialogs.editor(z,true)),
          button(z.disabled?"启用":"停用",()=>save({action:z.disabled?"enable":"disable",ids:[z.id]})),
          button("删除",()=>save({action:"delete",ids:[z.id]}),"danger"));
        else actions.append(button("详情",()=>zoneDialogs.details(z)));
        return [input,...fields.map(c=>cell(z,c.key)),actions];
      }));
      for(const th of grid.querySelectorAll("th:has(.record-sort-button)"))th.classList.add("record-sort-header");
      for(const row of grid.querySelectorAll("tbody tr")){
        fields.forEach((c,i)=>row.cells[i+1].dataset.label=c.label);
      }
      listLayout(grid,fields,can);
      listMotion.replace(area,grid,list,current);pager.update(total);shared.display(grid,filtered,current);
    }
    draw();
    const requested=jump;jump=null;
    if(requested&&requested.key===managementKey){
      const z=rows.find(z=>requested.id?z.id===requested.id:z.name===requested.name&&z.view===requested.view)
        || rows.find(z=>z.name===requested.name&&!z.view);
      if(z)zoneDialogs.details(z,requested.tab||0);
    }
  }
  // 以旧结果在当前视口内的高度占位，避免清空结果导致滚动位置回退。
  function invalidateResult(host, action="推演匹配") {
    if (!host.firstChild || host.firstElementChild?.classList.contains("simulation-stale")) return;
    const rect=host.getBoundingClientRect();
    const bottom=host.closest("dialog")?.getBoundingClientRect().bottom??innerHeight;
    const placeholder=el("div",undefined,"simulation-stale");
    placeholder.setAttribute("role","status");
    placeholder.style.minHeight=Math.max(0,Math.min(rect.height,bottom-rect.top))+"px";
    placeholder.append(el("p","条件已改变，请重新点击【"+action+"】查看结果。","help"));
    host.replaceChildren(placeholder);
  }
  function open(args){jump={...args,key:managementKey};navigate("zones");}
  return {show,open,types,clean,save,query,call,views,pagerFor,pageRows,layout,listLayout,totalLabel,detailTabs,detailBlock,historyPager,detailList,link,related,selectionWarning,represent,listControls,filterItems,invalidateResult};
})();
