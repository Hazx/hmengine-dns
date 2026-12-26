"use strict";

const DNSFormSchemas = {
  zones: [
    ["name", "区域名称"],
    ["view", "解析视图"],
  ],
  groups: [
    ["name", "上游组名称"],
    ["servers", "首选上游 / 每行一项", "lines"],
    ["fallback_servers", "备用上游 / 每行一项，可留空", "lines"],
    ["primary_timeout", "首选阶段超时", "duration", "2s"],
    ["server_timeout", "首选单次超时 / 单层留空跟随总超时", "duration", "1s"],
    ["fallback_server_timeout", "备用单次超时", "duration", "300ms"],
  ],
  forwards: [
    ["suffix", "匹配域名后缀"],
    ["group", "上游组名称"],
    ["view", "解析视图"],
  ],
  views: [
    ["name", "视图名称"],
    ["cidrs", "来源网段 / 每行一项", "lines"],
  ],
  policies: [
    ["suffix", "匹配域名后缀"],
    ["view", "解析视图"],
    ["action", "匹配动作", "action"],
    ["value", "返回地址 / address 动作使用"],
  ],
};

window.DNSForms = {
  section(title, key, help) {
    const p = panel(
      title,
      businessEditable()
        ? [button("添加", () => DNSForms.dialog(title, key), "primary")]
        : [],
    );
    p.append(el("p", help, "help"));
    if (key === "allowed_cidrs") {
      p.append(
        table(
          ["内容"],
          (state[key] || []).map((v) => [v]),
        ),
      );
      if (businessEditable())
        p.append(button("修改列表", () => DNSForms.dialog(title, key)));
    } else {
      const schema = DNSFormSchemas[key];
      p.append(
        table(
          [...schema.map((f) => f[1].split(" / ")[0]), "操作"],
          (state[key] || []).map((row, index) => {
            const actions = el("div");
            if (businessEditable())
              actions.append(
                button("编辑", () => DNSForms.dialog(title, key, index)),
                button(
                  "删除",
                  async () => {
                    if (!confirm("删除此配置项？")) return;
                    const next = structuredClone(state);
                    next[key].splice(index, 1);
                    await save(next);
                  },
                  "danger",
                ),
              );
            return [
              ...schema.map((f) =>
                Array.isArray(row[f[0]])
                  ? row[f[0]].join("；")
                  : row[f[0]] || (f[0] === "server_timeout" && !row.fallback_servers?.length ? "跟随总超时" : f[3]) || "默认",
              ),
              actions,
            ];
          }),
        ),
      );
    }
    $("#content").append(p);
  },
  dialog(title, key, index) {
    const strings = key === "allowed_cidrs" || key === "bootstrap_dns";
    const row = index === undefined ? {} : (state[key] || [])[index];
    const grid = el("div", undefined, "form-grid");
    if (strings)
      grid.append(
        field(
          key === "bootstrap_dns" ? "每行一个 UDP 或 TCP 地址，仅支持 IP，端口默认 53，IPv6 地址请加方括号" : "每行一项",
          "items",
          (state[key] || []).join("\n"),
          "textarea",
          true,
        ),
      );
    else
      for (const [name, label, kind, defaultValue] of DNSFormSchemas[key]) {
        if (kind === "action" || name === "view") {
          const l = el("label", label),
            select = el("select");
          select.name = name;
          const values =
            kind === "action"
              ? ["allow", "refuse", "nxdomain", "address"]
              : ["", ...(state.views || []).map((v) => v.name)];
          for (const value of values) {
            const option = el("option", value || "默认视图");
            option.value = value;
            select.append(option);
          }
          select.value = row[name] || values[0];
          l.append(select);
          grid.append(l);
        } else
          grid.append(
            field(
              label,
              name,
              kind === "lines" ? (row[name] || []).join("\n") : row[name] || (name === "server_timeout" && row.name && !row.fallback_servers?.length ? "" : defaultValue) || "",
              kind === "lines" ? "textarea" : "text",
              kind === "lines",
            ),
          );
      }
    $("#edit-title").textContent = title;
    $("#edit-fields").replaceChildren(grid);
    $("#edit-form").onsubmit = async (e) => {
      e.preventDefault();
      try {
        const data = Object.fromEntries(new FormData(e.target)),
          next = structuredClone(state);
        const lines = (value) =>
          value
            .split("\n")
            .map((v) => v.trim())
            .filter(Boolean);
        if (strings) {
          next[key] = [...new Set(lines(data.items))];
          if (key === "bootstrap_dns" && !next[key].length) throw Error("引导 DNS 不能为空");
        }
        else {
          const item = { ...row };
          for (const [name, , kind] of DNSFormSchemas[key])
            item[name] = kind === "lines" ? lines(data[name]) : data[name];
          next[key] = next[key] || [];
          if (index === undefined) next[key].push(item);
          else next[key][index] = item;
        }
        await save(next);
        $("#editor").close();
      } catch (err) {
        notice(err.message);
      }
    };
    openEditor();
  },
  recordsTools(actions, list) {
    const {key, selected} = list;
    const format = {blocks:"hmengine-dns-blocks/1", records:"hmengine-dns-records/2", common_records:"hmengine-dns-common-records/1"}[key];
    if (!editable()) return;
    const input = el("input");
    input.id = "record-import-file";
    input.type = "file";
    input.accept = ".json";
    input.hidden = true;
    input.onchange = async () => {
      const target = current;
      const file = input.files[0];
      input.value = "";
      if (!file) return;
      try {
        let data;
        try {
          data = JSON.parse(await file.text());
        } catch {
          throw Error("记录文件格式无效，请选择导出的 JSON 文件。");
        }
        const preview = await api("/api/" + key + "/import/preview", {
          method: "POST",
          body: JSON.stringify({ node: target, group: managementKey, data }),
        });
        if (current !== target || page !== key) return;
        if (!preview.changed) notice("导入文件与现有记录一致。", true);
        else if ($("dialog[open]")) notice("请关闭当前窗口后重新导入记录。");
        else DNSForms.showRecordImport(preview, target, key);
      } catch (err) {
        notice(err.message);
      }
    };
    const batch = button("批量操作", () => DNSForms.batchRecords(list));
    const importButton = button("导入记录", () => input.click());
    batch.disabled = importButton.disabled = !businessEditable();
    actions.append(
      batch,
      button("导出记录", () => {
        const records = state[key] || [];
        let rows = selected.size ? records.filter(record => selected.has(record.id)) : records;
        if (key === "records") rows = rows.map(({common_record_id, ...record}) => record);
        DNSForms.download("hmengine-dns-" + key + ".json", {
          format, [key]: rows,
        });
      }),
      importButton,
      input,
    );
  },
  showRecordImport(preview, target, key) {
    $("#record-import-title").textContent = {blocks:"导入屏蔽规则预览", common_records:"导入常用记录预览", records:"导入记录预览"}[key];
    const dialog = $("#record-import");
    const apply = $("#record-import-apply");
    const cancel = $("#record-import-cancel");
    const stats = el("dl", undefined, "backup-counts");
    for (const [label, count] of [
      ["新增", preview.added],
      ["覆盖", preview.overwritten],
      ...(key === "records" ? [["停用冲突记录", preview.disabled]] : []),
    ]) {
      const item = el("div");
      item.append(el("dt", label), el("dd", String(count)));
      stats.append(item);
    }
    const contents = $("#record-import-preview");
    const group = managementGroups.find(group => group.members.includes(target));
    contents.replaceChildren(el("p", `管理对象：${group?.label || target}`, "muted"), stats);
    if (key === "common_records") {
      const changes = commonImpacts(state, preview.state);
      if (changes.length) contents.append(el("h3", "将同步更新 " + changes.length + " 条关联域名记录"), commonTable(changes, null, true));
    }
    if (preview.ttl_changes.length > 0) {
      contents.append(
        el("h3", "记录集 TTL 调整"),
        table(
          ["域名", "视图", "类型", "原 TTL", "导入 TTL"],
          preview.ttl_changes.map((change) => [
            change.name, change.view || "默认", change.type, change.before, change.after,
          ]),
        ),
      );
    }
    cancel.onclick = () => dialog.close();
    dialog.oncancel = (event) => {
      if (apply.disabled) event.preventDefault();
    };
    dialog.onclose = () => {
      if (dialog.open) return;
      contents.replaceChildren();
      apply.onclick = null;
      cancel.onclick = null;
    };
    apply.onclick = async () => {
      apply.disabled = cancel.disabled = true;
      try {
        await writeState(preview.state, preview.state.revision, target);
        dialog.close();
        notice("记录已导入，后端会同步更新解析数据。", true);
        if (current === target) {
          await refresh().catch((err) => notice("记录已导入，页面刷新失败：" + err.message));
        }
      } catch (err) {
        notice("导入失败：" + err.message);
      } finally {
        apply.disabled = cancel.disabled = false;
      }
    };
    dialog.showModal();
    syncMessageSurface();
  },
  download(name, data) {
    const a = el("a");
    a.href = URL.createObjectURL(
      new Blob([JSON.stringify(data, null, 2)], { type: "application/json" }),
    );
    a.download = name;
    a.click();
    setTimeout(() => URL.revokeObjectURL(a.href), 1000);
  },
  batchRecords({key, selected}) {
    const baseline = state;
    const target = current;
    const ids = new Set((baseline[key] || [])
      .filter((record) => selected.has(record.id))
      .map((record) => record.id));
    if (!ids.size) {
      notice("请先勾选记录");
      return;
    }
    const dialog = $("#record-batch");
    const actions = $("#record-batch-actions");
    const events = new AbortController();
    this.batchEvents?.abort();
    this.batchEvents = events;
    let busy = false;
    const close = () => {
      events.abort();
      if (this.batchEvents === events) dialog.close();
    };
    const apply = async (action, label) => {
      if (busy || !dialog.open) return;
      busy = true;
      for (const button of controls) button.disabled = true;
      try {
        const next = structuredClone(baseline);
        if (key === "common_records" && action === "delete") {
          const used = (next.records || []).filter(r => ids.has(r.common_record_id)).length;
          if (used) throw Error(`选中项已关联 ${used} 条域名记录，请先解除关联。`);
        }
        if (action === "delete")
          next[key] = next[key].filter((r) => !ids.has(r.id));
        else
          for (const record of next[key])
            if (ids.has(record.id)) record.disabled = action === "disable";
        await writeState(next, baseline.revision, target);
        if (action === "delete") {
          for (const id of ids) selected.delete(id);
        }
        notice(`已${label} ${ids.size} 条记录。`, true);
        if (current === target) {
          await refresh().catch((err) => notice("批量操作已完成，页面刷新失败：" + err.message));
        }
        close();
      } catch (err) {
        notice(err.message);
      } finally {
        busy = false;
        for (const button of controls) button.disabled = false;
      }
    };
    $("#record-batch-title").textContent = `批量操作 ${ids.size} 条记录`;
    const controls = [
      recordHoldButton("启用", () => apply("enable", "启用"), events.signal),
      recordHoldButton("停用", () => apply("disable", "停用"), events.signal),
      recordHoldButton("删除", () => apply("delete", "删除"), events.signal),
      button("取消", close, "batch-cancel"),
    ];
    controls[2].classList.add("danger");
    actions.replaceChildren(...controls);
    dialog.oncancel = (event) => {
      event.preventDefault();
      if (!busy) close();
    };
    dialog.onclose = () => {
      if (dialog.open) return;
      events.abort();
      actions.replaceChildren();
    };
    dialog.showModal();
    syncMessageSurface();
  },
  async batchNodes(action) {
    if (!confirm("对全部后端执行此操作？")) return;
    const results = await Promise.all(
      nodes.backends.map(async (node) => {
        try {
          await nodeAPI(
            "/api/control",
            { method: "POST", body: JSON.stringify({ id: newID(), action }) },
            node.name,
          );
          return [node.name, "成功"];
        } catch (err) {
          return [node.name, err.message];
        }
      }),
    );
    const p = panel("批量操作结果");
    p.append(table(["节点", "结果"], results));
    $("#content").prepend(p);
  },
};

function recordHoldButton(label, execute, signal, hint = "需要长按3秒执行批量命令") {
  const control = el("button", label, "record-hold");
  control.type = "button";
  const ring = el("span", undefined, "record-hold-progress");
  ring.hidden = true;
  ring.setAttribute("aria-hidden", "true");
  control.append(ring);
  const duration = 3000;
  let hold = null;
  let completed = false;

  function stop() {
    if (!hold) return;
    cancelAnimationFrame(hold.frame);
    hold = null;
    ring.hidden = true;
  }
  function progress(now) {
    const elapsed = now - hold.started;
    if (elapsed < duration) {
      ring.style.setProperty("--hold-progress", `${Math.max(0, elapsed) / duration * 100}%`);
      hold.frame = requestAnimationFrame(progress);
      return;
    }
    stop();
    completed = true;
    execute();
  }
  function start(pointerID) {
    if (hold || control.disabled) return;
    completed = false;
    ring.style.setProperty("--hold-progress", "0%");
    ring.hidden = false;
    hold = { pointerID, started: performance.now(), frame: requestAnimationFrame(progress) };
  }

  control.onpointerdown = (event) => {
    if (!event.isPrimary || event.button !== 0) return;
    control.setPointerCapture(event.pointerId);
    start(event.pointerId);
  };
  control.onpointermove = (event) => {
    if (hold?.pointerID !== event.pointerId) return;
    const bounds = control.getBoundingClientRect();
    if (event.clientX < bounds.left || event.clientX > bounds.right ||
        event.clientY < bounds.top || event.clientY > bounds.bottom) {
      stop();
      control.releasePointerCapture(event.pointerId);
    }
  };
  control.onpointerup = control.onpointercancel = control.onlostpointercapture = (event) => {
    if (hold?.pointerID === event.pointerId) stop();
  };
  control.oncontextmenu = (event) => event.preventDefault();
  control.onclick = () => {
    if (!completed && !control.disabled) notice(hint);
  };
  function holdKey(event) {
    return event.key === " " || event.key === "Enter";
  }
  control.onkeydown = (event) => {
    if (!holdKey(event)) return;
    event.preventDefault();
    if (!event.repeat) start(null);
  };
  control.onkeyup = (event) => {
    if (!holdKey(event)) return;
    event.preventDefault();
    if (hold?.pointerID === null) {
      stop();
      notice(hint);
    }
  };
  control.onblur = stop;
  window.addEventListener("blur", stop, { signal });
  document.addEventListener("visibilitychange", stop, { signal });
  signal.addEventListener("abort", stop, { once: true });
  return control;
}
