// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

"use strict";

// 跨栏目组件只操作当前 DOM，数据范围、权限和版本由调用方核对。
const ui = (() => {
  const paths = {
    overview:"M3 3h7v9H3z M14 3h7v5h-7z M3 16h7v5H3z M14 12h7v9h-7z",
    records:"M4 4h16v16H4z M4 9h16 M4 14h16 M9 9v11",
    common_records:"M12 2.8l2.9 5.95 6.6.95-4.8 4.65 1.15 6.55L12 17.8 6.15 20.9l1.15-6.55L2.5 9.7l6.6-.95z",
    blocks:"M21 12a9 9 0 1 1-18 0 9 9 0 0 1 18 0 M6 6l12 12",
    routing:"M3 7h17m-4-4 4 4-4 4 M21 17H4m4 4-4-4 4-4",
    zones:"M3 12a9 9 0 1 1 18 0 9 9 0 1 1-18 0 M3 12h18 M12 3c-5 5-5 13 0 18 5-5 5-13 0-18",
    views:"M2 12q10-15 20 0Q12 27 2 12z M15 12a3 3 0 1 1-6 0 3 3 0 0 1 6 0",
    policies:"M12 2.5 20 6v5q0 7-8 10.5Q4 18 4 11V6z M8.5 12l2.5 2.5 4.5-5",
    nodes:"M9 3h6v5H9z M2 16h6v5H2z M16 16h6v5h-6z M5 16v-4h14v4 M12 8v4",
    diagnose:"M3 4h18v16H3z M3 12h5l2-4 4 8 2-4h5",
    audit:"M4 5v5h5 M4 10a8.5 8.5 0 1 1 1.5 7 M12 7.5V12l3 2",
    backup:"M3 5c0-4 18-4 18 0s-18 4-18 0z M3 5v14q0 3 9 3 M21 5v6 M3 12q0 3 9 3 M14 17l4-4 4 4 M18 13v9",
    copy:"M9 8h10a2 2 0 0 1 2 2v9a2 2 0 0 1-2 2H9a2 2 0 0 1-2-2v-9a2 2 0 0 1 2-2z M4 16a1 1 0 0 1-1-1V5a2 2 0 0 1 2-2h10a1 1 0 0 1 1 1v1",
    search:"M17.5 10.5a7 7 0 1 1-14 0 7 7 0 1 1 14 0 M16 16l5 5",
    menu:"M3 5h18 M3 12h18 M3 19h18", close:"M5 5l14 14M5 19L19 5",
    user:"M16 8a4 4 0 1 1-8 0 4 4 0 0 1 8 0 M4 21v-2a8 6 0 0 1 16 0v2",
  };
  function icon(name) {
    const ns="http://www.w3.org/2000/svg";
    const svg=document.createElementNS(ns,"svg"),path=document.createElementNS(ns,"path");
    svg.setAttribute("viewBox","0 0 24 24");svg.setAttribute("class","ui-icon");svg.setAttribute("aria-hidden","true");
    path.setAttribute("d",paths[name]);svg.append(path);return svg;
  }
  function group(grid,title) {
    const h=el("h3",title,"ui-form-title full");grid.append(h);return h;
  }
  // 仅更新提示文字，保留节点、焦点和已有的无障碍关联。
  function hint(node, text) {
    if (node.textContent === text) return;
    interactions.resize(node, () => { node.textContent = text; });
  }
  // 每份草稿独立去抖。key 只包含影响结果的字段，正式提交不复用这里的结果。
  function previewTask(root, delay, lifetime = pageController.signal) {
    let timer, request, lastKey;
    function cancel() {
      clearTimeout(timer);
      request?.abort();
      request = lastKey = undefined;
    }
    function schedule(key, run) {
      const next = JSON.stringify(key);
      if (lifetime.aborted || (request && lastKey === next)) return false;
      cancel();
      lastKey = next;
      const task = request = new AbortController();
      const dialog = root.closest("dialog");
      const current = () => request === task && !task.signal.aborted && !lifetime.aborted &&
        root.isConnected && (!dialog || dialog.open);
      const onClose = () => { if (!dialog.open) cancel(); };
      const onAbort = () => cancel();
      dialog?.addEventListener("close",onClose,{signal:task.signal});
      lifetime.addEventListener("abort",onAbort,{once:true,signal:task.signal});
      timer = setTimeout(async () => {
        if (!current()) { if (request === task) cancel(); return; }
        try {
          await run(task.signal,current);
        } catch (error) {
          if (current()) {
            cancel();
            if (error.name !== "AbortError") notice(error.message);
          }
        } finally {
          dialog?.removeEventListener("close",onClose);
          lifetime.removeEventListener("abort",onAbort);
        }
      },delay);
      return true;
    }
    return {schedule,cancel};
  }
  function valid(input) {
    const extra=input.dataset.errorId;
    if(!extra)return;
    const error=document.getElementById(extra);
    if(error){
      error.removeAttribute("role");
      error.setAttribute("aria-hidden","true");
      motion.field(error,false);
    }
    const ids=(input.getAttribute("aria-describedby")||"").split(/\s+/).filter(id=>id&&id!==extra);
    if(ids.length)input.setAttribute("aria-describedby",ids.join(" "));else input.removeAttribute("aria-describedby");
    delete input.dataset.errorId;delete input.dataset.keepError;input.removeAttribute("aria-invalid");
  }
  function invalid(input,message,focus=true,keepUntilChecked=false) {
    if(!input)return;
    if(!message){valid(input);return input;}
    const current=input.dataset.errorId && document.getElementById(input.dataset.errorId);
    if(current)hint(current,message);
    else {
      valid(input);
      const text=el("small",message,"ui-field-error");text.id="field-error-"+newID();text.setAttribute("role","alert");
      input.dataset.errorId=text.id;
      input.setAttribute("aria-invalid","true");
      input.setAttribute("aria-describedby",[input.getAttribute("aria-describedby"),text.id].filter(Boolean).join(" "));
      const wrap=input.closest("label");
      if(wrap)wrap.append(text);else input.after(text);
      motion.field(text,true);
    }
    input.toggleAttribute("data-keep-error",keepUntilChecked);
    if(focus){input.focus({preventScroll:true});input.scrollIntoView({block:"nearest"})}return input;
  }
  // 文本框失焦会触发 change，保留已有提示直到真正输入，避免下方操作按钮移位。
  document.addEventListener("input",e=>{
    if(e.target?.dataset?.errorId && !e.target.hasAttribute("data-keep-error"))valid(e.target);
  },true);
  // 详情请求只有最后一次主动查看可以打开窗口。切换页面、重新选择和取消都令旧请求失效。
  let opening;
  function cancelOpening() {
    opening?.abort();
    opening=undefined;
  }
  document.addEventListener("keydown",event=>{if(event.key==="Escape")cancelOpening();},true);
  document.addEventListener("click",cancelOpening,true);
  async function readDetail(read) {
    cancelOpening();
    const request=opening=new AbortController(),life=pageController.signal;
    const parent=motion.top(),group=managementKey,account=user,target=current,section=page;
    const stop=()=>request.abort();
    life.addEventListener("abort",stop,{once:true});
    const active=()=>opening===request&&!request.signal.aborted&&!life.aborted&&
      parent===motion.top()&&account===user&&section===page&&target===current&&group===managementKey;
    try {
      const result=await read(request.signal);
      if(active())return result;
    } catch(error) {
      if(active()&&error.name!=="AbortError")throw error;
    } finally {
      life.removeEventListener("abort",stop);
      if(opening===request)opening=undefined;
    }
  }

  // 缓存页签仍在 DOM 中。子操作只归属于发起时的那一次访问。
  function detailGuard(dialog) {
    const pane=dialog?.querySelector(":scope > [data-detail-section]:not([hidden])");
    const visit=pane?.dataset.visit;
    return ()=>!pane||dialog.open&&!dialog.classList.contains("related-active")&&pane.isConnected&&!pane.hidden&&pane.dataset.visit===visit;
  }
  function detailLoading(host,label="读取详情") {
    const skeleton=el("div",undefined,"detail-pending");
    skeleton.setAttribute("role","status");
    skeleton.setAttribute("aria-label",label);
    for(let i=0;i<3;i++)skeleton.append(el("div",undefined,"skeleton-surface"));
    host.replaceChildren(skeleton);
    return skeleton;
  }
  function detailError(host,message,retry) {
    const error=el("div",undefined,"detail-retry");
    const text=el("span",message);
    text.setAttribute("role","alert");
    error.append(text);
    if(retry)error.append(button("重新读取",retry));
    host.replaceChildren(error);
    return error;
  }
  // 保存本窗口内各页签的实际内容。只在重新挂载后恢复内层滚动，不跨对象复用。
  function rememberPane(host) {
    const nodes=[host,...host.querySelectorAll("*")].filter(n=>n.scrollTop||n.scrollLeft);
    const positions=nodes.map(n=>[n,n.scrollTop,n.scrollLeft]);
    return ()=>{
      for(const [node,top,left] of positions){
        if(!node.isConnected)continue;
        node.scrollTop=top;node.scrollLeft=left;
      }
    };
  }

  function empty(root,title,action) {
    const area=root.matches(".empty")?root:root.querySelector(".empty");
    if(!area)return root;
    area.classList.add("ui-empty");area.replaceChildren(el("span",title));
    if(action)area.append(action);
    return root;
  }
  // 在筛选抽屉中提供逐项移除和清空操作，主表只保留固定位置的条件计数。
  const summaries=new WeakMap();
  function filterSummary(dialog,filter) {
    const state=summaries.get(filter);
    if(!state?.items.length)return;
    const box=chips(null,state.items,state.clear);
    box.addEventListener("click",e=>{
      if(e.target.closest("button"))dialog.close();
    },true);
    dialog.append(box);
  }
  function chips(filter,items,clear) {
    const active=items.filter(x=>x&&x.label);
    const box=el("div",undefined,"ui-chips");box.setAttribute("aria-label","已生效的筛选条件");
    if(filter){
      const criteria=active.filter(x=>!/^搜索\s*·/.test(x.label));
      summaries.set(filter,{items:active,clear});
      const label=criteria.length?"筛选 ("+criteria.length+")":"筛选";
      if(filter.textContent!==label)filter.textContent=label;
      filter.classList.toggle("ui-filter-on",!!criteria.length);
      filter.classList.add("ui-filter-button");
      filter.title=criteria.map(x=>x.label).join("\n");
      box.hidden=true;
      return box;
    }
    box.hidden=!active.length;
    for(const x of active){
      const b=button(x.label,x.remove,"ui-chip");
      b.title="移除筛选条件 · "+x.label;b.setAttribute("aria-label",b.title);
      b.append(icon("close"));box.append(b);
    }
    if(active.length&&clear)box.append(button("清空筛选",clear,"plain ui-link"));
    return box;
  }
  // 卡片沿用所属列表的排序、分页和偏好，控件独立于刷新的表格以保留焦点。
  function cardSort(title,list,sort) {
    const element=el("div",undefined,"ui-card-sort");
    element.setAttribute("role","group");
    element.setAttribute("aria-label",title+"排序");
    const by=recordSelect("排序方式","sort",list.columns.map(c=>[c.key,c.label]));
    const select=$("select",by),direction=button("",()=>sort(list.sort.key));
    select.onchange=()=>sort(select.value);
    element.append(by,direction);
    function update(){
      const asc=list.sort.direction==="asc";
      select.value=list.sort.key;
      direction.textContent=asc?"升序 ↑":"降序 ↓";
      direction.title=asc?"切换为降序":"切换为升序";
    }
    update();
    return {element,update};
  }
  // 浮栏与卡片共用定位范围，避免表格的横向滚动容器截断吸附效果。
  function batchRegion(panel, dock) {
    const region=el("div",undefined,"ui-batch-region");
    dock.classList.add("ui-batch-dock");
    dock.hidden=true;
    region.append(panel,dock);
    return region;
  }
  function batch({count,offPage,outside,actions=[],choices=[],view,removeOutside,clear,unit="条",noun="记录"}) {
    const box=el("div",undefined,"ui-batch");box.hidden=!count;
    box.setAttribute("role","group");box.setAttribute("aria-label","已选项目操作");
    if(!count)return box;
    const summary=el("div",undefined,"ui-chosen"),bar=el("div",undefined,"ui-commands");
    const total=el("strong","已选择 "+count+" "+unit);total.setAttribute("aria-live","polite");summary.append(total);
    if(offPage||outside){
      const note=el("div",undefined,"ui-chosen-note");
      if(offPage)note.append(el("span",offPage+" "+unit+"不在本页"));
      if(outside)note.append(el("span",outside+" "+unit+"在筛选范围外","ui-warn"));
      summary.append(note);
    }
    box.append(summary,bar);
    bar.append(...actions.filter(Boolean));
    if(view)box.append(button("查看已选",view,"plain ui-link ui-batch-view"));
    const extra=[...choices];
    if(outside&&removeOutside)extra.push(button("移除筛选外"+noun,removeOutside,"plain ui-warn"));
    if(extra.length){
      const menu=more(extra);
      menu.firstElementChild.setAttribute("aria-label","更多批量操作");
      bar.append(menu);
    }
    if(clear)box.append(button("取消选择",clear,"plain ui-link ui-batch-clear"));
    return box;
  }
  let activeMenu;
  function closeMenu(focus=false) {
    const m=activeMenu;if(!m)return;
    activeMenu=null;m.control.setAttribute("aria-expanded","false");
    motion.floatOut(m.list);
    if(focus)m.control.focus({preventScroll:true});
  }
  // 弹层与触发器之间始终留出间距。滚动时优先保留展开方向，
  // 仅在原侧放不下基本操作区时才翻转。
  function placePopup(control,panel,ideal,side,minimum=80) {
    const rect=control.getBoundingClientRect(),edge=10,gap=6;
    const width=document.documentElement.clientWidth, height=innerHeight;
    if(!control.isConnected||!rect.width||rect.bottom<=0||rect.top>=height)return;
    const above=rect.top-gap-edge,below=height-rect.bottom-gap-edge;
    if(!side)side=below>=ideal||below>=above?"below":"above";
    if(side==="above"&&above<minimum&&below>above)side="below";
    else if(side==="below"&&below<minimum&&above>below)side="above";
    const up=side==="above";
    panel.style.maxHeight=Math.max(0,Math.floor(up?above:below))+"px";
    // 侧栏滑入期间按其到达后的横向位置对齐。
    const shift=control.closest("#sidebar")?.getBoundingClientRect().left || 0;
    const x=Math.min(rect.right-shift,width-edge)-panel.offsetWidth;
    panel.style.left=Math.max(edge,Math.floor(x))+"px";
    panel.style.top=(up?Math.floor(rect.top-gap-panel.offsetHeight):Math.ceil(rect.bottom+gap))+"px";
    return side;
  }
  function menu(control,list) {
    if(list.showPopover)list.setAttribute("popover","manual");
    list.hidden=true;list.id||="commands-"+newID();
    list.classList.add("ui-menu");list.setAttribute("role","group");
    control.setAttribute("aria-controls",list.id);control.setAttribute("aria-expanded","false");
    control.onclick=()=>{
      if(activeMenu?.control===control)return closeMenu();
      closeMenu();activeMenu={control,list};list.hidden=false;
      control.setAttribute("aria-expanded","true");
      if(list.showPopover&&!list.matches(":popover-open"))list.showPopover();
      list.style.maxHeight="";
      list.scrollTop=0;
      if(!placePopup(control,list,list.scrollHeight+2))return closeMenu();
      motion.floatIn(list,control);
      list.querySelector("button:not(:disabled):not([hidden])")?.focus({preventScroll:true});
    };
    list.addEventListener("click",e=>{if(e.target.closest("button:not(:disabled)"))closeMenu(true)},true);
    list.addEventListener("keydown",e=>{
      if(!["ArrowDown","ArrowUp","Home","End"].includes(e.key))return;
      const rows=[...list.querySelectorAll("button:not(:disabled):not([hidden])")];
      e.preventDefault();const i=rows.indexOf(document.activeElement);
      rows[e.key==="Home"?0:e.key==="End"?rows.length-1:(i+(e.key==="ArrowUp"?-1:1)+rows.length)%rows.length]?.focus();
    });
  }
  function more(items) {
    const wrap=el("div",undefined,"ui-more"),list=el("div"),toggle=button("更多");
    list.append(...items.filter(Boolean));list.setAttribute("aria-label","更多操作");
    wrap.append(toggle,list);wrap.hidden=!list.childElementCount;menu(toggle,list);return wrap;
  }
  for(const type of ["pointerdown","focusin"])document.addEventListener(type,e=>{
    if(activeMenu&&![activeMenu.list,activeMenu.control].some(x=>x.contains(e.target)))closeMenu();
  },true);
  addEventListener("resize",()=>closeMenu());
  document.addEventListener("scroll",e=>{
    // 定位固定侧栏时，正文或导航列表的滚动不会移动账号按钮。
    if(!activeMenu || !e.target.contains?.(activeMenu.control))return;
    if(e.target===document && activeMenu.control.closest("#sidebar"))return;
    closeMenu();
  },true);
  // 以本次打开的抽屉为单位保存草稿基准，子层和复用同一节点的新窗口互不影响。
  const drawers = new WeakMap();
  function drawerValues(root, exclude) {
    const fields = [];
    for (const input of root.querySelectorAll("input,select,textarea")) {
      if (input.matches('[type="button"],[type="submit"],[type="reset"],[type="search"]') ||
          input.closest(".search-box,.record-pager") || (exclude && input.closest(exclude))) continue;
      let value = input.value;
      if (input.type === "checkbox" || input.type === "radio") value = [value,input.checked];
      if (input.type === "select-multiple") value = Array.from(input.selectedOptions,o=>o.value);
      if (input.type === "file") value = Array.from(input.files,f=>[f.name,f.size,f.lastModified]);
      fields.push([input.name,input.type,input.dataset.draftIdentity,input.validity.badInput,value]);
    }
    return fields;
  }
  function drawerDraft(d, read = () => drawerValues(d)) {
    const state = drawers.get(d);
    if (!state) return;
    if (!read) { state.changed = null; return; }
    const initial = JSON.stringify(read());
    state.changed = () => JSON.stringify(read()) !== initial;
  }
  function drawerDirty(d) {
    return !!drawers.get(d)?.changed?.();
  }
  function drawerBusy(d, busy) {
    const state = drawers.get(d);
    if (state) state.busy = busy;
  }
  function drawerPending(d) {
    const state = drawers.get(d);
    if (state) state.pending++;
    return () => { if (state) state.pending--; };
  }
  // 原生 dialog 的空白区域和遮罩都可能以 dialog 为事件目标，只接受完全在左侧的单击。
  let press;
  function onShade(e, d) {
    return d && e.target === d && d === motion.top() && d.open && !d.inert &&
      e.clientX >= 0 && e.clientX < d.getBoundingClientRect().left;
  }
  document.addEventListener("pointerdown", e => {
    press = null;
    const d = e.target, state = drawers.get(d);
    if (!state || !e.isPrimary || e.button !== 0 || !onShade(e,d)) return;
    press = {d,state,id:e.pointerId,x:e.clientX,y:e.clientY};
  },true);
  function checkPress(e) {
    if (!press || e.pointerId !== press.id) return;
    if (Math.hypot(e.clientX-press.x,e.clientY-press.y) > 8 || !onShade(e,press.d)) press = null;
    else if (e.type === "pointerup") press.released = true;
  }
  document.addEventListener("pointermove",checkPress,true);
  document.addEventListener("pointerup",checkPress,true);
  document.addEventListener("pointercancel",()=>{press=null},true);
  document.addEventListener("click", e => {
    const hit = press;
    press = null;
    if (!hit?.released || !e.detail || !onShade(e,hit.d)) return;
    const {d,state} = hit;
    if (drawers.get(d) !== state || state.pending || state.busy?.() ||
        d.querySelector(".dialog-heading .dialog-close:disabled") || drawerDirty(d)) return;
    // 复用原生取消事件，保留提交保护、关联信息返回及焦点恢复。
    if (d.requestClose) d.requestClose();
    else if (d.dispatchEvent(new Event("cancel",{cancelable:true}))) d.close();
  },true);
  document.addEventListener("close",({target:d})=>{
    if (d.open) return;
    if (press?.d === d) press = null;
    drawers.delete(d);
  },true);
  // 每次打开时显式指定布局，复用同一个 dialog 也不会沿用上一次的宽度。
  function drawer(d, layout = "drawer") {
    if (layout === "center") drawers.delete(d);
    else drawers.set(d,{pending:0});
    d.classList.toggle("ui-drawer",layout !== "center");
    d.classList.toggle("ui-drawer-wide",layout === "wide");
    if(!d.hasAttribute("aria-labelledby")&&!d.hasAttribute("aria-label")){
      const h=d.querySelector("h2");if(h){h.id||="drawer-"+newID();d.setAttribute("aria-labelledby",h.id)}
    }
    return d;
  }
  function closeDrawers() {
    // 仅用于显式跳转。编辑器仍由自己的草稿保护和提交流程关闭。
    for (let d = motion.top(); d && d.id !== "editor"; d = motion.top()) {
      if (!d.matches(".ui-drawer,.record-tools,.record-review")) break;
      d.close();
    }
  }
  // 将字段网格和提交栏分开，保留同一原生 form 的校验、回车及 FormData 行为。
  function drawerForm(form) {
    const actions = form.lastElementChild;
    const fields = el("div",undefined,form.className);
    form.className = "drawer-form";
    fields.append(...form.childNodes);
    form.append(fields,actions);
    return form;
  }
  function reading(root) {
    const range=getSelection();
    // 翻页定位在结果容器上的焦点不阻止后台刷新，实际交互控件仍受保护。
    const focus=document.activeElement;
    return !!(root&&(root.contains(focus)&&!focus.matches(".page-results")||range&&!range.isCollapsed&&root.contains(range.anchorNode)||activeMenu&&root.contains(activeMenu.control)));
  }
  let navOpener;
  function showNav(show,restore=false,opener=$("#mobile-menu")) {
    const aside=document.querySelector("#sidebar");
    const enabled=matchMedia("(max-width:740px)").matches;
    const open=!!show&&enabled;
    if (open) motion.prepareScrollLock();
    document.body.classList.toggle("nav-open",open);
    aside.inert=enabled&&!open;
    $("#mobile-menu").setAttribute("aria-expanded",String(open));
    for(const item of document.querySelectorAll("#app > main,#app > .mobile-bar"))item.inert=open;
    if(open){
      navOpener=opener;
      if(opener.id==="mobile-account")$("#identity").focus({preventScroll:true});
      else ($("#nav a.active")||$("#nav-close")).focus();
    } else if(restore&&enabled)(navOpener||opener).focus({preventScroll:true});
  }
  function init() {
    $(".skip-link").onclick=e=>{e.preventDefault();$("#page-title").focus()};
    const search=$("#quick");search.firstElementChild.replaceWith(icon("search"));
    for(const [id,key] of [["mobile-menu","menu"],["mobile-search","search"],["mobile-account","user"],["nav-close","close"]])$("#"+id).append(icon(key));
    $("#mobile-menu").onclick=()=>showNav(true);
    $("#nav-close").onclick=$("#nav-shade").onclick=()=>showNav(false,true);
    $("#mobile-search").onclick=()=>$("#quick").click();
    $("#mobile-account").onclick=()=>{showNav(true,false,$("#mobile-account"));$("#identity").click()};
    const small=matchMedia("(max-width:740px)");
    small.addEventListener("change",()=>showNav(false));showNav(false);
  }
  document.addEventListener("keydown",e=>{
    if(e.key!=="Escape")return;
    if(activeMenu){e.preventDefault();e.stopImmediatePropagation();closeMenu(true)}
    else if(document.body.classList.contains("nav-open")&&!document.querySelector("dialog[open]")){e.preventDefault();showNav(false,true)}
  },true);
  return {detailGuard,detailLoading,detailError,rememberPane,readDetail,cancelOpening,icon,group,hint,previewTask,invalid,valid,empty,chips,filterSummary,batchRegion,batch,more,menu,closeMenu,drawer,drawerForm,closeDrawers,
    cardSort,drawerDraft,drawerDirty,drawerValues,drawerBusy,drawerPending,reading,showNav,placePopup,init};
})();
document.addEventListener("DOMContentLoaded",ui.init);
