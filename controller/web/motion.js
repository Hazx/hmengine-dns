// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

"use strict";

// 只负责呈现。关闭、校验、回执和焦点交还仍由原生 dialog 处理。
const motion = (() => {
  const reduced = matchMedia("(prefers-reduced-motion: reduce)");
  const enabled = () => !document.hidden && !reduced.matches && typeof Element.prototype.animate === "function";
  const discrete = CSS.supports("transition-behavior", "allow-discrete") && CSS.supports("overlay", "auto");
  const layers = [];
  const cleanups = new Map();
  const floats = new Map();
  function top(){
    for(let i=layers.length-1;i>=0;i--) if(layers[i].isConnected && layers[i].open)return layers[i];
  }
  const easeOut = "cubic-bezier(.18,.76,.25,1)";

  function stack() {
    for (let i=layers.length-1;i>=0;i--) {
      if (!layers[i].isConnected || !layers[i].open) layers.splice(i,1);
    }
    layers.forEach((d,i) => {
      const level=String(Math.min(4,i+1));
      if (d.dataset.layer!==level) d.dataset.layer=level;
    });
    if (typeof syncMessageSurface==="function") syncMessageSurface();
  }

  // 仅在上锁前测量，子窗口不能用已隐藏的滚动条覆盖首层记录。
  function prepareScrollLock() {
    const root = document.documentElement;
    if (getComputedStyle(root).overflowY === "hidden") return;
    // 短页也会由 scrollbar-gutter 预留空间，clientWidth 可能仍是完整视口宽。
    const width = Math.max(0, window.innerWidth - root.getBoundingClientRect().width);
    // 只给背景内容预留宽度。根元素的 stable gutter 会让固定抽屉也离开右边缘。
    root.style.setProperty("--locked-inset", width + "px");
  }

  function open(d) {
    if (d.open) return;
    ui.cancelOpening();
    const resuming = d.hasAttribute("data-layer");
    const pending = cleanups.get(d);
    if (pending) {
      clearTimeout(pending.timer);
      cleanups.delete(d);
    }
    stack();
    prepareScrollLock();
    d.dataset.layer = String(Math.min(4,layers.length+1));
    d.inert=false;
    if (enabled() && !resuming) d.dataset.entering="";
    else delete d.dataset.entering;
    d.showModal();
    if (d.classList.contains("ui-drawer")) d.scrollTop = 0;
    layers.push(d);
    stack();
    // 标题、表单和抽屉样式可能由调用方在 showModal 之后同步填入。
    if (d.hasAttribute("data-entering")) queueMicrotask(() => {
      if (!d.open || !d.hasAttribute("data-entering")) return;
      d.getBoundingClientRect();
      delete d.dataset.entering;
    });
    return d;
  }

  function finish(d) {
    const entry=cleanups.get(d);
    if (!entry) return;
    clearTimeout(entry.timer);
    cleanups.delete(d);
    if (!d.open) {
      d.inert=false;
      delete d.dataset.layer;
      delete d.dataset.entering;
      for (const fn of entry.work) fn();
    }
  }

  // 只推迟可能清空退出画面的清理。取消请求、释放锁和返回结果均不等待动画。
  function afterExit(d,fn) {
    if (d.open) return;
    if (!enabled() || !discrete || !d.isConnected || !d.hasAttribute("data-layer") ||
        document.documentElement.hasAttribute("data-instant")) {
      finish(d);
      d.inert=false;
      delete d.dataset.layer;
      delete d.dataset.entering;
      fn();
      return;
    }
    let entry=cleanups.get(d);
    if (!entry) {
      entry={work:[],timer:setTimeout(()=>finish(d),195)};
      cleanups.set(d,entry);
    }
    entry.work.push(fn);
  }
  document.addEventListener("close",e=>{
    const d=e.target;
    if (!(d instanceof HTMLDialogElement) || d.open) return;
    d.inert=true;
    stack();
    afterExit(d,()=>{});
  },true);

  function clear() {
    const root=document.documentElement;
    root.dataset.instant="";
    removeTrack?.();
    for(const {finish} of [...visibility.values()])finish();
    for (const d of [...layers].reverse()) {
      if (d.open && d.id!=="web-update") d.close();
    }
    for (const d of [...cleanups.keys()]) finish(d);
    for (const fx of [...floats.values()]) {fx.animation.cancel();fx.finish()}
    root.getBoundingClientRect();
    delete root.dataset.instant;
    stack();
  }

  function floatIn(panel,trigger) {
    const previous=floats.get(panel);
    // 反向操作从正在显示的这一帧接续，取消旧动画前先读取合成值。
    const style=previous && getComputedStyle(panel);
    const current=style && {opacity:style.opacity,transform:style.transform};
    if (previous) {
      previous.animation.cancel();
      floats.delete(panel);
    }
    panel.inert=false;
    if (!enabled()) return;
    const above=panel.getBoundingClientRect().bottom<=trigger.getBoundingClientRect().top+2;
    const y=above?4:-4;
    panel.style.transformOrigin=above?"right bottom":"right top";
    const animation=panel.animate([
      current || {opacity:0,transform:"translateY("+y+"px) scale(.982)"},
      {opacity:1,transform:"none"}
    ],{duration:panel.id==="record-columns"?140:120,easing:easeOut});
    const finish=()=>{if(floats.get(panel)?.animation===animation)floats.delete(panel)};
    floats.set(panel,{animation,finish});
    animation.onfinish=animation.oncancel=finish;
  }
  function floatOut(panel,done) {
    const previous=floats.get(panel);
    const {opacity,transform}=getComputedStyle(panel);
    previous?.animation.cancel();
    panel.inert=true;
    const complete=()=>{
      if (panel.hidePopover && panel.matches(":popover-open")) panel.hidePopover();
      panel.hidden=true;
      done?.();
      panel.inert=false;
    };
    if (!enabled() || !panel.isConnected) {
      floats.delete(panel);
      complete();
      return;
    }
    const y=panel.style.transformOrigin.includes("bottom")?3:-3;
    const animation=panel.animate([{opacity,transform},{opacity:0,transform:"translateY("+y+"px) scale(.99)"}],
      {duration:100,easing:"ease-in",fill:"forwards"});
    const finish=()=>{
      if(floats.get(panel)?.animation!==animation)return;
      floats.delete(panel);
      complete();
      animation.cancel();
    };
    floats.set(panel,{animation,finish});
    animation.onfinish=animation.oncancel=finish;
  }
  // 提示浮层按目标状态去重。重复轮询不重放进入动画，反向切换沿用当前透明度。
  const visibility=new Map();
  function hide(node) {
    visibility.get(node)?.animation.cancel();
    visibility.delete(node);
    node.hidden=true;
    node.inert=false;
  }
  function visible(node,show,kind,done) {
    const old=visibility.get(node);
    if (old ? old.show===show : node.hidden!==show) return;
    const current=old && getComputedStyle(node);
    const opacity=current?current.opacity:(show?0:1);
    const translate=current?.translate;
    old?.animation.cancel();
    visibility.delete(node);
    if (!enabled() || !node.isConnected) {
      node.hidden=!show;
      node.inert=false;
      done?.();
      return;
    }
    node.hidden=false;
    node.inert=!show;
    const y=kind==="hint"?3:-4;
    const duration=kind==="hint"?(show?120:90):(show?160:125);
    const animation=node.animate([
      {opacity,translate:translate || (show?"0 "+y+"px":"none")},
      {opacity:show?1:0,translate:show?"none":"0 "+y+"px"}
    ],{duration,easing:show?easeOut:"ease-in",fill:"both"});
    const finish=()=>{
      if(visibility.get(node)?.animation!==animation)return;
      visibility.delete(node);
      node.hidden=!show;
      node.inert=false;
      animation.cancel();
      done?.();
    };
    visibility.set(node,{show,animation,finish});
    animation.onfinish=animation.oncancel=finish;
  }
  function field(node,show) {
    if(!enabled()||!node.isConnected){if(!show)node.remove();return}
    const height=node.offsetHeight+"px";
    const open={height,opacity:1,overflow:"clip"};
    const closed={height:"0px",opacity:0,overflow:"clip"};
    const effect=node.animate(show?[closed,open]:[open,closed],{duration:show?140:100,easing:easeOut});
    if(!show)effect.onfinish=effect.oncancel=()=>node.remove();
  }
  // 在点击前记住选中项的几何信息。部分栏目会重建整个页签栏，故不持有旧按钮引用。
  let removeTrack;
  function followTab(event) {
    const target=event.target.closest?.(":is(.ui-tabs,.ui-segments,#about-tabs) > button");
    if (!target || !enabled()) return;
    const nav=target.parentElement;
    const selected=":scope > button:is([aria-current=page],[aria-selected=true],[aria-pressed=true],.active,.primary,.selected)";
    const old=nav.querySelector(selected);
    if (!old || old===target || target.disabled) return;
    removeTrack?.();
    const area=nav.closest("dialog,#content");
    if (!area) return;
    const selector=nav.matches(".ui-tabs")?".ui-tabs":nav.matches("#about-tabs")?"#about-tabs":".ui-segments";
    const index=[...area.querySelectorAll(selector)].indexOf(nav);
    const position=(host,button)=>{
      const outer=host.getBoundingClientRect(),r=button.getBoundingClientRect();
      return {left:r.left-outer.left+host.scrollLeft,top:r.top-outer.top+host.scrollTop,width:r.width,height:r.height};
    };
    const a=position(nav,old);
    const indexOfTab=[...nav.children].indexOf(target);
    let frame, timer, host;
    function stop(){
      cancelAnimationFrame(frame);
      clearTimeout(timer);
      if(host){
        host.removeAttribute("data-tab-motion");
        for(const key of ["x","y","w","h","delta","ratio"])host.style.removeProperty("--tab-"+key);
      }
      removeTrack=undefined;
    }
    removeTrack=stop;
    const end=performance.now()+360;
    function move(){
      const bar=area.querySelectorAll(selector)[index], next=bar?.querySelector(selected);
      if(!enabled()||!area.isConnected||!next)return stop();
      if(bar.children[indexOfTab]!==next){
        if(performance.now()<end)frame=requestAnimationFrame(move);else stop();
        return;
      }
      const b=position(bar,next);
      if(!b.width || Math.abs(b.top-a.top)>5 || Math.abs(a.left-b.left)<1)return stop();
      host=bar;
      const segment=selector===".ui-segments";
      for(const [name,v] of Object.entries({x:b.left,y:segment?b.top:b.top+b.height-2,w:b.width,h:segment?b.height:2,delta:a.left-b.left})){
        bar.style.setProperty("--tab-"+name,v+"px");
      }
      bar.style.setProperty("--tab-ratio",String(a.width/b.width));
      bar.dataset.tabMotion=segment?"segment":"underline";
      timer=setTimeout(stop,190);
    }
    frame=requestAnimationFrame(move);
  }
  document.addEventListener("click",followTab,true);
  function settle() {
    if (enabled()) return;
    removeTrack?.();
    for(const d of cleanups.keys())finish(d);
    for(const {finish}of [...visibility.values()])finish();
    for(const {animation,finish}of [...floats.values()]){animation.cancel();finish()}
  }
  reduced.addEventListener("change",settle);
  document.addEventListener("visibilitychange",settle);
  return {open,top,afterExit,clear,enabled,floatIn,floatOut,visible,hide,field,prepareScrollLock};
})();
