// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

"use strict";

const interactions = (() => {
  const reduced = matchMedia("(prefers-reduced-motion: reduce)");
  const running = new Map();
  const enabled = motion.enabled;
  const easing = "cubic-bezier(.2,.7,.25,1)";

  // 只撤销本模块创建的动画。快速反向操作时，从正在呈现的尺寸继续。
  function stop(host, settle = false) {
    const job = running.get(host);
    if (!job) return;
    running.delete(host);
    job.animation.cancel();
    if (settle) job.finish?.();
  }
  function play(host, frames, duration, finish, closing = false) {
    stop(host);
    if (!enabled() || !host.isConnected) return finish?.();
    const animation = host.animate(frames,{duration,easing,fill:"both"});
    running.set(host,{animation,finish,closing});
    animation.onfinish = animation.oncancel = () => {
      if (running.get(host)?.animation === animation) stop(host,true);
    };
  }
  function settle() {
    document.documentElement.classList.toggle("ix-hidden",document.hidden);
    if (!enabled()) for (const host of running.keys()) stop(host,true);
  }
  document.addEventListener("visibilitychange",settle);
  reduced.addEventListener("change",settle);
  settle();

  function fade(...panes) {
    for (const pane of panes) {
      if (pane && !pane.hidden && !running.get(pane)?.closing)
        play(pane,[{opacity:.32},{opacity:1}],150);
    }
  }
  function size(host) {
    const css = getComputedStyle(host);
    return {height:css.height,opacity:css.opacity,marginBottom:css.marginBottom,
      paddingTop:css.paddingTop,paddingBottom:css.paddingBottom,overflow:"clip"};
  }
  // 已显示的提示增减行数时只过渡高度，保留原内容的透明度。
  function resize(host, update) {
    if (host.hidden || !enabled() || !host.isConnected || running.has(host)) return update();
    const from = size(host);
    update();
    const to = size(host);
    if (from.height !== to.height) play(host,[from,to],150);
  }

  // 收起末页的批量栏可能使页面高度小于当前视口底部，浏览器会强制回滚。
  // 只在这种情况下托住页尾，列表之间不保留空栏。正文恢复高度或向上滚动后释放。
  let endGuard;
  function keepBatchEnd(dock) {
    if (!scrollY || dock.hidden || !dock.isConnected) return;
    const main = dock.closest("#app > main");
    if (!main || !dock.offsetHeight) return;
    const root = document.documentElement;
    const lost = dock.offsetHeight + parseFloat(getComputedStyle(dock).marginTop);
    if (main.getBoundingClientRect().bottom - root.clientHeight >= lost) return;
    const app = main.parentElement;
    const floor = Math.ceil(scrollY + root.clientHeight);
    endGuard?.abort();
    const controller = endGuard = new AbortController();
    const {signal} = controller;
    const release = () => controller.abort();
    function trim() {
      if (signal.aborted) return;
      if (!scrollY || !dock.isConnected || main.getBoundingClientRect().bottom >= root.clientHeight) {
        release();
        return;
      }
      app.style.minHeight = Math.ceil(scrollY + root.clientHeight) + "px";
    }
    const observer = new ResizeObserver(trim);
    signal.addEventListener("abort",()=>{
      observer.disconnect();
      app.style.removeProperty("min-height");
      endGuard = undefined;
    },{once:true});
    pageController.signal.addEventListener("abort",release,{once:true,signal});
    window.addEventListener("scroll",trim,{passive:true,signal});
    window.addEventListener("resize",release,{once:true,signal});
    app.style.minHeight = floor + "px";
    observer.observe(main);
  }

  // 浮栏只在挡住当前操作目标时让开，保持列表本身和页面滚动位置不变。
  const lastSelection=new WeakMap();
  function avoidTarget(dock,target){
    if(!dock||dock.hidden||dock.inert)return;
    dock.style.removeProperty("translate");
    if(dock.classList.contains("batch-at-end"))return;
    if(!target?.isConnected||!target.getClientRects().length)return;
    const rect=target.getBoundingClientRect();
    const bar=dock.getBoundingClientRect();
    // 首次显示有 8px 的进入动画，按最终边界判断。
    if(rect.bottom<=bar.top-12||rect.top>=bar.bottom+4||rect.right<=bar.left||rect.left>=bar.right)return;
    const shift=Math.ceil(bar.bottom-rect.top+10);
    if(bar.top-shift>=0)dock.style.translate="0 -"+shift+"px";
    else if(rect.bottom+bar.height+10<=innerHeight)dock.style.translate="0 "+Math.ceil(rect.bottom-bar.top+10)+"px";
    else target.scrollIntoView({block:"center",behavior:"instant"});
  }
  function trackBatch(region,dock){
    const panel=region.firstElementChild;
    panel.addEventListener("focusin",e=>{
      if(e.target.matches(".record-selection"))lastSelection.set(dock,e.target);
      avoidTarget(dock,e.target);
    });
    panel.addEventListener("change",e=>{
      if(!e.target.matches(".record-selection"))return;
      lastSelection.set(dock,e.target);
      avoidTarget(dock,e.target);
    },true);
    // 扩大只含复选框的单元格的命中范围，不接管链接、行详情或排序操作。
    panel.addEventListener("click",e=>{
      if(!e.target.matches("td,th"))return;
      const input=e.target.querySelector(":scope > input.record-selection:only-child");
      if(!input||input.disabled)return;
      e.stopPropagation();
      input.focus({preventScroll:true});input.click();
    },true);
  }
  function restoreSelection(dock){
    const region=dock.parentElement;
    if(!region?.isConnected)return;
    const visible=el=>{
      if(!el?.isConnected||el.disabled||el.closest("[inert]"))return false;
      const rect=el.getBoundingClientRect();
      return rect.width>0&&rect.top>=0&&rect.bottom<=innerHeight;
    };
    const recent=lastSelection.get(dock);
    const target=visible(recent)?recent:[...region.querySelectorAll(".record-selection,.record-pager button,.search-box input")].find(visible);
    target?.focus({preventScroll:true});
  }
  function placeBatch(dock){
    const region=dock.parentElement;
    const bar=dock.firstElementChild;
    if(!region||!bar||dock.hidden||dock.inert)return;
    bar.fitCommands?.(region.clientWidth);
    // 列表本身和操作栏能放进一屏时，停靠在分页之后，避免覆盖别的面板。
    dock.classList.toggle("batch-at-end",region.firstElementChild.offsetHeight+dock.offsetHeight+38<=innerHeight);
    const focus=document.activeElement;
    const target=region.firstElementChild.contains(focus)?focus:lastSelection.get(dock);
    avoidTarget(dock,target);
  }
  function adjustBatches(){
    for(const dock of document.querySelectorAll(".ui-batch-dock:not([hidden])"))placeBatch(dock);
  }
  window.addEventListener("resize",adjustBatches,{passive:true});
  window.addEventListener("scroll",()=>{
    for(const dock of document.querySelectorAll(".ui-batch-dock:not([hidden])")){
      const active=document.activeElement;
      if(dock.parentElement.firstElementChild.contains(active)&&active.matches(":focus-visible"))avoidTarget(dock,active);
      else dock.style.removeProperty("translate");
    }
  },{passive:true});

  // 保留已选清单的触发按钮。原生 dialog 关闭后可将焦点还给同一个节点。
  function replaceBatch(host,child){
    const current=host.firstElementChild;
    if(!current||!current.matches(".ui-batch"))return host.replaceChildren(child);
    for(const selector of [".ui-batch-view",".ui-batch-clear"]){
      const before=current.querySelector(selector),after=child.querySelector(selector);
      if(before&&after)before.onclick=after.onclick;
      else if(before)before.remove();
      else if(after)current.append(after);
    }
    current.querySelector(".ui-chosen").replaceWith(child.querySelector(".ui-chosen"));
    current.querySelector(".ui-commands").replaceWith(child.querySelector(".ui-commands"));
    current.fitCommands=child.fitCommands;
  }
  function show(host, visible, clear = false) {
    const open = !!visible, job = running.get(host);
    if (job?.closing === !open) return;
    // 加载中的列表也会给操作栏设置 inert。展开动画结束不能解除列表自己的禁用状态。
    if (!job && host.hidden === !open) {
      if (!open && clear && host.firstChild) host.replaceChildren();
      return;
    }
    const dock = host.classList.contains("ui-batch-dock");
    const finish = () => {
      if (dock && !open) {
        keepBatchEnd(host);
        host.style.removeProperty("translate");
      }
      host.hidden = !open;
      if (!open) host.inert = false;
      if (!open && clear) host.replaceChildren();
    };
    if (job?.closing) host.inert = false;
    if (!enabled() || !host.isConnected) {
      stop(host);
      return finish();
    }
    if (dock) {
      const enter = {opacity:0,transform:"translateY(8px)"};
      const shown = {opacity:1,transform:"translateY(0)"};
      const flow=!!host.parentElement?.nextElementSibling;
      const css = getComputedStyle(host);
      const from = host.hidden ? enter : {opacity:css.opacity,transform:css.transform};
      host.hidden = false;
      if (!open) host.inert = true;
      if(flow){
        // 短列表下面还有面板时，连同 14px 间距一起过渡，避免相邻面板瞬移。
        const collapsed=-(host.offsetHeight+parseFloat(css.marginTop))+"px";
        from.marginBottom=job ? css.marginBottom : open?collapsed:"0px";
        (open?shown:enter).marginBottom=open?"0px":collapsed;
      }
      play(host,[from,open ? shown : enter],open ? 170 : 150,finish,!open);
      return;
    }
    const zero = {height:"0px",opacity:0,marginBottom:"0px",paddingTop:"0px",paddingBottom:"0px",overflow:"clip"};
    const from = host.hidden ? zero : size(host);
    stop(host);
    host.hidden = false;
    if (!open) host.inert = true;
    play(host,[from,open ? size(host) : zero],open ? 180 : 140,finish,!open);
  }
  // 数量、筛选值和权限刷新只更新内容，不重复展开整栏。
  function bar(host, child) {
    if (!host.firstChild) host.hidden = true;
    const dock=host.classList.contains("ui-batch-dock");
    if (!child || child.hidden) {
      if(dock&&host.contains(document.activeElement))restoreSelection(host);
      return show(host,false,true);
    }
    host.classList.add("ix-bar");
    if(!dock)host.replaceChildren(child);
    else{
      keepBatchEnd(host);
      replaceBatch(host,child);
    }
    show(host,true);
    if(dock)placeBatch(host);
  }
  function clear(host) {
    stop(host);
    host.inert=false;
    host.hidden=true;
    host.replaceChildren();
  }

  // 部分栏目切换子页签会重建导航。只在当前焦点跟随旧导航消失时还原焦点。
  function renderTab(...panes) {
    const previous = document.activeElement;
    render();
    const root = document.getElementById("content");
    if (!previous?.isConnected && document.activeElement === document.body)
      root.querySelector(".ui-tabs [aria-current=page]")?.focus({preventScroll:true});
    fade(...panes.flatMap(selector => [...root.querySelectorAll(selector)]));
  }

  // 详情页签有同步和异步两种提交时机，只监听本次点击的页签栏，选中后立即解绑。
  const chosen = "[aria-current=page],[aria-pressed=true],[aria-selected=true],.active,.primary,.selected";
  function tabPanel(nav) {
    const body = nav.parentElement;
    if (nav.matches(".job-tabs")) return body.querySelector(".job-list");
    if (nav.matches(".us-detail-tabs")) return body.querySelector(".us-detail-content");
    if (nav.matches(".insight-kinds:not(.record-tabs)")) return body.querySelector(".change-preview,.insight-rows");
    const active=body.querySelector(":scope > [data-detail-section]:not([hidden])");
    if(active)return active;
    const pane = nav.nextElementSibling;
    return pane?.matches(".library-context") ? pane.nextElementSibling : pane;
  }
  let cancel;
  document.addEventListener("click", event => {
    const tab = event.target.closest?.(":is(.ui-segments,.record-tabs,.insight-kinds) > button");
    if (!tab) return;
    cancel?.();
    if (tab.matches(chosen) || !enabled()) return;
    const nav = tab.parentElement, index = [...nav.children].indexOf(tab);
    const dialog = nav.closest("dialog");
    const observer = new MutationObserver(() => {
      if (!nav.isConnected) return done();
      if (!nav.children[index]?.matches(chosen)) return;
      const pane = tabPanel(nav);
      if (!pane) return done();
      if (!pane.firstChild || pane.getAttribute("aria-busy") === "true") {
        observer.observe(pane,{childList:true,attributes:true,attributeFilter:["aria-busy"]});
        return;
      }
      done();
      fade(pane);
    });
    function done() {
      observer.disconnect();
      dialog?.removeEventListener("close",done);
      clearTimeout(timer);
      cancel = undefined;
    }
    const timer = setTimeout(done,5000);
    cancel = done;
    dialog?.addEventListener("close",done,{once:true});
    observer.observe(nav,{childList:true,subtree:true,attributes:true,attributeFilter:["class","aria-pressed","aria-current","aria-selected"]});
  },true);

  return {fade,show,resize,bar,clear,renderTab,trackBatch,restoreSelection};
})();
