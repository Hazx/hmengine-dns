// Copyright (c) 2026 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

"use strict";

// 以最近一次列表响应的服务端时间为基准，不用浏览器的本地时区判断有效期。
function recordServerNow() {
  return state?.now ? state.now + Math.floor((performance.now() - (state.receivedAt ?? performance.now())) / 1000)
    : Math.floor(Date.now() / 1000);
}

function domainQueryFailure(error) {
  state=null;
  showPageLoading(error.message);
  const field = searchBox("搜索域名、记录、负责人、项目或备注", recordList.search, v => recordList.search = v);
  $("#content").append(field, button("重新查询", () => { recordList.page=1; return refresh(); }));
}

function chosenRecords(rows, outside, redraw) {
  const dialog = recordModal("已选记录");
  const prefix = "hmengine-dns.selected.";
  const list = {key:"selected", prefix, size:readRecordPageSize(prefix), page:1};
  const body = el("div",undefined,"record-check-list");
  const pager = recordPager(draw,list);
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
    body.replaceChildren(table(["域名","视图","类型","记录值","范围","操作"],items.slice(start,start+list.size).map(r=>[
      r.name,r.view||"默认",r.type,r.value,outside.has(r.id)?el("span","筛选外","badge warn"):"筛选内",
      button("移除",()=>{selected.delete(r.id);changed();}),
    ])));
    pager.update(pages);
  }
  dialog.append(header,body,pager.element);
  draw();
}

function showRecycleBin() {
  const dialog = recordModal("回收站");
  const prefix = "hmengine-dns.recycle.";
  const list = {key:"recycle",prefix,size:readRecordPageSize(prefix),page:1};
  const pane=el("div",undefined,"record-bin");
  const toolbar=el("div",undefined,"record-check-toolbar");
  const body=el("div",undefined,"record-check-list");
  const pager=recordPager(load,list);
  const total=el("p","","help");
  let query="",data,timer,serial=0;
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
    body.inert=true;save.disabled=true;
    timer=setTimeout(async()=>{
      try {
        const result=await recordQuery("recycle",{search:query,page:list.page,size:list.size});
        if(ticket!==serial||!pane.isConnected)return;
        if(!data){input.value=result.retention_days;input.disabled=false;}
        data=result;
        list.page=data.page;
        total.textContent="共 "+data.total+" 条 · 从删除时起保留 "+data.retention_days+" 天，超期自动清理。";
        const rows=data.rows.map(item=>{
          const r=item.record;
          const seconds=item.deleted_at+data.retention_days*86400-data.now;
          const remaining=seconds>=86400?Math.floor(seconds/86400)+" 天":seconds>=3600?Math.floor(seconds/3600)+" 小时":"不足 1 小时";
          return [r.name,r.view||"默认",r.type,r.value,item.deleted_by,recordTime(item.deleted_at),
            remaining,button("恢复",()=>restore(r))];
        });
        body.replaceChildren(table(["域名","视图","类型","记录值","删除人","删除时间","剩余保留","操作"],rows));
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
  function restore(record){
    const form=el("form",undefined,"form-grid record-restore");
    const missing=record.view && !(data.views||[]).some(v=>v.name===record.view);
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
      const label=el("label",undefined,"full record-unlink");
      const box=el("input");box.type="checkbox";box.name="detach";
      label.append(box,"解除常用记录关联，使用删除时的记录值");form.append(label);
    }
    form.append(action);
    form.onsubmit=async event=>{
      event.preventDefault();
      if(select.selectedIndex<0)return notice("请选择有效的解析视图。");
      const values=new FormData(form);
      const change={action:"recover",ids:[record.id],restore_view:select.value,detached:values.has("detach"),
        expires:expirySeconds(values.get("expires"),record.expires_at)};
      preview.disabled=true;
      try { await planRecordChange(change,{parent:dialog,revision:data.revision}); }
      catch(err){notice(err.message);}finally{preview.disabled=false;}
    };
    pane.hidden=true;
    dialog.append(form);
  }
  load();
}

// 写请求返回不明确时，只向同一管理对象核对操作回执，绝不换 ID 自动重发。
async function submitDomainChange(command,preview,signal) {
  try {
    return await recordCall("apply",command,signal);
  } catch(error){
    if (signal.aborted || (error.status && error.status<500))throw error;
    const unknown="提交结果暂时无法确认，请核对记录或操作审计后再处理。操作 ID "+command.id;
    if (!preview.fingerprint)throw Error(unknown);
    for (const delay of [200,650,1200]) {
      await new Promise(resolve=>setTimeout(resolve,delay));
      if(signal.aborted) throw error;
      try {
        const result=await recordQuery("result",{id:command.id,fingerprint:preview.fingerprint},signal);
        if (result.committed)return result;
        if (result.committed===false && delay===1200)
          throw Object.assign(Error("尚未查到提交回执，请刷新核对后重试。操作 ID "+command.id),{missing:true});
      } catch(check) {
        if(check.missing || check.status===409)throw check;
      }
    }
    throw Error(unknown);
  }
}
