// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

"use strict";

// 本地清单的文件名与 JSON 格式标识分开，下载不改变备份目录中的原名。
window.DNSForms = (() => {
  const scopes={all:"全部",filtered:"筛选结果",selected:"已选"};
  const recent=new WeakMap();
  let lastTime="",sequence=0;
  function stamp(){
    const time=new Date(Date.now()+8*3600000).toISOString().slice(0,19).replace(/[-:]/g,"").replace("T","-");
    sequence=time===lastTime?sequence+1:0;
    lastTime=time;
    return time+(sequence?"-"+sequence:"");
  }
  function filename(kind,extension,scope,count){
    return ["dns",kind,scope,count,stamp()].filter(x=>x!==undefined&&x!=="").join("-")+"."+extension;
  }
  function file(name,blob){
    const link=el("a");
    link.download=name.startsWith("dns-")?name:"dns-"+name.replace(/^hmengine-dns-/,"");
    link.href=URL.createObjectURL(blob);
    try{link.click();}finally{setTimeout(()=>URL.revokeObjectURL(link.href),30000);}
    // 浏览器只确认发起下载，最终保存位置及取消由用户掌控。
    return link.download;
  }
  function download(kind,data,scope,count,limit){
    const name=filename(kind,"json",scope,count);
    let blob=new Blob([JSON.stringify(data,null,2)],{type:"application/json;charset=utf-8"});
    const max=limit?limit*1024*1024:Infinity;
    if(blob.size>max)blob=new Blob([JSON.stringify(data)],{type:"application/json;charset=utf-8"});
    file(name,blob);
    if(limit&&(blob.size>max||count>100000)){
      const d=recordModal("清单需要分批导入",false,"center");
      d.append(el("p","已发起完整清单下载。文件超过单次导入限制，请先按视图、项目或关键字缩小范围，分批导出。","help"),
        el("p","每份文件不超过 "+limit+" MB，且不超过 10 万条。同一记录集和有顺序依赖的规则应放在同一份中。跨环境完整迁移请使用全局备份。","help"));
    }
    return name;
  }
  function scopeLabel(scope,count,unit="条"){
    return "导出"+scopes[scope]+" · "+count+" "+unit;
  }
  function action(label,task,cls){
    const b=button(label,()=>run(b,task),cls);
    return b;
  }
  // 任务开始时固定身份、目标和窗口，关闭后或切换对象后丢弃迟到的响应。
  async function run(b,task){
    if(b.disabled||b.hasAttribute("aria-busy")||performance.now()<(recent.get(b)||0))return;
    const owner=user,group=managementKey,origin=page,signal=pageController?.signal;
    const dialog=b.closest("dialog"),surface=dialog?.firstElementChild;
    const live=()=>user===owner&&group===managementKey&&page===origin&&!signal?.aborted&&b.isConnected&&
      (!dialog||dialog.open&&surface?.isConnected);
    const before=b.textContent;
    b.disabled=true;b.setAttribute("aria-busy","true");b.classList.add("export-busy");
    const pending="正在生成文件，请稍候。";
    const timer=setTimeout(()=>{if(live()&&(motion.top()||null)===dialog)notice(pending,true);},450);
    try{
      const name=await task(live);
      if(name){
        recent.set(b,performance.now()+650);
        if(typeof name==="string"&&live()&&(motion.top()||null)===dialog)notice("已发起下载 · "+name,true);
      }
    }catch(e){
      if(live()&&e.name!=="AbortError")notice("导出失败。"+e.message);
    }finally{
      clearTimeout(timer);
      if(messageText.textContent===pending)closeMessage();
      b.removeAttribute("aria-busy");b.classList.remove("export-busy");
      if(!b.closest("[inert]")&&b.textContent===before&&!b.hasAttribute("data-export-empty"))b.disabled=false;
    }
  }
  return {action,run,file,download,filename,scopeLabel};
})();

function recordHoldButton(label, execute, signal, hint = "") {
  const action = label.replace(/^长按\s*3\s*秒(?:以)?\s*/, "");
  if(!hint||["请长按 3 秒确认","需要长按3秒执行变更","请长按 3 秒确认存储操作"].includes(hint))hint="请长按 3 秒"+action;
  const control = el("button", label, "record-hold");
  control.type = "button";
  const ring = el("span", undefined, "record-hold-progress");
  ring.hidden = true;
  ring.setAttribute("aria-hidden", "true");
  control.append(ring);
  const duration = 3000;
  let hold = null;
  let completed = false;

  function stop() {
    if (!hold) return;
    cancelAnimationFrame(hold.frame);
    hold = null;
    ring.hidden = true;
  }
  function progress(now) {
    const elapsed = now - hold.started;
    if (elapsed < duration) {
      ring.style.setProperty("--hold-progress", `${Math.max(0, elapsed) / duration * 100}%`);
      hold.frame = requestAnimationFrame(progress);
      return;
    }
    stop();
    completed = true;
    if(control.isConnected&&!control.disabled&&!signal.aborted&&DNSImport.canSubmit(control))execute();
  }
  function start(pointerID) {
    if (hold || control.disabled) return;
    completed = false;
    ring.style.setProperty("--hold-progress", "0%");
    ring.hidden = false;
    hold = { pointerID, started: performance.now(), frame: requestAnimationFrame(progress) };
  }

  control.onpointerdown = (event) => {
    if (!event.isPrimary || event.button !== 0) return;
    control.setPointerCapture(event.pointerId);
    start(event.pointerId);
  };
  control.onpointermove = (event) => {
    if (hold?.pointerID !== event.pointerId) return;
    const bounds = control.getBoundingClientRect();
    if (event.clientX < bounds.left || event.clientX > bounds.right ||
        event.clientY < bounds.top || event.clientY > bounds.bottom) {
      stop();
      control.releasePointerCapture(event.pointerId);
    }
  };
  control.onpointerup = control.onpointercancel = control.onlostpointercapture = (event) => {
    if (hold?.pointerID === event.pointerId) stop();
  };
  control.oncontextmenu = (event) => event.preventDefault();
  control.onclick = () => {
    if (!completed && !control.disabled) notice(hint);
  };
  function holdKey(event) {
    return event.key === " " || event.key === "Enter";
  }
  control.onkeydown = (event) => {
    if (!holdKey(event)) return;
    event.preventDefault();
    if (!event.repeat) start(null);
  };
  control.onkeyup = (event) => {
    if (!holdKey(event)) return;
    event.preventDefault();
    if (hold?.pointerID === null) {
      stop();
      notice(hint);
    }
  };
  control.onblur = stop;
  window.addEventListener("blur", stop, { signal });
  document.addEventListener("visibilitychange", stop, { signal });
  signal.addEventListener("abort", stop, { once: true });
  return control;
}
