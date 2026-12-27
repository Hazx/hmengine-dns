// Copyright (c) 2026 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

"use strict";

const trendPreference = "hmengine-dns.overview.hiddenNodes";
const trendColors = ["#4869df", "#9060d6", "#0aa487", "#ed9029", "#dc5573", "#2098c3", "#798b36", "#b56237"];
const trendRate = new Intl.NumberFormat("zh-CN", {maximumFractionDigits: 3});

function trendScale(peak) {
  const target = (peak || 1) / 4;
  const unit = 10 ** Math.floor(Math.log10(target));
  const step = [1, 2, 2.5, 5, 10].find(n => n * unit >= target) * unit;
  const count = Math.max(3, Math.ceil((peak || 1) / step));
  const digits = Math.max(0, -Math.floor(Math.log10(step))) + (step === 2.5 * unit && unit < 10 ? 1 : 0);
  const labels = Array.from({length: count + 1}, (_, i) => i ? (i * step).toFixed(digits) : "0");
  return {labels, max: count * step};
}

// 对齐北京时间的整秒、整分、整点或自然日，刻度密度随绘图区宽度变化。
function trendTicks(start, end, width) {
  const day = 86400000, offset = 8 * 3600000;
  const span = end - start;
  const target = span / Math.max(2, Math.floor(width / (span >= day ? 115 : 85)));
  const steps = [1, 2, 5, 10, 15, 30, 60, 120, 300, 600, 900, 1800, 3600, 7200, 10800, 21600, 43200].map(s => s * 1000);
  let step = steps.find(ms => ms >= target) || Math.ceil(target / day) * day;
  if (step > span / 2) step = steps.findLast(ms => ms <= span / 2) || 1000;
  const ticks = [];
  for (let time = Math.ceil((start + offset) / step) * step - offset; time <= end; time += step) {
    const clock = beijingClock.format(time);
    const date = new Date(time + offset).toISOString().slice(5, 10).replace("-", "/");
    const label = step >= day ? date : (span >= day ? date + " " : "") + clock.slice(0, step < 60000 ? 8 : 5);
    ticks.push({time, label});
  }
  return ticks;
}

function trendSample(points, time, tolerance, interval) {
  let lo = 0, hi = points.length;
  while (lo < hi) {
    const mid = (lo + hi) >> 1;
    if (points[mid].t < time) lo = mid + 1;
    else hi = mid;
  }
  const left = points[lo - 1], right = points[lo];
  if (right?.break_before && left) tolerance = Math.min(tolerance, interval / 2);
  const point = !right || (left && time - left.t < right.t - time) ? left : right;
  if (!point || point.missing || Math.abs(point.t - time) > tolerance) return;
  return point;
}

function createTrendChart(nodes, kind, title, unit) {
  const preference = trendPreference + (kind === "qps" ? "" : "." + kind);
  const percent = kind === "hit";
  const format = value => !Number.isFinite(value) ? "—" :
    (value > 0 && value < 0.001 ? "<0.001" : trendRate.format(value)) + (percent ? "%" : "");
  const range = el("span", "", "trend-range");
  const root = panel(title, [range]);
  root.classList.add("trend-panel");
  $("h2", root).append(el("small", unit));
  const plot = el("div", undefined, "trend-plot");
  const canvas = el("canvas", undefined, "chart");
  canvas.setAttribute("role", "img");
  const guide = el("div", undefined, "trend-guide");
  const tip = el("div", undefined, "trend-tip");
  const tipTitle = el("strong");
  tip.hidden = guide.hidden = true;
  plot.append(canvas, guide, tip);
  const legend = el("div", undefined, "trend-legend");
  legend.setAttribute("role", "group");
  legend.setAttribute("aria-label", "显示或隐藏节点曲线");
  const stats = el("div", undefined, "trend-tip trend-stats");
  stats.hidden = true;
  root.append(plot, legend, stats);
  let highlighted;
  function highlight(line) {
    highlighted = line;
    stats.hidden = !line;
    draw();
  }
  function showStats(line) {
    const data = line.stats;
    stats.replaceChildren(el("strong", line.name + " · " + unit));
    for (const [label, value] of [
      ["当前", format(data.current)], ["平均", format(data.average)], ["峰值", format(data.peak)],
      ["峰值时间", data.peak_time ? beijingTime(new Date(data.peak_time)) : "—"],
    ]) {
      const row = el("div");
      row.append(el("span", label), el("b", value));
      stats.append(row);
    }
    stats.hidden = false;
    const rect = line.item.getBoundingClientRect(), box = root.getBoundingClientRect();
    stats.style.left = Math.max(6, Math.min(root.clientWidth - stats.offsetWidth - 6, rect.left - box.left + (rect.width - stats.offsetWidth) / 2)) + "px";
    stats.style.top = Math.max(5, rect.top - box.top - stats.offsetHeight - 6) + "px";
  }

  let hidden = new Set();
  try {
    const saved = JSON.parse(localStorage.getItem(preference));
    if (Array.isArray(saved)) hidden = new Set(saved);
  } catch {}
  const lines = nodes.map(({name, colorIndex: index}) => {
    const color = trendColors[index] || `hsl(${(index * 137.508) % 360} 57% 46%)`;
    const item = button(name, () => {
      if (hidden.has(name)) hidden.delete(name);
      else hidden.add(name);
      item.setAttribute("aria-pressed", String(!hidden.has(name)));
      try { localStorage.setItem(preference, JSON.stringify([...hidden])); } catch {}
      draw();
    }, "plain");
    item.style.setProperty("--line", color);
    item.setAttribute("aria-pressed", String(!hidden.has(name)));
    legend.append(item);
    const row = el("div", undefined, "trend-value");
    row.style.setProperty("--line", color);
    const value = el("b");
    row.append(el("span", name), value);
    const line = {name, color, points: [], row, value, item, stats: {}};
    item.onpointerenter = item.onfocus = () => highlight(line);
    item.onpointerleave = item.onblur = () => highlight(undefined);
    return line;
  });

  let start, end, interval, bounds, pointer, frame;
  function update(data) {
    start = data.start;
    end = data.end;
    interval = kind === "quality" || data.window_ms > data.retention_ms ? Math.max(60000, data.interval_ms) : data.interval_ms;
    for (const line of lines) {
      line.stats = data.charts[kind][line.name] || {};
      line.points = line.stats.points || [];
      if (!line.points.length) continue;
      const first = line.points[0].t, last = line.points.at(-1).t;
      // 降采样保留各桶的实际峰值时间，允许相邻节点的代表点略有偏移。
      line.tolerance = Math.max(interval, (last - first) / Math.max(1, line.points.length - 1)) * 0.95;
    }
    range.textContent = "";
    if (end >= start) {
      const sameDay = beijingDate.format(start) === beijingDate.format(end);
      const stamp = t => sameDay ? beijingClock.format(t).slice(0, end - start < 60000 ? 8 : 5) : beijingTime(new Date(t)).slice(0, -3);
      range.textContent = `${stamp(start)} – ${stamp(end)} · 北京时间`;
      if (end - start < data.interval_ms) start = end - data.interval_ms;
    }
    draw();
  }

  function draw() {
    const w = canvas.clientWidth, h = canvas.clientHeight;
    if (!w || !h) return;
    if (highlighted) showStats(highlighted);
    const dpr = window.devicePixelRatio || 1;
    canvas.width = Math.round(w * dpr);
    canvas.height = Math.round(h * dpr);
    const ctx = canvas.getContext("2d");
    ctx.scale(dpr, dpr);
    ctx.font = '11px "Segoe UI", "Microsoft YaHei", sans-serif';
    ctx.textBaseline = "middle";
    ctx.fillStyle = "#7e8aa1";
    const visible = lines.filter(line => !hidden.has(line.name));
    let peak = -1;
    for (const line of visible) {
      for (const p of line.points) if (!p.missing) peak = Math.max(peak, p.v ?? 0);
    }
    if (peak < 0) {
      bounds = undefined;
      tip.hidden = guide.hidden = true;
      const message = lines.length && !visible.length ? "点击下方图例显示节点" : end >= start ? "暂无有效采样" : "等待采集";
      ctx.textAlign = "center";
      ctx.fillText(message, w / 2, h / 2);
      canvas.setAttribute("aria-label", message);
      return;
    }
    canvas.setAttribute("aria-label", title + "（" + unit + "） " + visible.map(l => l.name).join("、"));
    const {labels, max} = percent ? {labels: ["0", "25", "50", "75", "100"], max: 100} : trendScale(peak);
    const left = Math.ceil(Math.max(...labels.map(label => ctx.measureText(label).width))) + 16;
    const right = w - 7, top = 10, bottom = h - 30;
    const x = t => left + (right - left) * (t - start) / (end - start);
    const y = value => bottom - (bottom - top) * value / max;
    bounds = {left, right, top, bottom, visible};
    tip.replaceChildren(tipTitle, ...visible.map(line => line.row));
    ctx.strokeStyle = "#e9edf4";
    ctx.lineWidth = 1;
    ctx.beginPath();
    ctx.textAlign = "right";
    labels.forEach((label, i) => {
      const row = Math.round(bottom - i * (bottom - top) / (labels.length - 1)) + 0.5;
      ctx.moveTo(left, row);
      ctx.lineTo(right, row);
      ctx.fillText(label, left - 12, row);
    });
    ctx.stroke();
    ctx.strokeStyle = "#edf1f6";
    ctx.setLineDash([3, 4]);
    ctx.beginPath();
    ctx.textAlign = "center";
    let previous = -Infinity;
    for (const {time, label} of trendTicks(start, end, right - left)) {
      const col = Math.round(x(time)) + 0.5;
      const half = ctx.measureText(label).width / 2;
      const center = Math.max(half, Math.min(w - half, col));
      if (center - half < previous + 10) continue;
      previous = center + half;
      ctx.moveTo(col, top);
      ctx.lineTo(col, bottom);
      ctx.fillText(label, center, bottom + 20);
    }
    ctx.stroke();
    ctx.setLineDash([]);
    ctx.lineWidth = 1.2;
    ctx.lineJoin = ctx.lineCap = "round";
    for (const line of visible) {
      ctx.globalAlpha = highlighted && !hidden.has(highlighted.name) && highlighted !== line ? 0.16 : 1;
      ctx.strokeStyle = ctx.fillStyle = line.color;
      ctx.beginPath();
      let connected = false;
      for (const [i, p] of line.points.entries()) {
        if (p.missing) { connected = false; continue; }
        const px = x(p.t), py = y(p.v ?? 0);
        if (connected && !p.break_before) ctx.lineTo(px, py);
        else {
          ctx.moveTo(px, py);
          const next = line.points[i + 1];
          if (!next || next.missing || next.break_before) ctx.arc(px, py, 1.4, 0, 2 * Math.PI);
        }
        connected = true;
      }
      ctx.stroke();
    }
    showTip();
  }

  function showTip() {
    if (!bounds || !pointer || pointer.x < bounds.left || pointer.x > bounds.right ||
        pointer.y < bounds.top || pointer.y > bounds.bottom) {
      tip.hidden = guide.hidden = true;
      return;
    }
    const {left, right, visible} = bounds;
    const time = start + (pointer.x - left) / (right - left) * (end - start);
    guide.style.left = pointer.x + "px";
    guide.hidden = tip.hidden = false;
    tipTitle.textContent = beijingTime(new Date(time)) + " · " + unit;
    for (const line of visible) {
      const p = trendSample(line.points, time, line.tolerance, interval);
      const value = p ? format(p.v ?? 0) : "—";
      if (line.value.textContent !== value) line.value.textContent = value;
    }
    const width = tip.offsetWidth;
    const x = pointer.x + 14 + width <= plot.clientWidth ? pointer.x + 14 : pointer.x - width - 14;
    tip.style.left = Math.max(0, x) + "px";
    tip.style.top = Math.max(0, Math.min(pointer.y - 18, plot.clientHeight - tip.offsetHeight)) + "px";
  }

  canvas.onpointermove = event => {
    pointer = {x: event.offsetX, y: event.offsetY};
    cancelAnimationFrame(frame);
    frame = requestAnimationFrame(showTip);
  };
  canvas.onpointerleave = canvas.onpointercancel = () => { pointer = undefined; showTip(); };
  canvas.addEventListener("wheel", event => {
    if (tip.hidden || event.ctrlKey || tip.scrollHeight <= tip.clientHeight) return;
    const before = tip.scrollTop;
    tip.scrollTop += event.deltaY * (event.deltaMode === 1 ? 24 : 1);
    if (tip.scrollTop !== before) event.preventDefault();
  }, {passive: false});
  const observer = new ResizeObserver(draw);
  observer.observe(canvas);
  return {
    panel: root, update,
    destroy() { observer.disconnect(); cancelAnimationFrame(frame); },
  };
}
