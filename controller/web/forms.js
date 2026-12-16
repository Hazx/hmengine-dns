"use strict";

const DNSFormSchemas = {
  zones: [
    ["name", "区域名称"],
    ["view", "解析视图"],
  ],
  groups: [
    ["name", "上游组名称"],
    ["servers", "上游地址 / 每行一项", "lines"],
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
      editable()
        ? [button("添加", () => DNSForms.dialog(title, key), "primary")]
        : [],
    );
    p.append(el("p", help, "help"));
    if (key === "allowed_cidrs" || key === "tag_types") {
      p.append(
        table(
          ["内容"],
          (state[key] || []).map((v) => [v]),
        ),
      );
      if (editable())
        p.append(button("修改列表", () => DNSForms.dialog(title, key)));
    } else {
      const schema = DNSFormSchemas[key];
      p.append(
        table(
          [...schema.map((f) => f[1].split(" / ")[0]), "操作"],
          (state[key] || []).map((row, index) => {
            const actions = el("div");
            if (editable())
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
                  : row[f[0]] || "默认",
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
    const strings = key === "allowed_cidrs" || key === "tag_types";
    const row = index === undefined ? {} : (state[key] || [])[index];
    const grid = el("div", undefined, "form-grid");
    if (strings)
      grid.append(
        field(
          "每行一项",
          "items",
          (state[key] || []).join("\n"),
          "textarea",
          true,
        ),
      );
    else
      for (const [name, label, kind] of DNSFormSchemas[key]) {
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
              kind === "lines" ? (row[name] || []).join("\n") : row[name] || "",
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
        if (strings) next[key] = [...new Set(lines(data.items))];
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
        notice(err.message, true);
      }
    };
    $("#editor").showModal();
  },
  recordsTools(actions) {
    if (!editable()) return;
    actions.append(
      button("批量操作", () => DNSForms.batchRecords()),
      button("导出记录", () => {
        DNSForms.download("hmengine-dns-records.json", {
          format: "hmengine-dns-records/1",
          records: state.records || [],
          domains: state.domains || [],
          tag_types: state.tag_types || [],
        });
      }),
      button("导入记录", () => {
        const input = el("input");
        input.type = "file";
        input.accept = ".json";
        input.onchange = async () => {
          try {
            const data = JSON.parse(await input.files[0].text());
            if (
              data.format !== "hmengine-dns-records/1" ||
              !Array.isArray(data.records)
            )
              throw Error("记录文件格式无效");
            const next = structuredClone(state),
              map = new Map((next.records || []).map((r) => [r.id, r]));
            for (const record of data.records) {
              record.id = record.id || newID();
              map.set(record.id, record);
            }
            next.records = [...map.values()];
            const domains = new Map(
              (next.domains || []).map((d) => [d.name, d]),
            );
            for (const domain of data.domains || [])
              domains.set(domain.name, domain);
            next.domains = [...domains.values()];
            next.tag_types = [
              ...new Set([
                ...(next.tag_types || []),
                ...(data.tag_types || []),
              ]),
            ];
            await save(next);
          } catch (err) {
            notice(err.message, true);
          }
        };
        input.click();
      }),
    );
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
  batchRecords() {
    const grid = el("div", undefined, "form-grid"),
      label = el("label", "操作"),
      select = el("select");
    select.name = "action";
    for (const [value, text] of [
      ["enable", "启用"],
      ["disable", "停用"],
      ["delete", "删除"],
    ]) {
      const option = el("option", text);
      option.value = value;
      select.append(option);
    }
    label.append(select);
    grid.append(label);
    const list = el("div", undefined, "full");
    for (const record of state.records || []) {
      const l = el("label"),
        input = el("input");
      input.type = "checkbox";
      input.name = "record";
      input.value = record.id;
      l.className = "status-line";
      l.append(
        input,
        el("span", record.name + " · " + record.type + " · " + record.value),
      );
      list.append(l);
    }
    grid.append(list);
    $("#edit-title").textContent = "批量操作域名记录";
    $("#edit-fields").replaceChildren(grid);
    $("#edit-form").onsubmit = async (e) => {
      e.preventDefault();
      try {
        const data = new FormData(e.target),
          ids = new Set(data.getAll("record"));
        if (!ids.size) throw Error("请至少选择一条记录");
        const next = structuredClone(state),
          action = data.get("action");
        if (action === "delete")
          next.records = next.records.filter((r) => !ids.has(r.id));
        else
          for (const record of next.records)
            if (ids.has(record.id)) record.disabled = action === "disable";
        await save(next);
        $("#editor").close();
      } catch (err) {
        notice(err.message, true);
      }
    };
    $("#editor").showModal();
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
