// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

"use strict";

// 栏目在 index.html 中登记随程序交付的文档。只在打开时读取，正文始终按文本渲染。
const pageHelp = (() => {
  const sources = new Map(Array.from(document.querySelectorAll('meta[name="page-help"]'),
    meta => [meta.dataset.page, meta.content]));
  const cache = new Map();
  const trigger = document.getElementById("page-help");
  const dialog = document.getElementById("help-dialog");
  const body = document.getElementById("help-body");
  const count = document.getElementById("help-count");
  const expand = document.getElementById("help-expand");
  const collapse = document.getElementById("help-collapse");
  let current, title, request;

  function update(id, label) {
    if (id !== current && dialog.open) dialog.close();
    current = id;
    title = label;
    trigger.hidden = !sources.has(id);
  }

  async function copyValue(value) {
    try {
      await navigator.clipboard.writeText(value);
    } catch {
      // 内网 HTTP 页面可能没有 Clipboard API。复制辅助控件必须位于当前模态窗口内。
      const field = el("textarea", undefined, "help-clipboard");
      const previous = document.activeElement;
      field.readOnly = true;
      field.value = value;
      dialog.append(field);
      try {
        field.focus({preventScroll:true});
        field.select();
        if (!document.execCommand("copy")) throw Error();
      } catch {
        throw Error("无法写入剪贴板，请选中示例后手动复制");
      } finally {
        field.remove();
        previous?.focus({preventScroll:true});
      }
    }
    notice("已复制", true);
  }

  function copyButton(value, label) {
    const b = button("", () => copyValue(value), "plain help-copy");
    b.append(ui.icon("copy"));
    b.title = "复制" + label;
    b.setAttribute("aria-label", b.title);
    return b;
  }

  // 仅给正文、示例、标题建立搜索索引。高亮不会改变复制的原文。
  function build(doc) {
    const fields = [];
    function text(box, value) {
      const raw = String(value);
      box.textContent = raw;
      fields.push({box,raw,lower:raw.toLowerCase()});
      return box;
    }
    function prose(box, value) {
      const parts = value.split("`");
      parts.forEach((v,i) => {
        if (v) box.append(text(el(i%2 ? "code" : "span"), v));
      });
      return box;
    }
    function examples(block) {
      const heads = block.headers || ["配置项","示例值"];
      const copies = block.copy ?? (block.headers ? [] : [1]);
      const table = el("table", undefined, "help-table");
      const row = table.createTHead().insertRow();
      for (const heading of heads) {
        const th = text(el("th"), heading);
        th.scope = "col";
        row.append(th);
      }
      const tbody = table.createTBody();
      for (const cells of block.rows) {
        const tr = tbody.insertRow();
        cells.forEach((v,i) => {
          const td = tr.insertCell();
          if (!copies.includes(i) || /^(留空|不勾选$|关闭$|开启$)/.test(v)) {
            prose(td, v);
            return;
          }
          const value = v.replace(/^`(.+)`$/, "$1");
          const pair = el("div", undefined, "help-example");
          pair.append(text(el("code"),value), copyButton(value, i===0 ? heads[i] : cells[0]));
          td.append(pair);
        });
      }
      const wrap = el("div", undefined, "help-table-wrap");
      wrap.append(table);
      return wrap;
    }
    function render(block) {
      if (typeof block === "string") return prose(el("p"),block);
      if (block.rows) return examples(block);
      if (block.steps) {
        const list = el("ol");
        for (const step of block.steps) list.append(prose(el("li"),step));
        return list;
      }
      if (block.code) {
        const panel = el("div", undefined, "help-code");
        const pre = el("pre");
        pre.append(text(el("code"),block.code));
        panel.append(pre,copyButton(block.code,"示例"));
        return panel;
      }
      const warning = !!block.warning;
      const box = el("div",undefined,warning?"help-warning":"help-tip");
      box.append(el("strong",warning?"注意":"提示"),prose(el("div"),block.warning||block.tip));
      return box;
    }
    function entry(item, path) {
      const start = fields.length;
      const details = el("details",undefined,"help-topic");
      const summary = el("summary");
      const number = path.length===1 ? String(path[0]).padStart(2,"0") : path.join(".");
      summary.append(el("span",number,"help-number"),text(el("span",undefined,"help-label"),item.title));
      if (item.summary) summary.append(el("small",item.summary));
      const content = el("div",undefined,"help-section");
      for (const block of item.blocks||[]) content.append(render(block));
      const own = fields.slice(start);
      const children = (item.children||[]).map((child,i) => entry(child,[...path,i+1]));
      for (const child of children) content.append(child.details);
      details.append(summary,content);
      return {details,own,children};
    }
    const roots = doc.sections.map((item,i) => entry(item,[i+1]));
    const empty = el("p","没有找到相关帮助，请换个关键词或清空搜索。","help-empty");
    empty.hidden = true;
    body.replaceChildren(...roots.map(t=>t.details),empty);
    const topics = Array.from(body.querySelectorAll("details"));
    let saved, scroll = 0;

    function all(open) {
      clearTimeout(revealTimer);
      for (const node of topics) if (!node.hidden) node.open = open;
      body.scrollTop = 0;
    }
    expand.onclick = () => all(true);
    collapse.onclick = () => all(false);

    function search(value) {
      clearTimeout(revealTimer);
      const term = value.trim().toLowerCase();
      if (term && !saved) {
        saved = new Set(topics.filter(t=>t.open));
        scroll = body.scrollTop;
      }
      let matches = 0;
      for (const f of fields) {
        let i = term ? f.lower.indexOf(term) : -1;
        if (i<0 && !f.hit) continue;
        f.hit = i>=0;
        f.box.replaceChildren();
        let pos=0;
        while (i>=0) {
          const next=i+term.length;
          f.box.append(f.raw.slice(pos,i),el("mark",f.raw.slice(i,next)));
          matches++;
          pos=next;
          i=f.lower.indexOf(term,pos);
        }
        f.box.append(f.raw.slice(pos));
      }
      function filter(topic, include=false) {
        const own = topic.own.some(field=>field.hit);
        let hit = own;
        for (const child of topic.children) {
          if (filter(child,include||topic.own[0].hit)) hit=true;
        }
        topic.details.hidden = !include && !hit;
        topic.details.open = hit;
        return hit;
      }
      if (term) {
        for (const topic of roots) filter(topic);
        body.scrollTop=0;
      } else if (saved) {
        for (const node of topics) {
          node.hidden=false;
          node.open=saved.has(node);
        }
        body.scrollTop=scroll;
        saved=null;
      }
      empty.hidden = !term || matches>0;
      count.textContent = term ? "匹配 "+matches+" 处" : "";
      expand.disabled = collapse.disabled = !empty.hidden;
    }
    return search;
  }

  // 只响应手动展开，避免批量展开、搜索或恢复阅读位置时逐项跳动。
  let revealTimer;
  body.addEventListener("click", event => {
    clearTimeout(revealTimer);
    const summary = event.target.closest("summary");
    if (!summary || summary.parentElement.open) return;
    const start = body.scrollTop;
    revealTimer = setTimeout(() => {
      if (!dialog.open || !summary.isConnected || !summary.parentElement.open ||
          Math.abs(body.scrollTop-start)>2) return;
      const top = summary.getBoundingClientRect().top - body.getBoundingClientRect().top;
      if (top>body.clientHeight*.48) {
        body.scrollBy({top:top-12,behavior:motion.enabled()?"smooth":"instant"});
      }
    }, motion.enabled()?175:0);
  });

  async function open() {
    if (dialog.open || !sources.has(current) || !user) return;
    const id = current;
    const ctrl = new AbortController();
    request?.abort();
    request = ctrl;
    activeColumns?.close();
    ui.closeMenu();
    let search;
    const box = searchBox("搜索帮助内容", "", value=>search?.(value));
    box.prepend(ui.icon("search"));
    const input = $("input",box);
    input.type = "search";
    input.autocomplete = "off";
    input.setAttribute("aria-controls","help-body");
    input.onkeydown = e => {
      if (e.key==="Escape" && !e.isComposing) {
        e.preventDefault();
        dialog.close();
      }
    };
    $("#help-search").replaceChildren(box);
    $("#help-title").textContent = title + " · 使用帮助";
    count.textContent = "";
    expand.disabled = collapse.disabled = true;
    body.replaceChildren();
    body.setAttribute("aria-busy","true");
    motion.open(ui.drawer(dialog));
    if (matchMedia("(pointer:fine)").matches) input.focus({preventScroll:true});
    try {
      if (!cache.has(id)) {
        const res = await fetch(sources.get(id), {signal:ctrl.signal,mode:"same-origin"});
        if (!res.ok) throw Error();
        const doc = await res.json();
        if (!doc.sections?.length) throw Error();
        cache.set(id,doc);
      }
      if (!dialog.open || ctrl.signal.aborted) return;
      search = build(cache.get(id));
      search(input.value);
      body.scrollTop=0;
    } catch {
      if (ctrl.signal.aborted || !dialog.open) return;
      cache.delete(id);
      body.replaceChildren(el("p","无法读取本栏目的帮助内容。"),
        button("重新读取",()=>{dialog.close();open()}));
    } finally {
      if (request===ctrl) body.removeAttribute("aria-busy");
    }
  }

  trigger.onclick = open;
  dialog.addEventListener("close",()=>{
    if (dialog.open) return;
    clearTimeout(revealTimer);
    request?.abort();
    expand.onclick = collapse.onclick = null;
    motion.afterExit(dialog,()=>{
      body.replaceChildren();
      document.getElementById("help-search").replaceChildren();
    });
  });
  return {update};
})();
