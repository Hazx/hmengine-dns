// Copyright (c) 2026 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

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
        ? [button(key === "allowed_cidrs" ? "修改列表" : "添加", () => DNSForms.dialog(title, key), "primary")]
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
    } else {
      const schema = DNSFormSchemas[key];
      const columns = schema.map(([, label]) => label.split(" / ")[0]);
      const canEdit = businessEditable();
      if (canEdit) columns.push("操作");
      const grid = table(columns, (state[key] || []).map((row, index) => {
        const cells = schema.map(([name, , , fallback]) => {
          const value = row[name];
          if (Array.isArray(value)) return value.join("\n") || "—";
          return value || (name === "server_timeout" && !row.fallback_servers?.length ? "跟随总超时" : fallback) || "默认";
        });
        if (canEdit) {
          const actions = el("div", undefined, "record-row-actions");
          actions.append(
            button("编辑", () => DNSForms.dialog(title, key, index)),
            button("删除", async () => {
              if (!confirm("删除此配置项？")) return;
              const next = structuredClone(state);
              next[key].splice(index, 1);
              await save(next);
            }, "danger"),
          );
          cells.push(actions);
        }
        return cells;
      }));
      p.classList.add("settings-panel");
      for (const row of grid.querySelectorAll("tbody tr")) {
        [...row.cells].forEach((cell, i) => cell.dataset.label = columns[i]);
        if (canEdit) row.lastElementChild.classList.add("settings-actions");
      }
      if (canEdit) $("thead tr", grid).lastElementChild.classList.add("settings-actions");
      p.append(grid);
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
  download(name, data) {
    const a = el("a");
    a.href = URL.createObjectURL(
      new Blob([JSON.stringify(data, null, 2)], { type: "application/json" }),
    );
    a.download = name;
    a.click();
    setTimeout(() => URL.revokeObjectURL(a.href), 1000);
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
