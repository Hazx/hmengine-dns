// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

"use strict";

// 基于所选管理对象的配置快照编辑。排序、分页和选择均不改变实际转发顺序。
const routingConfig = (() => {
  const protocols = {udp:"UDP", tcp:"TCP", tls:"DoT", https:"DoH"};
  const tiers = [
    {key:"servers", disabled:"disabled_servers", label:"首选", tier:"primary"},
    {key:"fallback_servers", disabled:"disabled_fallback_servers", label:"备用", tier:"fallback"},
  ];
  const columns = [
    {key:"suffix", label:"域名后缀", required:true},
    {key:"view", label:"解析视图", initial:true},
    {key:"group", label:"上游组", required:true},
    {key:"remark", label:"备注", initial:true},
    {key:"created_by", label:"操作员", initial:true},
    {key:"disabled", label:"状态", required:true},
    {key:"created_at", label:"创建时间"},
    {key:"updated_at", label:"修改时间"},
  ];
  const exportFormat = "hmengine-dns-forwards/1";
  let list, owner, scope;

  function draft() {
    return structuredClone({
      groups:state.groups || [], forwards:state.forwards || [], bootstrap_dns:state.bootstrap_dns || [],
    });
  }
  function lines(value) {
    return value.split(/\r?\n/).map(s => s.trim()).filter(Boolean);
  }
  function viewOptions() {
    return [["","所有视图"], ...(state.views || []).map(v => [v.name || v, (v.name || v)+(v.disabled?"（停用）":"")])];
  }
  function status(disabled) {
    return el("span", disabled ? "停用" : "启用", "badge " + (disabled ? "neutral" : "good"));
  }
  function options(enabled) {
    return recordSelect("状态", "disabled", [["0","启用"], ["1","停用"]], enabled ? "0" : "1");
  }
  function remarkField(value) {
    const label = field("备注","remark",value || "","textarea",true);
    label.classList.add("record-metadata-field");
    $("textarea",label).rows = 1;
    return label;
  }
  function rowActions(...items) {
    const box = el("div",undefined,"record-row-actions");
    box.append(...items);
    return box;
  }
  function link(label, open) {
    return button(label,open,"plain rc-link");
  }
  function displayTable(headers,rows) {
    const wrap = table(headers,rows);
    for (const row of wrap.querySelectorAll("tbody tr")) {
      [...row.cells].forEach((cell,i) => {
        cell.dataset.label = typeof headers[i] === "string" ? headers[i] : headers[i].firstElementChild.textContent;
      });
    }
    return wrap;
  }
  function editor(title, grid, read, {match=false,identity="bootstrap"}={}) {
    requireBusinessWrite();
    const dialog = $("#editor"), form = $("#edit-form");
    const submit = $("button[type=submit]", form);
    const original = state, signal = pageController.signal;
    const active = () => dialog.open && grid.isConnected && state === original && !signal.aborted;
    $("#edit-title").textContent = title;
    $("#edit-fields").replaceChildren(grid);
    let check;
    if (match) {
      check = button("推演草稿",() => {
        if (form.reportValidity() && active()) showMatch(read());
      }, "rc-match-button");
      $(".dialog-actions",form).prepend(check);
      dialog.addEventListener("close",() => check.remove(),{once:true});
    }
    let busy = false;
    form.onsubmit = async event => {
      event.preventDefault();
      if (busy || !active()) return;
      try {
        requireBusinessWrite();
        const next = read();
        busy = grid.inert = submit.disabled = true;
        if (check) check.disabled = true;
        if (await routingSave(next) && grid.isConnected && dialog.open) dialog.close();
      } catch (error) {
        if (active()) notice(error.message);
      } finally {
        busy = grid.inert = false;
        if (check) check.disabled = false;
        if (active()) submit.disabled = !businessEditable();
      }
    };
    openEditor(true,identity,"预览变更");
  }

  // 只计算匹配路径，不发起 DNS 请求。
  function showMatch(config, initial="") {
    const dialog = recordModal(config?"推演转发草稿":"转发匹配推演");
    const form = el("form",undefined,"form-grid rc-match");
    const name = field("查询域名","name",initial), source = field("模拟客户端 IP · 留空按默认视图","source");
    const type = recordSelect("记录类型","type", recordTypes.map(t=>[t,t]),"A");
    const result = el("div",undefined,"rc-match-result");
    const submit = el("button","推演匹配","primary");
    $("input",name).required = true;
    $("input",name).placeholder = "www.example.com";
    $("input",source).placeholder = "192.168.10.25";
    submit.type = "submit";
    form.append(name,type,source,submit);
    result.setAttribute("aria-live","polite");
    dialog.append(el("p",(config ? "按当前草稿" : "按已保存配置")+"计算，不向上游发送 DNS 请求。","help"),form,result);
    const signal = pageController.signal;
    let request = 0;
    form.oninput = () => {
      request++;
      submit.disabled = false;
      zonePage.invalidateResult(result);
    };
    form.onsubmit = async event => {
      event.preventDefault();
      const serial = ++request;
      const active = () => serial===request && !signal.aborted && dialog.open && form.isConnected;
      const data = Object.fromEntries(new FormData(form));
      data.name = data.name.trim();
      data.source = data.source.trim();
      if (!data.name) return ui.invalid($("input",name),"请填写查询域名");
      submit.disabled = true;
      try {
        if (/[^\x00-\x7F]/.test(data.name)) data.name = normalizeSuffix(data.name);
        const info = await routingMatch(config, data);
        if (!active()) return;
        const path = el("ol");
        for (const step of info.steps || []) path.append(el("li",step));
        result.replaceChildren(path);
        if (info.candidates?.length) {
          result.append(table(["匹配后缀","解析视图","上游组","结果"],info.candidates.map(f => [
            f.suffix, f.view || "所有视图", f.group, f.selected ? el("span","最终命中","badge good") : "—",
          ])));
        }
        result.append(el("div",info.result || (info.group ? "转发至 "+info.group : "无需转发"),"rc-summary"));
      } catch (error) {
        if (active()) notice(error.message);
      } finally { if (active()) submit.disabled = false; }
    };
    $("input",name).focus();
  }

  function showBootstrap(container) {
    const actions = [button("变更历史",() => routingHistory("bootstrap",0))];
    if (businessEditable()) actions.push(button("编辑引导 DNS",editBootstrap,"primary"));
    const box = panel("引导 DNS",actions);
    const endpoints = el("div",undefined,"bootstrap-list");
    for (const address of state.bootstrap_dns || []) endpoints.append(el("code",address));
    box.append(el("p","仅用于解析 DoH 和 DoT 服务器自身的域名。直接配置 IP 的上游无需引导解析。","help"),endpoints);
    container.append(box);
  }
  function editBootstrap() {
    const grid = el("div",undefined,"form-grid rc-form");
    const list = field("引导服务器 · 每行一个地址","bootstrap_dns",state.bootstrap_dns.join("\n"),"textarea",true);
    const input = $("textarea",list);
    input.required = true;
    input.placeholder = "udp://223.5.5.5:53\ntcp://223.6.6.6:53";
    grid.append(list,el("p","可配置 1 至 32 个 UDP 或 TCP 地址，仅支持 IP，省略端口时使用 53。IPv6 地址加方括号。请勿指向本系统的网关，以免循环解析。","full help"));
    editor("修改引导 DNS",grid,() => {
      const next = draft();
      next.bootstrap_dns = lines(input.value);
      if (!next.bootstrap_dns.length) throw Error("引导 DNS 不能为空。");
      return next;
    });
  }

  function protocol(raw) {
    return /^([a-z]+):\/\//i.exec(raw)?.[1].toLowerCase();
  }
  function parseAddress(raw, fallback="udp") {
    const scheme = protocol(raw) || fallback;
    return {scheme, value:raw.replace(/^[a-z]+:\/\//i,"").trim()};
  }
  function protocolSummary(g, tier) {
    const all = g[tier.key] || [];
    if (!all.length) return "—";
    const disabled = new Set(g[tier.disabled] || []), counts = new Map();
    for (const address of all) {
      if (disabled.has(address)) continue;
      const label = protocols[protocol(address)] || "其他";
      counts.set(label,(counts.get(label)||0)+1);
    }
    const items = [...counts].map(([name,count]) => name+" × "+count);
    if (disabled.size) items.push("停用 "+disabled.size);
    return items.join(" · ");
  }
  function references(group) {
    return (state.forwards || []).filter(f => f.group === group.name);
  }
  function guardGroup(g,remove) {
    if (g.name === "default") throw Error("默认组不能删除或停用。");
    const count = references(g).filter(f=>remove || !f.disabled).length;
    if (count) throw Error(`有 ${count} 条条件转发引用该组，请先调整这些规则。`);
  }
  function changeGroup(index,remove) {
    const next = draft(), g = next.groups[index];
    if (remove || !g.disabled) guardGroup(g,remove);
    if (remove) next.groups.splice(index,1);
    else g.disabled = !g.disabled;
    return routingSave(next,{verb:remove?"删除上游组":g.disabled?"停用上游组":"启用上游组",remove});
  }
  function showGroups(container,signal,focus) {
    const actions = [button("推演匹配",() => showMatch())];
    if (businessEditable()) actions.push(button("添加上游组",() => editGroup(),"primary"));
    const box = panel("上游服务器组",actions);
    box.classList.add("rc-groups");
    const rows = [], groups = state.groups || [];
    const counts = new Map(), active = new Set();
    for (const f of state.forwards || []) {
      counts.set(f.group,(counts.get(f.group)||0)+1);
      if (!f.disabled) active.add(f.group);
    }
    for (const [index,g] of groups.entries()) {
      const name = el("div",undefined,"rc-name");
      const configLink=link(g.name,() => groupDetails(index));
      configLink.title="查看上游组配置";
      name.append(configLink);
      if (g.remark) name.append(el("small",g.remark));
      const count = counts.get(g.name) || 0;
      const end = tiers.map(tier => {
        const info = protocolSummary(g,tier);
        return info === "—" ? info : link(info,() => groupDetails(index,tier));
      });
      const ops = rowActions(button("查看运行状态",() => routingTab("status",{group:g.name})));
      if (editable() && !g.disabled) ops.prepend(button("测试上游组",() => routingOpenTest(g.name,"group","")));
      if (businessEditable()) {
        ops.prepend(button("编辑",() => editGroup(index)),button("复制为新组",() => editGroup(index,true)));
        if (g.name!=="default") {
          const toggle = button(g.disabled ? "启用" : "停用",() => changeGroup(index,false));
          const remove = button("删除",() => changeGroup(index,true),"danger");
          if (count) {
            remove.disabled = true;
            toggle.disabled = !g.disabled && active.has(g.name);
            remove.title = "请先调整引用该组的条件转发规则。";
            if (toggle.disabled) toggle.title = "请先停用或调整引用该组的条件转发规则。";
          }
          ops.prepend(toggle,remove);
        }
      }
      rows.push([name, ...end, count ? link(String(count),() => routingTab("forwards",{group:g.name})) : "0",status(g.disabled),ops]);
    }
    const grid = displayTable(["组名称","首选上游","备用上游","转发规则","状态","操作"], rows);
    zonePage.layout(grid,[0,0,0,84,72,businessEditable()?414:editable()?210:130]);
    listMotion.identify(grid,groups);
    if(!groups.length)ui.empty(grid,"尚未配置上游组");
    grid.classList.add("rc-table");
    box.append(el("p","点击组名称查看配置。首选耗尽或阶段超时后启用备用，下一次查询仍从首选开始。","help"),grid);
    container.append(box);
    const index = groups.findIndex(g => g.name === focus?.diagnosis?.label);
    if (index >= 0) {
      const row = $("tbody",grid).rows[index];
      row.classList.add("rc-target");
      requestAnimationFrame(() => {
        if (!signal.aborted && row.isConnected) row.scrollIntoView({block:"nearest"});
      });
    }
  }
  function groupDetails(index,tier) {
    const g = state.groups[index];
    const dialog = recordModal("上游组配置",false,"wide");
    workspace.addLinks(dialog,"groups",g.id);
    const body = el("div",undefined,"rc-group-detail");
    const hasBackup = (g.fallback_servers || []).some(raw => !g.disabled_fallback_servers?.includes(raw));
    const facts = [["组名称",g.name],["状态",status(g.disabled)],["备注",g.remark,true]];
    const timing = [["首选单次超时",g.server_timeout || (hasBackup ? "1s" : "跟随总超时")]];
    if (hasBackup) timing.push(["首选阶段超时",g.primary_timeout || "2s"],["备用单次超时",g.fallback_server_timeout || "300ms"]);
    body.append(detailFacts(facts,timing));
    const actions = el("div",undefined,"dialog-actions");
    actions.append(dnsDiagnostic.buttonTo(dialog,{group:g.name}),button("查看运行状态",()=>{
      ui.closeDrawers();routingTab("status",{group:g.name});
    }));
    const refs = references(g);
    if (refs.length) actions.append(button("转发规则 "+refs.length,() => {
      ui.closeDrawers();
      routingTab("forwards",{group:g.name});
    }));
    actions.append(button("变更历史",() => routingHistory("group",index)));
    if (businessEditable()) actions.append(button("编辑",() => editGroup(index),"primary"));
    for (const t of tiers) {
      const section = el("div");
      section.append(el("h3",t.label+"上游"));
      const rows = (g[t.key] || []).map(address => {
        const disabled = g[t.disabled]?.includes(address);
        const action = !g.disabled && !disabled && editable()
          ? button("测试上游",() => routingOpenTest(g.name,t.tier,address)) : "—";
        const label = status(g.disabled || disabled);
        if (g.disabled && !disabled) label.title = "所属上游组已停用，地址本身仍启用";
        return [address,label,action];
      });
      section.append(rows.length ? table(["上游地址","状态","操作"],rows) : el("p","未配置备用上游","help"));
      body.append(section);
      if (tier===t) requestAnimationFrame(() => section.scrollIntoView({block:"nearest"}));
    }
    dialog.append(body,actions);
  }

  // 毫秒编辑，保留未动过的原始时长字符串以免仅格式变化也触发更新。
  function toMS(value) {
    const input = String(value).trim();
    if (/^(?:\d+\.?\d*|\.\d+)$/.test(input)) return Number(input);
    const unit = {h:3600000,m:60000,s:1000,ms:1,us:.001,µs:.001,μs:.001,ns:.000001};
    let result = 0;
    const extra = input.replace(/^\+/,"").replace(/(\d+\.?\d*|\.\d+)(ms|us|µs|μs|ns|h|m|s)/g,(_,n,u) => {
      result += Number(n)*unit[u];
      return "";
    });
    return extra ? NaN : result;
  }
  function timeoutEditor(grid, g, signal) {
    const body = el("div",undefined,"full rc-timeout");
    const controls = el("div",undefined,"rc-limits");
    const mode = recordSelect("首选单次超时","timeout_mode",[["","跟随总超时"],["custom","自定义"]],g.server_timeout ? "custom" : "");
    const selector = $("select",mode);
    function limit(key, label, fallback) {
      const raw = g[key] || "";
      const value = String(toMS(raw || fallback));
      const container = field(label+"（ms）",key,value);
      const input = $("input",container);
      input.inputMode = "decimal";
      const error = el("small","","ui-field-error rc-limit-error");
      error.id = "rc-error-"+key;
      error.setAttribute("aria-live","polite");
      input.setAttribute("aria-describedby",error.id);
      container.append(error);
      // 输入未完成时仅图表沿用最近的有效值，推演和提交始终重新读取原文。
      let last = Number(value), timer;
      function validate(immediate) {
        clearTimeout(timer);
        const ms = toMS(input.value);
        if (Number.isFinite(ms) && ms>0) {
          last = ms;
          if (error.textContent) {
            error.textContent = "";
            input.removeAttribute("aria-invalid");
          }
          return true;
        }
        if (immediate) {
          if (!error.textContent) {
            error.textContent = "请填写正时长";
            input.setAttribute("aria-invalid","true");
          }
        } else {
          timer = setTimeout(() => {
            if (!signal.aborted && input.isConnected && !container.hidden) validate(true);
          },350);
        }
        return false;
      }
      function changed(event) {
        if (!event.isComposing && validate(false)) update();
      }
      input.addEventListener("input",changed);
      input.addEventListener("compositionstart",()=>clearTimeout(timer));
      input.addEventListener("compositionend",changed);
      input.addEventListener("blur",()=>validate(true));
      signal.addEventListener("abort",()=>clearTimeout(timer),{once:true});
      return {
        container, ms:() => last,
        read() {
          if (!validate(true)) {
            input.focus();
            throw Error(label+"必须大于 0。可填写毫秒数或 1s、300ms 等时长。");
          }
          if (input.value===value) return raw;
          return /^\+?[\d.]+$/.test(input.value.trim()) ? input.value.trim()+"ms" : input.value.trim();
        },
      };
    }
    const stage = limit("primary_timeout","首选阶段",2000);
    const single = limit("server_timeout","首选单次",1000);
    const inherited = el("label","首选单次（ms）");
    const inheritedValue = el("input");
    inheritedValue.type = "text";
    inheritedValue.disabled = inheritedValue.readOnly = true;
    inherited.append(inheritedValue,el("small","","ui-field-error rc-limit-error"));
    const backup = limit("fallback_server_timeout","备用单次",300);
    const chart = el("div",undefined,"rc-budget");
    const note = el("p","单次请求还受阶段时限和剩余总时限约束，收到正常空答案或 NXDOMAIN 即结束查询。","help");
    const members = routingMembers(), limits = new Map(), missing = new Set();
    controls.append(mode,inherited,single.container,stage.container,backup.container);
    body.append(el("h3","超时策略"),controls,chart,note);
    grid.append(body);
    const enabled = index => grid.querySelectorAll(`[data-tier="${tiers[index].tier}"] .rc-line input[type=checkbox]:checked`).length;
    const format = ms => ms.toLocaleString("zh-CN",{maximumFractionDigits:3,useGrouping:false});
    const rows = new Map();
    const empty = el("p","","help");
    const unavailable = el("small");
    chart.append(empty,unavailable);
    function budgetRow(total) {
      const row = el("div"), title = el("div"), bar = el("progress");
      bar.max = total;
      bar.setAttribute("aria-label","首选阶段最多可用时间（ms）");
      const legend = el("div",undefined,"rc-legend");
      const first = el("span"), reserve = el("span");
      const advice = el("p",undefined,"rc-advice");
      legend.append(first,reserve);
      row.append(title,bar,legend,advice);
      chart.insertBefore(row,empty);
      const item = {title,bar,first,reserve,advice};
      rows.set(total,item);
      return item;
    }
    function setText(node,text) {
      if (node.textContent!==text) node.textContent = text;
    }
    let previous;
    function update() {
      const primaryN = enabled(0), fallbackN = enabled(1);
      const key = JSON.stringify([primaryN,fallbackN,selector.value && single.ms(),fallbackN && stage.ms(),
        fallbackN && backup.ms(),state.query_timeout_ms,[...limits],[...missing]]);
      if (key===previous) return;
      previous = key;
      setText(selector.options[0],fallbackN ? "默认 1000 ms" : "跟随总超时");
      if (stage.container.hidden !== !fallbackN) stage.container.hidden = backup.container.hidden = !fallbackN;
      if (single.container.hidden !== !selector.value) single.container.hidden = !selector.value;
      inherited.hidden = !!selector.value;
      const budgets = new Map();
      if (state.query_timeout_ms>0) budgets.set(state.query_timeout_ms,[]);
      for (const [name,ms] of limits) {
        if (!budgets.has(ms)) budgets.set(ms,[]);
        budgets.get(ms).push(name);
      }
      inheritedValue.value = fallbackN ? "1000" : budgets.size === 1 ? format(budgets.keys().next().value)
        : budgets.size ? "按节点总超时" : "暂无节点时限";
      for (const [total,names] of budgets) {
        const {title,bar,first,reserve,advice} = rows.get(total) || budgetRow(total);
        const primary = fallbackN ? Math.min(stage.ms(),total*2/3) : total;
        const attempt = selector.value ? single.ms() : fallbackN ? 1000 : total;
        if (bar.value!==primary) bar.value = primary;
        bar.classList.toggle("rc-split",!!fallbackN);
        setText(title,`${names.join("、") || "配置读取节点"} · 总查询超时 ${format(total)} ms`);
        setText(first,"首选最多 "+format(primary)+" ms");
        setText(reserve,fallbackN ? "备用至少预留 "+format(total-primary)+" ms" : "");
        const warnings = [];
        if (fallbackN && stage.ms()>primary) warnings.push("首选阶段最多使用剩余时间的三分之二");
        if (primaryN*attempt>primary && primaryN>1) {
          const count = Math.ceil(primary/attempt);
          warnings.push(count<primaryN ? "连续超时时，首选 "+primaryN+" 台中最多尝试 "+count+" 台" : "最后一台首选服务器的可用时间可能短于单次超时");
        }
        if (fallbackN && fallbackN*backup.ms()>total-primary) warnings.push("备用预留时间不足以完整尝试每台服务器");
        ui.hint(advice,warnings.length ? warnings.join("。")+"。" : "");
      }
      setText(empty,budgets.size ? "" : "未取得总查询超时。");
      setText(unavailable,missing.size ? "未取得节点时限 · "+[...missing].join("、") : "");
    }
    let cursor = 0;
    async function worker() {
      while (cursor<members.length && !signal.aborted) {
        const node = members[cursor++];
        try {
          const r = await routingRuntime(node,{action:"stats",minutes:15},signal);
          if (!signal.aborted && r.query_timeout_ms>0) limits.set(node,r.query_timeout_ms);
        } catch { /* 保留当前配置读取节点已知的时限。 */ }
        if (!limits.has(node)) missing.add(node);
        if (!signal.aborted && body.isConnected) update();
      }
    }
    for (let i=0;i<Math.min(4,members.length);i++) worker();
    selector.addEventListener("input",update);
    return {update, save(edited) {
      if (enabled(1)) {
        edited.primary_timeout = stage.read();
        edited.fallback_server_timeout = backup.read();
      }
      edited.server_timeout = selector.value ? (single.read() || "1000ms") : "";
    }};
  }

  function editGroup(index=-1,copy=false) {
    const before = state.groups[index] || {};
    const isDefault = !copy && before.name==="default";
    const grid = el("div",undefined,"form-grid rc-form rc-group-form");
    const nameLabel = field("上游组名称","name",copy ? before.name+"-副本" : before.name || "");
    const name = $("input",nameLabel);
    name.required = true;
    name.readOnly = isDefault;
    const statusField = options(!before.disabled);
    const lock = $("select",statusField);
    const refs = copy ? [] : references(before);
    lock.disabled = isDefault || refs.some(f=>!f.disabled) && !before.disabled;
    ui.group(grid,"名称与状态");grid.append(nameLabel,statusField);
    if (refs.length) grid.append(el("p",`${refs.length} 条条件转发引用此组。修改组名会同步更新引用。`,"full help"));
    ui.group(grid,"上游优先级");
    grid.append(el("p","每次查询先轮询首选，耗尽或达到阶段时限后再轮询备用。两级均可混用不同协议。","full help"));
    const sections = [], pools = [];
    let dragging = null;
    const life = new AbortController();
    $("#editor").addEventListener("close",() => life.abort(),{once:true});
    const examples = {
      udp:"223.5.5.5:53",tcp:"223.6.6.6:53",tls:"223.5.5.5:853?server_name=dns.alidns.com",https:"dns.alidns.com/dns-query",
    };
    function clearDrag() {
      for (const section of sections) section.classList.remove("rc-over");
      dragging?.classList.remove("rc-dragging");
      dragging = null;
    }
    function move(row,to,anchor=null) {
      if (row.parentElement!==pools[to] && pools[to].children.length>=32) return notice("每级上游最多配置 32 项。");
      pools[to].insertBefore(row,anchor);
      updateRows();
      $(".rc-move",row).focus();
    }
    function updateRows() {
      for (const [i,pool] of pools.entries()) {
        const rows = [...pool.children], level = tiers[i].label;
        $(".rc-count",sections[i]).textContent = rows.length ? rows.length+" / 32" : i ? "可选" : "至少一项";
        for (const [pos,row] of rows.entries()) {
          const label = `${level}第 ${pos+1} 项`;
          const enabled = $("input[type=checkbox]",row);
          const address = $("input[type=text]",row);
          const select = $("select",row);
          const change = $(".rc-move",row);
          enabled.setAttribute("aria-label","启用"+label);
          enabled.title = enabled.checked ? "已启用" : "停用";
          change.textContent = "移至"+tiers[1-i].label;
          $(".rc-up",row).disabled = pos===0;
          $(".rc-down",row).disabled = pos===rows.length-1;
          for (const [input,kind] of [[address,"地址"],[select,"协议"],[enabled,"启用"]]) {
            input.name = label+kind;
            input.setAttribute("aria-label",input.name);
          }
        }
      }
      timeout.update();
    }
    function add(i,raw="",enabled=true) {
      const row = el("div",undefined,"rc-line");
      const drag = el("span","⠿","rc-grip");
      drag.draggable = true;
      drag.title = "拖动调整顺序或移至另一层级";
      drag.setAttribute("aria-hidden","true");
      drag.ondragstart = event => {
        dragging = row;
        event.dataTransfer.effectAllowed = "move";
        event.dataTransfer.setData("text/plain","hmengine-dns/upstream");
        row.classList.add("rc-dragging");
      };
      drag.ondragend = clearDrag;
      const select = el("select");
      for (const [value,label] of Object.entries(protocols)) select.add(new Option(label,value));
      const addr = el("input");
      addr.type = "text";
      addr.required = true;
      addr.autocomplete = "off";
      addr.spellcheck = false;
      function fill(value) {
        const end = parseAddress(value,select.value);
        if (!Object.hasOwn(protocols,end.scheme)) return;
        select.value = end.scheme;
        addr.value = end.value;
        addr.placeholder = examples[select.value];
      }
      fill(raw);
      select.onchange = () => {addr.placeholder=examples[select.value];};
      let composing = false;
      function splitProtocol(event) {
        if (composing || event.isComposing) return;
        const prefix = /^\s*([a-z]+):\/\/\s*/i.exec(addr.value);
        const scheme = prefix?.[1].toLowerCase();
        if (!Object.hasOwn(protocols,scheme)) return;
        select.value = scheme;
        addr.placeholder = examples[scheme];
        // 只移除光标前的协议，保留原地址内的插入点或选区。
        addr.setRangeText("",0,prefix[0].length,"preserve");
      }
      addr.addEventListener("input",splitProtocol);
      addr.addEventListener("compositionstart",()=>{composing=true;});
      addr.addEventListener("compositionend",event=>{composing=false;splitProtocol(event);});
      const level = () => pools.indexOf(row.parentElement);
      addr.onpaste = event => {
        const data = lines(event.clipboardData.getData("text/plain"));
        if (data.length<2) return;
        event.preventDefault();
        const i = level();
        const insert = !addr.value.trim() || addr.selectionStart===0 && addr.selectionEnd===addr.value.length;
        if (pools[i].children.length+data.length-Number(insert)>32) return notice("每级上游最多配置 32 项。");
        if (data.some(v=>protocol(v) && !Object.hasOwn(protocols,protocol(v)))) return notice("仅支持 udp、tcp、tls 和 https 地址。");
        const after = row.nextElementSibling;
        if (insert) fill(data.shift());
        for (const item of data) pools[i].insertBefore(add(i,item),after);
        updateRows();
      };
      const toggle = el("input",undefined,"record-force-switch");
      toggle.type = "checkbox";
      toggle.checked = enabled;
      toggle.setAttribute("role","switch");
      toggle.onchange = updateRows;
      const up = button("↑",()=>move(row,level(),row.previousElementSibling),"rc-up");
      const down = button("↓",()=>move(row,level(),row.nextElementSibling?.nextElementSibling || null),"rc-down");
      up.title = "上移";
      down.title = "下移";
      const change = button("",()=>move(row,1-level()),"rc-move");
      const remove = button("移除",()=>{row.remove();updateRows();},"danger");
      row.append(drag,select,addr,toggle,rowActions(up,down,change,remove));
      pools[i].append(row);
      return row;
    }
    function bulk(i) {
      const dialog = recordModal("批量粘贴"+tiers[i].label+"上游");
      const label = field("每行一个地址，可混合使用不同协议","items","","textarea");
      const input = $("textarea",label);
      input.placeholder = "https://dns.alidns.com/dns-query\nudp://223.5.5.5:53";
      const actions = el("div",undefined,"dialog-actions");
      actions.append(button("取消",()=>dialog.close()),button("添加到列表",()=>{
        const values = lines(input.value);
        if (!values.length) throw Error("请粘贴上游地址。");
        if (values.some(raw=>protocol(raw) && !Object.hasOwn(protocols,protocol(raw)))) throw Error("仅支持 udp、tcp、tls 和 https 地址。");
        const empty = [...pools[i].children].filter(row => !$("input[type=text]",row).value.trim());
        if (pools[i].children.length-empty.length+values.length>32) throw Error("每级上游最多配置 32 项。");
        for (const row of empty) row.remove();
        for (const raw of values) add(i,raw);
        updateRows();
        dialog.close();
      },"primary"));
      dialog.append(label,el("p","未写协议的地址按 UDP 处理。DoT 使用 tls://，DoH 使用 https://。","help"),actions);
      ui.drawerDraft(dialog);
      input.focus();
    }
    for (const [i,t] of tiers.entries()) {
      const section = el("section",undefined,"full rc-tier");
      section.dataset.tier = t.tier;
      const head = el("div",undefined,"rc-tier-head");
      const pool = el("div",undefined,"rc-pool");
      head.append(el("h3",t.label+"上游"),el("small","","rc-count"),
        button("批量粘贴",()=>bulk(i),"plain"),button("+ 添加",()=>{
          if (pool.children.length>=32) throw Error("每级上游最多配置 32 项。");
          const row = add(i);
          updateRows();
          $("input[type=text]",row).focus();
        }));
      section.append(head,pool);
      section.ondragover = event => {
        if (!dragging) return;
        event.preventDefault();
        event.dataTransfer.dropEffect = "move";
        for (const item of sections) item.classList.toggle("rc-over",item===section);
      };
      section.ondrop = event => {
        if (!dragging) return;
        event.preventDefault();
        const anchor = [...pool.children].find(row => {
          const rect = row.getBoundingClientRect();
          return event.clientY<rect.top+rect.height/2;
        });
        move(dragging,i,anchor || null);
        clearDrag();
      };
      sections.push(section);
      pools.push(pool);
      grid.append(section);
      for (const addr of before[t.key] || []) add(i,addr,!before[t.disabled]?.includes(addr));
      if (i===0 && !pool.children.length) add(i);
    }
    grid.append(el("p","可粘贴含协议的完整地址。UDP / TCP 使用 IP 和端口，DoT 支持 ?server_name=证书名称，IPv6 地址需加方括号。","full help"));
    const timeout = timeoutEditor(grid,before,life.signal);
    const remark = remarkField(before.remark);
    grid.append(remark);
    updateRows();
    function read() {
      const next = draft();
      const item = {...before, name:name.value.trim(),remark:$("textarea",remark).value,disabled:lock.value==="1"};
      if (copy) delete item.id;
      const replace = !copy && index>=0;
      if (!item.name){ui.invalid(name,"请填写上游组名称");throw Error("请填写上游组名称。");}
      if (next.groups.some((g,j)=>g.name===item.name && !(replace && j===index))){ui.invalid(name,"已有同名上游组，请更换名称");throw Error("上游组名称重复。");}
      for (const [i,t] of tiers.entries()) {
        const raw = [], disabled = [];
        for (const [j,row] of [...pools[i].children].entries()) {
          const addr = $("input[type=text]",row), value=addr.value.trim();
          const level = t.label+"第 "+(j+1)+" 项";
          if (!value || protocol(value)) {
            ui.invalid(addr,"请检查协议和地址");
            throw Error(level+"地址无效，请检查协议和地址。");
          }
          const address = $("select",row).value+"://"+value;
          if (raw.includes(address)) {
            ui.invalid(addr,"该地址与同级服务器重复");
            throw Error(level+"与同级服务器重复。");
          }
          raw.push(address);
          if (!$("input[type=checkbox]",row).checked) disabled.push(address);
        }
        item[t.key] = raw;
        item[t.disabled] = disabled;
      }
      if (item.servers.length===item.disabled_servers.length) throw Error("至少需要一个已启用的首选上游。");
      timeout.save(item);
      if (replace) {
        next.groups[index] = item;
        for (const rule of next.forwards) if (rule.group===before.name) rule.group = item.name;
      } else next.groups.push(item);
      return next;
    }
    const identity=JSON.stringify(["group",copy?"copy":index<0?"new":"edit",before.id||before.name]);
    editor(copy ? "复制为新上游组" : index<0 ? "添加上游组" : "编辑上游组",grid,read,{match:true,identity});
    if (copy) name.select();
  }

  function normalizeSuffix(value) {
    if (typeof value!=="string" || !value.trim()) throw Error("请填写域名后缀，匹配全部域名需显式填写 .");
    const name = value.trim().replace(/[。．｡]/g,".");
    if (name===".") return ".";
    if (name.includes("*")) throw Error("后缀已包含子域名，请直接填写域名，去掉通配符。");
    if (/[\s\\/#:@?%]/.test(name) || name.startsWith(".") || name.includes("..")) throw Error("请输入有效的域名后缀。");
    // 加上保留后缀，避免 URL 把数字标签解释成 IPv4。后端仍负责最终的 IDN 校验。
    try {
      const value = new URL("https://"+name.replace(/\.$/,"")+".invalid").hostname;
      if (!value.endsWith(".invalid")) throw Error();
      return value.slice(0,-7);
    } catch { throw Error("请输入有效的域名后缀。"); }
  }

  function editForward(index=-1, copy=false) {
    const before = state.forwards?.[index] || {};
    const grid = el("div",undefined,"form-grid rc-form");
    const suffix = field("域名后缀","suffix",before.suffix || "");
    const input = $("input",suffix);
    input.placeholder = "example.com";
    input.required = true;
    const views = recordSelect("解析视图","view",viewOptions(),before.view || "");
    const view = $("select",views);
    const group = recordSelect("上游组","group",state.groups.map(g=>[g.name, g.name+(g.disabled?"（停用）":"")]),
      before.group || list.filters.group || "default");
    const target = $("select",group);
    const enabled = options(!before.disabled);
    const disabled = $("select",enabled);
    const memo = remarkField(before.remark);
    const notes = el("div",undefined,"full rc-explain");
    notes.setAttribute("aria-live","polite");
    const preference = el("label",undefined,"full rc-priority");
    const priority = el("input",undefined,"record-selection");
    priority.type = "checkbox";
    priority.name = "view_first";
    preference.append(priority,"本视图优先");
    const replace = index>=0 && !copy;
    function groupOptions() {
      for (let i=0;i<target.options.length;i++) {
        target.options[i].disabled = disabled.value==="0" && !!state.groups[i].disabled;
      }
    }
    function explain(event) {
      if (event?.isComposing) return;
      let suffix;
      try {suffix = normalizeSuffix(input.value);} catch {}
      const special = !!view.value;
      const legacy = special && replace && !before.view_first && view.value===before.view &&
        suffix===before.suffix;
      if (preference.hidden===legacy) preference.hidden = !legacy;
      const help = [];
      const global = suffix===".";
      if (global) help.push("根域规则会匹配该范围内所有未命中更长后缀的查询。");
      else help.push("填写 example.com 会同时匹配本域名和任意层级的子域名。优先匹配最长后缀。");
      if (special) {
        help.push(legacy && !priority.checked ? "此规则沿用原有顺序。勾选「本视图优先」后，同后缀的所有视图规则将让位于本规则。" :
          "相同后缀优先使用本视图规则。");
      }
      const duplicate = state.forwards?.some((f,j)=>(!replace || j!==index) && f.suffix===suffix && (f.view || "")===view.value);
      if (duplicate) {
        help.push("相同视图和后缀已有规则，请修改原规则或更换后缀。");
      }
      notes.classList.toggle("rc-caution",global || !!duplicate);
      ui.hint(notes,help.join(""));
    }
    ui.group(grid,"匹配范围与转发目标");grid.append(suffix,views,group,enabled,preference,notes,memo);
    for (const control of [input,view,priority]) control.addEventListener("input",explain);
    input.addEventListener("compositionend",explain);
    disabled.addEventListener("input",groupOptions);
    groupOptions();
    explain();
    function read() {
      const next = draft();
      const item = replace ? {...before} : {};
      try{item.suffix=normalizeSuffix(input.value);}catch(e){ui.invalid(input,e.message);throw e;}
      item.view = view.value;
      item.group = target.value;
      item.disabled = disabled.value==="1";
      item.remark = $("textarea",memo).value;
      item.view_first = !!item.view && (preference.hidden || priority.checked);
      if (!item.group || (!item.disabled && target.selectedOptions[0]?.disabled)) throw Error("请选择可用的上游组。");
      if (next.forwards.some((f,j)=>(!replace || j!==index) && f.suffix===item.suffix && (f.view || "")===item.view)) {
        ui.invalid(input,"同一视图已有此后缀，请修改后缀或更换视图");throw Error("同一视图下不能重复配置该域名后缀。");
      }
      if (replace) next.forwards[index] = item;
      else next.forwards.push(item);
      return next;
    }
    // 相同后缀可以有多个视图，草稿只允许回到同一条规则和同一种操作。
    const identity=JSON.stringify(["forward",copy?"copy":index<0?"new":"edit",before.id||[before.suffix,before.view||""]]);
    editor(copy?"复制为新条件转发规则":index<0?"添加条件转发":"编辑条件转发",grid,read,{match:true,identity});
    if (copy) input.select();
  }

  function forwardDetails(f,index) {
    const dialog = recordModal("条件转发详情");
    workspace.addLinks(dialog,"forwards",f.id);
    const body = el("div",undefined,"rc-forward-detail");
    const group = link(f.group,()=>workspace.jump({page:"routing",kind:"groups",id:state.groups.find(g=>g.name===f.group)?.id||f.group,title:f.group,
      from:{page:"routing",kind:"forwards",id:f.id,title:f.suffix}}));
    const order = !f.view ? "适用所有视图" : f.view_first ? "同后缀本视图优先" : "沿用原有顺序";
    body.append(detailFacts([["域名后缀",f.suffix,true],["解析视图",f.view || "所有视图"],["优先级",order],
      ["上游组",group],["状态",status(f.disabled)],["备注",f.remark,true]],
      [["操作员",f.created_by,true],["创建时间",recordTime(f.created_at)],["修改时间",recordTime(f.updated_at)]]));
    const actions = el("div",undefined,"dialog-actions");
    actions.append(dnsDiagnostic.buttonTo(dialog,{name:f.suffix,view:f.view||undefined,group:f.group}),button("推演匹配",()=>showMatch(null,f.suffix==="."?"":f.suffix)),
      button("变更历史",()=>routingHistory("forward",index)));
    if (businessEditable()) actions.append(button("编辑",()=>editForward(index),"primary"));
    dialog.append(body,actions);
  }
  function filterDialogForwards(trigger,apply) {
    const dialog = recordModal("筛选条件转发");
    ui.filterSummary(dialog,trigger);
    const grid = el("form",undefined,"form-grid rc-filter");
    const filter = list.filters;
    const view = recordSelect("解析视图","view",[["","不限"],...viewOptions().map(([v,label])=>["v:"+v,label])],filter.view || "");
    const group = recordSelect("上游组","group",[["","不限"],...state.groups.map(g=>[g.name,g.name])],filter.group || "");
    const active = recordSelect("状态","status",[["","不限"],["active","启用"],["disabled","停用"]],filter.status || "");
    const actions = el("div",undefined,"dialog-actions full");
    const submit = el("button","应用筛选","primary");
    submit.type = "submit";
    actions.append(button("清除筛选",()=>{dialog.close();apply({});}),submit);
    grid.append(view,group,active,actions);
    grid.onsubmit = event => {
      event.preventDefault();
      const values = Object.fromEntries(new FormData(grid));
      dialog.close();
      apply(values);
    };
    dialog.append(ui.drawerForm(grid));
  }
  function exportForwards(items) {
    if (!editable()) throw Error("仅管理员可导出规则。");
    if (!items.length) throw Error("没有可导出的规则。");
    DNSForms.download("hmengine-dns-forwards.json",{format:exportFormat,forwards:items});
  }
  // 导入按规范化后的后缀和视图定位。创建者和时间沿用本地信息，新增项由主节点赋值。
  function mergeForwards(payload) {
    if (payload?.format!==exportFormat || !Array.isArray(payload.forwards) || !payload.forwards.length) {
      throw Error("请选择由条件转发列表导出的非空 JSON 文件。");
    }
    const next = draft(), keys = new Map(), seen = new Set();
    const groups = new Map(next.groups.map(g=>[g.name,g]));
    const views = new Set(viewOptions().map(v=>v[0]));
    const key = rule => JSON.stringify([rule.suffix,rule.view || ""]);
    next.forwards.forEach((f,i) => keys.set(key(f),keys.has(key(f)) ? -1 : i));
    for (const [i,raw] of payload.forwards.entries()) {
      try {
        if (!raw || typeof raw!=="object" || Array.isArray(raw) ||
            (raw.remark!==undefined && typeof raw.remark!=="string") ||
            (raw.disabled!==undefined && typeof raw.disabled!=="boolean")) throw Error("规则格式无效。");
        const f = {
          suffix:normalizeSuffix(raw.suffix),view:raw.view ?? "",group:raw.group,
          remark:raw.remark || "",disabled:raw.disabled || false,
        };
        if (!views.has(f.view)) throw Error("解析视图不存在。");
        if (!groups.has(f.group)) throw Error("上游组不存在，请先创建对应上游组。");
        if (!f.disabled && groups.get(f.group).disabled) throw Error("所选上游组已停用。");
        const id = key(f), index = keys.get(id);
        if (index===-1) throw Error("本地已有多条相同视图和后缀的规则，请先清理重复项。");
        if (seen.has(id)) throw Error("导入文件内存在相同视图和后缀的重复规则。");
        seen.add(id);
        if (index===undefined) next.forwards.push(f);
        else Object.assign(next.forwards[index],f);
      } catch (error) { throw Error(`第 ${i+1} 条规则 · ${error.message}`); }
    }
    return next;
  }
  function importForwards(signal) {
    requireBusinessWrite();
    const dialog = recordModal("导入条件转发");
    const input = el("input");
    input.type = "file";
    input.accept = "application/json,.json";
    input.setAttribute("aria-label","选择 JSON 文件");
    const apply = button("预览导入",async () => {
      const file = input.files[0];
      if (!file) throw Error("请选择 JSON 文件。");
      if (file.size>8*1024*1024) throw Error("导入文件不能超过 8 MB。");
      const original = state;
      const active = () => !signal.aborted && input.isConnected && dialog.open && original===state;
      input.disabled = apply.disabled = true;
      try {
        let payload;
        try { payload = JSON.parse((await file.text()).replace(/^\uFEFF/,"")); }
        catch { throw Error("无法读取 JSON 文件，请检查文件内容和编码。"); }
        if (!active()) return;
        const ok = await routingSave(mergeForwards(payload),{hold:true,verb:"合并导入规则"});
        if (ok && input.isConnected && dialog.open) dialog.close();
      } finally { input.disabled = apply.disabled = false; }
    },"primary");
    const actions = el("div",undefined,"dialog-actions");
    actions.append(button("取消",()=>dialog.close()),apply);
    dialog.append(el("p","相同视图和域名后缀的规则会被更新，其余规则保留。请先在当前管理对象中配置所需的上游组和解析视图。","help"),input,actions);
    ui.drawerDraft(dialog);
  }
  function changeForwards(ids,action,batch=false,outside=0) {
    const next = draft();
    if (action==="delete") next.forwards = next.forwards.filter(f=>!ids.has(f.id));
    else for (const f of next.forwards) if (ids.has(f.id)) f.disabled = action==="disable";
    return routingSave(next,{hold:batch,outside,verb:({enable:"启用规则",disable:"停用规则",delete:"删除规则"})[action],remove:action==="delete"});
  }

  function showForwards(container,signal,focus) {
    if (owner!==user || scope!==managementKey || !list) {
      owner = user;
      scope = managementKey;
      list = desk.scopedList("forwards",()=>createList("forwards",columns));
      list.filters ??= {};
    }
    if (list.revision!==state.revision) {
      list.selected.clear();
      list.revision = state.revision;
    }
    if (focus?.group) {
      list.filters = {group:focus.group};
      list.search = "";
      list.page = 1;
    }
    const selected = list.selected, rows = state.forwards || [], canEdit = businessEditable();
    const byID = new Map(rows.map((f,i)=>[f.id,i]));
    const title = el("span",undefined,"rc-total");
    const search = searchBox("搜索后缀、视图、上游组或备注",list.search,value=>{
      list.search = value;
      list.page = 1;
      draw();
    });
    const filter = button("筛选",()=>filterDialogForwards(filter,value=>{
      list.filters=value;
      list.page=1;
      draw();
    }));
    const pager = recordPager(draw,list);
    const shared=zonePage.listControls({
      list,rows,pager,search,filter,draw,subject:"条件转发规则",
      describe:f=>f.suffix+" · "+(f.view||"所有视图")+" → "+f.group,
      criteria:()=>zonePage.filterItems(list.filters,{group:"上游组",view:"视图",status:"状态"},(k,v)=>
        k==="view"?v.slice(2)||"所有视图":k==="status"?(v==="disabled"?"停用":"启用"):v),
      clear:()=>{list.filters={};},
      batchActions:(ids,outside)=>canEdit?["enable","disable"].map((key,i)=>
        button(["批量启用","批量停用"][i],()=>changeForwards(new Set(ids),key,true,outside))):[],
      download:exportForwards
    });
    const actions = [search,filter];
    if (canEdit) actions.push(button("添加规则",()=>editForward(),"primary"));
    actions.push(columnButton(draw,list),button("推演匹配",()=>showMatch()));
    const menu=[button("来源访问控制",()=>workspace.jump({page:"policies",tab:"source"}))];
    if(canEdit)menu.push(button("导入规则",()=>importForwards(signal)));
    if(shared.exportButton)menu.push(shared.exportButton);
    actions.push(ui.more(menu));
    const box = panel("条件转发",actions);
    box.classList.add("rc-forwards");
    $("h2",box).append(title);
    const area = el("div",undefined,"record-table rc-table");
    pager.element.setAttribute("aria-label","条件转发分页");
    const all = el("label",undefined,"record-select-all");
    all.append(pager.selectAll,"全选本页");
    pager.element.prepend(all);
    box.append(shared.chips,area,pager.element);
    container.append(ui.batchRegion(box,shared.bulk));
    let visible = [], pageItems = [];
    const compare = new Intl.Collator("zh-CN",{numeric:true,sensitivity:"base"});
    function textOf(f,key) {
      if (key==="view") return f.view || "所有视图";
      if (key==="disabled") return Number(!!f.disabled);
      return f[key] ?? "";
    }
    function matches() {
      const {group,view,status} = list.filters;
      const {key,direction} = list.sort;
      const q = list.search.trim().toLowerCase();
      return rows.filter(f=>
        (!group || group===f.group) && (!view || view==="v:"+(f.view || "")) &&
        (!status || (status==="disabled")===!!f.disabled) &&
        (!q || [f.suffix,f.group,textOf(f,"view"),f.remark,f.created_by].some(v=>v?.toLowerCase().includes(q)))
      ).sort((a,b)=>{
        const x = textOf(a,key), y = textOf(b,key);
        if ((x==="")!==(y==="")) return x==="" ? 1 : -1;
        const delta = typeof x==="number" ? x-y : compare.compare(x,y);
        return delta * (direction==="asc"?1:-1) || (b.created_at||0)-(a.created_at||0);
      });
    }
    function sort(key) {
      list.sort = {key,direction:list.sort.key===key && list.sort.direction==="asc" ? "desc" : "asc"};
      try {desk.prefs.setItem(list.prefix+"sort",JSON.stringify(list.sort));} catch {}
      list.page = 1;
      draw();
    }
    function cell(f,index,key) {
      switch (key) {
        case "suffix": return link(f.suffix,()=>forwardDetails(f,index));
        case "group": return link(f.group,()=>routingTab("groups",{diagnosis:{label:f.group}}));
        case "created_at": case "updated_at": return recordTime(f[key]);
        case "disabled": return status(f.disabled);
        default: return textOf(f,key) || "—";
      }
    }
    function row(f,fields) {
      const check = el("input",undefined,"record-selection");
      check.type = "checkbox";
      check.setAttribute("aria-label","选择 "+f.suffix+" · "+textOf(f,"view"));
      check.checked = selected.has(f.id);
      check.onchange = () => {
        if (check.checked) selected.add(f.id);
        else selected.delete(f.id);
        shared.update();
      };
      const index = byID.get(f.id);
      const ids = new Set([f.id]);
      const ops = canEdit ? rowActions(
        button("编辑",()=>editForward(index)), button("复制为新规则",()=>editForward(index,true)),
        button(f.disabled?"启用":"停用",()=>changeForwards(ids,f.disabled?"enable":"disable")),
        button("删除",()=>changeForwards(ids,"delete"),"danger")
      ) : button("详情",()=>forwardDetails(f,index));
      return [check,...fields.map(c=>cell(f,index,c.key)),ops];
    }
    function draw() {
      if (signal.aborted || !box.isConnected) return;
      visible = matches();
      const filtered = list.search.trim()||Object.values(list.filters).some(Boolean);
      title.textContent = filtered ? `匹配 ${visible.length} / ${rows.length} 条` : `共 ${rows.length} 条`;
      const total = Math.max(1,Math.ceil(visible.length/list.size));
      list.page = Math.max(1,Math.min(total,list.page));
      const start = (list.page-1)*list.size;
      pageItems = visible.slice(start,start+list.size);
      const fields = columns.filter(c=>list.visible.has(c.key));
      const headers = ["",...fields.map(c=>recordSortHeader(c,sort,list.sort)),"操作"];
      const grid = displayTable(headers,pageItems.map(f=>row(f,fields)));
      for (const th of grid.querySelectorAll("th:has(.record-sort-button)")) th.classList.add("record-sort-header");
      zonePage.listLayout(grid,fields,canEdit);
      listMotion.replace(area,grid,list,pageItems);
      pager.update(total);
      shared.display(grid,visible,pageItems);
    }
    draw();
  }
  return function routingConfig(tab,container,signal,focus) {
    if (state.legacy_warnings?.length) {
      const warning = el("details",undefined,"domain-warnings rc-legacy");
      warning.append(el("summary",`已有配置有 ${state.legacy_warnings.length} 项需要核对`));
      for (const text of state.legacy_warnings) warning.append(el("p",text));
      container.append(warning);
    }
    if (tab==="groups") showGroups(container,signal,focus);
    if (tab==="forwards") showForwards(container,signal,focus);
    if(focus?.diagnosis){
      const f=focus.diagnosis;
      let idx;
      if(f.suffix){
        const matches=(state.forwards||[]).filter(v=>v.suffix===f.suffix&&(v.view||"")===(f.view||"")&&v.group===f.group);
        if(matches.length>1)return notice("同一后缀、视图和上游组有多条规则，请核对后选择");
        if(matches.length)idx=state.forwards.indexOf(matches[0]);
      }else if(f.id)idx=state.forwards?.findIndex(v=>v.id===f.id);
      else idx=state.groups?.findIndex(v=>f.groupID&&f.groupID!==f.label?v.id===f.groupID:v.name===f.label);
      if(!(idx>=0))notice("配置已变化，未找到关联项");
      else if(f.id||f.suffix)forwardDetails(state.forwards[idx],idx);
      else groupDetails(idx);
    }
    if (tab==="bootstrap") showBootstrap(container);
  };
})();
