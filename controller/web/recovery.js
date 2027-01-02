// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

"use strict";

// 回收站快照和审计历史是两类恢复依据。历史恢复只提交事件和原 ID。
const recoveryUI=(()=>{
  function offer(target,open,archive=false){
    if(page!==target||messagePopup.hidden||!messagePopup.classList.contains("success")||!messageText.textContent.includes("找回"))return;
    const scope=managementKey,account=user;
    const jump=button(archive?"查看回收站":"查看删除历史",()=>{
      closeMessage();
      if(page!==target||account!==user||managementKey!==scope||motion.top()||refreshPending)throw Error("页面已切换，请在对应栏目打开删除记录。");
      return open();
    },"plain recovery-jump");
    messageText.append(" ",jump);
  }
  function history({title,read,current,describe,restore,openHistory}) {
    const dialog=recordModal(title,false,"wide");
    const nav=el("div",undefined,"ui-segments record-tabs"),panel=el("div",undefined,"recovery-history");
    const buttons=["待恢复","当前已存在"].map((text,i)=>button(text,()=>load(i)));
    nav.append(...buttons);
    dialog.append(nav,el("p","仅列出审计保留期内每个对象最近一次删除。已有相同 ID 的对象请先比较当前配置。","help"),panel);
    function load(index) {
      buttons.forEach((b,i)=>{b.classList.toggle("primary",i===index);b.setAttribute("aria-pressed",String(i===index));});
      const host=el("div");
      panel.replaceChildren(host);
      zonePage.historyPager(host,(page,signal)=>read(index?"restored":"deleted",page,signal),(body,result)=>{
        if(!result.items?.length){
          body.append(el("p",index?"没有已重新出现的对象。":"没有待恢复的删除记录。","empty"));
          return;
        }
        const rows=result.items.map(item=>{
          const now=current(item.id);
          const compare=()=>{
            const d=recordModal("比较当前配置",false,"wide");
            d.append(el("p","同一对象当前已存在。回退会影响现有配置，请在变更历史中核对版本。","help"),
              table(["删除前 · 版本 "+item.revision,"当前 · 版本 "+result.revision],[[describe(item.value),describe(now)]]));
            d.append(button("查看变更历史",()=>{d.close();openHistory(now);}));
          };
          const control=index?(now?button("比较当前配置",compare):"请刷新列表"):
            businessEditable()?button("恢复",()=>restore(item)):"仅查看";
          return [recordTime(item.time),item.actor,item.revision,describe(item.value),index?"已存在":"待恢复",control];
        });
        body.append(table(["删除时间","操作员","版本","删除前配置","当前状态","操作"],rows));
      });
    }
    load(0);
  }
  const nameOf=r=>r.name||r.value;
  const entity=x=>x.record||x.rule;
  const isExpired=(r,now)=>r.expires_at>0&&r.expires_at<=now;
  function status(r,now){
    return r.disabled?"停用":isExpired(r,now)?"已到期":"启用";
  }
  function resultText(rows,preview=false){
    const now=recordServerNow();
    const counts=new Map();
    for(const r of rows){const key=status(r,now);counts.set(key,(counts.get(key)||0)+1);}
    return (preview?"预计恢复 ":"已恢复 ")+rows.length+" 条 · "+[...counts].map(([k,n])=>k+" "+n+" 条").join("，");
  }
  function cleanup(host,preview,days) {
    const c=preview.cleanup;
    if(!c){
      host.append(el("p","期限调整适用于本栏目的整个回收站，包括筛选外对象。请核对永久清理提示。","zone-warning"));
      return true;
    }
    const cutoff=recordServerNow()-Math.min(c.days,days)*86400;
    host.append(el("p","整个回收站 · "+c.days+" 天 → "+days+" 天 · 预计永久清理 "+c.count+" 条。按提交时的北京时间计算，当前截止时间约为 "+recordTime(cutoff)+(c.count?"，永久清理无法撤销。":"，延长期限不会找回已过期条目。"),c.count?"zone-warning":"help"));
    if(c.count){
      if(host.classList.contains("library-review"))host.append(el("p","原常用记录清理后，相关域名仍可解除关联，使用删除时的值恢复。","help"));
      const details=el("details",undefined,"recovery-examples");
      details.append(el("summary","核对清理对象"+(c.count>c.examples.length?"（前 "+c.examples.length+" 条）":"")));
      for(const line of c.examples)details.append(el("div",line));
      host.append(details);
    }
    return !!c.count;
  }
  function bin(kind,{recordRestore,commonHistory}={}) {
    const block=kind==="blocks",common=kind==="common",records=!block&&!common;
    const title=(block?"屏蔽规则":common?"常用记录":"域名记录")+"回收站";
    const dialog=recordModal(title,false,"wide"),pane=el("div",undefined,"recovery-bin");
    const source=state.revision,lifetime=new AbortController(),{signal}=lifetime;
    const prefix=block?"hmengine-dns.blocks.recycle.":common?"hmengine-dns.common-bin.":"hmengine-dns.recycle.";
    const list={key:block?"recycle":common?"common_bin":"recycle",prefix,size:readRecordPageSize(prefix),page:1};
    let timer,ticket=0,data,pending=true,editing=false;
    const query=block?blockQuery:common?libraryQuery:recordQuery;
    const selected=new Map(),checks=new Map();
    const toolbar=el("div",undefined,"recovery-toolbar"),area=el("div",undefined,"recovery-grid");
    const pager=recordPager(()=>load(),list,area,title);
    const search=searchBox(block?"搜索域名、分类、来源或删除人":common?"搜索名称、记录、项目或删除人":"搜索域名、类型、记录值、项目或删除人","",()=>{list.page=1;load(260)});
    const fieldSearch=$("input",search);
    const days=field("保留天数","retention_days",30,"number"),input=$("input",days);
    Object.assign(input,{min:1,max:3650,required:true,disabled:true});
    const run=body=>{
      if(pending||!data||source!==state.revision)throw Error("请刷新回收站后重试");
      const opts={parent:dialog,revision:source,hold:body.ids?.length>1};
      if(block)return blockChange(body,opts);
      if(common)return libraryChange(body,opts);
      return planRecordChange(body,opts);
    };
    const save=button("修改期限",()=>input.reportValidity()&&run({action:common?"recycle_retention":"retention",retention_days:Number(input.value)}));
    const selectAll=el("input");selectAll.type="checkbox";selectAll.setAttribute("aria-label","全选本页");
    const stats=el("span",undefined,"help"),summary=el("div",undefined,"recovery-summary");
    const batch=button("批量恢复",()=>restoreSelected(),"primary"),clear=button("取消选择",()=>{selected.clear();sync()});
    toolbar.append(search,days,save);summary.append(stats,batch,clear);
    pane.append(toolbar,summary,area,pager.element);dialog.append(pane);
    const missing=r=>entity(r).view&&!(data.views||[]).some(v=>v.name===entity(r).view&&(!r.view_id||v.id===r.view_id));
    const stamp=()=>data.now+Math.floor((performance.now()-data.received)/1000);
    function sync(){
      const write=!pending&&data&&businessEditable();
      save.disabled=!write||Number(input.value)===data?.retention_days;
      batch.disabled=!write||!selected.size;
      clear.disabled=!selected.size;
      let n=0;
      for(const [id,box] of checks){box.checked=selected.has(id);if(box.checked)n++;}
      selectAll.checked=!!n&&n===checks.size;selectAll.indeterminate=!!n&&n<checks.size;
      if(data)stats.textContent=(fieldSearch.value?"匹配 ":"共 ")+data.total+" 条 · 保留 "+data.retention_days+" 天 · 已选 "+selected.size+" 条"+(selected.size>n?"（本页外 "+(selected.size-n)+" 条）":"");
    }
    input.oninput=sync;
    selectAll.onchange=()=>{
      if(selectAll.checked&&new Set([...selected.keys(),...checks.keys()]).size>200){notice("一次最多恢复 200 条，请减少选择");sync();return;}
      for(const row of data.rows||[]){
        const id=entity(row).id;
        if(selectAll.checked)selected.set(id,row);else selected.delete(id);
      }
      sync();
    };
    function choose(row){
      const id=entity(row).id,box=el("input");box.type="checkbox";box.setAttribute("aria-label","选择 "+nameOf(entity(row)));
      box.onchange=()=>{
        if(!box.checked)selected.delete(id);
        else if(selected.size===200)notice("一次最多恢复 200 条，请减少选择");
        else selected.set(id,row);
        sync();
      };
      checks.set(id,box);return box;
    }
    async function restoreSelected(){
      const issues=[];
      for(const row of selected.values()){
        const r=entity(row);
        const reason=!common&&missing(row)?"原视图缺失或已重建":records&&isExpired(r,stamp())&&!r.disabled?"需调整到期时间":
          records&&r.common_record_id&&row.common?.status!=="active"?"需确认常用记录关联":"";
        if(reason)issues.push([nameOf(r),reason]);
      }
      if(issues.length){
        const d=recordModal("本批次需要单独处理",true,"wide");
        d.append(el("p","已选 "+selected.size+" 条，其中 "+issues.length+" 条需单独恢复。请返回处理或取消勾选这些条目，整批尚未提交。","zone-warning"),table(["对象","原因"],issues));
        return;
      }
      batch.disabled=true;
      try{
        await run({action:block?"undelete":common?"recycle_restore":"recover",ids:[...selected.keys()]});
      }catch(e){
        if(signal.aborted||!dialog.open)return;
        if(e.status!==400)throw e;
        const d=recordModal("无法批量恢复",true,"wide");
        d.append(el("p","本批次未提交。"+e.message,"zone-warning"),el("p","请核对下列条目与现有配置。返回回收站后可调整勾选或单独恢复。","help"),
          table(["对象","所属范围","原状态"],[...selected.values()].map(x=>{
            const r=entity(x);
            return [nameOf(r),common?r.project||"—":r.view||(block?"所有视图":"默认"),status(r,stamp())];
          })));
      }finally{sync();}
    }
    function restore(row){
      const r=entity(row),ids=[r.id];
      if(records)return recordRestore(dialog,pane,data,r,row.common,row.view_id,fn=>editing=fn);
      if(common)return run({action:"recycle_restore",ids});
      if(!missing(row)&&!isExpired(r,stamp()))return run({action:"undelete",ids});
      const form=el("form",undefined,"form-grid");
      form.append(el("strong",r.name+" · "+blockText(r,"action"),"full"));
      const view=recordSelect("恢复视图","view",[["","请选择"],["v:","所有视图"],...(data.views||[]).map(v=>["v:"+v.name,v.name])],"");
      if(missing(row)){
        $("select",view).required=true;
        form.append(el("p","原视图已删除或重建。选择所有视图可能扩大规则范围。","zone-warning full"),view);
      }
      const mode=recordSelect("到期处理","mode",[["keep","保留原时间 · 恢复后仍已到期"],["date","指定未来时间"],["permanent","永久有效"]],"keep");
      const expiry=field("新到期时间（北京时间）","expires","","datetime-local");
      const expired=isExpired(r,stamp());
      if(expired){
        form.append(el("p","原规则已于 "+recordTime(r.expires_at)+" 到期。默认保留原到期时间。","help full"),mode,expiry);
        const update=()=>{expiry.hidden=$("select",mode).value!=="date";$("input",expiry).required=!expiry.hidden;};
        $("select",mode).onchange=update;update();
      }
      const actions=el("div",undefined,"dialog-actions full"),next=el("button","预览恢复","primary");
      const back=()=>{form.remove();pane.hidden=false;editing=false;dialog.scrollTop=position;};
      actions.append(button("返回列表",back),next);form.append(actions);
      form.onsubmit=async e=>{
        e.preventDefault();const values=new FormData(form),body={action:"undelete",ids};
        if(missing(row))body.restore_view=values.get("view").slice(2);
        if(values.get("mode")==="permanent")body.restore_expiry=0;
        if(values.get("mode")==="date")body.restore_expiry=expirySeconds(values.get("expires"));
        next.disabled=true;
        try{await run(body)}catch(e){notice(e.message)}finally{next.disabled=false}
      };
      const position=dialog.scrollTop;
      pane.hidden=true;dialog.append(ui.drawerForm(form));dialog.scrollTop=0;
      const initial=JSON.stringify(ui.drawerValues(form));editing=()=>JSON.stringify(ui.drawerValues(form))!==initial;
    }
    function cells(row){
      const r=entity(row),due=row.deleted_at+data.retention_days*86400;
      const identity=el("div",nameOf(r)),scope=block?blockText(r,"view"):r.view||"默认";
      if(common){
        const detail=el("details");
        detail.append(el("summary",nameOf(r)));
        for(const [key,val] of [["负责人",r.owner],["备注",r.remark],["原操作员",r.created_by],["创建时间",recordTime(r.created_at)],
          ["修改时间",recordTime(r.updated_at)],["域名回收站关联",row.references+" 条"],["记录 ID",r.id],["合并保留项 ID",row.target]]){
          if(val)detail.append(el("div",key+" · "+val,"help"));
        }
        identity.replaceChildren(detail);
      }
      identity.append(el("small",common?(r.project||"未填写项目"):[scope,r.expires_at&&"到期 "+recordTime(r.expires_at)].filter(Boolean).join(" · ")));
      const stampCell=el("div",recordTime(row.deleted_at));
      stampCell.append(el("small",row.deleted_by||"—"));
      const left=Math.max(0,due-stamp()),time=el("div",recordTime(due));
      time.append(el("small",left>86400?"剩余约 "+Math.ceil(left/86400)+" 天":left>3600?"剩余约 "+Math.ceil(left/3600)+" 小时":"不足 1 小时"));
      const actions=el("div",undefined,"recovery-actions");
      if(common)actions.append(button("历史",()=>commonHistory(r,source)));
      actions.append(button("恢复",()=>restore(row)));
      if(block)actions.append(button("彻底删除",()=>blockChange({action:"purge",ids:[r.id]},{
        parent:dialog,revision:source,hold:true,render(host){
          host.append(detailFacts([["域名",r.name,true],["匹配方式",blockText(r,"match")],["视图",scope],
            ["动作",blockText(r,"action")],["删除人",row.deleted_by],["删除时间",recordTime(row.deleted_at)],["清理时间",recordTime(due)]]));
        }
      }),"danger"));
      const value=block?blockText(r,"action")+" · "+blockText(r,"match"):r.type+" · "+r.value;
      const meta=el("div",value);
      if(common)meta.append(el("small",row.reason==="merge"?"合并移除":"主动删除"));
      return [choose(row),identity,meta,status(r,stamp()),stampCell,time,actions];
    }
    function load(delay=0){
      clearTimeout(timer);const n=++ticket;
      pending=true;area.inert=true;pager.busy(true);sync();
      timer=setTimeout(async()=>{
        try {
          const term=fieldSearch.value;
          const result=await query("recycle",{search:term,page:list.page,size:list.size,expected:source},signal);
          if(signal.aborted||n!==ticket||!pane.isConnected)return;
          if(result.revision!==source)throw Error("配置已更新，请关闭回收站并刷新页面。");
          if(!data){
            input.value=result.retention_days;input.disabled=false;
            ui.drawerDraft(dialog,()=>[input.value,editing&&editing()]);
          }
          data=result;data.received=performance.now();list.page=data.page;
          checks.clear();
          const rows=data.rows||[];
          const out=table([selectAll,common?"名称 / 项目":"域名 / 视图",block?"动作 / 匹配":"类型 / 记录","原状态","删除时间 / 删除人","清理时间","操作"],rows.map(cells));
          if(!rows.length){
            const empty=el("div",term?"没有符合条件的条目。":"回收站为空。","empty");
            if(term)empty.append(button("清空搜索",()=>{fieldSearch.value="";fieldSearch.dispatchEvent(new Event("input",{bubbles:true}));fieldSearch.focus()}));
            out.replaceChildren(empty);
          }
          listMotion.replace(area,out,{...list,search:term});
          pager.element.hidden=false;pager.update(Math.max(1,Math.ceil(data.total/list.size)));
          pending=false;sync();
        }catch(err){
          if(!signal.aborted&&n===ticket){
            pager.element.hidden=true;
            area.replaceChildren(el("p",err.message,"zone-warning"),button("重新查询",()=>load()));
          }
        }finally{if(n===ticket)area.inert=false;}
      },delay);
    }
    dialog.addEventListener("close",()=>{ticket++;clearTimeout(timer);lifetime.abort()},{once:true});
    load();
  }
  return {bin,history,cleanup,resultText,status,offer};
})();
