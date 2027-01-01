// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

"use strict";

function eventDuration(item) {
  if (!item.started) return "—";
  const seconds = Math.max(0, Math.floor(((item.ended ?? Date.now()) - item.started) / 1000));
  if (seconds < 60) return seconds + "秒";
  if (seconds < 3600) return Math.floor(seconds / 60) + "分" + seconds % 60 + "秒";
  return uptime(seconds);
}

function eventSummary(item) {
  const {message, level} = overviewEvent(item);
  const details = el("details");
  details.dataset.id = item.id;
  const title = el("summary", message);
  details.append(title);
  if (item.started) details.append(el("div", "触发时间 · " + beijingTime(new Date(item.started))));
  if (item.ended) details.append(el("div", (item.retired ? "结束监测 · " : "恢复时间 · ") + beijingTime(new Date(item.ended))));
  const action=opsAlertLink(item);
  details.append(nodeLink(action.label,action.run));
  const raw = item.value;
  if (typeof raw === "string" && raw && !message.includes(raw)) details.append(el("div", raw));
  if (raw?.backends?.length) details.append(el("div", "返回 SERVFAIL 的后端 · " + raw.backends.join("、")));
  if (item.incident) details.append(el("div", "关联事件 · " + item.incident));
  const active = item.started && !item.ended;
  const state = item.retired ? "已停止监测" : item.ended ? "已恢复" : active ? "未恢复" : "—";
  return [beijingTime(new Date(item.time)), el("span", level[0], "badge " + level[1]), item.category,
    overviewSource(item), details.childElementCount > 1 ? details : message, eventDuration(item),
    state === "—" ? state : el("span", state, "badge " + (item.retired ? "neutral" : active ? "warn" : "good"))];
}

function openEventHistory() {
  const dialog = $("#event-history");
  const header = el("div", undefined, "dialog-heading");
  const title = el("h2", "运行事件");
  title.id = "event-title";
  header.append(title, dialogCloseButton(dialog));
  const filters = el("div", undefined, "event-filters");
  const dates = el("div", undefined, "event-filters");
  const prefix = "hmengine-dns.events.";
  const list = {key:"events", prefix, size:readRecordPageSize(prefix), page:1};
  let order = {key:"time",direction:"desc"}, timer, request, keyword = "", last = "", lastView;
  const search = searchBox("搜索事件内容、节点或上游地址", "", text => {
    keyword = text.trim();
    change(250);
  });
  function select(label, items) {
    const box = el("select");
    box.setAttribute("aria-label", label);
    box.add(new Option(label, ""));
    for (const text of items) box.add(new Option(text, text));
    box.onchange = () => change();
    return box;
  }
  const level = select("全部级别", ["严重", "异常", "提醒", "恢复", "信息"]);
  const category = select("全部类型", ["节点连接", "解析错误", "解析延迟", "上游异常", "缓存异常", "数据同步", "存储异常", "定时备份", "记录到期", "操作审计"]);
  const node = select("全部节点", []);
  filters.append(search, level, category, node);
  function date(label) {
    const field = el("input");
    field.type = "datetime-local";
    field.setAttribute("aria-label", label + "（北京时间）");
    field.onchange = () => change();
    return field;
  }
  const from = date("开始时间"), to = date("结束时间");
  const scope = el("select");
  scope.setAttribute("aria-label","事件时间范围");
  const windowMs=trend?.window_ms || overviewWindow;
  scope.add(new Option(overviewRangeLabel(windowMs),"overview"));
  scope.add(new Option("全部保留期","all"));
  scope.add(new Option("自定义时间","custom"));
  const sep = el("span","至");
  const interval = el("div",undefined,"event-interval"), caption = el("span");
  interval.append(caption,from,sep,to);
  dates.classList.add("event-dates");
  function datesVisible() {
    from.hidden=to.hidden=sep.hidden=scope.value!=="custom";
    caption.hidden=!from.hidden;
    caption.textContent=scope.value==="all"?"显示保留期内的全部事件":"";
    if(!from.hidden&&!from.value&&!to.value){
      const end=Date.parse(trend?.to)||Date.now();
      from.value=expiryInput((end-windowMs)/1000);
      to.value=expiryInput(end/1000);
    }
  }
  scope.onchange=()=>{datesVisible();change()};
  datesVisible();
  const only = el("label");
  const active = el("input");
  active.type = "checkbox";
  active.onchange = () => change();
  only.append(active, "仅显示未恢复的事件");
  const reset = button("重置筛选", () => {
    keyword = $("input", search).value = level.value = category.value = node.value = from.value = to.value = "";
    $("input",search).dispatchEvent(new Event("input"));
    scope.value="overview";datesVisible();
    active.checked = false;
    order = {key:"time",direction:"desc"};
    change();
  });
  dates.append(el("span", "北京时间"), scope, interval, only, reset);
  const body = el("div", undefined, "event-results");
  const total = el("span", "", "help");
  const pager = recordPager(() => load(true), list,body,"全部事件");
  pager.element.prepend(total);
  const failure=el("div",undefined,"event-failure"),reason=el("span"),retry=button("重试",()=>load(true));
  failure.hidden=true;
  failure.setAttribute("role","alert");
  failure.append(reason,retry);
  header.insertBefore(failure,header.lastElementChild);
  function pending() {
    pager.busy(true);
    body.setAttribute("aria-busy","true");
    retry.disabled=true;
    const rows=$("tbody",body);
    if(rows)rows.inert=true;
  }
  function failed(message,invalid=false) {
    reason.textContent=invalid?message:last?"读取失败，暂留上次结果":"读取失败";
    reason.title=message;
    if(!invalid&&failure.hidden)notice(message);
    retry.hidden=invalid;
    retry.disabled=false;
    failure.hidden=false;
    body.removeAttribute("aria-busy");
    body.inert=true;
    pager.busy(true);
  }
  const columns = [["time","时间"],["level","级别"],["category","类型"],["node","节点 / 对象"],["message","事件内容"],["duration","持续时间"],["state","状态"]];
  function sortEvents(key) {
    order = nextRecordSort(order, key);
    change();
  }
  dialog.replaceChildren(header, filters, dates, body, pager.element);
  dialog.onclose = () => {
    clearTimeout(timer);
    request?.abort();
    motion.afterExit(dialog,()=>dialog.replaceChildren());
  };
  motion.open(ui.drawer(dialog,"wide"));
  syncMessageSurface();
  load(true);

  function change(delay = 0) {
    request?.abort();
    clearTimeout(timer);
    pending();
    list.page = 1;
    timer = setTimeout(() => load(true), delay);
  }

  async function load(manual = false) {
    clearTimeout(timer);
    request?.abort();
    const controller = request = new AbortController();
    if (!dialog.open) return;
    if (scope.value==="custom" && from.value && to.value && from.value > to.value) {
      return failed("开始时间不能晚于结束时间",true);
    }
    const {key:sort, direction:dir} = order;
    const params = new URLSearchParams({page:list.page, size:list.size, q:keyword, level:level.value,
      category:category.value, node:node.value, sort, dir});
    if (active.checked) params.set("active", "1");
    if(scope.value==="overview"){
      const end=Date.parse(trend?.to)||Date.now();
      caption.textContent=beijingTime(new Date(end-windowMs))+" 至 "+beijingTime(new Date(end));
      params.set("from",new Date(end-windowMs).toISOString());
      params.set("to",new Date(end).toISOString());
    }
    if (scope.value==="custom" && from.value) params.set("from", from.value.slice(0, 16) + ":00+08:00");
    if (scope.value==="custom" && to.value) params.set("to", to.value.slice(0, 16) + ":59.999+08:00");
    try {
      if (!manual&&(document.hidden||ui.reading(body))) return;
      if(manual)pending();
      const data = await api("/api/events?" + params, {signal:controller.signal});
      if (!dialog.open || controller.signal.aborted) return;
      if (!manual && ui.reading(body)) return;
      failure.hidden=true;
      body.inert=false;
      body.removeAttribute("aria-busy");
      const rows=$("tbody",body);
      if(rows)rows.inert=false;
      const names = [...new Set([...nodes.backends, ...nodes.gateways].map(n => n.name).concat(data.nodes))];
      if (node.value && !names.includes(node.value)) names.push(node.value);
      if (node.dataset.names !== JSON.stringify(names)) {
        const selected = node.value;
        node.replaceChildren(new Option("全部节点 / 对象",""), ...names.map(n => new Option(n,n)));
        node.value = selected;
        node.dataset.names = JSON.stringify(names);
      }
      list.page = data.page;
      const view = JSON.stringify([sort,dir,data.page,list.size,keyword,level.value,category.value,
        node.value,active.checked,scope.value,from.value,to.value]);
      const key = JSON.stringify([view,data.rows]);
      if (last !== key) {
        const heads = columns.map(([key, label]) => recordSortHeader({key, label}, sortEvents, order));
        const wrap = table(heads, data.rows.map(eventSummary));
        if(!data.rows.length)ui.empty(wrap,"所选范围没有运行事件",keyword||level.value||category.value||node.value||active.checked||from.value||to.value?button("重置筛选",()=>reset.click()):null);
        const prev = $(".table-wrap", body);
        const y = prev?.scrollTop || 0, x = prev?.scrollLeft || 0;
        const opened = new Set([...body.querySelectorAll("details[open]")].map(d => d.dataset.id));
        for (const d of wrap.querySelectorAll("details")) d.open = opened.has(d.dataset.id);
        // 矮屏滚动抽屉，常规屏滚动表格。新事件插入时按可见事件 ID 恢复阅读位置。
        const visibleTop=Math.max(header.getBoundingClientRect().bottom,prev?.querySelector("thead th")?.getBoundingClientRect().bottom||0);
        const anchor=!manual&&(dialog.scrollTop>0||y>0)&&[...body.querySelectorAll("tbody details")].find(item=>
          item.closest("tr").getBoundingClientRect().bottom>visibleTop && item.closest("tr").getBoundingClientRect().top<innerHeight);
        const offset=anchor&&anchor.closest("tr").getBoundingClientRect().top;
        const focused = [...body.querySelectorAll("thead button")].indexOf(document.activeElement);
        body.replaceChildren(wrap);
        if (focused >= 0) heads[focused]?.focus({preventScroll:true});
        if (manual && lastView && lastView !== view) {
          if (body.getBoundingClientRect().top<header.getBoundingClientRect().bottom) dialog.scrollTop=0;
          interactions.fade($("tbody",wrap));
        }
        lastView = view;
        wrap.scrollLeft=x;
        if (!manual) {
          wrap.scrollTop=y;
          if(anchor) {
            const item=[...wrap.querySelectorAll("tbody details")].find(d=>d.dataset.id===anchor.dataset.id);
            if(item)(y?wrap:dialog).scrollTop+=item.closest("tr").getBoundingClientRect().top-offset;
          }
        }
        last = key;
      } else {
        body.querySelectorAll("tbody tr").forEach((row, i) => ui.hint(row.cells[5],eventDuration(data.rows[i])));
      }
      pager.update(Math.max(1, Math.ceil(data.total / list.size)));
      total.textContent = "共 " + data.total.toLocaleString() + " 条事件";
    } catch (err) {
      if (!controller.signal.aborted && dialog.open) failed("运行事件读取失败，"+err.message);
    } finally {
      if (dialog.open && !controller.signal.aborted) timer = setTimeout(load, 10000);
    }
  }
}
