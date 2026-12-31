// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

"use strict";

const trendPreference = "hmengine-dns.overview.hiddenNodes";
const trendColors = ["#4869df", "#9060d6", "#0aa487", "#ed9029", "#dc5573", "#2098c3", "#798b36", "#b56237"];
const trendRate = new Intl.NumberFormat("zh-CN", {maximumFractionDigits: 3});
const trendSmall = new Intl.NumberFormat("zh-CN", {maximumSignificantDigits: 4});

function trendValue(value) {
  if (!Number.isFinite(value)) return "—";
  if (value && Math.abs(value) < 0.01) return Math.abs(value) < 1e-7 ? value.toExponential(3) : trendSmall.format(value);
  return trendRate.format(value);
}

function trendDay(time) {
  // 北京时间的月、日固定各两位，跨月不改变图头和悬浮提示所需宽度。
  return new Date(time + 8 * 3600000).toISOString().slice(5, 10).replace("-", "/");
}

function trendScale(peak) {
  const target = (peak || 1) / 4;
  const unit = 10 ** Math.floor(Math.log10(target));
  const step = [1, 2, 2.5, 5, 10].find(n => n * unit >= target) * unit;
  const count = Math.max(3, Math.ceil((peak || 1) / step));
  const digits = Math.max(0, -Math.floor(Math.log10(step))) + (step === 2.5 * unit && unit < 10 ? 1 : 0);
  const labels = Array.from({length: count + 1}, (_, i) => {
    if (!i) return "0";
    const n = i * step;
    if (n >= 1e12 || digits > 6) return n.toExponential(2);
    if (n >= 1e8) return Number((n / 1e8).toPrecision(3)) + "亿";
    if (n >= 1e4) return Number((n / 1e4).toPrecision(3)) + "万";
    return n.toFixed(digits);
  });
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
    const date = trendDay(time);
    const midnight = (time + offset) % day === 0 && start < time;
    const label = step >= day ? date : (span >= day || midnight ? date + " " : "") + clock.slice(0, step < 60000 ? 8 : 5);
    ticks.push({time, label});
  }
  return ticks;
}

function trendSample(points, time, tolerance, interval, bucket) {
  let lo = 0, hi = points.length;
  while (lo < hi) {
    const mid = (lo + hi) >> 1;
    if (points[mid].t < time) lo = mid + 1;
    else hi = mid;
  }
  const left = points[lo - 1], right = points[lo];
  if (bucket > 0) {
    const point = right?.t === time ? right : left;
    if (!point || point.missing || Math.floor(point.t / bucket) !== Math.floor(time / bucket)) return;
    return point;
  }
  if (right?.break_before || left?.missing || right?.missing || !right || !left) {
    tolerance = Math.min(tolerance, interval / 2);
  }
  const point = !right || (left && time - left.t < right.t - time) ? left : right;
  if (!point || point.missing || Math.abs(point.t - time) > tolerance) return;
  return point;
}

function createTrendChart(nodes, kind, title, unit) {
  const preference = trendPreference + (kind === "qps" ? "" : "." + kind);
  const percent = kind === "hit";
  const format = value => trendValue(value) + (percent && Number.isFinite(value) ? "%" : "");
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
  let expanded = false;
  const expand = button("", () => {
    expanded = !expanded;
    fitLegend();
    if (!expanded) expand.focus({preventScroll: true});
  }, "plain trend-expand");
  expand.hidden = true;
  root.append(plot, legend, expand, stats);
  // 按真实换行位置折叠。隐藏的图例不进入键盘焦点顺序，曲线仍可见。
  function fitLegend() {
    if (lines.length <= 2 || !legend.clientWidth) return;
    for (const line of lines) line.item.hidden = false;
    const tops = [...new Set(lines.map(line => line.item.offsetTop))];
    expand.hidden = tops.length <= 2;
    if (expand.hidden) return;
    const fold = lines.filter(line => line.item.offsetTop >= tops[2]);
    if (!expanded && !fold.some(line => line.item === document.activeElement)) {
      for (const line of fold) line.item.hidden = true;
    } else expanded = true;
    expand.textContent = expanded ? "收起图例" : "展开全部图例（" + lines.length + "）";
    expand.setAttribute("aria-expanded", String(expanded));
  }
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
      ["当前", Number.isFinite(data.current) ? format(data.current) : data.currentLabel || "—"],
      ["平均", format(data.average)], ["峰值", format(data.peak)],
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
    const saved = JSON.parse(desk.prefs.getItem(preference));
    if (Array.isArray(saved)) hidden = new Set(saved);
  } catch {}
  // 节点经常共用长前缀，窄屏省略中段时保留末尾的编号。
  function seriesName(name) {
    const label = el("span", name, "trend-name");
    const suffix = name.match(/[-_.]\d{1,5}$/)?.[0];
    if (suffix && name.length > 10) label.replaceChildren(el("span", name.slice(0, -suffix.length)), suffix);
    return label;
  }
  const lines = nodes.map(({name, colorIndex: index}) => {
    const color = trendColors[index] || `hsl(${(index * 137.508) % 360} 57% 46%)`;
    const item = button(name, () => {
      if (hidden.has(name)) hidden.delete(name);
      else hidden.add(name);
      item.setAttribute("aria-pressed", String(!hidden.has(name)));
      try { desk.prefs.setItem(preference, JSON.stringify([...hidden])); } catch {}
      draw();
    }, "plain");
    item.replaceChildren(seriesName(name));
    item.setAttribute("aria-label", name);
    item.style.setProperty("--line", color);
    item.setAttribute("aria-pressed", String(!hidden.has(name)));
    legend.append(item);
    const row = el("div", undefined, "trend-value");
    row.style.setProperty("--line", color);
    const value = el("b");
    const at = el("small");
    row.append(seriesName(name), at, value);
    const line = {name, color, points: [], row, value, at, item, stats: {}};
    item.onpointerenter = item.onfocus = () => highlight(line);
    item.onpointerleave = item.onblur = () => highlight(undefined);
    return line;
  });

  let start, end, interval, bucket, bounds, pointer, frame, lastWindow, emptyLabel;
  function update(data) {
    if (lastWindow !== data.window_ms) pointer = undefined;
    lastWindow = data.window_ms;
    start = data.start;
    end = data.end;
    interval = data.interval_ms || 10000;
    bucket = data.bucket_ms;
    emptyLabel = data.emptyLabel;
    if (kind === "quality" || data.window_ms > data.retention_ms) interval = Math.max(60000, interval);
    for (const line of lines) {
      line.stats = data.charts[kind][line.name] || {};
      line.points = line.stats.points || [];
      if (!line.points.length) { line.tolerance = 0; continue; }
      const first = line.points[0].t, last = line.points.at(-1).t;
      // 降采样保留各桶的实际峰值时间，允许相邻节点的代表点略有偏移。
      line.tolerance = Math.max(interval, (last - first) / Math.max(1, line.points.length - 1)) * 0.95;
    }
    let text = "";
    if (end >= start) {
      const sameDay = beijingDate.format(start) === beijingDate.format(end);
      const stamp = t => (sameDay ? "" : trendDay(t) + " ") + beijingClock.format(t).slice(0, end - start < 60000 ? 8 : 5);
      text = (end === start ? stamp(start) : stamp(start) + " – " + stamp(end)) + " · 北京时间";
    }
    if (range.textContent !== text) range.textContent = text;
    draw();
  }

  function draw() {
    const w = canvas.clientWidth, h = canvas.clientHeight;
    if (!w || !h) return;
    if (highlighted) showStats(highlighted);
    const dpr = window.devicePixelRatio || 1;
    const width = Math.round(w * dpr), height = Math.round(h * dpr);
    if (canvas.width !== width) canvas.width = width;
    if (canvas.height !== height) canvas.height = height;
    const ctx = canvas.getContext("2d");
    ctx.resetTransform();
    ctx.clearRect(0, 0, width, height);
    ctx.globalAlpha = 1;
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
      const message = lines.length && !visible.length ? "点击下方图例显示节点" : emptyLabel || (end >= start ? "暂无有效采样" : "等待采集");
      ctx.textAlign = "center";
      ctx.fillText(message, w / 2, h / 2);
      canvas.setAttribute("aria-label", message);
      return;
    }
    canvas.setAttribute("aria-label", title + "（" + unit + "） " + visible.map(l => l.name).join("、"));
    const {labels, max} = percent ? {labels: ["0", "25", "50", "75", "100"], max: 100} : trendScale(peak);
    // 刻度变化不能改变横轴映射，同宽的图表保留相同的绘图区。
    const left = 64;
    const right = w - 7, top = 10, bottom = h - 30;
    const x = t => end === start ? (left + right) / 2 : left + (right - left) * (t - start) / (end - start);
    const y = value => bottom - (bottom - top) * value / max;
    if (bounds?.visible.length !== visible.length || visible.some((line, i) => bounds.visible[i] !== line)) {
      tip.replaceChildren(tipTitle, ...visible.map(line => line.row));
    }
    bounds = {left, right, top, bottom, visible, x};
    ctx.strokeStyle = "#e9edf4";
    ctx.lineWidth = 1;
    ctx.beginPath();
    ctx.textAlign = "right";
    labels.forEach((label, i) => {
      const row = Math.round(bottom - i * (bottom - top) / (labels.length - 1)) + 0.5;
      ctx.moveTo(left, row);
      ctx.lineTo(right, row);
      ctx.fillText(label, left - 12, row, left - 14);
    });
    ctx.stroke();
    ctx.strokeStyle = "#edf1f6";
    ctx.setLineDash([3, 4]);
    ctx.beginPath();
    ctx.textAlign = "center";
    let previous = -Infinity;
    const ticks = start === end ? [{time:start, label:beijingClock.format(start)}] : trendTicks(start, end, right - left);
    for (const {time, label} of ticks) {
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
    const {left, right, visible, x} = bounds;
    // 自动刷新时保留正在核对的时刻，直到用户移动指针或该时刻离开窗口。
    const time = pointer.time ??= start + (pointer.x - left) / (right - left) * (end - start);
    if (time < start || time > end) {
      pointer = undefined;
      tip.hidden = guide.hidden = true;
      return;
    }
    const anchor = x(time);
    guide.style.left = anchor + "px";
    guide.hidden = tip.hidden = false;
    const stamp = beijingTime(new Date(time));
    tipTitle.textContent = stamp + " · " + unit;
    for (const line of visible) {
      const p = trendSample(line.points, time, line.tolerance, interval, bucket);
      const value = p ? format(p.v ?? 0) : "—";
      if (line.value.textContent !== value) line.value.textContent = value;
      const clock = !p || Math.floor(p.t / 1000) === Math.floor(time / 1000) ? "" :
        (beijingDate.format(p.t) === beijingDate.format(time) ? "" : trendDay(p.t) + " ") + beijingClock.format(p.t);
      if (line.at.textContent !== clock) line.at.textContent = clock;
    }
    const width = tip.offsetWidth, room = plot.clientWidth - width;
    const narrow = plot.clientWidth < 460;
    // 指针在临界位置微动时不反复翻边。较窄的图内固定在顶部。
    if (pointer.left == null) pointer.left = anchor > plot.clientWidth / 2;
    if (anchor < width - 12) pointer.left = false;
    else if (anchor > room + 12) pointer.left = true;
    const offset = pointer.left ? anchor - width - 14 : anchor + 14;
    tip.style.left = (narrow ? Math.max(0, room / 2) : Math.max(0, Math.min(offset, room))) + "px";
    tip.style.top = (narrow ? 0 : Math.max(0, Math.min(pointer.y - 18, plot.clientHeight - tip.offsetHeight))) + "px";
  }

  canvas.onpointermove = event => {
    pointer = {x: event.offsetX, y: event.offsetY, left: pointer?.left};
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
  const observer = new ResizeObserver(() => { fitLegend(); draw(); });
  observer.observe(canvas);
  return {
    panel: root, update,
    destroy() { observer.disconnect(); cancelAnimationFrame(frame); },
  };
}
