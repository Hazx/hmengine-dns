// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

"use strict";

const listMotion = (() => {
  const queries = new WeakMap(), items = new WeakMap(), styles = new WeakMap();
  const active = new Set(), duration = 135;
  const stop = () => { for (const animation of active) animation.cancel(); };
  document.addEventListener("visibilitychange", stop);
  matchMedia("(prefers-reduced-motion: reduce)").addEventListener("change", stop);
  window.addEventListener("resize", stop);
  document.addEventListener("scroll", () => {
    for (const animation of active) {
      if (animation.effect.target.classList.contains("list-motion-layer")) animation.cancel();
    }
  });

  function play(target, frames, ms = duration, cleanup) {
    const animation = target.animate(frames, {duration:ms, easing:"ease-out"});
    active.add(animation);
    const signal = pageController.signal;
    const cancel = () => animation.cancel();
    signal.addEventListener("abort", cancel, {once:true});
    const finish = () => {
      signal.removeEventListener("abort", cancel);
      active.delete(animation);
      cleanup?.();
    };
    animation.finished.then(finish, finish);
    return animation;
  }

  // 只复制视口中的旧行。独立的影子树隔离旧控件、选择器和表单，沿用已加载的同源样式。
  function sheet(source) {
    if (!styles.has(source)) {
      const copy = new CSSStyleSheet();
      copy.replaceSync(Array.from(source.cssRules, rule => rule.cssText).join("\n"));
      styles.set(source,copy);
    }
    return styles.get(source);
  }
  function snapshot(grid, removed) {
    const table = grid?.querySelector("table"), body = table?.tBodies[0];
    if (!body?.rows.length || !("adoptedStyleSheets" in ShadowRoot.prototype)) return;
    const bounds = grid.getBoundingClientRect(), parent = grid.parentElement;
    const clipBounds = parent.getBoundingClientRect();
    const ceiling = Math.max(0,bounds.top,clipBounds.top,table.tHead?.rows[0]?.cells[0]?.getBoundingClientRect().bottom || 0);
    const bottom = Math.min(bounds.bottom,clipBounds.bottom,innerHeight);
    const rows = Array.from(body.rows).filter(row => {
      const rect = row.getBoundingClientRect();
      return rect.height && rect.bottom > ceiling && rect.top < bottom;
    });
    if (!rows.length || (removed && !rows.some(row => removed.has(row)))) return;
    const layer = el("div",undefined,"list-motion-layer");
    layer.inert = true;
    layer.setAttribute("aria-hidden","true");
    const shadow = layer.attachShadow({mode:"closed"});
    try {
      shadow.adoptedStyleSheets = Array.from(document.styleSheets).filter(s => !s.disabled).map(sheet);
    } catch { return; }
    const shell = el("div"), panel = el("div"), host = el("div"), clip = el("div");
    shell.id = "app";
    shell.style.display = "block";
    for (const name of ["au","bk","nm-cache"]) if (grid.closest("."+name)) shell.classList.add(name);
    panel.className = grid.closest(".panel,.library-picker,.library-references,.library-preview-table")?.className || "";
    panel.classList.remove("panel");
    host.className = parent.className;
    host.style.margin = "0";
    clip.className = grid.className;
    const copy = table.cloneNode(false), group = body.cloneNode(false);
    if (table.tHead?.rows.length && getComputedStyle(table).display === "table") {
      copy.style.tableLayout = "fixed";
      copy.style.width = table.getBoundingClientRect().width + "px";
      const columns = el("colgroup");
      for (const th of table.tHead.rows[0].cells) {
        if (!th.offsetWidth) continue;
        const column = el("col");
        column.style.width = th.getBoundingClientRect().width + "px";
        columns.append(column);
      }
      copy.append(columns);
    }
    for (const row of rows) {
      const clone = row.cloneNode(true);
      if (removed && !removed.has(row)) clone.style.visibility = "hidden";
      group.append(clone);
    }
    copy.append(group); clip.append(copy); host.append(clip); panel.append(host); shell.append(panel); shadow.append(shell);
    const top = rows[0].getBoundingClientRect().top, left = grid.scrollLeft;
    Object.assign(layer.style,{left:bounds.left+"px",top:top+"px",width:bounds.width+"px",height:(bottom-top)+"px"});
    const surface = grid.closest("dialog") || document.body;
    return destination => {
      // 筛选后列表可能缩短，限制离场副本的边界，保留分页栏和弹窗操作区。
      const next = destination.getBoundingClientRect();
      const inset = [Math.max(0,ceiling-top,next.top-top),Math.max(0,bounds.right-next.right),
        Math.max(0,bottom-next.bottom),Math.max(0,next.left-bounds.left)];
      layer.style.clipPath = "inset("+inset.join("px ")+"px)";
      surface.append(layer);
      clip.scrollLeft = left;
      return play(layer,{opacity:[1,0]},duration,()=>layer.remove());
    };
  }

  // 本地过滤同步更新，连续键入时只在首个变化播放。远程查询由各列表原有的防抖和请求序号控制。
  function begin(host, list, filters = list.filters) {
    const previous = queries.get(host);
    const search = list.search?.trim(), sort = JSON.stringify(list.sort);
    const signature = JSON.stringify([search,filters,sort,list.page,list.size]);
    if (previous?.signature === signature) return;
    previous?.fade?.cancel();
    previous?.out?.cancel();
    const typing = previous && search !== previous.search;
    const now = performance.now();
    const current = {search,sort,signature,typed:typing ? now : previous?.typed};
    queries.set(host,current);
    if (!previous || !motion.enabled() || !host.isConnected || (typing && now - previous.typed < 300)) return;
    const old = host.firstElementChild;
    const outgoing = snapshot(old);
    const header = old?.querySelector(".record-sort-button.active");
    return () => {
      current.out = outgoing?.(host);
      const result = host.querySelector("tbody:has(tr)") || host.querySelector(".empty");
      if (result) current.fade = play(result,{opacity:[outgoing ? 0 : .5,1]},duration,()=>{
        current.fade = current.out = undefined;
      });
      if (sort === previous.sort) return;
      for (const button of host.querySelectorAll(".record-sort-button")) {
        const icon = button.querySelector(".record-sort-icon");
        const same = header?.dataset.recordSort === button.dataset.recordSort;
        if (button.classList.contains("active")) {
          play(icon,{opacity:[.25,1],transform:[same?"rotateX(180deg)":"translateY(3px)","none"]});
        } else if (same) {
          icon.dataset.leaving = header.querySelector(".record-sort-icon").textContent;
          play(icon,{opacity:[1,0]},duration,()=>delete icon.dataset.leaving);
        }
      }
    };
  }
  // 只定位本次主动翻页绑定的结果区，避免定位到相邻表格或滚动抽屉背后的页面。
  function pageStart(region) {
    if(!region?.isConnected||!region.getClientRects().length||region.closest("[inert]"))return;
    const dialog=region.closest("dialog");
    if(document.querySelector("dialog[open]")&&motion.top()!==dialog)return;
    const wrap=region.querySelector(".table-wrap");
    if(wrap)wrap.scrollTop=0;
    region.scrollTop=0;
    const header=dialog?.querySelector(".dialog-heading")||(!dialog&&document.querySelector(".mobile-bar"));
    const top=header?.getBoundingClientRect().bottom||0;
    // 同一列表会随可用高度在表格、面板与抽屉之间切换滚动层。仅复位纵向位置。
    for(let parent=region.parentElement;parent&&parent!==document.body;parent=parent.parentElement){
      if(parent.scrollHeight>parent.clientHeight&&/auto|scroll/.test(getComputedStyle(parent).overflowY)){
        const bounds=parent.getBoundingClientRect(),rect=region.getBoundingClientRect();
        const start=Math.max(bounds.top,top)+(parent===dialog?12:0);
        if(rect.top<start||rect.top>start+parent.clientHeight*.45)parent.scrollTop+=rect.top-start;
      }
      if(parent===dialog)break;
    }
    if(!dialog){
      const y=region.getBoundingClientRect().top;
      if(y<top||y>innerHeight*.55)window.scrollBy({top:y-top-16,behavior:"instant"});
    }
    // 页尾按钮已在屏外，键盘继续浏览时从新页内容开始。
    region.classList.add("page-results");
    region.tabIndex=-1;
    region.focus({preventScroll:true});
  }
  // 排序前记录按键来源。旧表失去焦点后，仅在用户没有转向其他控件时恢复。
  const sortFocus=new WeakMap();
  document.addEventListener("click",event=>{
    const control=event.target.closest?.("[data-record-sort]");
    const host=control?.closest(".table-wrap")?.parentElement;
    if(host&&document.activeElement===control)sortFocus.set(host,control.dataset.recordSort);
  },true);
  function restoreSort(host,grid) {
    const key=sortFocus.get(host);
    if(!key)return;
    sortFocus.delete(host);
    const button=Array.from(grid.querySelectorAll("[data-record-sort]")).find(b=>b.dataset.recordSort===key);
    // 远程列表在绘制完成后才解除 inert。等这一轮异步更新结束再恢复焦点。
    if(button)requestAnimationFrame(()=>{
      if(button.isConnected&&!button.closest("[inert]")&&document.activeElement===document.body)button.focus({preventScroll:true});
    });
  }
  function identify(grid, rows) {
    grid.dataset.editableList = "";
    items.set(grid,rows);
  }
  function replace(host, grid, list, rows, filters) {
    const finish = begin(host,list,filters);
    updateColumnSort(list);
    if (rows) identify(grid,rows);
    const left = host.firstElementChild?.scrollLeft || 0;
    host.replaceChildren(grid);
    restoreSort(host,grid);
    if (left) grid.scrollLeft = left;
    finish?.();
  }

  // 只消费本次提交的预览。翻页补入的旧记录、筛选外对象和其他控制器的更新均不标记。
  const importKey = row => JSON.stringify([row.name,row.view || "",row.type,row.value]);
  async function commit(changes, {kind, imported, compare} = {}) {
    const content = $("#content"), old = content.querySelector("[data-editable-list]");
    for (const panel of content.children) panel.inert = true;
    content.setAttribute("aria-busy","true");
    const request = refresh({afterWrite:true}), signal = pageController.signal;
    if (!old) return request;
    const animate = motion.enabled(), left = old.scrollLeft;
    const positions = new Map(), removed = new Set();
    if (animate) {
      const rows = old.querySelector("tbody").rows;
      const byID = new Map(items.get(old).map((item,i)=>[item.id,rows[i]]));
      for (const change of changes || []) {
        if (change.after != null || change.skipped || (kind && change.kind !== kind)) continue;
        const row = byID.get(change.before?.id || change.id);
        if (row) removed.add(row);
      }
    }
    if (removed.size) {
      const rows = old.querySelector("tbody").rows;
      items.get(old).forEach(({id},i) => {
        if (!removed.has(rows[i])) positions.set(id,rows[i].getBoundingClientRect().top);
      });
    }
    const outgoing = removed.size && snapshot(old,removed);
    await request;
    const grid = content.querySelector("[data-editable-list]");
    if (!grid || signal.aborted || grid === old) return;
    grid.scrollLeft = left;
    if (!animate || !motion.enabled()) return;
    if (outgoing) outgoing(grid);
    // 大批导入时只为当前页建立匹配索引。域名导入预览以规范化名称、视图、类型和值标识记录。
    const visible = items.get(grid), affected = new Set(), ids = new Set(visible.map(item=>item.id));
    for (const change of changes || []) {
      if (change.after == null || change.skipped || (kind && change.kind !== kind)) continue;
      const id = change.after?.id || change.id;
      if (!ids.has(id) || (compare && JSON.stringify(change.before)===JSON.stringify(change.after))) continue;
      affected.add(id);
    }
    if (imported?.length) {
      const keys = new Map(visible.map(item=>[importKey(item),item.id]));
      for (const entry of imported) {
        if (entry.kind === "unchanged") continue;
        const id = keys.get(importKey(entry));
        if (id) affected.add(id);
      }
    }
    if (!affected.size && !removed.size) return;
    const rows = grid.querySelector("tbody").rows;
    const positionsNow = Array.from(rows,row => row.getBoundingClientRect());
    visible.forEach((item,i) => {
      const row = rows[i], rect = positionsNow[i];
      if (rect.top >= innerHeight || rect.bottom <= 0) return;
      if (removed.size) {
        const delta = positions.get(item.id) - rect.top;
        if (!Number.isFinite(delta) || Math.abs(delta) > innerHeight) play(row,{opacity:[0,1]});
        else if (delta) play(row,{transform:["translateY("+delta+"px)","none"]},180);
      }
      if (affected.has(item.id)) {
        row.classList.add("list-changed");
        play(row,[{backgroundColor:"#dfeeff"},{backgroundColor:"#e8f3ff",offset:.35},
          {backgroundColor:"transparent"}],900,()=>row.classList.remove("list-changed"));
      }
    });
  }
  return {begin,replace,identify,commit,pageStart};
})();
