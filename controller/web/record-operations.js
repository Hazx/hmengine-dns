// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

"use strict";

// 以最近一次列表响应的服务端时间为基准，不用浏览器的本地时区判断有效期。
function recordServerNow() {
  return state?.now ? state.now + Math.floor((performance.now() - (state.receivedAt ?? performance.now())) / 1000)
    : Math.floor(Date.now() / 1000);
}

function chosenRecords(rows, outside, redraw) {
  const dialog = recordModal("已选记录",false,"wide");
  const prefix = "hmengine-dns.selected.";
  const list = {key:"selected", prefix, size:readRecordPageSize(prefix), page:1};
  const body = el("div",undefined,"record-check-list");
  const pager = recordPager(draw,list,body,"已选记录");
  const selected = recordList.selected;
  const count = el("span",undefined,"help");
  const remove = button("移除筛选外记录",()=>{
    for (const id of outside) selected.delete(id);
    changed();
  });
  const header = el("div",undefined,"record-check-toolbar");
  header.append(count,remove);
  function changed() {
    redraw();
    if (!selected.size) dialog.close();
    else draw();
  }
  function draw() {
    const items=rows.filter(r=>selected.has(r.id));
    const pages=Math.max(1,Math.ceil(items.length/list.size));
    list.page=Math.min(pages,list.page);
    const start=(list.page-1)*list.size;
    count.textContent="共 "+items.length+" 条 · 筛选外 "+items.filter(r=>outside.has(r.id)).length+" 条";
    remove.hidden=!items.some(r=>outside.has(r.id));
    listMotion.replace(body,table(["域名","视图","类型","记录值","范围","操作"],items.slice(start,start+list.size).map(r=>[
      r.name,r.view||"默认",r.type,r.value,outside.has(r.id)?el("span","筛选外","badge warn"):"筛选内",
      button("移除",()=>{selected.delete(r.id);changed();}),
    ])),list);
    pager.update(pages);
  }
  dialog.append(header,body,pager.element);
  draw();
}

function showRecycleBin() {
  const dialog = recordModal("回收站",false,"wide");
  const prefix = "hmengine-dns.recycle.";
  const list = {key:"recycle",prefix,size:readRecordPageSize(prefix),page:1};
  const pane=el("div",undefined,"record-bin");
  const toolbar=el("div",undefined,"record-check-toolbar");
  const body=el("div",undefined,"record-check-list list-recycle");
  const pager=recordPager(load,list,body,"域名记录回收站");
  const total=el("p","","help");
  let query="",data,timer,serial=0,restoreChanged=()=>false;
  const search=searchBox("搜索域名、类型、记录值、项目或删除人","",value=>{
    query=value; list.page=1; load(300);
  });
  const days=field("保留天数","retention",30,"number");
  const input=$("input",days);
  input.min=1;input.max=3650;input.required=true;input.disabled=true;
  const save=button("修改期限",()=>{
    if (!input.reportValidity())return;
    return planRecordChange({action:"retention",retention_days:Number(input.value)},{parent:dialog,revision:data.revision});
  });
  toolbar.append(search,days,save);
  pane.append(toolbar,total,body,pager.element);
  dialog.append(pane);
  dialog.addEventListener("close",()=>{serial++;clearTimeout(timer);},{once:true});
  function load(delay=0) {
    const ticket=++serial;
    clearTimeout(timer);
    body.inert=true;pager.busy(true);save.disabled=true;
    timer=setTimeout(async()=>{
      try {
        const result=await recordQuery("recycle",{search:query,page:list.page,size:list.size});
        if(ticket!==serial||!pane.isConnected)return;
        if(!data){
          input.value=result.retention_days;input.disabled=false;
          ui.drawerDraft(dialog,()=>[input.value,restoreChanged()]);
        }
        data=result;
        list.page=data.page;
        total.textContent="共 "+data.total+" 条 · 从删除时起保留 "+data.retention_days+" 天，超期自动清理。";
        const rows=data.rows.map(item=>{
          const r=item.record;
          const seconds=item.deleted_at+data.retention_days*86400-data.now;
          const remaining=seconds>=86400?Math.floor(seconds/86400)+" 天":seconds>=3600?Math.floor(seconds/3600)+" 小时":"不足 1 小时";
          return [r.name,r.view||"默认",r.type,r.value,item.deleted_by,recordTime(item.deleted_at),
            remaining,button("恢复",()=>restore(r,item.common,item.view_id))];
        });
        listMotion.replace(body,table(["域名","视图","类型","记录值","删除人","删除时间","剩余保留","操作"],rows),{...list,search:query});
        body.inert=false;save.disabled=!businessEditable();
        pager.element.hidden=false;pager.update(Math.max(1,Math.ceil(data.total/list.size)));
      } catch(err){
        if(ticket!==serial||!pane.isConnected)return;
        total.textContent=err.message;
        body.replaceChildren(button("重新查询",()=>load()));
        body.inert=false;pager.element.hidden=true;
      }
    },delay);
  }
  function restore(record,common,viewID){
    const form=el("form",undefined,"form-grid record-restore");
    const missing=record.view && !(data.views||[]).some(v=>v.name===record.view && (!viewID||v.id===viewID));
    const views=recordViewField(data.views,record.view);
    const select=$("select",views);
    if (missing) {
      select.selectedIndex=-1;
      form.append(el("p","原视图已删除，请重新选择恢复视图。","help full"));
    }
    const expiry=field("到期时间（北京时间，留空为永久）","expires",expiryInput(record.expires_at),"datetime-local");
    const action=el("div",undefined,"dialog-actions full");
    const preview=el("button","预览恢复","primary");preview.type="submit";
    action.append(button("返回列表",()=>{form.remove();pane.hidden=false;}),preview);
    form.append(el("strong",record.name+" · "+record.type+" · "+record.value,"full"),views,expiry);
    if(record.common_record_id){
      const choices=[];
      const status=common?.status;
      const current=common?.current, dest=common?.target;
      if(status==="active")choices.push(["","保留原关联 · "+commonIdentity(current)]);
      if(status==="disabled")choices.push(["enable","启用原常用记录并关联 · "+commonIdentity(current)]);
      if(status==="merged"&&dest&&!dest.disabled&&dest.type===record.type)choices.push(["target","关联到合并保留项 · "+commonIdentity(dest)]);
      if(["deleted","merged"].includes(status))choices.push(["restore","同时恢复并启用原常用记录 · "+commonIdentity(common.deleted)]);
      choices.push(["detach","解除关联 · 保留删除时的值 "+record.value]);
      if(choices.length>1 && status!=="active") choices.unshift(["choose","请选择原关联的处理方式"]);
      const pick=recordSelect("常用记录关联","linkMode",choices);
      pick.classList.add("full");
      form.append(pick);
      if(status==="missing"||status==="incompatible")form.append(el("p","原常用记录已清理或类型不匹配，只能使用原值独立恢复。","help full"));
    }
    form.append(action);
    form.onsubmit=async event=>{
      event.preventDefault();
      if(select.selectedIndex<0)return notice("请选择有效的解析视图。");
      const values=new FormData(form);
      const mode=values.get("linkMode");
      if(mode==="choose")return notice("请选择常用记录的恢复方式。");
      const change={action:"recover",ids:[record.id],restore_view:select.value,detached:mode==="detach",
        common_action:mode && mode!=="detach" ? mode : undefined,
        expires:expirySeconds(values.get("expires"),record.expires_at)};
      preview.disabled=true;
      try { await planRecordChange(change,{parent:dialog,revision:data.revision}); }
      catch(err){notice(err.message);}finally{preview.disabled=false;}
    };
    pane.hidden=true;
    dialog.append(ui.drawerForm(form));
    const initial=JSON.stringify(ui.drawerValues(form));
    restoreChanged=()=>form.isConnected&&JSON.stringify(ui.drawerValues(form))!==initial;
  }
  load();
}

// 写请求返回不明确时，只向同一管理对象核对操作回执，绝不换 ID 自动重发。
async function submitRecordCommand(command,preview,signal,call,query) {
  const release=ui.drawerPending(motion.top());
  try {
    return await call("apply",command,signal);
  } catch(error){
    if (signal.aborted || error.committed || (error.status && error.status<500))throw error;
    const unknown="提交结果暂时无法确认，请核对记录或操作审计后再处理。操作 ID "+command.id;
    if (!preview.fingerprint)throw Error(unknown);
    for (const delay of [200,650,1200]) {
      await new Promise(resolve=>setTimeout(resolve,delay));
      if(signal.aborted) throw error;
      try {
        const result=await query("result",{id:command.id,fingerprint:preview.fingerprint},signal);
        if (result.committed)return result;
        if (result.committed===false && delay===1200)
          throw Object.assign(Error("尚未查到提交回执，请刷新核对后重试。操作 ID "+command.id),{missing:true});
      } catch(check) {
        if(check.missing || check.status===409)throw check;
      }
    }
    throw Error(unknown);
  } finally {
    release();
  }
}
