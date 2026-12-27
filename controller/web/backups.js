// Copyright (c) 2026 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

"use strict";

function saveBackupJSON(blob, name) {
  const link = el("a");
  link.href = URL.createObjectURL(blob);
  link.download = name;
  link.click();
  setTimeout(() => URL.revokeObjectURL(link.href), 1000);
}

function scheduledBackups(node, group, run) {
  const signal = pageController.signal;
  const root = el("div", undefined, "backup-manager");
  const schedule = el("section", undefined, "panel backup-schedule");
  const files = panel("备份文件", [button("刷新", () => load())]);
  files.classList.add("backup-files");
  root.append(schedule, files);
  $("#content").append(root);
  const active = () => root.isConnected && !signal.aborted && group === managementKey && page === "backup";
  const endpoint = (path = "", name = "") => "/api/backups" + path + "?" + new URLSearchParams({node, group, name});
  let pending = false, dirty = false, revision, items = [], hold, timer, readSerial = 0;
  const prefix = "hmengine-dns.backups.";
  const list = {key: "backups", prefix, page: 1, size: readRecordPageSize(prefix)};
  const pages = recordPager(draw, list);
  const rows = el("div");
  files.append(rows, pages.element);
  schedule.innerHTML = `
    <div class="toolbar">
      <h2>定时备份</h2>
      <label class="backup-switch">启用定时备份<input type="checkbox" name="enabled" role="switch" form="backup-settings" class="record-force-switch"></label>
    </div>
    <form id="backup-settings">
      <fieldset disabled>
        <div class="schedule-fields">
          <div class="schedule-period">
            <label for="backup-every">备份周期</label>
            <div><input id="backup-every" name="every" type="number" required min="1" max="365">
            <select name="unit" aria-label="周期单位"><option value="hour">小时</option><option value="day">天</option></select></div>
          </div>
          <label>执行时间（北京时间）<input type="time" name="at" required></label>
          <label>自动备份保留份数<input name="keep" type="number" min="1" max="10000" required></label>
          <label>失败重试次数<input name="retry_count" type="number" min="0" max="10" required></label>
          <label>重试间隔（分钟）<input name="retry_minutes" type="number" min="1" max="1440" required></label>
          <label class="backup-switch">启动后补备份<input type="checkbox" name="catch_up" role="switch" class="record-force-switch"></label>
        </div>
        <p class="schedule-hint"></p>
      </fieldset>
      <div class="backup-facts">
        <div><span>备份目录</span><code></code></div>
        <div class="backup-times">
          <span>上次备份</span><div class="backup-last"></div>
          <span>下次备份</span><div class="backup-next"></div>
        </div>
      </div>
      <div class="backup-feedback" role="status" hidden></div>
      <div class="backup-buttons">
        <button type="submit" class="primary" disabled>保存设置</button>
      </div>
    </form>`;
  const form = $("form", schedule), fields = form.elements;
  const feedback = $(".backup-feedback", schedule), save = $(".primary", form);
  const enabled = fields.namedItem("enabled");
  enabled.disabled = true;
  let running = false;
  function updateControls() {
    const hourly = fields.unit.value === "hour";
    fields.namedItem("at").disabled = hourly;
    fields.retry_minutes.disabled = fields.retry_count.value === "0";
    $(".schedule-hint", form).textContent = (hourly ? "从启用或调整周期时开始计时。" : "") +
      "仅自动备份按份数清理，手动备份需自行删除。";
    const busy = pending || running || revision === undefined;
    $("fieldset", form).disabled = busy;
    enabled.disabled = busy;
    run.disabled = busy || managementReadOnly;
    save.disabled = busy;
  }
  function message(text) {
    feedback.textContent = text;
    feedback.hidden = !text;
  }
  function edit() {
    dirty = true;
    updateControls();
  }
  enabled.onchange = edit;
  form.oninput = edit;
  form.onchange = edit;

  function display(data, saved = false) {
    running = data.running;
    if (saved || (!dirty && revision !== data.revision)) {
      for (const [key, value] of Object.entries(data.settings)) {
        const input = fields.namedItem(key);
        if (input.type === "checkbox") input.checked = value;
        else input.value = value;
      }
      revision = data.revision;
      dirty = false;
    }
    $("code", form).textContent = data.directory;
    const last = $(".backup-last", form);
    last.replaceChildren(recordTime(data.last));
    if (data.last) last.append(badge(data.last_auto ? "自动" : "手动"), badge(data.last_error ? "失败" : "成功", !data.last_error));
    const next = $(".backup-next", form);
    next.textContent = running ? "正在备份" : !data.settings.enabled ? "未启用" : recordTime(data.retry_at || data.next);
    if (data.retry_at) next.append(badge("第 " + data.retries + " 次重试"));
    message([dirty && revision !== data.revision && "设置已被其他管理员更新，请刷新页面后重新编辑。", data.last_error, data.warning].filter(Boolean).join(" · "));
    const incoming = data.files || [];
    if (!rows.firstChild || incoming.length !== items.length || incoming.some((f,i) => f.name !== items[i].name)) {
      items = incoming;
      draw();
    }
    clearTimeout(timer);
    const due = (data.retry_at || data.next) * 1000 - Date.now();
    if (running || data.settings.enabled) {
      timer = setTimeout(() => load(), running ? 3000 : Math.min(60000, Math.max(6000, due + 5500)));
    }
  }
  async function load(path = "", options = {}, success = "") {
    if (!active() || pending) return;
    const serial = ++readSerial;
    if (path) {
      pending = true;
      updateControls();
    }
    if (path === "/run") run.textContent = "正在备份…";
    try {
      const result = await api(endpoint(path, options.name), {
        method: options.method, body: options.body, signal: path ? undefined : signal,
      });
      if (!active() || serial !== readSerial) return;
      if (path === "/run") list.page = 1;
      display(result, path === "/settings");
      if (success) notice(success, true);
    } catch (error) {
      if (!active() || serial !== readSerial) return;
      message(error.message);
      if (path) notice(error.message);
      if (path === "/run") {
        try {
          const latest = await api(endpoint(), {signal});
          if (active()) display(latest);
        } catch { /* 保留原错误提示 */ }
      }
    } finally {
      if (serial === readSerial) {
        pending = false;
        run.textContent = "立即备份";
        updateControls();
      }
    }
  }
  form.onsubmit = event => {
    event.preventDefault();
    if (save.disabled) return;
    const settings = {};
    for (const key of ["enabled", "every", "unit", "at", "keep", "retry_count", "retry_minutes", "catch_up"]) {
      const input = fields.namedItem(key);
      settings[key] = input.type === "checkbox" ? input.checked : input.type === "number" ? input.valueAsNumber : input.value;
    }
    load("/settings", {method: "PUT", body: JSON.stringify({settings, revision})}, "定时备份设置已保存");
  };
  run.onclick = () => load("/run", {method: "POST", body: "{}"}, "备份已保存到控制器");

  function actions(file) {
    const group = el("div", undefined, "record-row-actions");
    const read = () => api(endpoint("/file", file.name), {signal}, true);
    group.append(button("下载", async () => {
      const data = await read();
      if (active()) saveBackupJSON(data, file.name);
    }));
    if (businessEditable()) group.append(button("恢复", () => $(".backup-panel")?.previewSaved?.(file.name, read)));
    const remove = recordHoldButton("删除", () => {
      if (active() && group.isConnected) load("/file", {method: "DELETE", name: file.name}, "备份已删除");
    }, hold.signal, "需要长按3秒删除备份");
    remove.classList.add("danger");
    remove.title = "长按 3 秒删除备份";
    group.append(remove);
    return group;
  }
  function draw() {
    hold?.abort();
    hold = new AbortController();
    const count = Math.max(1, Math.ceil(items.length / list.size));
    list.page = Math.min(list.page, count);
    const start = (list.page - 1) * list.size;
    const data = items.slice(start, start + list.size).map(file => {
      const name = el("span", file.name);
      name.title = file.name;
      const size = file.size < 1024 ? file.size + " B" : file.size < 1048576
        ? (file.size / 1024).toFixed(1) + " KB" : (file.size / 1048576).toFixed(2) + " MB";
      return [name, recordTime(file.created), size, badge(file.auto ? "自动" : "手动"), actions(file)];
    });
    const grid = table(["文件名", "备份时间", "文件大小", "类型", "操作"], data);
    if (!data.length) $(".empty", grid).textContent = "暂无备份文件";
    rows.replaceChildren(grid);
    pages.update(count);
  }
  root.addEventListener("accesschange", () => { updateControls(); draw(); });
  signal.addEventListener("abort", () => { clearTimeout(timer); hold?.abort(); }, {once:true});
  load();
}
