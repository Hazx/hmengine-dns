// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

"use strict";

const backupCenter=(()=>{
  let switchTab;
  const openTab=(tab,group)=>switchTab?.(tab,group);
  const tabs={files:"备份文件",schedule:"定时备份",history:"执行历史",storage:"存储管理"};
  const kinds={auto:"自动",manual:"手动",pre:"恢复前"};
  const integrity={bad:"全部异常",ok:"正常",unchecked:"未校验",missing:"文件缺失",corrupt:"文件损坏",unsupported:"版本不兼容",foreign:"归属异常",temporary:"临时文件",unknown:"其他文件",legacy:"旧版来源未知",orphan:"未登记"};
  const fields=[["name","文件名",2],["created","备份时间",2],["kind","备份类型",2],["size","文件大小",1],["revision","业务版本",1],["dns_revision","解析版本"],["backend","来源节点"],["backend_version","后端版本"],["controller_version","控制器版本"],["actor","操作人"],["note","备注",1],["status","完整性",2],["protected","保护状态"]].map(([key,label,n])=>({key,label,required:n===2,initial:!!n}));
  const opNames={manual:"手动备份",auto:"自动备份",pre:"恢复前备份",settings:"调整计划",restore:"恢复备份",download:"下载",delete:"删除",note:"修改备注",protect:"保护",unprotect:"解除保护",verify:"校验",scan:"扫描",repair:"修复",zip:"打包下载",report:"导出对比报告"};
  const bytes=n=>!Number.isFinite(n)?"—":n>=1024**2?nodeCapacity(n):n>=1024?(n/1024).toFixed(1)+" KB":n+" B";
  const flag=v=>nodeFlag(integrity[v]||"未校验",v==="ok"?"good":v==="corrupt"?"bad":v==="unchecked"?"neutral":"warn");
  function drop(label,dict,value,change){
    const s=el("select");s.setAttribute("aria-label",label);s.add(new Option(label,""));
    for(const [k,v] of Object.entries(dict))s.add(new Option(v,k));
    s.value=value||"";s.onchange=()=>change(s.value);return s;
  }
  function show(){
    const group=managementKey,node=current,account=user,signal=pageController.signal;
    const endpoint=(path="",name="")=>"/api/backups"+path+"?"+new URLSearchParams({node,group,name,compact:"1"});
    const root=el("div",undefined,"bk"),cards=el("div",undefined,"bk-cards"),main=el("div",undefined,"panel backup-panel");
    const active=()=>root.isConnected&&user===account&&page==="backup"&&managementKey===group&&!signal.aborted;
    $("#content").append(root);
    if(!editable()){main.append(el("p","仅管理员可管理服务器备份和执行恢复。","help"));root.append(main);return;}
    const run=el("button","立即备份","primary backup-run");
    const top=backupRow("全局备份","将所选管理对象的公共配置与业务数据保存到本控制器。",run);
    $("h2",top).append(fieldHelp(root,run,"backup-scope","备份范围","包含域名与记录、常用记录及关联、屏蔽与批次、上游、区域、视图、访问策略及三类回收站。节点配置、证书、密钥、控制器计划、审计历史、网关缓存和 Raft 运行状态需独立管理。"));
    const upload=el("input");upload.type="file";upload.accept=".json,application/json";upload.hidden=true;
    const actions=el("div",undefined,"backup-file"),pick=button("选择 JSON 文件",()=>upload.click());
    const file=el("span",undefined,"backup-filename"),selection=el("div",undefined,"backup-selection");
    const buttons=el("div",undefined,"backup-file-actions");
    let chosen=null,busy=false;
    const clear=button("×",()=>{
      chosen=null;file.title=file.textContent="";selection.hidden=check.disabled=true;
      pick.textContent="选择 JSON 文件";pick.focus({preventScroll:true});
    },"backup-clear");
    clear.setAttribute("aria-label","清除所选文件");selection.hidden=true;
    const check=button("选择恢复范围",async()=>{
      const f=chosen;
      if(!f||!active()||busy)return;
      busy=upload.disabled=pick.disabled=clear.disabled=check.disabled=true;
      let id="";
      try{
        const raw=await DNSImport.readText(f,16);
        const data=DNSImport.parse(raw);
        if(!["hmengine-dns/1","hmengine-dns/2"].includes(data?.format)||!data.state)
          throw Error("请选择全局 JSON 备份。普通清单请在对应栏目导入，ZIP 请先解压。");
        const content=new Blob([raw]);
        for(let offset=0;offset<content.size;){
          if(!active())return;
          const slice=new Uint8Array(await content.slice(offset,offset+512*1024).arrayBuffer());
          let block="";
          for(let p=0;p<slice.length;p+=16384)block+=String.fromCharCode(...slice.subarray(p,p+16384));
          const state=await call("upload",{id,offset,data:btoa(block)});
          id=state.id;
          if(state.offset!==offset+slice.length)throw Error("上传进度不一致，请重新选择文件。");
          offset=state.offset;check.textContent=Math.floor(offset/content.size*100)+"%";
        }
        if(active())await dialogs.restore("local:"+id,f.name);
      }catch(e){
        if(id)call("discard",{id}).catch(()=>{});
        if(active())notice(DNSImport.explain(e));
      }finally{busy=upload.disabled=pick.disabled=clear.disabled=check.disabled=false;check.textContent="选择恢复范围";}
    },"primary");
    check.disabled=true;
    DNSImport.drop(actions,upload,f=>{
      if(busy||!active())return;
      chosen=f;file.textContent=file.title=f.name;
      pick.textContent="重新选择";selection.hidden=check.disabled=false;
    });
    selection.append(file,clear);buttons.append(pick,check);actions.append(upload,selection,buttons);
    const restoreRow=backupRow("恢复备份","拖入或选择全局 JSON 备份（UTF-8，最多 16 MB）。ZIP 请先解压，预览后再确认恢复。",actions);
    main.append(top,restoreRow);
    const toDatabase=button("查看节点数据库备份",()=>{
      const members=managementGroups.find(g=>g.key===group)?.members||[];
      if(!members.length)return notice("无法确认本组后端，请先核对节点状态");
      const jump=name=>workspace.jump({page:"nodes",id:name,tab:"db-backups"});
      if(members.length===1)return jump(members[0]);
      const d=recordModal("选择备份所在节点",false,"center");
      d.append(el("p","节点数据库备份保存在各后端本机。整节点恢复须离线执行。","help"));
      for(const name of members)d.append(button(name,()=>jump(name)));
    },"plain node-link");
    main.append(toDatabase);
    const nav=el("nav",undefined,"routing-nav ui-tabs"),body=el("div"),warning=el("div",undefined,"bk-warning");
    const failure=el("div",undefined,"list-read-error");
    root.append(cards,main,warning,nav,body);
    for(let i=0;i<4;i++)cards.append(el("div",undefined,"dx-shimmer"));
    const list=desk.scopedList("backups",()=>createList("backups",fields));list.filters??={};
    if(list.sort.key==="created_at")list.sort.key="created";
    const jobs=desk.scopedList("backup-log",()=>createList("backup-log",[]));jobs.filters??={};
    let tab="files",data,pending=false,timer,seq=0,scope,draw,update,dirty=false;
    let request,delay,lock,waiting=false;
    root.dataset.listRefresh="";
    root.listRefresh=()=>load();
    try{const saved=desk.prefs.getItem("hmengine-dns.backup.tab");if(Object.hasOwn(tabs,saved))tab=saved;}catch{}
    const call=(op,params={},asFile=false,requestSignal=signal)=>api(endpoint("/manage"),{method:"POST",body:JSON.stringify({op,...params}),signal:requestSignal},asFile);
    const write=async(path,obj)=>{
      if(pending||!active())throw Error("正在处理其他请求");
      pending=true;access();
      try{
        await api(endpoint(path),{method:path==="/settings"?"PUT":"POST",body:JSON.stringify(obj)});
        if(!active())return;
        if(path==="/settings")dirty=false;
        if(path==="/run")list.page=1;
        notice(path==="/run"?"备份已保存到控制器":"备份设置已保存",true);
      }finally{pending=false;if(active())await load();}
    };
    const dialogs=backupDialogs({call,active,group,signal,load,write,flag,bytes,kinds,opNames,integrity,drop,get:()=>data});
    run.onclick=()=>dialogs.manual();
    function access(){
      run.disabled=pending||!data||managementReadOnly||data.running||data.checking||!!data.problem;
      restoreRow.hidden=managementReadOnly;
      run.title=managementReadOnly?managementReason||"需要可写主节点":data?.checking?"校验完成后可备份":data?.running?"正在执行备份":data?.problem||"";
      if(data)update?.();
    }
    main.addEventListener("accesschange",()=>{access();if(tab==="files"&&!waiting)draw?.();});
    for(const [k,name] of Object.entries(tabs))nav.append(button(name,()=>choose(k),"plain"));
    switchTab=(k,key)=>{
      if(!active()||key&&key!==group)return;
      choose(k);
    };
    function clearFileSelection(){
      if(!list.selected.size)return;
      list.selected.clear();
      notice("备份搜索或筛选条件已变更，已取消原勾选。",true);
    }
    function choose(k){
      if(!Object.hasOwn(tabs,k)&&k!=="bad-files")return;
      if(scope&&k===tab){if(!dirty&&!waiting)load();return;}
      if(k!==tab&&dirty){notice("请先保存设置或放弃修改");return;}
      if(k==="bad-files"){k="files";list.search="";list.filters={status:"bad"};list.page=1;clearFileSelection()}
      const changed=!!scope&&k!==tab;
      tab=k;try{desk.prefs.setItem("hmengine-dns.backup.tab",k);}catch{}
      for(const [i,b] of [...nav.children].entries())b.setAttribute("aria-current",Object.keys(tabs)[i]===tab?"page":"false");
      scope?.abort();failure.replaceChildren();body.replaceChildren(failure);draw=update=lock=null;scope=new AbortController();
      if(tab==="files")fileList();
      if(tab==="schedule")schedule();
      if(tab==="history")historyList();
      if(tab==="storage")storage();
      if(changed)interactions.fade(body);
      load();
    }
    function paintCards(rows){
      rows.forEach(([label,value,hint,k],index)=>{
        let card=cards.children[index];
        if(!card.classList.contains("bk-stat")){
          const b=button("",()=>b.dataset.tab?choose(b.dataset.tab):load(),"bk-stat");
          b.append(el("span",label),el("strong"),el("small"));card.replaceWith(b);card=b;
        }
        const v=$("strong",card),note=$("small",card);
        card.dataset.tab=k||"";
        card.disabled=!k&&index!==0;
        if(value instanceof Node){
          if(!v.firstChild?.isEqualNode(value))v.replaceChildren(value);
        }else if(v.textContent!==value)v.textContent=value;
        if(note.textContent!==hint)note.textContent=hint;
      });
    }
    function cardsUnavailable(){
      paintCards([
        ["备份状态",nodeFlag("读取失败","warn"),"点击重新读取"],
        ["最近成功备份","—","暂无有效数据"],
        ["备份文件","—","暂无有效数据"],
        ["存储占用","—","暂无有效数据"]
      ]);
    }
    function cardsView(){
      const j=data.job,a=j.automatic,m=j.manual;
      const ok=Math.max(a.success||0,m.success||0);
      const success=new Date(ok*1000);
      const overdue=j.settings.enabled&&(j.missed||j.next)+data.grace<data.now;
      const [status,color]=data.problem||data.disk.error||data.disk.available<data.disk.reserve?["存储异常","bad"]:data.running?["正在备份","normal"]:data.count.bad?["校验异常","bad"]:j.retry_at?["等待重试","warn"]:overdue?["备份逾期","warn"]:a.error&&j.settings.enabled?["备份失败","bad"]:!j.settings.enabled?["定时已关闭","neutral"]:["正常","good"];
      const stateTab={"存储异常":"storage","校验异常":"bad-files","备份失败":"history","正在备份":"history"}[status]||"schedule";
      paintCards([
        ["备份状态",nodeFlag(status,color),stateTab==="storage"?"核对存储空间":stateTab==="bad-files"?"查看 "+data.count.bad+" 份异常文件":stateTab==="history"?"查看执行历史":j.settings.enabled?"下次执行 "+nodeTime(j.retry_at||j.next,true):"仍可手动备份",stateTab],
        ["最近成功备份",ok?beijingClock.format(success):"—",ok?beijingDate.format(success)+(ok===a.success?" · 自动备份":" · 手动备份"):"没有成功记录","history"],
        ["备份文件",data.total.toLocaleString()+" 份","自动 "+(data.count.auto||0)+" · 手动 "+(data.count.manual||0)+" · 恢复前 "+(data.count.pre||0),"files"],
        ["存储占用",bytes(data.used.all||0),data.disk.error?"磁盘容量未知":"磁盘可用 "+bytes(data.disk.available),"storage"]
      ]);
      warning.replaceChildren();
      for(const text of [data.problem,data.disk.error,j.warning,a.error&&"自动备份 · "+a.error,m.error&&"手动备份 · "+m.error])if(text)warning.append(el("p",text,"zone-warning"));
      for(const r of data.pending||[]){
        const row=el("div",undefined,"bk-pending zone-warning");
        const own=r.actor===account.name;
        row.append(el("strong",r.result==="partial"?"已恢复，解析发布待核对":"恢复结果待核对"),
          el("span",[r.target,r.actor,r.id].filter(Boolean).join(" · ")));
        if(own)row.append(button("核对结果",()=>dialogs.receipt(r.id)));
        else row.append(el("span","仅原操作人可核对回执"));
        row.append(nodeLink("查看操作审计",()=>auditPage.go(r.target,r.id,false,group)));
        warning.append(row);
      }
    }
    // 搜索刚开始就作废旧请求。文件、跨页勾选和执行历史只接受当前页签的最新结果。
    function cancel(){
      clearTimeout(timer);clearTimeout(delay);request?.abort();seq++;
    }
    function queue(ms){
      cancel();waiting=true;lock?.(true);
      delay=setTimeout(load,ms);
    }
    async function load(background=false){
      if(!active())return;
      cancel();
      const id=seq,handle=request=new AbortController();
      const current=()=>active()&&seq===id&&!handle.signal.aborted;
      const reading=()=>background===true&&($("dialog[open]")||ui.reading(body));
      waiting=true;
      if(background!==true)lock?.(true);
      let freshSummary=false;
      try{
        const result=await call("list",{page:list.page,size:list.size,sort:list.sort.key,dir:list.sort.direction,search:list.search,...list.filters},false,handle.signal);
        if(!current()||reading())return;
        if(data&&result.job.catalog!==data.job.catalog&&list.selected.size){list.selected.clear();notice("备份目录已变化，已取消原选择，请重新核对。");}
        data=result;cardsView();access();freshSummary=true;
        await draw?.(handle.signal,reading);
        if(!current())return;
        failure.replaceChildren();lock?.(false);markUpdated();
      }catch(e){
        if(!current()||e.name==="AbortError")return;
        lock?.(true);
        listReadError(failure,e.message,()=>load());
        if(tab==="files"&&list.selected.size){list.selected.clear();notice("备份文件读取失败，已取消原勾选。");}
        // 执行历史另外读取，失败时仍保留本轮已成功取得的备份摘要。
        if(!freshSummary){data=null;cardsUnavailable();access();}
      }finally{if(current()){
        waiting=false;
        const tick=()=>{if(!active())return;if(!document.hidden&&!pending&&!$("dialog[open]")&&!ui.reading(body))load(true);else timer=setTimeout(tick,10000);};
        timer=setTimeout(tick,data?.running||data?.checking?3000:30000);
      }}
    }
    signal.addEventListener("abort",()=>{cancel();scope?.abort();},{once:true});
    function layout(grid,widths,elastic){
      // 已知字段分配稳定的最小宽度，不根据某一页最长的文件名或说明重新计算。
      const group=el("colgroup"),table=$("table",grid);
      for(const [index,width] of widths.entries()){
        const col=el("col");
        if(index!==elastic)col.style.width=width+"px";
        group.append(col);
      }
      table.prepend(group);
      table.style.setProperty("--backup-min",widths.reduce((a,b)=>a+b,0)+"px");
    }
    function fileList(){
      const p=panel("备份文件"),tools=el("div",undefined,"bk-tools"),area=el("div",undefined,"bk-files"),summary=el("span",undefined,"help");
      let painted;
      const pager=recordPager(load,list,area,"备份文件"),sel=list.selected;
      const reset=()=>{list.page=1;clearFileSelection();load();};
      const search=searchBox("搜索文件名、备注、操作人或版本",list.search,v=>{list.search=v;list.page=1;clearFileSelection();queue(280);});
      const batch=button("批量操作",()=>dialogs.batch([...sel]));
      const bulk=el("div");
      const compare=button("对比备份",()=>dialogs.compare([...sel][0],[...sel][1]));
      const filter=button("筛选",()=>{
        const d=recordModal("筛选备份文件"),grid=el("div",undefined,"form-grid"),v=list.filters;
        for(const [k,title,obj] of [["kind","备份类型",kinds],["status","完整性",integrity],["protect","保护状态",{yes:"已保护",no:"未保护"}]])grid.append(recordSelect(title,k,[["","全部"],...Object.entries(obj)],v[k]||""));
        for(const [k,t] of [["from","开始时间"],["to","结束时间"]])grid.append(field(t+"（北京时间）",k,expiryInput(v[k]),"datetime-local"));
        const draft=ui.filterDraft(d,filter,grid,search,list);
        d.append(grid,draft.actions(()=>{
          const f={};for(const x of grid.querySelectorAll("input,select"))if(x.value)f[x.name]=x.type==="datetime-local"?expirySeconds(x.value)+(x.name==="to"?59:0):x.value;
          if(f.from>f.to)throw Error("开始时间不能晚于结束时间");
          list.filters=f;draft.commit();reset();
        }));
      });
      const resetAll=()=>{list.search="";list.filters={};$("input",search).value="";$("input",search).dispatchEvent(new Event("input"));};
      const view=()=>{
        ui.selectionReview({title:"已选备份文件",key:"selected-backups",unit:"份",items:[...sel],
          selected:sel,id:name=>name,headers:["文件名"],cells:name=>[name],redraw:draw});
      };
      const columns=columnButton(()=>{if(!waiting)draw();},list);
      tools.append(summary,search,filter,columns);
      lock=busy=>{
        area.inert=bulk.inert=columns.disabled=busy;
        pager.selectAll.disabled=busy||!data?.files?.length;
        pager.busy(busy);
        area.setAttribute("aria-busy",String(busy));
      };
      const cardSort=ui.cardSort("备份文件",list,sort);
      p.append(tools,cardSort.element,failure,area,pager.element);
      body.append(ui.batchRegion(p,bulk));
      function selected(){
        if(!data)return;
        const n=data.files.filter(f=>sel.has(f.name)).length;
        pager.selectAll.checked=!!n&&n===data.files.length;pager.selectAll.indeterminate=n>0&&n<data.files.length;
        batch.disabled=!sel.size;compare.disabled=sel.size!==2;
        summary.textContent="共 "+data.matched+" 份";
        const names={kind:"类型",status:"完整性",protect:"保护状态",from:"开始",to:"结束"};
        const labels={...integrity,...kinds,yes:"已保护",no:"未保护"};
        const conditions=Object.entries(list.filters).map(([key,value])=>names[key]+" · "+(labels[value]||(key==="from"||key==="to"?recordTime(value):value)));
        ui.filterCount(filter,conditions);
        interactions.bar(bulk,ui.batch({count:sel.size,unit:"份备份",noun:"备份",offPage:sel.size-n,view,clear:()=>{sel.clear();draw()},actions:[batch,...(sel.size===2?[compare]:[])]}));
      }
      pager.selectAll.onchange=()=>{for(const f of data.files)pager.selectAll.checked?sel.add(f.name):sel.delete(f.name);draw();};
      function sort(key){
        list.sort=nextRecordSort(list.sort,key);
        cardSort.update();
        try{desk.prefs.setItem(list.prefix+"sort",JSON.stringify(list.sort));}catch{}
        list.page=1;load();
      }
      draw=()=>{
        if(!data)return;
        const cols=list.columns.filter(c=>list.visible.has(c.key));
        const pages=Math.max(1,Math.ceil(data.matched/list.size));list.page=Math.min(list.page,pages);
        const key=JSON.stringify([list.page,list.size,list.search,list.sort,list.filters,cols,data.files,data.matched,data.total,managementReadOnly,!data.files.length&&run.disabled]);
        if(key===painted){
          const boxes=area.querySelectorAll("tbody input.record-selection");
          data.files.forEach((file,i)=>{boxes[i].checked=sel.has(file.name);});
          pager.update(pages);selected();return;
        }
        const grid=table(["",...cols.map(c=>recordSortHeader(c,sort,list.sort)),"操作"],data.files.map(f=>{
          const box=el("input",undefined,"record-selection");box.type="checkbox";box.setAttribute("aria-label","选择 "+f.name);box.checked=sel.has(f.name);
          box.onchange=()=>{box.checked?sel.add(f.name):sel.delete(f.name);selected();};
          const group=el("div",undefined,"record-row-actions");
          group.append(button("详情",()=>dialogs.inspect(f)),DNSForms.action("下载",async live=>{
            const raw=await api(endpoint("/file",f.name),{signal},true);
            if(live())return DNSForms.file(f.name,raw);
          }));
          if(!managementReadOnly)group.append(button("选择恢复范围",()=>dialogs.restore(f.name,f.name)));
          group.append(button("管理文件",()=>dialogs.more(f)));
          const values={name:nodeLink((f.protected?"🔒 ":"")+f.name,()=>dialogs.inspect(f)),kind:badge(kinds[f.kind]||"手动"),size:bytes(f.size),created:recordTime(f.created),status:flag(f.status),protected:f.protected?"已保护":"未保护"};
          if(f.kind==="pre"&&/^恢复前自动保存 · [a-f0-9]{32}$/.test(f.note)){
            values.note=el("span",f.note.slice(0,-24)+"…");values.note.title=f.note;
          }
          return [box,...cols.map(({key})=>values[key]??(f[key]||"—")),group];
        }));
        for(const tr of grid.querySelectorAll("tbody tr"))cols.forEach((v,i)=>tr.cells[i+1].dataset.field=v.label);
        if(!data.files.length){
          const filtered=list.search.trim()||Object.values(list.filters).some(v=>v!=null&&v!=="");
          ui.empty(grid,filtered?"没有符合条件的备份文件":"尚未保存全局备份",
            filtered?button("清空搜索和筛选",resetAll):!run.disabled?button("立即备份",()=>run.click()):null);
        }
        const widths={name:164,created:119,kind:78,revision:78,size:78,note:94,status:82,backend_version:106,controller_version:112};
        layout(grid,[36,...cols.map(c=>widths[c.key]||96),managementReadOnly?186:268],1);
        listMotion.replace(area,grid,list);painted=key;pager.update(pages);selected();
      };
    }

    function schedule(){
      const p=panel("定时备份"),form=el("form"),grid=el("div",undefined,"schedule-fields"),facts=el("div",undefined,"bk-facts"),next=el("div",undefined,"bk-times"),bar=el("div",undefined,"dialog-actions");
      form.id="backup-settings";
      let revision,baseSettings;
      const preview=ui.previewTask(form,280,scope.signal);
      function toggle(key,title){
        const l=el("label",undefined,"backup-switch"),c=el("input",undefined,"record-force-switch");c.type="checkbox";c.setAttribute("role","switch");c.name=key;l.append(el("span",title),c);return l;
      }
      const enabled=toggle("enabled","启用定时备份");
      form.inert=enabled.inert=true;
      $(".toolbar .actions",p).append(enabled);$("input",enabled).setAttribute("form",form.id);
      const week=el("div",undefined,"bk-week");
      for(const [i,title] of [..."一二三四五六日"].entries()){
        const l=el("label"),x=el("input");x.type="checkbox";x.value=i+1;l.append(x,el("span","周"+title));week.append(l);
      }
      const every=field("每隔","every",1,"number"),at=field("执行时间（北京时间）","at","02:00","time");
      const month=recordSelect("执行日期","month_day",[[0,"最后一天"],...Array.from({length:31},(_,i)=>[i+1,(i+1)+" 日"])]);
      ui.group(grid,"执行安排");
      const plan=el("div",undefined,"bk-plan");
      plan.append(recordSelect("备份周期","unit",[["hour","按小时"],["day","按天"],["week","每周"],["month","每月"]]),every,month,at,week);
      grid.append(plan);
      for(const [key,title] of [["keep","自动备份保留份数"],["pre_keep","恢复前备份保留份数"],["auto_days","自动备份保留天数"],["manual_days","手动备份保留天数"],["retry_count","失败重试次数"],["retry_minutes","重试间隔（分钟）"]]){
        if(key==="keep")ui.group(grid,"备份留存");
        if(key==="retry_count")ui.group(grid,"失败与补备份");
        const l=field(title,key,0,"number"),x=$("input",l);x.required=true;x.min=key.endsWith("days")||key==="retry_count"?0:1;
        x.max=key.endsWith("days")?3650:key==="retry_minutes"?1440:key==="retry_count"?10:10000;grid.append(l);
      }
      grid.append(toggle("catch_up","启动后补备份"));
      const save=el("button","保存设置","primary");save.type="submit";
      const abandon=button("放弃修改",()=>{dirty=false;revision=undefined;update();});
      const warn=el("p",undefined,"zone-warning");
      const help=el("p","天数为 0 表示不按天清理。保护文件不占留存名额。手动备份默认永久保留。按月遇到短月时在月末执行。","help");
      const timing=el("p",undefined,"bk-timing");
      timing.setAttribute("role","status");
      bar.append(abandon,save);form.append(grid,help,timing,next,warn,bar);p.append(form,facts);body.append(p);
      const fields=form.elements;
      lock=busy=>{form.inert=enabled.inert=busy||pending;};
      $("input",every).min="1";$("input",every).max="365";$("input",every).required=true;
      fields.at.required=true;
      for(const input of grid.querySelectorAll('input[type="number"]')){
        const range=el("small",input.min+" – "+input.max,"bk-range");
        range.id="range-"+input.name;
        input.setAttribute("aria-describedby",range.id);
        input.parentElement.classList.add("bk-number");
        input.before(range);
      }
      function read(){
        const settings={};
        for(const x of [...fields])if(x.name)settings[x.name]=x.type==="checkbox"?x.checked:x.type==="number"||x.name==="month_day"?Number(x.value):x.value;
        settings.weekdays=[...week.querySelectorAll(":checked")].map(x=>x.value).join(",");
        if(["month","week"].includes(settings.unit))settings.every=1;
        if(settings.unit==="hour"&&!settings.at)settings.at=baseSettings.at;
        // 禁用重试时不让未填完的间隔阻止提交，重新启用后仍校验输入框原值。
        const minutes=settings.retry_minutes;
        if(!settings.retry_count&&(!Number.isInteger(minutes)||minutes<1||minutes>1440))settings.retry_minutes=baseSettings.retry_minutes;
        return settings;
      }
      function caption(){
        const title=$("strong",next);
        if(title)ui.hint(title,fields.enabled.checked?"未来 5 次执行时间":"启用后的 5 次执行时间");
      }
      function times(){
        const v=read();
        every.hidden=!["hour","day"].includes(v.unit);at.hidden=v.unit==="hour";week.hidden=v.unit!=="week";month.hidden=v.unit!=="month";
        fields.every.disabled=every.hidden;
        fields.at.disabled=at.hidden;
        const label=v.unit==="hour"?"每隔（小时）":"每隔（天）";
        if(every.firstChild.nodeValue!==label)every.firstChild.nodeValue=label;
        fields.retry_minutes.disabled=!v.retry_count;
        caption();
        const missing=!week.hidden&&!v.weekdays;
        $("input",week).setCustomValidity(missing?"请至少选择一个星期几。":"");
        if(missing||(!every.hidden&&!fields.every.validity.valid)||(!at.hidden&&!fields.at.validity.valid)){
          preview.cancel();
          next.removeAttribute("aria-busy");
          ui.hint(timing,missing?"请至少选择一个星期几。":"请补全执行安排后再核对预览。");
          return;
        }
        // 排期接口校验整份设置，留存和重试使用已保存值，避免未填完的字段干扰时间计算。
        const calendar={unit:v.unit,every:v.every,at:v.at,weekdays:v.weekdays,month_day:v.month_day};
        const settings={...baseSettings,...calendar};
        if(preview.schedule([revision,calendar],async(requestSignal,current)=>{
          try{
            const t=await call("times",{settings},false,requestSignal);
            if(!current()||!active())return;
            if(!next.firstChild)next.append(el("strong"),...t.map(()=>el("span")));
            caption();
            t.forEach((x,i)=>ui.hint(next.children[i+1],recordTime(x)));
            ui.hint(timing,"");
          }catch(e){
            if(!current()||!active())return;
            ui.hint(timing,e.message);
            next.removeAttribute("aria-busy");
            preview.cancel();
          }finally{
            if(current())next.removeAttribute("aria-busy");
          }
        }))next.setAttribute("aria-busy","true");
      }
      desk.plan({root:form,version:()=>revision,read,fill:values=>{
        for(const v of values){
         if(v.name==="weekdays"){for(const x of week.querySelectorAll("input"))x.checked=v.value.split(",").includes(x.value);continue}
         const x=fields.namedItem(v.name);if(!x)continue;
         if(x.type==="checkbox")x.checked=v.value;else x.value=v.value;
        }edit();
      },changed:()=>dirty,text:()=>[...p.querySelectorAll("input,select")].map(x=>(x.name||"星期"+x.value)+" · "+(x.type==="checkbox"?x.checked:x.value)).join("\n")});
      function edit(event){
        dirty=true;abandon.hidden=false;
        const input=event?.target;
        if(!input||week.contains(input)||["unit","every","month_day","at"].includes(input.name))times();
        else if(input.name==="enabled")caption();
        else if(input.name==="retry_count")fields.retry_minutes.disabled=!Number(input.value);
        save.disabled=pending||!data||data.running||data.checking||!!data.problem;
      }
      form.oninput=edit;form.onchange=edit;enabled.onchange=edit;
      form.onsubmit=async e=>{
        e.preventDefault();if(save.disabled||pending)return;
        let settings=read();
        try{
          if(revision!==data.job.revision){
            const actual=data.job;
            settings=await collaboration.choose(baseSettings,actual.settings,settings,Object.keys(settings),signal);
            for(const [k,v] of Object.entries(settings)){
              const x=fields.namedItem(k);if(!x)continue;
              if(x.type==="checkbox")x.checked=v;else x.value=v;
            }
            for(const x of week.querySelectorAll("input"))x.checked=settings.weekdays.split(",").includes(x.value);
            baseSettings=structuredClone(actual.settings);revision=actual.revision;edit();
            return notice("选择已应用，请核对并再次保存");
          }
          await write("/settings",{settings,revision})
        }catch(err){if(!signal.aborted&&err.name!=="AbortError")notice(err.message)}
      };
      update=()=>{
        const s=data.job;
        form.inert=enabled.inert=pending;
        if(!dirty&&revision!==s.revision){
          for(const [k,v] of Object.entries(s.settings)){
            const x=fields.namedItem(k);
            if(!x)continue;
            if(x.type==="checkbox")x.checked=v;else x.value=v;
          }
          for(const c of week.querySelectorAll("input"))c.checked=(s.settings.weekdays||"1").split(",").includes(c.value);
          baseSettings=structuredClone(s.settings);revision=s.revision;times();desk.offer();
        }
        save.disabled=!dirty||pending||data.running||data.checking||!!data.problem;
        abandon.hidden=!dirty;
        warn.hidden=!dirty||revision===s.revision;warn.textContent="其他管理员已更新计划，点击保存设置对比最新值。";
        const info=(v,name)=>[[name+"上次执行",recordTime(v.time)],[name+"最近成功",recordTime(v.success)],[name+"耗时",v.time?v.duration+" ms":"—"],[name+"结果",v.error||(v.time?"成功":"—")]];
        facts.replaceChildren(detailFacts([["下次计划",recordTime(s.next)],["下次重试",recordTime(s.retry_at)],["连续失败",String(s.failures)],["本轮重试",String(s.retries)]],info(s.automatic,"自动"),info(s.manual,"手动")));
      };
    }
    function historyList(){
      const p=panel("执行历史"),bar=el("div",undefined,"bk-tools"),area=el("div",undefined,"bk-log-area"),pager=recordPager(load,jobs,area,"备份执行历史");
      let painted;
      lock=busy=>{area.inert=busy;pager.busy(busy);area.setAttribute("aria-busy",String(busy));};
      const reset=()=>{jobs.page=1;load();};
      bar.append(searchBox("搜索任务 ID、文件名或操作人",jobs.search,v=>{jobs.search=v;jobs.page=1;queue(300);}),
        drop("全部任务",opNames,jobs.filters.kind,v=>{jobs.filters.kind=v;reset();}),
        drop("全部结果",{success:"成功",failed:"失败",denied:"拒绝",partial:"部分成功",unknown:"待核对"},jobs.filters.status,v=>{jobs.filters.status=v;reset();}));
      p.append(bar,failure,area,pager.element);body.append(p);
      draw=async(requestSignal,reading)=>{
        const result=await call("history",{page:jobs.page,size:jobs.size,search:jobs.search,...jobs.filters},false,requestSignal);
        if(!area.isConnected||requestSignal.aborted||reading())return;
        const pages=Math.max(1,Math.ceil(result.total/jobs.size));jobs.page=Math.min(jobs.page,pages);
        const key=JSON.stringify([jobs.search,jobs.filters,jobs.page,jobs.size,result.total,result.items]);
        if(key===painted){pager.update(pages);return;}
        const grid=table(["执行时间","类型","操作人","文件或对象","大小","耗时","结果","说明","操作"],result.items.map(x=>{
          const kind=x.action.split(".").at(-1);
          return [beijingTime(new Date(x.at)),x.attempt?"自动重试 "+x.attempt:opNames[kind]||kind,x.actor,x.object,bytes(x.bytes),x.duration==null?"—":x.duration+" ms",
            nodeFlag(({success:"成功",failed:"失败",unknown:"待核对",partial:"部分成功",denied:"拒绝"})[x.result]||x.result,x.result==="success"?"good":"bad"),x.note,
            nodeLink("查看审计",()=>auditPage.go(x.node,x.request||x.id,false,group))];
        }));
        if(!result.items.length)ui.empty(grid,jobs.search||Object.values(jobs.filters).some(Boolean)?"没有符合条件的执行记录":"暂无备份执行记录");
        const fields=[...grid.querySelectorAll("th")].map(x=>x.textContent);
        for(const tr of grid.querySelectorAll("tbody tr"))[...tr.cells].forEach((cell,i)=>cell.dataset.label=fields[i]);
        grid.classList.add("bk-log-grid");
        layout(grid,[145,90,85,190,80,75,78,130,100],3);
        listMotion.replace(area,grid,jobs);painted=key;pager.update(pages);
      };
    }
    function storage(){
      const p=panel("存储管理",[button("扫描备份目录",()=>dialogs.scan()),button("校验全部",()=>dialogs.verifyAll())]),area=el("div");
      p.append(area);body.append(p);
      draw=()=>{
        const v=data.disk,s=data.job;
        const usage=k=>bytes(data.used[k]||0)+" · "+(data.count[k]||0)+" 份";
        area.replaceChildren(detailFacts([["备份目录",data.root,true],["当前对象目录",data.directory,true]],
          [["自动备份",usage("auto")],["手动备份",usage("manual")],["恢复前备份",usage("pre")],["受保护（已计入）",usage("protected")]],
          [["磁盘总容量",v.error?"—":bytes(v.total)],["磁盘可用",v.error?"—":bytes(v.available)],["使用率",v.error||!Number.isFinite(v.percent)?"—":v.percent.toFixed(2)+"%"],["最低预留",bytes(v.reserve)]],
          [["最近扫描",recordTime(s.scanned)],["最近全量校验",recordTime(s.checked)],["最近清理",recordTime(s.pruned)],["清理结果",s.warning||(s.pruned?"正常":"—")]]));
        const mean=data.count.auto?data.used.auto/data.count.auto:0;
        area.append(el("p",mean?"按当前平均文件大小估算，保留 "+s.settings.keep+" 份自动备份约需 "+bytes(mean*s.settings.keep)+"。":"生成自动备份后可按平均文件大小估算存储需求。","help"));
      };
    }
    choose(tab);
  }
  return {show,openTab};
})();
function updateBackupAccess(){
  $(".backup-panel")?.dispatchEvent(new Event("accesschange"));
}
