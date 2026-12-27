"use strict";

function commonIndex(snapshot) {
  const links = new Map((snapshot.common_records || []).map(item => [item.id, {item, records: []}]));
  for (const r of snapshot.records || []) {
    if (r.common_record_id) links.get(r.common_record_id)?.records.push(r);
  }
  return links;
}

function commonWindow(title, kind) {
  const dialog = $("#common-window");
  dialog.className = "common-" + kind;
  dialog.style.removeProperty("width");
  dialog.style.removeProperty("height");
  const heading = el("div", undefined, "dialog-heading");
  const label = el("h2", title);
  label.id = "common-title";
  heading.append(label, button("关闭", () => dialog.close(), "plain"));
  dialog.replaceChildren(heading);
  dialog.onclick = event => {
    if (event.target !== dialog) return;
    const rect = dialog.getBoundingClientRect();
    if (event.clientX < rect.left || event.clientX > rect.right ||
        event.clientY < rect.top || event.clientY > rect.bottom) dialog.close();
  };
  dialog.onclose = () => {
    if (!dialog.open) {
      syncMessageSurface();
      dialog.replaceChildren();
    }
  };
  return dialog;
}

function showCommon(dialog) {
  dialog.showModal();
  syncMessageSurface();
  dialog.scrollTop = 0;
}

function linkedRecordValue(record, links) {
  const entry = links?.get(record.common_record_id);
  if (!entry) return record.value;
  const wrap = el("div", undefined, "common-value");
  const value = el("span", record.value);
  value.title = record.value;
  const tag = button("常用", () => {
    const {item, records} = entry;
    const dialog = commonWindow("常用记录详情", "details");
    const fields = el("dl", undefined, "common-facts");
    for (const [label, text] of [
      ["记录", item.value], ["类型", item.type], ["负责人", item.owner],
      ["项目", item.project], ["备注", item.remark], ["操作员", item.created_by],
      ["状态", item.disabled ? "停用" : "启用"], ["关联数量", String(entry.references ?? records.length)],
      ["创建时间", recordTime(item.created_at)], ["修改时间", recordTime(item.updated_at)],
    ]) fields.append(el("dt", label), el("dd", text || "—"));
    dialog.append(fields);
    showCommon(dialog);
  }, "badge common-tag");
  tag.setAttribute("aria-label", "查看常用记录详情");
  wrap.append(value, tag);
  return wrap;
}

function commonCountButton(item, links) {
  if (!item.references) return "0";
  return button(String(item.references), () => {
    const dialog = commonWindow("关联域名记录", "references");
    dialog.append(el("p", item.type + " · " + item.value, "common-description"));
    dialog.append(commonTable(links.get(item.id).records));
    showCommon(dialog);
  }, "common-count");
}

// 关联清单、影响预览和选择窗口只创建当前页的行。
function commonTable(records, use, impact = false) {
  const container = el("div", undefined, "common-table");
  const prefix = use ? "hmengine-dns.common-picker." : "hmengine-dns.references.";
  const list = {key: use ? "picker" : "references", page: 1, size: readRecordPageSize(prefix), prefix};
  const pager = recordPager(draw, list);
  const rows = el("div", undefined, "common-rows");
  let matches = records;
  if (use) {
    const search = searchBox("搜索记录、项目或备注", "", value => {
      const query = value.trim().toLowerCase();
      matches = records.filter(r => [r.value,r.project,r.remark].some(v => v?.toLowerCase().includes(query)));
      list.page = 1;
      draw();
    });
    $("input", search).autofocus = true;
    container.append(search);
  }
  container.append(rows, pager.element);
  function draw() {
    const count = Math.max(1, Math.ceil(matches.length / list.size));
    list.page = Math.min(list.page, count);
    const start = (list.page - 1) * list.size;
    const data = matches.slice(start, start + list.size).map(r => {
      if (use) return [r.value, r.project || "—", r.remark || "—", button("使用", () => use(r), "common-use")];
      const cells = [r.name, r.view || "默认", badge(r.type)];
      return impact ? [...cells, r.value, r.nextValue] : [...cells, recordStatusCell(r)];
    });
    const headings = use ? ["记录", "项目", "备注", "操作"] :
      ["域名", "视图", "类型", ...(impact ? ["原记录值", "新记录值"] : ["状态"])];
    const grid = table(headings, data);
    if (!matches.length) $(".empty", grid).textContent = use && !records.length ? "当前类型没有已启用的常用记录" : "没有匹配的记录";
    rows.replaceChildren(grid);
    pager.update(count);
  }
  draw();
  return container;
}

function commonBinding(label, type, record, choicesSource) {
  const binding = {id: record.common_record_id || ""};
  const input = $("input", label);
  const wrap = el("div", undefined, "common-input");
  const actions = el("div", undefined, "common-input-actions");
  const unlink = button("解除关联", () => {
    binding.id = "";
    update();
    input.focus();
  });
  const pick = button("常用", () => {
    const choices = choicesSource.filter(r => !r.disabled && r.type === type.value);
    const dialog = commonWindow("选择常用记录", "picker");
    const rect = $("#edit-form").getBoundingClientRect();
    dialog.style.width = rect.width + "px";
    dialog.style.height = rect.height + "px";
    $(".dialog-heading h2", dialog).append(badge(type.value + " 记录"));
    dialog.append(commonTable(sortRecords(choices, {key: "created_at", direction: "desc"}), item => {
      if (!input.isConnected || !businessEditable() || item.type !== type.value) return;
      input.value = item.value;
      binding.id = item.id;
      update();
      dialog.close();
    }));
    showCommon(dialog);
  }, "common-pick");
  function update() {
    input.readOnly = !!binding.id;
    unlink.hidden = !binding.id;
    type.disabled = !!binding.id;
    type.title = binding.id ? "请先解除常用记录关联，再修改记录类型" : "";
    type.parentElement.title = type.title;
    wrap.classList.toggle("linked", !!binding.id);
  }
  input.id = "record-value";
  label.htmlFor = input.id;
  label.classList.remove("full");
  const field = el("div", undefined, "full common-value-field");
  actions.append(unlink, pick);
  wrap.append(input, actions);
  field.append(label, wrap);
  update();
  return {field, get id() {return binding.id;}};
}

function commonImpacts(before, after) {
  const values = new Map((after.common_records || []).map(c => [c.id, c.value]));
  return (before.records || []).filter(r => r.common_record_id && values.has(r.common_record_id) &&
    r.value !== values.get(r.common_record_id)).map(r => ({...r, nextValue: values.get(r.common_record_id)}));
}

function confirmCommonChanges(changes) {
  const dialog = commonWindow("确认修改常用记录", "impact");
  dialog.append(el("p", "本次修改将同步更新 " + changes.length + " 条关联域名记录。", "common-description"),
    commonTable(changes, null, true));
  const buttons = el("div", undefined, "dialog-actions");
  let confirmed = false;
  buttons.append(button("取消", () => dialog.close()), button("确认修改", () => {
    confirmed = true;
    dialog.close();
  }, "primary"));
  dialog.append(buttons);
  return new Promise(resolve => {
    dialog.addEventListener("close", () => resolve(confirmed), {once: true});
    showCommon(dialog);
  });
}

function commonEditor(record) {
  const baseline = state, target = current, group = managementKey;
  const grid = el("div", undefined, "form-grid");
  const kind = el("label", "记录类型", "full");
  const type = el("select");
  type.name = "type";
  for (const t of recordTypes) type.add(new Option(t + "记录", t));
  type.value = record?.type || "A";
  kind.append(type);
  if (record?.references) {
    type.disabled = true;
    kind.append(el("small", "已关联 " + record.references + " 条域名记录，解除全部关联后可修改类型。"));
  }
  const value = field("记录", "value", record?.value || "", "text", true);
  $("input", value).required = true;
  grid.append(kind, value);
  appendRecordMetadata(grid, record || {});
  $("#edit-title").textContent = record ? "编辑常用记录" : "添加常用记录";
  $("#edit-fields").replaceChildren(grid);
  let saving = false;
  const valid = () => grid.isConnected && $("#editor").open && group === managementKey && target === current;
  $("#edit-form").onsubmit = async event => {
    event.preventDefault();
    if (saving || !valid()) return;
    saving = true;
    try {
      requireBusinessWrite();
      const data = Object.fromEntries(new FormData(event.target));
      const next = structuredClone(baseline);
      next.common_records ||= [];
      const item = {id: record?.id || newID(), type: type.value, value: data.value, owner: data.owner, project: data.project, remark: data.remark};
      if (record) {
        const original = next.common_records.find(c => c.id === record.id);
        Object.assign(original, item);
      } else next.common_records.push(item);
      const impacts = commonImpacts(baseline, next);
      if (impacts.length) {
        const preview = await nodeAPI("/api/preview", {method:"POST", body:JSON.stringify(next)}, target);
        if (!valid()) return;
        if (preview.affected_records !== impacts.length) throw Error("关联记录已变化，请刷新后重试。");
        if (!await confirmCommonChanges(impacts) || !valid()) return;
      }
      await writeState(next, baseline.revision, target);
      if (valid()) $("#editor").close();
      notice("常用记录已保存。", true);
      if (group === managementKey && page === "common_records") await refresh();
    } catch (err) {
      notice(err.message);
    } finally {
      saving = false;
    }
  };
  openEditor(true);
}
