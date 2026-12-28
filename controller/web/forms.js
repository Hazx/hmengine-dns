// Copyright (c) 2026 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

"use strict";

window.DNSForms = {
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
