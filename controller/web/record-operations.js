// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

"use strict";

// 以最近一次列表响应的服务端时间为基准，不用浏览器的本地时区判断有效期。
function recordServerNow() {
  return state?.now ? state.now + Math.floor((performance.now() - (state.receivedAt ?? performance.now())) / 1000)
    : Math.floor(Date.now() / 1000);
}

function chosenRecords(rows, outside, redraw) {
  ui.selectionReview({title:"已选记录",key:"selected",wide:true,items:rows,selected:recordList.selected,
    outside,removeLabel:"移除筛选外记录",redraw,
    headers:["域名","视图","类型","记录值"],cells:r=>[r.name,r.view||"默认",r.type,r.value]});
}

function showRecycleBin() {
  recoveryUI.bin("records",{recordRestore:restore});
  function restore(dialog,pane,data,record,common,viewID,setEditing){
    const position=dialog.scrollTop;
    const form=el("form",undefined,"form-grid record-restore");
    const missing=record.view && !(data.views||[]).some(v=>v.name===record.view && (!viewID||v.id===viewID));
    const views=recordViewField(data.views,record.view);
    const select=$("select",views);
    if (missing) {
      select.selectedIndex=-1;
      form.append(el("p","原视图已删除，请重新选择恢复视图。","help full"));
    }
    if(record.expires_at&&record.expires_at<=data.now)form.append(el("p","原记录已到期。启用的记录需指定未来时间，或清空到期时间后永久恢复。","zone-warning full"));
    const expiry=field("到期时间（北京时间，留空为永久）","expires",expiryInput(record.expires_at),"datetime-local");
    const action=el("div",undefined,"dialog-actions full");
    const preview=el("button","预览恢复","primary");preview.type="submit";
    action.append(button("返回列表",()=>{form.remove();pane.hidden=false;dialog.scrollTop=position;}),preview);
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
    let priorError;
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
      try { if(messageText.textContent===priorError)closeMessage(); await planRecordChange(change,{parent:dialog,revision:data.revision}); }
      catch(err){priorError=err.message;notice(err.message);}finally{preview.disabled=false;}
    };
    pane.hidden=true;dialog.scrollTop=0;
    dialog.append(ui.drawerForm(form));
    const initial=JSON.stringify(ui.drawerValues(form));
    setEditing(()=>form.isConnected&&JSON.stringify(ui.drawerValues(form))!==initial);
  }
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
