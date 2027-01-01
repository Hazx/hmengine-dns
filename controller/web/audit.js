// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

"use strict";

// 读取失败时留住原列表和当前位置，仅允许从当前条件重试。
function listReadError(host,message,retry){
  const bar=el("div");bar.setAttribute("role","alert");
  bar.append(el("span",message));
  if(retry)bar.append(button("重新读取",retry));
  host.replaceChildren(bar);
}

const auditPage=(()=>{
  const tabs={all:"全部操作",business:"业务变更",node:"节点操作",login:"登录审计",backup:"备份与恢复"};
  const categories={record:"域名记录",common:"常用记录",block:"域名屏蔽",routing:"上游与转发",zone:"解析区域",view:"解析视图",policy:"访问策略",node:"节点操作",login:"登录审计",backup:"备份与恢复",business:"全局配置"};
  const actions={rrset:"记录集设置",create:"新增",edit:"修改",update:"更新",save:"保存",copy:"复制",delete:"删除",enable:"启用",disable:"停用",import:"导入",export:"导出",restore:"历史恢复",recover:"回收站恢复",undelete:"回收站恢复",purge:"彻底删除",expire:"调整有效期",expiry:"调整到期时间",replace:"批量替换",owner:"变更负责人",project:"变更项目",bind:"关联",relink:"迁移关联",unlink:"解除关联",merge:"合并",retention:"保留设置",recycle_restore:"回收站恢复",recycle_retention:"回收站设置",recycle_purge:"清空回收站",order:"调整顺序",reorder:"调整优先级",migrate:"迁移",modify:"修改属性",address:"替换地址",ttl:"调整 TTL",update_source:"更新来源",batch_enable:"启用批次",batch_disable:"停用批次",batch_purge:"清理批次",batch_undo:"撤销批次",source:"维护来源",category:"维护分类",source_default:"修改默认访问动作",default:"修改默认动作",disable_all:"全部停用",refresh:"重载解析数据",pause:"暂停服务",resume:"恢复服务",maintenance:"进入维护",clear:"清理缓存",switch:"主备切换",diagnose:"解析诊断",login:"登录",logout:"主动退出",limit:"登录限流",permission:"权限拒绝",manual:"立即备份",auto:"定时备份",download:"下载",settings:"修改备份计划",voter:"调整集群成员"};
  const named={...storageUI.names,"ha.cancel":"取消主备交接","ha.resume":"续接主备交接","raft.join":"添加非投票成员","raft.promote":"提升投票资格","raft.transfer":"转移领导权","raft.remove":"移除 Raft 成员","raft.replace":"替换 Raft 成员","backup.pre":"恢复前安全备份","backup.verify":"校验备份","backup.protect":"保护备份","backup.unprotect":"解除备份保护","backup.scan":"扫描备份目录","backup.repair":"修复备份索引","backup.note":"修改备份备注","backup.zip":"批量下载备份","backup.report":"导出备份差异","recycle.cleanup":"自动清理回收站","state.replace":"更新配置","routing.test":"测试上游","routing.refresh":"刷新引导缓存","routing.update":"修改上游与转发配置","maintenance.resume":"维护到期自动恢复","backup.restore":"恢复全局备份","audit.export":"导出审计记录","audit.restore":"恢复历史配置","record.restore":"历史恢复","node.refresh":"重载解析数据"};
  const risks={normal:"普通",important:"重要",high:"高风险"};
  const sources={web:"Web 管理",auto:"自动任务",system:"系统内部",internal:"内部接口",api:"自动化接口"};
  const results={cancelled:"已取消",partial:"部分完成",errors:"失败、拒绝及超时",success:"成功",failed:"失败",running:"执行中",unknown:"待核对",timeout:"超时",denied:"已拒绝",skipped:"未执行"};
  const columns=[["created_at","操作时间",2],["actor","操作人",2],["category","操作分类",1],["action","操作内容",2],["object","操作对象",2],["ip","来源 IP"],["node","执行节点",1],["source","操作来源"],["count","影响数量",1],["revision","业务版本"],["dns","解析版本"],["duration","操作耗时"],["risk","风险等级"],["result","执行结果",2],["id","操作 ID"]].map(([key,label,n])=>({key,label,initial:!!n,required:n===2}));
  const windows={"3600":"最近 1 小时","21600":"最近 6 小时","86400":"最近 24 小时","604800":"最近 7 天","2592000":"最近 30 天",all:"全部保留期",custom:"自定义时间"};
  const labels={actor:"操作人",category:"操作分类",action:"操作动作",risk:"风险等级",result:"执行结果",source:"操作来源",ip:"来源 IP / CIDR",min:"最少影响数量",max:"最多影响数量",low:"最低业务版本",high:"最高业务版本",start:"开始时间",end:"结束时间"};
  const dictionaries={category:categories,action:actions,risk:risks,result:results,source:sources};
  const result=r=>nodeFlag(results[r.result]||"待核对",r.result==="success"?"good":["failed","denied","timeout"].includes(r.result)?"bad":"warn");
  const risk=r=>nodeFlag(risks[r.risk]||"普通",r.risk==="high"?"bad":r.risk==="important"?"warn":"normal");
  const title=r=>{
    if(r.action==="expire")return "会话到期";
    if(Object.hasOwn(named,r.action))return named[r.action];
    const action=r.action.split(".").at(-1);
    return Object.hasOwn(actions,action)?actions[action]:"配置变更";
  };
  const count=r=>Math.max(r.affected||0,r.count||0);
  let list,account,filter={},node="",scope="",tab="all",period="86400",ticket="",focus="",loadNow;
  function clear(){list=account=loadNow=undefined;filter={};node=scope=ticket=focus="";period="86400";tab="all";}
  function setup(){
    if(account===user&&list)return;
    clear();account=user;scope=managementKey||managementGroups[0]?.key||"";
    list=createList("audit",columns.filter(v=>editable()||v.key!=="ip"));
    try{const choice=desk.prefs.getItem(list.prefix+"tab");if(Object.hasOwn(tabs,choice))tab=choice;}catch{}
  }
  function go(name="",id="",searchOnly=false,group=""){
    setup();
    const owner=group?managementGroups.find(x=>x.key===group):managementGroups.find(x=>x.members.includes(name));
    if(group&&!owner)return notice("原管理对象无法访问，不能核对这条审计记录");
    node=name;scope=owner?.key||managementKey||"";
    focus=searchOnly?"":id;filter={};period=id?"all":"86400";list.search=id;list.page=1;
    tab=id||nodes.backends.some(n=>n.name===name)?"all":"node";
    for(const dlg of document.querySelectorAll("dialog[open]"))dlg.close();
    navigate("audit");
  }
  const call=(mode,args={},signal,file=false)=>api("/api/audit",{method:"POST",body:JSON.stringify({mode,group:scope,snapshot:ticket,...args}),signal},file);
  function conditions(){
    const f={...filter,search:list.search.trim()};
    if(period==="custom"){
      if(f.start)f.from=expirySeconds(f.start)*1000;
      if(f.end)f.to=expirySeconds(f.end)*1000+59999;
    }else if(period!=="all")f.from=Date.now()-Number(period)*1000;
    delete f.start;delete f.end;
    return f;
  }
  function filters(reset,custom,trigger,search,context){
    const d=recordModal("筛选操作记录"),form=el("form"),grid=el("div",undefined,"form-grid");
    const fields=Object.keys(labels).filter(key=>key!=="start"&&key!=="end");
    if(custom)fields.unshift("start","end");
    for(const key of fields){
      if(key==="ip"&&!editable())continue;
      const text=labels[key];
      const dict=dictionaries[key];
      if(dict)grid.append(recordSelect(text,key,[["","全部"],...Object.entries(dict)],filter[key]||""));
      else{
        const type=["min","max","low","high"].includes(key)?"number":["start","end"].includes(key)?"datetime-local":"text";
        const control=field(type==="datetime-local"?text+"（北京时间）":text,key,filter[key]??"",type);
        if(type==="number")$("input",control).min="0";
        grid.append(control);
      }
    }
    const draft=ui.filterDraft(d,trigger,grid,search,list,context);
    form.append(grid,draft.actions());d.append(form);
    if(custom){
      const {start,end}=form.elements;
      const clearDates=()=>{ui.valid(start);ui.valid(end);};
      start.oninput=end.oninput=clearDates;
      start.focus({preventScroll:true});
      start.scrollIntoView({block:"nearest"});
    }
    form.onsubmit=e=>{
      e.preventDefault();const next={};
      for(const [k,v] of new FormData(form))if(v.trim())next[k]=["min","max","low","high"].includes(k)?Number(v):v.trim();
      if(custom&&!next.start&&!next.end&&!draft.resetRequested&&period!=="custom")return ui.invalid(form.elements.start,"请指定开始或结束时间");
      if(custom&&next.start&&next.end&&next.start>next.end)return ui.invalid(form.elements.end,"开始时间不能晚于结束时间");
      if(custom)period=next.start||next.end?"custom":"86400";
      filter=next;draft.commit();reset();
    };
  }
  function select(title,entries,value,change){
    const x=el("select");x.setAttribute("aria-label",title);
    for(const [id,name] of entries)x.add(new Option(name,id));
    x.value=value;x.onchange=()=>change(x.value);return x;
  }
  function nodeMenu(reset){
    const g=managementGroups.find(v=>v.key===scope);
    const names=[...new Set([...(g?.members||[]),...nodes.gateways.map(x=>x.name)])];
    return select("执行节点",[["","全部节点"],["controller","当前控制器"],...names.map(n=>[n,n])],node,v=>{node=v;reset();});
  }
  async function storage(){
    const d=recordModal("审计存储状态"),area=el("div",undefined,"au-storage");
    d.append(el("p","控制器操作和登录审计共用 events.db，展示的文件大小包含 WAL。","help"),area);
    area.append(el("div",undefined,"dx-shimmer"));
    const data=await call("info",{},pageController.signal);
    if(!area.isConnected)return;
    area.replaceChildren();
    for(const v of data){
      const part=el("section");part.append(el("h3",v.name));
      if(v.error)part.append(el("p",v.error,"zone-warning"));
      else part.append(detailFacts([["磁盘占用",nodeCapacity(v.bytes)],["记录数 / 上限",v.count+" / "+v.max_entries],["保留期限",v.retention_hours+" 小时"],["待转存 / 上限",v.pending==null?"—":v.pending+" / "+v.max_pending],["最早记录",at(v.first)],["最新记录",at(v.last)],["上次成功清理",at(v.last_cleanup)],["存储状态",v.transfer_error||v.cleanup_error||"正常"]]));
      if(v.sqlite_version)part.append(el("p","SQLite "+v.sqlite_version,"help"));
      if(v.queue)part.append(detailFacts(storageUI.queueFields(v.queue)));
      area.append(part);
    }
  }
  function exportLogs(total,keys=[...list.selected],single=false){
    const d=recordModal("导出审计记录",single,"center"),bar=el("div",undefined,"dialog-actions"),grid=el("div",undefined,"form-grid");
    const format=recordSelect("文件格式","format",[["csv","CSV 表格"],["json","JSON 完整记录"],["html","HTML 报告"]]);
    const range=recordSelect("导出范围","scope",[...(keys.length?[["checked","选中 "+keys.length+" 条"]]:[]),...(single?[]:[["all","全部筛选结果 "+total+" 条"]])]);
    const l=el("label",undefined,"au-check"),check=el("input");check.type="checkbox";check.checked=true;l.append(check,el("span","脱敏导出"));
    if(single){$("select",format).value="json";$("select",range).disabled=true;}
    grid.append(format,range,l);
    const start=DNSForms.action("下载审计记录",async live=>{
      const ext=$("select",format).value,masked=check.checked;
      const selected=$("select",range).value==="checked"?keys:[];
      const fileScope=(selected.length?"selected":"filtered")+(masked?"-masked":"");
      grid.inert=true;
      try{
        const blob=await call("export",{selected,format:ext,masked},pageController.signal,true);
        if(!live())return;
        const incomplete=ext==="json"&&!/"complete":true\s*\}$/.test(await blob.slice(-100).text());
        if(!live())return;
        DNSForms.file(DNSForms.filename("audit",ext,fileScope,selected.length||total),blob);
        d.close();
        if(incomplete)notice("部分明细未能导出，请复核报告的完整标记。");
        else notice("已发起审计下载 · "+(selected.length||total)+" 条",true);
      }finally{grid.inert=false;}
    },"primary");
    bar.append(button("取消",()=>d.close()),start);
    const windowText=period==="custom"?(filter.start?.replace("T"," ")||"不限起点")+" 至 "+(filter.end?.replace("T"," ")||"不限终点")+"（北京时间）":windows[period];
    const target=managementGroups.find(g=>g.key===scope)?.label||"仅本控制器";
    const body=el("div",undefined,"au-export-body");
    body.append(el("p",[target,node==="controller"?"当前控制器":node||"全部节点",tabs[tab],windowText].join(" · "),"zone-subtitle"),grid,el("p","CSV 和 HTML 导出摘要。完整 JSON 包含历史变更，脱敏后省略明细和内部标识。","help"));
    d.append(body,bar);
  }
  const at=ms=>ms?beijingTime(new Date(ms)):"—";
  const time=r=>at(r.at);
  function cell(r,key){
    const value={created_at:time(r),action:title(r),source:sources[r.source],category:categories[r.category],risk:risk(r),result:result(r),count:count(r)||"—",duration:r.duration==null?"—":r.duration+" ms"}[key]??r[key];
    if(key==="object"||key==="id"){
      if(key==="object"&&value==="bootstrap_dns")return nodeLink("引导 DNS",()=>details(r));
      const b=nodeLink(value||r.id,()=>details(r));b.title=value||r.id;return b;
    }
    if(key==="result"&&(r.conflict||r.pending||r.partial)){
      const box=el("div",undefined,"au-result");
      box.append(value,nodeFlag(r.conflict?"内容冲突":r.pending?"待转存":"部分可见",r.conflict?"bad":"warn"));return box;
    }
    return value==="controller"&&key==="node"?"当前控制器":value??"—";
  }
  function details(r){
    const snap=ticket;
    return auditDetails.open(r,{call:(mode,q,signal)=>call(mode,{...q,snapshot:snap},signal),title,time,risk,result,categories,sources,count,load:()=>loadNow?.(true),exportOne:()=>exportLogs(1,[r.key],true),group:scope});
  }
  function show(){
    setup();ticket="";list.selected.clear();
    if(auditNode){node=auditNode;auditNode="";tab="all";}
    const root=el("div",undefined,"au"),nav=el("nav",undefined,"routing-nav ui-tabs"),cards=el("div",undefined,"au-cards");
    const signal=pageController.signal;
    const tools=el("div",undefined,"au-bar"),meta=el("div",undefined,"au-meta"),area=el("div",undefined,"au-data");
    const metadata=el("div",undefined,"au-context"),error=el("div",undefined,"list-read-error");
    meta.append(metadata);
    let seq=0,request,timer,rows=[],total=0,waiting=false,slow,lastScope,restoreFocus,displayed="";
    const active=()=>!signal.aborted&&root.isConnected&&page==="audit"&&account===user;
    const rememberTab=()=>{try{desk.prefs.setItem(list.prefix+"tab",tab);}catch{}};
    const reset=()=>{list.page=1;windowPick.value=period;load(true);};
    const changeTab=(k,keepFilters=false)=>{
      if(tab===k)return;
      tab=k;rememberTab();
      if(!keepFilters){delete filter.category;delete filter.action;}
      [...nav.children].forEach((b,i)=>b.setAttribute("aria-current",Object.keys(tabs)[i]===tab?"page":"false"));
      reset();
    };
    for(const [k,label] of Object.entries(tabs)){
      const b=button(label,()=>changeTab(k),"plain");if(k===tab)b.setAttribute("aria-current","page");nav.append(b);
    }
    const windowPick=select("时间范围",Object.entries(windows),period,v=>{
      if(v==="custom"){
        windowPick.value=period;
        openFilter(true);
        return;
      }
      period=v;delete filter.start;delete filter.end;reset();
    });
    const nodeHost=el("div");nodeHost.append(nodeMenu(reset));
    const group=select("管理对象",[...managementGroups.map(g=>[g.key,g.label]),["","仅本控制器"]],scope,v=>{
      scope=v;node="";nodeHost.replaceChildren(nodeMenu(reset));reset();
    });
    const p=panel("操作记录",[group,nodeHost,windowPick,...(control()?[button("操作进度",workspace.tasks),button("审计存储",storage)]:[])]);
    const countText=el("span",undefined,"help"),search=searchBox("搜索操作人、域名、记录值或操作 ID",list.search,v=>{
      list.search=v;clearTimeout(timer);hold();timer=setTimeout(reset,300);
    });
    const download=button("导出审计",()=>exportLogs(total));
    const selection=el("div");
    const filterBtn=button("筛选",()=>openFilter(period==="custom"));
    function openFilter(custom){
      const context=[];
      if(node)context.push({label:"执行节点 · "+$("select",nodeHost).selectedOptions[0].textContent,clear:()=>{
        node="";nodeHost.replaceChildren(nodeMenu(reset));
      }});
      if(!custom&&period!=="86400")context.push({label:"时间范围 · "+windows[period],clear:()=>{period="86400";}});
      filters(reset,custom,filterBtn,search,context);
    }
    const clearAll=()=>{
      filter={};$("input",search).value=list.search=node="";period="86400";
      nodeHost.replaceChildren(nodeMenu(reset));filterBtn.focus({preventScroll:true});reset();
    };
    const clearButton=button("清空搜索和筛选",clearAll,"plain node-link");
    const columnsButton=columnButton(draw,list);
    tools.append(countText,search,filterBtn,columnsButton);
    if(editable())tools.append(download);
    const pager=recordPager(()=>load(false),list,area,"操作审计");
    if(!editable())$(".record-select-all",pager.element)?.remove();
    pager.selectAll.onchange=()=>{for(const r of rows)pager.selectAll.checked?list.selected.add(r.key):list.selected.delete(r.key);draw();};
    const range=el("div",undefined,"au-range"),caption=el("span"),retry=button("重新读取",reset,"plain");
    caption.setAttribute("role","status");retry.hidden=true;
    range.append(caption,retry);
    const cardSort=ui.cardSort("操作审计",list,sort);
    p.append(tools,meta,cardSort.element,error,area,pager.element);root.append(nav,range,cards,ui.batchRegion(p,selection));$("#content").append(root);
    function scopeText(){
      const span=period==="custom"?[filter.start||"不限",filter.end||"不限"].join(" 至 ").replaceAll("T"," "):windows[period];
      return [tabs[tab],node&&$("select",nodeHost).selectedOptions[0]?.textContent,span].filter(Boolean).join(" · ");
    }
    function report(text,failed=false){
      caption.textContent=caption.title=text;
      range.classList.toggle("failed",failed);
      retry.hidden=!failed;
    }
    function stats(counts){
      if(cards.dataset.counts===JSON.stringify(counts)&&cards.firstElementChild?.classList.contains("au-stat"))return;
      cards.dataset.counts=JSON.stringify(counts);
      cards.replaceChildren();
      ["操作总数","业务变更","失败操作","高风险操作"].forEach((label,i)=>{
        const b=button("",()=>{
          // 统计值已包含当前页签及所有筛选条件。点击卡片时只在原范围内筛选。
          if(i===1&&tab==="all"){changeTab("business",true);return;}
          if(i===2&&!filter.result)filter.result="errors";
          if(i===3)filter.risk="high";
          reset();
        },"au-stat");
        b.disabled=!counts[i];
        b.title=i===0?"查看当前筛选范围内的全部记录":"在当前筛选范围内查看"+label;
        b.append(el("span",label),el("strong",counts[i]?.toLocaleString()??"—"));cards.append(b);
      });
    }
    // 只保留勾选项目的显示摘要。导出仍使用当前查询快照和原始选择键。
    const selectedRows=new Map();
    function reviewSelected(){
      ui.selectionReview({title:"已选审计记录",key:"selected-audit",wide:true,items:[...selectedRows.values()],
        selected:list.selected,id:item=>item.key,pageIDs:new Set(rows.map(r=>r.key)),redraw:draw,
        headers:["操作时间","操作人","操作内容","操作对象"],cells:item=>item.values});
    }
    function stateText(){
      for(const key of selectedRows.keys())if(!list.selected.has(key))selectedRows.delete(key);
      for(const row of rows)if(list.selected.has(row.key))selectedRows.set(row.key,{
        key:row.key,values:[time(row),row.actor||"—",title(row),row.object||row.id||"—"]
      });
      pager.selectAll.disabled=!rows.length;
      const n=rows.filter(r=>list.selected.has(r.key)).length;
      pager.selectAll.checked=n>0&&n===rows.length;pager.selectAll.indeterminate=n>0&&n<rows.length;
      countText.textContent="共 "+total.toLocaleString()+" 条";
      download.disabled=!total;
      if(!editable())return;
      download.classList.toggle("au-export-selected",!!list.selected.size);
      interactions.bar(selection,ui.batch({count:list.selected.size,offPage:list.selected.size-n,
        actions:[button("导出已选",()=>exportLogs(total))],view:reviewSelected,clear:()=>{list.selected.clear();draw();}}));
    }
    function sort(k){
      list.sort=nextRecordSort(list.sort,k);
      cardSort.update();
      try{desk.prefs.setItem(list.prefix+"sort",JSON.stringify(list.sort));}catch{}
      reset();
    }
    let painted;
    function draw(){
      if(waiting||!ticket)return;
      const fields=list.columns.filter(x=>list.visible.has(x.key));
      const key=JSON.stringify([fields.map(x=>x.key),list.sort,list.page,list.size,rows]);
      if(painted===key&&area.querySelector("table")){
        const boxes=area.querySelectorAll("tbody input.record-selection");
        rows.forEach((row,i)=>boxes[i]&&(boxes[i].checked=list.selected.has(row.key)));
        pager.update(Math.max(1,Math.ceil(total/list.size)));stateText();return;
      }
      const grid=table([...(editable()?[""]:[]),...fields.map(x=>recordSortHeader(x,sort,list.sort)),"操作"],rows.map(r=>{
        const c=el("input",undefined,"record-selection");c.type="checkbox";c.checked=list.selected.has(r.key);
        c.setAttribute("aria-label","选择 "+r.id);
        c.onchange=()=>{c.checked?list.selected.add(r.key):list.selected.delete(r.key);stateText();};
        return [...(editable()?[c]:[]),...fields.map(x=>cell(r,x.key)),button("审计详情",()=>details(r))];
      }));
      // 操作对象吸收剩余空间，行内容、空结果和排序不参与列宽计算。
      const widths={created_at:150,actor:104,category:88,action:116,node:96,count:88,result:94,id:170,ip:135};
      const group=el("colgroup");
      let minimum=0;
      for(const width of [...(editable()?[36]:[]),...fields.map(x=>x.key==="object"?0:widths[x.key]||100),94]){
        const col=el("col");if(width)col.style.width=width+"px";group.append(col);
        minimum+=width||126;
      }
      const t=$("table",grid);t.prepend(group);t.style.setProperty("--au-min",minimum+"px");
      for(const tr of grid.querySelectorAll("tbody tr"))fields.forEach((col,k)=>tr.cells[k+(editable()?1:0)].dataset.field=col.label);
      if(!rows.length)ui.empty(grid,list.search.trim()||node||period!=="86400"||Object.keys(filter).length?
        "没有符合当前条件的操作记录":"当前范围内没有操作记录");
      listMotion.replace(area,grid,list,null,[scope,node,period,tab,filter]);painted=key;
      pager.update(Math.max(1,Math.ceil(total/list.size)));stateText();
    }
    const parts=[cards,meta,area,selection];
    function hold(){
      seq++;request?.abort();ticket="";rows=[];total=0;
      const target=document.activeElement;
      if(!waiting&&parts.some(part=>part.contains(target))){
        const key=target.dataset.recordSort,index=[...cards.children].indexOf(target);
        restoreFocus=()=>key?area.querySelector('[data-record-sort="'+key+'"]'):index>=0?cards.children[index]:target;
      }
      waiting=true;pager.busy(true);pager.selectAll.disabled=true;
      root.setAttribute("aria-busy","true");
      for(const part of parts)part.inert=true;
      columnsButton.disabled=download.disabled=true;
      // 初次读取或切换管理对象立即移除旧内容，其他操作保持就地占位。
      if(!area.firstChild||scope!==lastScope){
        lastScope=scope;painted=undefined;displayed="";
        area.replaceChildren(el("div",undefined,"dx-shimmer dx-wait"));pager.element.hidden=true;
        countText.textContent="";ui.filterCount(filterBtn,[]);metadata.replaceChildren();
        cards.replaceChildren(...[1,2,3,4].map(()=>el("div",undefined,"dx-shimmer")));
      }
      error.replaceChildren();
      report(displayed?"仍显示上次结果 · "+displayed+"，正在更新":"正在读取 · "+scopeText());
    }
    function release(){
      clearTimeout(slow);waiting=false;
      root.classList.remove("au-waiting");root.removeAttribute("aria-busy");
      for(const part of parts)part.inert=false;
      columnsButton.disabled=false;
    }
    function restore(){
      if(restoreFocus&&document.activeElement===document.body){
        const target=restoreFocus();
        const next=target?.isConnected&&!target.disabled?target:filterBtn;
        next.focus({preventScroll:true});
      }
      restoreFocus=undefined;
    }
    async function load(reload=false){
      if(!active())return;
      clearTimeout(timer);clearTimeout(slow);
      const prior=reload?"":ticket;hold();
      if(!prior){
        if(list.selected.size)notice("审计查询范围或快照已更新，已取消原勾选。",true);
        list.selected.clear();selectedRows.clear();
      }
      const current=seq;
      slow=setTimeout(()=>{
        if(active()&&seq===current&&waiting&&area.querySelector(".table-wrap"))root.classList.add("au-waiting");
      },180);
      request=new AbortController();
      const handle=request;
      signal.addEventListener("abort",()=>handle.abort(),{once:true,signal:handle.signal});
      try{
        const data=await call("list",{snapshot:prior,node,filter:conditions(),tab,page:list.page,size:list.size,sort:list.sort.key,dir:list.sort.direction},handle.signal);
        if(!active()||seq!==current)return;
        ticket=data.snapshot;total=data.total;rows=data.rows||[];
        if(list.page>1&&!rows.length){list.page=Math.max(1,Math.ceil(total/list.size));return load();}
        release();error.replaceChildren();pager.element.hidden=false;pager.selectAll.disabled=false;
        const chips=Object.entries(filter).map(([key,v])=>
          labels[key]+" · "+(key==="start"||key==="end"?v.replace("T"," "):dictionaries[key]?.[v]??v));
        ui.filterCount(filterBtn,chips);
        clearButton.disabled=!(chips.length||list.search.trim()||node||period!=="86400");
        const sources=el("small");
        const sourceNames=el("span","已读取 "+data.sources.join("、"));
        sourceNames.title=sourceNames.textContent;
        sources.append(sourceNames," · 北京时间 "+at(data.time));
        metadata.replaceChildren(clearButton,sources);
        if(data.warnings?.length)metadata.append(el("p","记录覆盖不完整 · "+data.warnings.join("，"),"zone-warning"));
        displayed=scopeText();report(displayed);
        stats(data.counts);draw();restore();markUpdated();
        if(focus){const id=focus;focus="";const match=rows.find(r=>r.id===id)||rows.find(r=>r.related===id);if(match)details(match);else notice("当前范围未找到对应审计，可能尚未归档或记录已过保留期");}
      }catch(e){
        if(!active()||current!==seq||e.name==="AbortError")return;
        if(prior&&e.status===409){
          list.selected.clear();selectedRows.clear();
          notice("查询快照已过期，已重新读取并取消原选择");return load(true);
        }
        release();ticket="";download.disabled=columnsButton.disabled=true;
        for(const part of parts)part.inert=true;
        if(!area.querySelector("table")){area.replaceChildren();pager.element.hidden=true;}
        report("统计读取失败 · "+scopeText(),true);
        stats([]);countText.textContent=displayed?"上次列表 · "+displayed:"";
        listReadError(error,e.message);
        restore();
      }
    }
    signal.addEventListener("abort",()=>{clearTimeout(timer);clearTimeout(slow);request?.abort();},{once:true});
    root.dataset.listRefresh="";
    root.listRefresh=()=>load(true);
    loadNow=load;load(true);
  }
  return {show,go,clear,title};
})();
