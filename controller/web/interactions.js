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
      if (dock && !open) keepBatchEnd(host);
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
      const css = getComputedStyle(host);
      const from = host.hidden ? enter : {opacity:css.opacity,transform:css.transform};
      host.hidden = false;
      if (!open) host.inert = true;
      play(host,[from,open ? shown : enter],open ? 170 : 130,finish,!open);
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
    if (!child || child.hidden) return show(host,false,true);
    host.classList.add("ix-bar");
    if (host.classList.contains("ui-batch-dock")) keepBatchEnd(host);
    host.replaceChildren(child);
    show(host,true);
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

  return {fade,show,resize,bar,clear,renderTab};
})();
