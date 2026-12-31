// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

"use strict";

const webUpdate = (() => {
  // 基准取自当前文档，避免重启后用新接口返回的版本标记旧页面。
  const { version, buildId } = document.documentElement.dataset;
  const dialog = document.querySelector("#web-update");
  const note = dialog.querySelector("#update-note");
  const preview = dialog.querySelector("textarea");
  const actions = dialog.querySelector(".dialog-actions");
  const signIn = dialog.querySelector("#update-login");
  const reload = dialog.querySelector("#update-reload");
  const editor = document.querySelector("#editor");
  const keep=document.createElement("button");
  keep.hidden=true;keep.textContent="暂存普通字段并刷新";keep.type="button";
  keep.onclick=()=>{try{desk.rememberDraft(draft);desk.saved();refresh()}catch{note.textContent="无法在本标签页暂存，请复制需要保留的内容。"}};
  actions.prepend(keep);
  const marker = "_hm_update";
  // 在 URL 中传递刷新时间，即使浏览器禁用站点存储也能阻止刷新循环。
  const address = new URL(location.href);
  const lastReload = Number(address.searchParams.get(marker)) || 0;
  if (address.searchParams.has(marker)) {
    address.searchParams.delete(marker);
    history.replaceState(history.state, "", address);
  }
  let account, baseline, draft;
  let pending = false, checking = false, queued = false, reloading = false, awaitingLogin = false;

  function fields() {
    return Array.from(editor.querySelectorAll("[name]"), field => ({
      name: field.labels?.[0]?.firstChild?.textContent.trim() || field.name,
      value: field.type === "checkbox" ? (field.checked ? "开启" : "关闭") : field.value,
    }));
  }

  // 仅在本页内存保留有改动的业务字段，不保存登录表单或自动重放写入。
  function captureDraft() {
    if(!account||draft)return;
    if(typeof desk!=="undefined"&&desk.dirty()){draft=desk.draft();return}
    if(!editor.open||!baseline)return;
    const changes = fields().filter((field, i) => field.value !== baseline[i]?.value);
    if (changes.length) {
      draft = { account, text: changes.map(field => field.name + "：" + field.value).join("\n") };
    }
  }

  function refresh() {
    if (reloading) return;
    reloading = true;
    actions.hidden = preview.hidden = true;
    dialog.querySelector(".sync-spinner").hidden = false;
    note.textContent = "正在加载最新版本…";
    setTimeout(() => {
      const url = new URL(location.href);
      url.searchParams.set(marker, Date.now());
      location.replace(url);
    }, 400);
  }

  function showUpdate() {
    if (reloading || awaitingLogin) return;
    if(typeof desk!=="undefined"&&desk.pending()){setTimeout(showUpdate,500);return}
    captureDraft();
    if (!dialog.open) motion.open(dialog);
    if (!draft && Math.abs(Date.now() - lastReload) >= 30000) {
      refresh();
      return;
    }
    dialog.querySelector(".sync-spinner").hidden = true;
    actions.hidden = false;
    signIn.hidden = !draft || !!account;
    keep.hidden=!account||!draft?.values?.length;
    preview.hidden = !draft || !account;
    preview.value = preview.hidden ? "" : draft.text;
    reload.textContent = draft ? "放弃更改并刷新" : "重新加载";
    if (draft) {
      note.textContent = account
        ? "有未保存的更改。可复制内容，或仅在本标签页暂存普通字段 30 分钟。密码、文件和特殊字段不会暂存。"
        : "有未保存的更改。请使用原账号登录后查看并复制，或放弃更改。";
    } else {
      note.textContent = "控制器返回的版本仍不一致，已暂停自动刷新。请稍后重试。";
    }
  }

  async function check() {
    if (reloading || pending) return;
    if (checking) {
      queued = true;
      return;
    }
    checking = true;
    const abort = new AbortController();
    const timer = setTimeout(() => abort.abort(), 5000);
    try {
      const response = await fetch("/api/version", {
        cache: "no-store", credentials: "omit", signal: abort.signal,
      });
      if (!response.ok) return;
      const info = await response.json();
      if (!info || typeof info.version !== "string" || !info.version || !/^[a-f0-9]{32}$/.test(info.build_id)) return;
      if (info.version !== version || info.build_id !== buildId) {
        pending = true;
      } else if (!queued) {
        // 若检测途中会话失效，等新请求确认版本后再清理临时更改。
        draft = undefined;
      }
    } catch {
      // 重启或网络中断时保留当前页面，等待下一次检测。
    } finally {
      clearTimeout(timer);
      checking = false;
      if (queued) {
        queued = false;
        void check();
      }
    }
    if (pending) showUpdate();
  }

  dialog.oncancel = event => event.preventDefault();
  reload.onclick = ()=>{desk.saved();refresh()};
  signIn.onclick = () => {
    awaitingLogin = true;
    dialog.close();
  };
  window.addEventListener("online", check);
  window.addEventListener("pageshow", check);
  document.addEventListener("visibilitychange", () => {
    if (!document.hidden) void check();
  });
  setInterval(check, 10000);
  return {
    beginEdit() { baseline = fields(); },
    signedOut() {
      captureDraft();
      account = undefined;
      if (pending) showUpdate();
      else void check();
    },
    signedIn(name) {
      account = name;
      if (draft && draft.account !== account) draft = undefined;
      awaitingLogin = false;
      if (pending) showUpdate();
      else void check();
      return pending;
    },
  };
})();
