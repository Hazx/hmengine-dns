// Copyright (c) 2026 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

"use strict";

function commonIndex(snapshot) {
  return new Map((snapshot.common_records || []).map(item => [item.id, {item}]));
}

function commonWindow(title, kind) {
  const dialog = $("#common-window");
  dialog.className = "common-" + kind;
  delete dialog.dataset.tab;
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
      motion.afterExit(dialog,()=>dialog.replaceChildren());
    }
  };
  return dialog;
}

function showCommon(dialog) {
  motion.open(dialog);
  syncMessageSurface();
  dialog.scrollTop = 0;
}

function libraryCall(path, body, signal) {
  return nodeAPI("/api/common_records/" + path, {method:"POST",body:JSON.stringify(body),signal});
}

function libraryQuery(mode, fields = {}, signal = pageController?.signal) {
  return libraryCall("query", {mode,expected:state?.revision,...fields}, signal);
}
