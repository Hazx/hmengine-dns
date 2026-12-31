// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

"use strict";

const programInfo = (() => {
  const dialog = $("#about-dialog"), title = $("#about-title"), content = $("#about-content");
  const nodeDialog = $("#node-details"), nodeBox = $("#node-program");
  const tabs = Array.from($("#about-tabs").children);
  const labels = {controller: "控制器", gateway: "网关", backend: "后端服务"};
  let currentView, nodeRequest;

  // 年份来自各组件自身的署名，保留旧节点报告的实际年份。
  function copyrightLabel(value) {
    return typeof value === "string" ? value.replace(/^Copyright \(c\) /, "© ") : "";
  }

  // 节点提供的地址只在用户主动点击时打开，始终按文本呈现许可内容。
  function link(value, caption) {
    if (typeof value !== "string" || !/^https?:\/\/[^/\s]/i.test(value) || /[\s\\]/.test(value)) return null;
    let url;
    try { url = new URL(value); } catch { return null; }
    if (url.username || url.password || !["https:", "http:"].includes(url.protocol)) return null;
    const a = el("a", caption || value);
    a.href = url.href;
    a.target = "_blank";
    a.rel = "noopener noreferrer";
    return a;
  }

  function fields(entries) {
    const list = el("dl", undefined, "about-fields");
    for (const [label, value] of entries) {
      const cell = el("dd");
      cell.append(value || "—");
      list.append(el("dt", label), cell);
    }
    return list;
  }

  function actions(...items) {
    const row = el("div", undefined, "about-actions");
    row.append(...items);
    return row;
  }

  function downloadLicense(text) {
    const a = el("a");
    a.href = URL.createObjectURL(new Blob([text], {type: "text/plain;charset=utf-8"}));
    a.download = "LICENSE";
    a.click();
    setTimeout(() => URL.revokeObjectURL(a.href), 1000);
  }

  function showProject(info) {
    const hero = el("div", undefined, "about-hero");
    hero.append(el("strong", "HMengine-DNS"), el("span", "内网 DNS 解析与管理系统"));
    const repo = link(info.repository, info.repository?.replace(/^https?:\/\//, "") + " ↗");
    const facts = fields([
      [labels[info.component] + "版本", info.version],
      ["版权所有", copyrightLabel(info.copyright)],
      ["开源协议", el("span", info.license, "badge")],
      ["项目主页", repo],
    ]);
    const note = el("p", "本项目原创部分依 GNU AGPL 第 3 版授权。遵守许可即可使用、修改和再分发软件。在适用法律允许的范围内，除另有书面约定外，软件按现状提供，不附带担保。", "about-note");
    const contact = el("span", "商业授权咨询　", "about-contact");
    if (/^[\w.+-]+@[\w.-]+$/.test(info.contact)) {
      const a = el("a", info.contact);
      a.href = "mailto:" + info.contact;
      contact.append(a);
    } else contact.hidden = true;
    content.append(hero, facts, note, actions(contact, button("查看开源协议", () => activate("license")),
      button("获取对应源码", () => activate("source"), "primary")));
  }

  function showSource(info) {
    content.append(fields([
      ["组件及版本", labels[info.component] + " " + info.version],
      ["项目仓库", link(info.repository)],
    ]));
  }

  function reader(text) {
    const area = el("pre", text, "about-reader");
    area.tabIndex = 0;
    return area;
  }

  function showLicense({files}) {
    const fullText = files.LICENSE;
    const guide = files["LICENSING.md"] || "";
    const sections = guide.split(/^## (?:中文|English)\s*$/m);
    const paper = reader("");
    const choices = el("div", undefined, "about-languages");
    const reading=new Map();
    let language;
    function change(index) {
      if(language===index)return;
      if(language!==undefined)reading.set(language,paper.scrollTop);
      language=index;
      Array.from(choices.children).forEach((b, i) => b.setAttribute("aria-pressed", String(index === i)));
      paper.replaceChildren();
      paper.lang = index ? "en" : "zh-CN";
      paper.classList.toggle("about-guide", index !== 2);
      if (index === 2) paper.textContent = fullText;
      else {
        for (const raw of (sections[index + 1] || guide).trim().split(/\n+/)) {
          const label = raw.replace(/^### /, "").replace(/\[([^\]]+)\]\([^)]+\)/g, "$1").replace(/\*\*|`/g, "");
          paper.append(raw.startsWith("### ") ? el("strong", label) : label, "\n\n");
        }
      }
      paper.scrollTop = reading.get(index)||0;
    }
    ["中文说明", "English", "AGPL 原文"].forEach((label, i) => choices.append(button(label, () => change(i))));
    content.append(actions(choices, button("复制正文", () => copyNodeField(paper)),
      button("下载 LICENSE", () => downloadLicense(fullText))), paper);
    change(0);
  }

  function showNotices(data) {
    const {modules, files} = data;
    const names = Object.keys(files).filter(name => !["LICENSE", "COPYRIGHT", "LICENSING.md"].includes(name)).sort();
    const results = el("div", undefined, "about-results");
    const search = searchBox("搜索组件名称或许可证", "", draw);
    const controls = actions(search, button("全部声明", () => inspect()),
      button("下载声明", () => DNSForms.download("hmengine-dns-notices.json", data)));
    function inspect(module, origin) {
      const select = el("select");
      select.setAttribute("aria-label", "声明文件");
      // 有些清单先列 AUTHORS。打开组件时优先读主许可，再列目录内的补充声明。
      const preferred = module ? [...module.files] : ["THIRD-PARTY-NOTICES.md"];
      const additional = module ? names.filter(path => preferred.some(file =>
        path.startsWith(file.slice(0, file.lastIndexOf("/") + 1)))) : names;
      if (module?.license.includes("Apache-2.0")) additional.push("licenses/Apache-2.0.txt");
      preferred.sort((a, b) => Number(b.endsWith("/LICENSE.txt")) - Number(a.endsWith("/LICENSE.txt")));
      for (const path of new Set([...preferred, ...additional])) {
        if (names.includes(path)) select.add(new Option(path, path));
      }
      const paper = reader(files[select.value]);
      select.onchange = () => {
        paper.textContent = files[select.value];
        paper.scrollTop = 0;
      };
      const back = button("返回列表", () => {
        controls.hidden = results.hidden = false;
        detail.remove();
        (origin || $("button:not(.search-clear)", controls)).focus({preventScroll: true});
      });
      const detail = el("div", undefined, "about-detail");
      detail.append(actions(back, select));
      if (module) {
        const credits = actions(el("strong", module.name + " " + module.version));
        for (const item of [link(module.url, "上游项目 ↗"), link(module.source, "版本源码 ↗")]) {
          if (item) credits.append(item);
        }
        detail.append(credits);
      }
      detail.append(paper);
      controls.hidden = results.hidden = true;
      content.append(detail);
      back.focus();
    }
    function draw(query) {
      const needle = query.trim().toLowerCase();
      const rows = modules.filter(m => (m.name + " " + m.license).toLowerCase().includes(needle)).map(m => {
        const open = button("查看", () => inspect(m, open));
        return [m.name, m.version, m.license, open];
      });
      results.replaceChildren(table(["第三方组件", "版本", "许可证", "操作"], rows));
    }
    content.append(controls, results);
    draw("");
  }

  function request(node, path, signal) {
    return node ? nodeAPI(path, {signal}, node) : api(path, {signal});
  }

  async function activate(section,retry=false) {
    const view=currentView;
    if(!view||!dialog.open||section===view.active&&!retry)return;
    const tab=$("#about-"+section),previous=view.active;
    if(previous&&view.ready){
      view.panes.set(previous,{nodes:[...content.childNodes],restore:ui.rememberPane(content)});
    }
    view.active=section;
    view.ready=false;
    view.request?.abort();
    view.request=new AbortController();
    const {signal}=view.request;
    for(const choice of tabs){
      choice.tabIndex=choice===tab?0:-1;
      choice.setAttribute("aria-selected",String(choice===tab));
    }
    content.setAttribute("aria-labelledby",tab.id);
    tab.focus({preventScroll:true});
    content.scrollTop=0;
    const saved=view.panes.get(section);
    if(saved){
      content.replaceChildren(...saved.nodes);
      saved.restore();
      view.panes.delete(section);
      view.ready=true;
      interactions.fade(content);
      return;
    }
    const materials=section==="license"||section==="notices";
    const key=materials?"notices":"about";
    try{
      if(!view[key]){
        ui.detailLoading(content,"读取程序信息");
        const data=await request(view.node,"/api/"+key,signal);
        if(signal.aborted||!dialog.open||view!==currentView)return;
        view[key]=data;
      }
      content.replaceChildren();
      if(section==="project")showProject(view.about);
      if(section==="source")showSource(view.about);
      if(section==="license")showLicense(view.notices);
      if(section==="notices")showNotices(view.notices);
      view.ready=true;
      if(previous)interactions.fade(content);
    }catch{
      if(signal.aborted||!dialog.open||view!==currentView)return;
      ui.detailError(content,"无法读取授权信息，请检查连接后重试。",()=>activate(section,true));
    }
  }

  function open(section, node, about) {
    currentView?.request?.abort();
    currentView = {node,about,panes:new Map()};
    title.textContent = "关于 HMengine-DNS" + (node ? " · " + node : "");
    motion.open(dialog);
    syncMessageSurface();
    activate(section);
  }

  tabs.forEach((tab, i) => {
    tab.onclick = () => activate(tab.id.slice(6));
    tab.onkeydown = event => {
      const next = {ArrowLeft: i - 1, ArrowRight: i + 1, Home: 0, End: tabs.length - 1}[event.key];
      if (next === undefined) return;
      event.preventDefault();
      tabs[(next + tabs.length) % tabs.length].click();
    };
  });
  document.querySelectorAll(".about-entry button").forEach(b => b.onclick = () => open("project"));
  dialog.addEventListener("close", () => {
    if (dialog.open) return;
    currentView?.request?.abort();
    currentView = undefined;
    motion.afterExit(dialog,()=>{
      content.replaceChildren();
      title.textContent = "关于 HMengine-DNS";
    });
  });

  // 只在打开节点详情时请求程序信息，状态刷新仅更新原有的状态区域。
  nodeDialog.addEventListener("close", () => {
    if (nodeDialog.open) return;
    nodeRequest?.abort();
    motion.afterExit(nodeDialog,()=>nodeBox.replaceChildren());
    if (currentView?.node) dialog.close();
  });
  async function showNode(name, backend) {
    nodeRequest?.abort();
    nodeRequest = new AbortController();
    const {signal} = nodeRequest;
    nodeBox.replaceChildren(el("h3", "程序信息"));
    try {
      const info = await request(name, "/api/about", signal);
      if (signal.aborted || !nodeDialog.open) return;
      if (info?.component !== (backend ? "backend" : "gateway")) throw Error();
      const details = fields([
        ["程序名称", "HMengine-DNS " + (backend ? "Backend" : "Gateway")],
        ["运行架构", [info.os, info.arch].filter(Boolean).join("/")],
        ["Go 版本", info.go_version],
        ["构建时间", nodeTime(info.build_time)],
        ["开源协议", info.license],
        ["版权所有", copyrightLabel(info.copyright)],
      ]);
      const show = section => open(section, name, info);
      nodeBox.append(details, actions(button("查看开源协议", () => show("license")),
        button("第三方声明", () => show("notices")), button("获取源码", () => show("source"))));
    } catch {
      if (!signal.aborted && nodeDialog.open) nodeBox.append(el("small", "该节点暂不提供程序授权信息"));
    }
  }
  return {showNode};
})();
