// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

"use strict";

const loginMemory = (() => {
  const form = document.querySelector("#login-form");
  const row = document.querySelector("#remember-login");
  const checkbox = row.querySelector("input");
  const version = document.querySelector("#login-version");
  const {name, password} = form.elements;
  let clicks = 0, lastClick = 0, revision = 0;
  let submitting = false, hasSaved = false;
  let pendingRemoval = Promise.resolve();

  function available() {
    try {
      return !!(window.isSecureContext && window.crypto?.subtle && window.indexedDB);
    } catch {
      return false;
    }
  }

  // 密钥与密文在同一事务内替换或删除，不保留旧账号。
  function access(mode, action) {
    return new Promise((resolve, reject) => {
      const open = indexedDB.open("hmengine-dns.login", 1);
      let cancelled = false;
      const timeout = setTimeout(() => {
        cancelled = true;
        reject(new Error("无法打开登录存储"));
      }, 3000);
      open.onupgradeneeded = () => open.result.createObjectStore("credentials");
      open.onerror = () => {
        clearTimeout(timeout);
        reject(open.error);
      };
      open.onsuccess = () => {
        clearTimeout(timeout);
        const db = open.result;
        try {
          if (cancelled) return;
          const tx = db.transaction("credentials", mode);
          tx.onabort = () => reject(tx.error);
          const request = action(tx.objectStore("credentials"));
          tx.oncomplete = () => resolve(request.result);
        } catch (error) {
          reject(error);
        } finally {
          db.close();
        }
      };
    });
  }

  version.addEventListener("click", () => {
    if (submitting || !row.hidden || !version.textContent) return;
    const now = performance.now();
    clicks = now - lastClick > 2000 ? 1 : clicks + 1;
    lastClick = now;
    if (clicks < 10) return;
    clicks = 0;
    checkbox.checked = false;
    checkbox.disabled = !available();
    row.title = checkbox.disabled ? "请使用 HTTPS 或 localhost，并允许浏览器存储网站数据" : "";
    row.hidden = false;
  });

  // 用户开始输入后，迟到的读取结果不能覆盖表单。
  form.addEventListener("input", () => ++revision);
  function forget() {
    pendingRemoval = access("readwrite", store => store.delete("current"))
      .then(() => { hasSaved = false; })
      .catch(() => {
        notice("无法清除已保存的登录信息，请在浏览器中清除此网站的数据");
      });
    return pendingRemoval;
  }
  checkbox.addEventListener("change", () => {
    if (!checkbox.checked) forget();
  });

  function reset() {
    ++revision;
    clicks = 0;
    form.reset();
    checkbox.checked = false;
    row.hidden = true;
  }

  async function restore() {
    if (submitting || !available() || !row.hidden) return;
    const current = ++revision;
    try {
      await pendingRemoval;
      const saved = await access("readonly", store => store.get("current"));
      hasSaved = !!saved;
      if (!saved || current !== revision) return;
      const plain = await crypto.subtle.decrypt({name: "AES-GCM", iv: saved.iv}, saved.key, saved.data);
      const value = JSON.parse(new TextDecoder().decode(plain));
      if (current !== revision || !row.hidden) return;
      if (typeof value.name !== "string" || typeof value.password !== "string") return;
      if ((name.value && name.value !== value.name) || (password.value && password.value !== value.password)) return;
      name.value = value.name;
      password.value = value.password;
      checkbox.checked = true;
      checkbox.disabled = false;
      row.hidden = false;
    } catch {
      // 存储被禁用或记录损坏时仍可手动登录。
    }
  }

  function begin() {
    ++revision;
    submitting = true;
    const remember = !row.hidden && checkbox.checked && !checkbox.disabled;
    checkbox.disabled = true;
    return remember;
  }

  function end() {
    submitting = false;
    checkbox.disabled = !available();
  }

  async function save(credentials, remember) {
    await pendingRemoval;
    if (!remember) {
      if (hasSaved && available()) await forget();
      return;
    }
    try {
      const key = await crypto.subtle.generateKey({name: "AES-GCM", length: 256}, false, ["encrypt", "decrypt"]);
      const iv = crypto.getRandomValues(new Uint8Array(12));
      const plain = new TextEncoder().encode(JSON.stringify(credentials));
      const data = await crypto.subtle.encrypt({name: "AES-GCM", iv}, key, plain);
      await access("readwrite", store => store.put({key, iv, data}, "current"));
      hasSaved = true;
    } catch {
      notice("登录成功，但浏览器无法保存登录信息");
    }
  }

  return {restore, save, reset, begin, end};
})();
