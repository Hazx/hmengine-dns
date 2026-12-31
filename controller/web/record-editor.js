// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

"use strict";

const recordEditor = (() => {
  const hints = {
    A: "IPv4 地址，例如 192.0.2.10",
    AAAA: "IPv6 地址，例如 2001:db8::10",
    CNAME: "目标域名，例如 service.example.com.",
    PTR: "目标域名，例如 host.example.com.",
    NS: "名称服务器域名，例如 ns1.example.com.",
    MX: "10 mail.example.com.",
    SRV: "10 100 443 service.example.com.",
    SOA: "ns1.example.com. hostmaster.example.com. 2026010101 3600 600 86400 300",
    TXT: '"example text"',
  };
  const short = 65535, long = 4294967295;
  const parts = {
    MX: [["优先级", short], ["邮件服务器"]],
    SRV: [["优先级", short], ["权重", short], ["端口", short], ["目标服务器"]],
    SOA: [["主服务器"], ["管理员邮箱"], ["序列号", long], ["刷新 / 秒", long],
      ["重试 / 秒", long], ["过期 / 秒", long], ["最小 TTL / 秒", long]],
  };

  // 负责人、项目和备注不改变解析。输入这些字段也不能打断正在等待的预检。
  const metadata = new Set(["owner", "project", "remark"]);
  const expiredCopy = "新记录的到期时间已过，请续期或选择永久。";

  // 单项编辑直接说明当前字段的格式，批量导入仍保留后端的行号。
  function valueHint(type, message) {
    const mismatch = message.trim().match(/^第\s*\d+\s*条常用记录的值不符合\s*([A-Z]+)\s*类型[。.]?$/);
    if (!mismatch || mismatch[1] !== type) return "";
    if (["A","AAAA","CNAME","PTR","NS"].includes(type)) return "请输入有效的 " + hints[type] + "。";
    return "请检查 " + type + " 记录值的格式，例如 " + hints[type] + "。";
  }

  // 属性提示和预检结果独立更新，收起时连同下方间距一起过渡。
  function editorFeedback(grid, draft) {
    let invalidField;
    // 新结果替换旧结果；同一字段的连续错误交给 ui.invalid 原位更新。
    function fieldError(input,message,focus=false) {
      if (invalidField?.hasAttribute("data-keep-error") && invalidField !== input) ui.valid(invalidField);
      invalidField = input;
      if (!input) return;
      ui.invalid(input,message,false,true);
      // 保存锁解除后再聚焦，避免 inert 吞掉焦点。
      if (focus) requestAnimationFrame(()=>{
        if (input.isConnected && grid.closest("dialog[open]") && !grid.inert && input.hasAttribute("aria-invalid")) {
          input.focus({preventScroll:true});
          input.scrollIntoView({block:"nearest"});
        }
      });
    }
    const area = el("div", undefined, "record-notices full");
    grid.append(area);
    function panel() {
      const box = el("div", undefined, "record-feedback");
      box.setAttribute("role", "status");
      box.hidden = true;
      area.append(box);
      return (kind, ...items) => {
        if (!items.length) return interactions.show(box, false, true);
        const same = (item, i) => {
          const old = box.children[i];
          return typeof item === "string" ? old?.tagName === "P" && old.textContent === item : old === item;
        };
        if (!box.classList.contains(kind) || box.children.length !== items.length || !items.every(same)) {
          interactions.resize(box, () => {
            box.className = "record-feedback " + kind;
            items.forEach((item, i) => {
              if (same(item, i)) return;
              const old = box.children[i];
              if (typeof item === "string") {
                if (old?.tagName === "P") { old.textContent = item; return; }
                item = el("p", item);
              }
              if (old) old.replaceWith(item);
              else box.append(item);
            });
            while (box.children.length > items.length) box.lastElementChild.remove();
          });
        }
        interactions.show(box, true);
      };
    }
    const properties = panel(), preview = panel();
    ui.group(area,"归属与备注");
    appendRecordMetadata(grid,draft);
    // 这类错误可通过修改管理信息解决，不能锁住保存并等待下一次解析预检。
    function managementError(err) {
      if (err.status !== 400 || !/没有需要变更的|负责人、项目或备注过长|名称或管理信息无效/.test(err.message)) return false;
      notice(err.message);
      return true;
    }
    return {properties, preview, managementError, fieldError};
  }

  // 单个 TXT 字符串最多 255 字节，按 Unicode 码点切分，换行和控制字符按 DNS 十进制转义。
  function txtValue(text) {
    if (!text) return "";
    const bytes = new TextEncoder();
    let result = '"', size = 0;
    for (const char of text) {
      const length = bytes.encode(char).length;
      if (size + length > 255) { result += '" "'; size = 0; }
      const n = char.codePointAt(0);
      if (n < 32 || n === 127) result += "\\" + String(n).padStart(3, "0");
      else result += (char === '"' || char === "\\" ? "\\" : "") + char;
      size += length;
    }
    return result + '"';
  }

  // 无法无损转换的已有值停留在原始值模式，避免重写第三方生成的分段或转义。
  function txtText(value) {
    if (!value) return "";
    if (/^[^\s"\\;()]+$/.test(value)) return value;
    const chunks = value.match(/"(?:\\.|[^"\\])*"/g);
    if (!chunks || chunks.join(" ") !== value) return null;
    const text = chunks.map(s => s.slice(1, -1).replace(/\\(\d{3}|.)/g, (_, code) =>
      code.length === 3 ? String.fromCharCode(Number(code)) : code)).join("");
    return txtValue(text) === value ? text : null;
  }

  function soaMailbox(value) {
    const at = value.lastIndexOf("@");
    if (at < 0) return value;
    return value.slice(0, at).replaceAll(".", "\\.") + "." + value.slice(at + 1).replace(/\.$/, "") + ".";
  }

  function valueControl(type, record, options) {
    const box = el("div", undefined, "record-input full");
    const raw = field("记录值", "value", record.value);
    const input = $("input", raw);
    input.required = true;
    const binding = options.has_common || record.common_record_id
      ? commonBinding(raw, type, record, options) : null;
    const columns = el("div", undefined, "record-value-parts");
    const heading = el("div", undefined, "record-value-heading");
    const switcher = button("", () => {
      if (guided && !input.value && [...columns.querySelectorAll("input")].some(f=>f.value)) {
        notice("请先补全或清空分栏内容，再切换到原始值模式。");
        return;
      }
      if (!guided && !canSplit()) {
        notice("当前内容无法无损拆分，请按示例检查原始值。");
        return;
      }
      configure(!guided);
      input.dispatchEvent(new Event("input", {bubbles:true}));
    }, "plain");
    let guided = false;
    function canSplit() {
      if (type.value === "TXT") return txtText(input.value) !== null;
      if (!parts[type.value]) return false;
      if (!input.value) return true;
      const tokens = input.value.trim().split(/\s+/);
      return tokens.length === parts[type.value].length &&
        parts[type.value].every(([, max], i) => !max || /^\d+$/.test(tokens[i]));
    }
    function configure(preferGuided = true, savedFields) {
      const kind = type.value;
      const format = parts[kind];
      const linked = !!binding?.id;
      input.placeholder = hints[kind] || "";
      switcher.hidden = linked || (!format && kind !== "TXT");
      guided = !switcher.hidden && preferGuided && (!!savedFields || canSplit());
      switcher.textContent = guided ? "原始值模式" : (kind === "TXT" ? "文本模式" : "分栏输入");
      raw.firstChild.textContent = guided ? "生成的记录值" : "记录值";
      input.readOnly = linked || guided;
      columns.replaceChildren();
      columns.hidden = !guided;
      heading.hidden = switcher.hidden;
      heading.firstChild.textContent = linked ? "" : kind + " 记录值";
      if (!guided) return;
      columns.dataset.type = kind;
      if (savedFields) {
        columns.append(...savedFields);
        return;
      }
      if (kind === "TXT") {
        const label = field("文本内容 / 支持换行", "recordText", txtText(input.value), "textarea");
        const text = $("textarea", label);
        text.required = true;
        text.rows = 3;
        text.oninput = () => { input.value = txtValue(text.value); };
        columns.append(label);
        return;
      }
      const values = input.value.trim().split(/\s+/);
      const fields = format.map(([label, limit], index) => {
        const holder = field(label, "recordPart" + index, values[index], limit ? "number" : "text");
        const item = $("input", holder);
        item.placeholder = kind === "SOA" && index === 1 ? "hostmaster@example.com" : hints[kind].split(" ")[index];
        item.required = true;
        if (limit) { item.min = "0"; item.max = limit; item.step = "1"; }
        item.oninput = () => {
          const tokens = fields.map(f => f.value.trim());
          if (kind === "SOA" && tokens[1]) tokens[1] = soaMailbox(tokens[1]);
          input.value = tokens.every(Boolean) ? tokens.join(" ") : "";
          item.setCustomValidity("");
          if (limit && item.value && !/^\d+$/.test(item.value)) item.setCustomValidity("请输入非负整数");
          if (!limit && /\s/.test(item.value.trim())) item.setCustomValidity("域名或邮箱中不能含有空格");
          if (kind === "SOA" && index === 1 && item.value.includes("@") && !/^[^@\s]+@[^@\s]+$/.test(item.value.trim())) {
            item.setCustomValidity("请填写有效邮箱或 DNS 格式的邮箱域名");
          }
        };
        columns.append(holder);
        return item;
      });
    }
    heading.append(el("span"), switcher);
    box.append(heading, columns, binding?.field || raw);
    if(binding)box.addEventListener("input",binding.showBinding);
    let previousType = type.value;
    const drafts = new Map();
    function changeType() {
      if (previousType === type.value) return;
      // 分栏未填全时最终记录值为空。保留实际输入控件及其校验状态，
      // 离开当前类型时从表单移除，避免未选类型参与校验或提交。
      drafts.set(previousType, {
        value: input.value, guided, fields: guided ? [...columns.children] : undefined,
      });
      previousType = type.value;
      const saved = drafts.get(previousType);
      drafts.delete(previousType);
      input.value = saved?.value ?? "";
      configure(saved?.guided, saved?.fields);
      binding?.showBinding();
    }
    // 在冒泡的 input 被预检读取前先切换各类型草稿。
    type.addEventListener("input", changeType);
    type.addEventListener("change", changeType);
    input.addEventListener("bindingchange", () => configure());
    configure();
    return {box, input, id: () => binding?.id || ""};
  }

  // 原始值和分栏共用同一记录值。只有未填全的分栏还没有写入记录值。
  function drawerValues(editor) {
    const values = ui.drawerValues(editor, ".record-value-parts");
    if (!$('[name="value"]',editor).value) {
      const partial = [...editor.querySelectorAll(".record-value-parts input")].map(input=>input.validity.badInput ? null : input.value);
      if (partial.some(part=>part!=="")) values.push(partial);
    }
    return values;
  }

  function expiryControls(grid, original, start) {
    const input = $('input[name="expires"]',grid);
    let exact = start;
    const wrap = el("div", undefined, "record-period full");
    const tools = el("div", undefined, "expiry-presets");
    const comparison = el("small");
    function read() { return expirySeconds(input.value, exact); }
    function show() {
      const next = read();
      const shortens = original && next && next < original;
      const fmt = value => value ? recordTime(value) : "永久";
      ui.hint(comparison,"原到期时间 " + fmt(original) + "　→　新到期时间 " + fmt(next) +
        (shortens ? "（将缩短有效期）" : ""));
      interactions.show(comparison,next !== original);
      comparison.classList.toggle("shortens", !!shortens);
    }
    function apply(days) {
      exact = days ? Math.max(original, recordServerNow()) + days * 86400 : 0;
      input.value = expiryInput(exact);
      input.dispatchEvent(new Event("input", {bubbles:true}));
    }
    const extending = original > recordServerNow();
    for (const days of [1,7,30,90,180,365]) {
      const caption = days === 365 ? "1 年" : days + " 天";
      const pick = button((extending ? "延长 " : "") + caption, () => apply(days));
      pick.title = (extending ? "从原到期时间延长 " : "从当前时间起算 ") + caption;
      tools.append(pick);
    }
    const custom = button("指定时间", () => {input.focus();try {input.showPicker?.();} catch {}});
    tools.append(custom,button("永久", () => apply(0)));
    wrap.append(tools,comparison);
    input.addEventListener("input",show);
    grid.append(wrap);
    show();
    return read;
  }

  // 类型、解析值与常用记录引用必须共同选择，防止合并出类型错误或隐式改绑的记录。
  function mergePlan(before, latest, draft, fields = domainFields, values = ["type","value","common_record_id"]) {
    const groups = fields.filter(([k]) => !values.includes(k)).map(([key,label]) => ({label, keys:[key]}));
    groups.splice(1,0,{label:values.includes("common_record_id") ? "类型、记录值及关联" : "类型及记录值", keys:values});
    const original = {disabled:false, force_resolve:false, expires_at:0};
    const get = (record,key) => record[key] ?? original[key] ?? "";
    const rows = [];
    for (const group of groups) {
      const changed = (a,b) => group.keys.some(k => get(a,k) !== get(b,k));
      const fromServer = changed(before,latest), fromEditor = changed(before,draft);
      if (!fromServer && !fromEditor) continue;
      const conflict = fromServer && fromEditor && changed(latest,draft);
      const use = conflict ? "" : fromEditor ? "draft" : "server";
      rows.push({...group, fromServer, conflict, use});
    }
    return rows;
  }

  function mergeDialog(plan, original, latest, draft, apply, describeField = domainText) {
    const dialog = recordModal("记录已被其他管理员修改", true, "wide");
    dialog.append(el("p","请核对发生变化的字段。双方修改了同一项时，请明确选择保留的内容。应用后仍需检查并保存。","help"));
    const merged = {...latest};
    const rows = plan.map(row => {
      const describe = record => row.keys.map(k => describeField(record,k)).join(" · ");
      const select = el("select");
      select.setAttribute("aria-label",row.label+"采用");
      if (row.conflict) select.add(new Option("请选择",""));
      select.add(new Option("服务器最新","server"));
      select.add(new Option("本次填写","draft"));
      select.value = row.use;
      select.onchange = () => {row.use = select.value;};
      return [row.label,describe(original),describe(latest),describe(draft),select];
    });
    const content = table(["字段","编辑前","服务器最新","本次填写","采用"],rows);
    content.classList.add("record-merge-table");
    const buttons = el("div",undefined,"dialog-actions");
    buttons.append(button("返回编辑",()=>dialog.close()), button("应用选择并重新校验",()=>{
      for (const row of plan) {
        if (!row.use) return notice("请选择「"+row.label+"」要保留的内容。");
        for (const key of row.keys) merged[key] = (row.use === "draft" ? draft : latest)[key];
      }
      dialog.close();
      apply(merged);
    },"primary"));
    dialog.append(content,buttons);
    ui.drawerDraft(dialog);
  }

  function forceControl(grid, r) {
    const input = el("input", undefined, "record-force-switch");
    input.type = "checkbox";
    input.id = "record-force-resolve";
    input.name = "force_resolve";
    input.checked = !!r.force_resolve;
    input.setAttribute("role", "switch");
    const label = el("label", "强制解析", "record-force-label");
    label.htmlFor = input.id;
    const help = fieldHelp(grid, input, "record-force-hint", "强制解析说明", "忽略当前域名在上游的其他类型解析");
    const row = el("div", undefined, "record-force-row");
    row.append(label, help, input);
    return row;
  }

  function copySettings(options, draft) {
    const source = options.record;
    const box = el("div", undefined, "record-copy full");
    const summary = el("div");
    const enabled = el("input");
    enabled.type = "checkbox";
    enabled.name = "copy_enabled";
    enabled.checked = !draft.disabled;
    const label = el("label");
    label.append(enabled,"启用新记录");
    summary.append(el("strong","复制自 "+source.name),label);
    box.append(summary);
    const notes = [];
    if (source.common_record_id) {
      if (options.common?.disabled) notes.push("原常用记录已停用，仅复制记录值，不建立关联。");
      else notes.push("默认保留常用记录关联。如需独立维护，请解除关联。");
    }
    if (source.force_resolve) notes.push("原记录开启了强制解析。");
    if (notes.length) box.append(el("p",notes.join(" ")));
    return box;
  }

  function initialRecord(options, copy) {
    if (!copy) return options.record || options.seed || {name:"",type:"A",value:"",ttl:300,view:""};
    const {id,created_at,updated_at,created_by,reverse_of,...draft} = options.record;
    if (options.common?.disabled) delete draft.common_record_id;
    return draft;
  }

  function openDomainEditor(initial,copy = false,detail) {
    const editor = $("#editor"), form = $("#edit-form");
    const submit = $('button[type="submit"]',form);
    const target = managementKey;
    const create = copy || !initial.record;
    const id = create ? newID() : initial.record.id;
    const associations = new Map();
    const scope = new AbortController();
    const {signal} = scope;
    let stop = () => {};
    editor.addEventListener("close", () => {
      scope.abort();
      stop();
    },{once:true});

    function render(options, draft) {
      stop();
      const grid = el("div", undefined, "form-grid record-edit-grid");
      const active = () => grid.isConnected && editor.open && !signal.aborted &&
        page === "records" && managementKey === target;
      const original = options.record;
      const typeBox = recordSelect("记录类型","type",recordTypes.map(type=>[type,type+"记录"]),draft.type);
      const type = $("select",typeBox);
      if(options.common)associations.set(options.common.id,options.common);
      const value = valueControl(type,draft,{...options,associations,original:create?null:original});
      const ttl = field("TTL / 秒","ttl",draft.ttl,"number");
      Object.assign($("input",ttl), {required:true, min:"0", max:String(long), step:"1"});
      const view = recordViewField(options.views,draft.view);
      const viewField = $("select",view);
      if (draft.view && viewField.selectedIndex < 0) {
        viewField.add(new Option(draft.view+"（已移除，请重新选择）",draft.view,true,true));
        viewField.setCustomValidity("请选择有效的解析视图");
        viewField.addEventListener("change", () => viewField.setCustomValidity(
          viewField.value === draft.view ? "请选择有效的解析视图" : ""));
      }
      const name = field("域名","name",draft.name);
      const hostname = $("input",name);
      hostname.required = true;
      if (copy) grid.append(copySettings(options,draft));
      ui.group(grid,"解析内容");
      grid.append(name,typeBox,value.box);
      ui.group(grid,"解析选项");
      grid.append(ttl,view,
        field("到期时间（北京时间） / 留空为永久","expires",expiryInput(draft.expires_at),"datetime-local"),
        forceControl(grid,draft));
      const expiry = expiryControls(grid,original?.expires_at || 0,draft.expires_at || 0);
      const ptr=recordPTRControl(grid,options,copy,type,value.input,viewField,hostname);
      const feedback = editorFeedback(grid,draft);

      let busy = false, blocked = false, expiredIDs = [], expiredAction, duplicateHint = "", conflictKey = "";
      const previewTask = ui.previewTask(grid,400);
      const stopPreview = () => previewTask.cancel();
      stop = stopPreview;
      function panel(kind,...items) {
        expiredAction = null;
        blocked = kind === "error";
        submit.disabled = blocked || busy || !businessEditable();
        feedback.preview(kind,...items);
      }
      function show(kind,...items) {
        duplicateHint = conflictKey = "";
        feedback.fieldError();
        panel(kind,...items);
      }
      function read() {
        const data = Object.fromEntries(new FormData(form));
        return {...draft,id,name:data.name.trim().toLowerCase(),type:type.value,value:value.input.value,
          common_record_id:value.id() || undefined,ttl:Number(data.ttl),view:data.view,
          owner:data.owner,project:data.project,remark:data.remark,force_resolve:!!data.force_resolve,
          expires_at:expiry(), disabled:copy ? !data.copy_enabled : !!draft.disabled};
      }
      function command(item) {
        return {action:create?"create":"edit",record:item,...(copy&&initial.record?.id&&synchronization.nodes?.find(n=>n.name===current)?.status?.audit_schema?{copy_from:initial.record.id}:{}),...ptr(),...(expiredIDs.length ? {disable_expired:expiredIDs} : {})};
      }
      function localError(item) {
        if (!item.name) return "请填写域名。";
        if (!item.value.trim()) return "请填写记录值。";
        if (copy && item.expires_at && item.expires_at <= recordServerNow()) return expiredCopy;
        return "";
      }
      function conflictIdentity(item) {
        return JSON.stringify([item.name,item.view,item.type,item.value,item.common_record_id,item.disabled,item.expires_at]);
      }
      function showFieldError(message,focus=false){
        const item=read();
        const duplicate=/重复 DNS|只能有一条 CNAME|CNAME.*共存/.test(message);
        const target=message.includes("重复 DNS")?value.input:/TTL/i.test(message)?$("input",ttl):/到期|永久/.test(message)&&!message.includes("域名")?$("input[name=expires]",grid):
          /域名|名称|CNAME/.test(message)?hostname:value.input;
        const addressError=!duplicate && target===value.input && ["A","AAAA"].includes(item.type) &&
          /bad A(?:AAA)?\b|IPv[46]|invalid|记录值无效|地址无效/.test(message);
        const hint=addressError ? "请输入有效的 " + hints[item.type] + "。" : message;
        feedback.fieldError(target,hint,focus);
        const actions=[];
        if(duplicate){
          const key = conflictIdentity(item);
          if (duplicateHint === hint && conflictKey === key) return;
          duplicateHint = hint;
          conflictKey = key;
          const existing=button("查看已有记录",async()=>{
            if(conflictKey!==key)return;
            existing.disabled=true;
            try{
              const data=await recordCall("query",{search:"domain:"+item.name,page:1,size:200},signal);
              if(!active()||!existing.isConnected||conflictKey!==key)return;
              const norm=x=>x.toLowerCase().replace(/\.$/,"");
              const similar=(data.records||[]).filter(x=>norm(x.name)===norm(item.name)&&(x.view||"")===(item.view||""));
              const box=el("div",undefined,"existing-records");
              for(const x of similar)box.append(el("p",[x.name,x.type,x.value,x.view||"默认视图",x.disabled?"停用":"启用"].join(" · ")));
              if(!similar.length)box.append(el("p","当前结果中未查到对应记录，请重新核对域名和视图。"));
              interactions.resize(existing.parentElement,()=>existing.replaceWith(box));
            }finally{existing.disabled=false}
          },"plain");
          actions.push(existing);
        } else duplicateHint = conflictKey = "";
        panel("error",...actions);
      }
      function reportError(err,focus=false) {
        if (!active() || err.name === "AbortError") return;
        if (feedback.managementError(err)) return show("");
        const message = err.message.replace(id,"当前记录");
        if(/域名|视图|重复 DNS|CNAME|TTL|IPv4|IPv6|bad A|记录值|到期时间|地址无效/.test(message))showFieldError(message,focus);
        else show("error",message);
      }

      async function reviewExpired(item) {
        const data = await recordQuery("editor",{id:item.id,latest:true},signal);
        if (!active()) return;
        const dialog = recordModal("已到期的冲突记录",true);
        dialog.append(domainFacts(data.record,data.common));
        const actions = el("div",undefined,"dialog-actions");
        actions.append(button("返回编辑",()=>dialog.close()),button("放弃当前草稿，编辑原记录",()=>{
          if (!active()) return;
          dialog.close();
          editor.close();
          // 等旧窗口的 close 清理完成，再打开续期表单。
          editor.addEventListener("close",()=>{
            if (page!=="records" || managementKey!==target || !businessEditable() || editor.open) return;
            openDomainEditor(data,false,detail);
            $('input[name="expires"]',editor).focus();
          },{once:true});
        },"primary"));
        dialog.append(actions);
      }
      function conflicts(expired) {
        if (!active()) return;
        const list = el("div",undefined,"record-expired-list");
        for (const r of expired) {
          const row = el("div");
          row.append(el("span",[r.name,r.view||"默认",r.type,r.value,recordTime(r.expires_at)].join(" · ")),
            button("查看 / 续期",()=>reviewExpired(r),"plain"));
          list.append(row);
        }
        const resolve = button("停用冲突记录并预览",()=>{
          if (!active() || busy || expiredAction !== resolve) return;
          expiredIDs = expired.map(r=>r.id);
          show("");
          form.requestSubmit();
        });
        show("error",el("strong","与 "+expired.length+" 条已到期记录冲突"),list,resolve,
          button("取消操作",()=>editor.close(),"plain"));
        expiredAction = resolve;
      }

      // 未改动的记录不会进入后端的变更预览，打开窗口和还原原值时也要显示自身属性。
      function properties(expired) {
        const raw = hostname.value.trim().toLowerCase();
        const fqdn = raw && !raw.endsWith(".") ? raw + "." : raw;
        const label = fqdn ? fqdn + "（" + (viewField.value || "默认") + "）" : "当前记录";
        const notes = [];
        if (raw.startsWith("*.") && raw.length > 2) {
          const disabled = copy ? !$("input[name=copy_enabled]",grid).checked : draft.disabled;
          notes.push(label + " 为通配记录，" + (disabled || expired ? "生效后" : "") + "已有精确名称优先匹配。");
        }
        if (associations.get(value.id())?.disabled)
          notes.push(label + " 引用的常用记录已停用，原关联仍然有效。");
        if (expired && !copy) notes.push(label + " 到期时间已过，记录不会生效。");
        feedback.properties("warning",...notes);
        return notes;
      }
      const recheck = button("核对最新数据",()=>lock(()=>rebase(read(),false)));
      function schedule(event) {
        if (metadata.has(event?.target.name)) return;
        if (busy || !active()) return;
        if (!event) stopPreview();
        const end = expiry();
        const expired = end > 0 && end <= recordServerNow();
        const notes = properties(expired);
        if (copy && expired) {
          expiredIDs = [];
          stopPreview();
          return show("error",expiredCopy);
        }
        const draftNow = read(), identity = conflictIdentity(draftNow);
        const key = [identity,draftNow.ttl,draftNow.force_resolve,ptr(),!!$(":invalid",grid)];
        const changed = previewTask.schedule(key, async (signal,current) => {
          if (!active() || busy) return;
          if ($(":invalid",grid)) return show("");
          const item = read();
          const error = localError(item);
          if (error) return error === expiredCopy ? show("error",error) : show("");
          if (!create && !ptr().ptr_mode && !mergePlan(original,original,item).some(row=>!metadata.has(row.keys[0])))
            return show("");
          try {
            const preview = await recordCall("preview",{
              ...command(item),id:newID(),expected:options.revision,
            }, signal);
            if (!active() || !current()) return;
            if (preview.expired_conflicts?.length) return conflicts(preview.expired_conflicts);
            show("warning",...(preview.warnings||[]).filter(text=>!notes.includes(text)));
          } catch (err) {
            if (!current() || !active()) return;
            if (err.status === 409) {
              show("warning","记录或配置已更新，草稿已保留。",recheck);
            } else if (err.status === 400) reportError(err);
            else show("warning","无法提前校验，保存时将再次检查。");
          }
        });
        // 不把旧的冲突处理授权带到新草稿。普通字段提示等下一次校验再原位更新。
        if (changed && (expiredAction || expiredIDs.length || (duplicateHint && conflictKey !== identity) ||
            event?.target === type || event?.type === "bindingchange")) {
          expiredIDs = [];
          show("");
        }
      }
      // 文本框失焦还会触发 change。此时若清空预检区，会吞掉用户对冲突处理按钮的点击。
      for (const event of ["input","bindingchange"]) grid.addEventListener(event,schedule);

      async function lock(task) {
        if (!active() || busy) return;
        stopPreview();
        grid.inert = busy = submit.disabled = true;
        try {
          requireBusinessWrite();
          await task();
        } catch(err) {
          if (!active() || err.name==="AbortError") return;
          if (err.status === 400) reportError(err,true);
          else notice(err.message);
        } finally {
          grid.inert = busy = false;
          if (active()) submit.disabled = blocked || !businessEditable();
        }
      }
      async function rebase(item, submitAgain) {
        const latest = await recordQuery("editor",{id:create ? "" : id,latest:true},signal);
        if (!active()) return;
        if (latest.revision === options.revision) {
          notice("校验结果已变化，请重新检查并保存。");
          setTimeout(() => { if (active()) schedule(); },0);
          return;
        }
        if (!create) {
          const plan = mergePlan(original,latest.record,item);
          if (plan.some(row=>row.fromServer)) {
            mergeDialog(plan,original,latest.record,item,merged=>{
              if (active()) render(latest,merged);
            });
            return;
          }
        } else if (copy) {
          // 复制品没有自己的旧版本，保留复制来源，仅用服务器最新版本重新校验。
          latest.record = original;
          latest.common = options.common;
        }
        const confirm = submitAgain && !expiredIDs.length;
        const next = render(latest,item);
        if (confirm) await next();
        else notice("已更新版本并保留草稿，请重新检查后保存。",true);
      }
      function save(direct) {
        if (blocked) return;
        return lock(async()=>{
          const item = read();
          const error = localError(item);
          if (error) {showFieldError(error,true);return}
          if (expiredIDs.length) {
            show("warning","已选择同时停用 "+expiredIDs.length+" 条冲突记录，确认预览后生效。",
              button("撤销",()=>schedule(),"plain"));
          }
          try {
            await planRecordChange(command(item),{
              revision:options.revision,parent:editor,detail,direct:direct && !expiredIDs.length,
              onExpired:conflicts,onConflict:()=>lock(()=>rebase(item,false)),
            });
          } catch (err) {
            if (err.status === 409 && direct && active()) return rebase(item,true);
            throw err;
          }
        });
      }

      $("#edit-title").textContent = copy ? "复制" : create ? "添加记录" : "编辑记录";
      // 首次排版前就填好提示，避免打开窗口后再推开下方表单。
      properties(draft.expires_at > 0 && draft.expires_at <= recordServerNow());
      $("#edit-fields").replaceChildren(grid);
      form.onsubmit = event => {
        event.preventDefault();
        void save(true);
      };
      submit.disabled = !businessEditable();
      if (!editor.open) {
        openEditor(true,create?"":id,"保存记录");
        ui.drawerDraft(editor,()=>drawerValues(editor));
        if (copy) hostname.select();
      }
      schedule();
      return () => form.reportValidity() && save(false);
    }
    render(initial,initialRecord(initial,copy));
  }
  return Object.assign(openDomainEditor,{valueControl,valueHint,drawerValues,mergePlan,mergeDialog,editorFeedback,metadata});
})();
