(function () {
  "use strict";

  const $ = (id) => document.getElementById(id);
  const id = decodeURIComponent(location.pathname.split("/")[2] || "");
  const dev = wtt.of(id);
  const series = [
    { key: "temperature", el: "chart-temperature", label: "Temperature", unit: " °C", digits: 1, color: "#ef4444" },
    { key: "humidity", el: "chart-humidity", label: "Humidity", unit: " %", digits: 0, color: "#3b82f6" },
    { key: "abs_humidity", el: "chart-abs-humidity", label: "Absolute humidity", unit: " g/m³", digits: 1, color: "#14b8a6" },
  ];
  let range = { hours: 24, step: 300 };
  let data = null;
  let charts = [];
  let latestTs = null;

  function fmt(v, digits, unit) {
    return v == null ? "–" : v.toFixed(digits) + unit;
  }

  function cssVar(name) {
    return getComputedStyle(document.documentElement).getPropertyValue(name).trim();
  }

  function renderUpdated() {
    if (latestTs == null) {
      $("updated").textContent = "No data yet";
      return;
    }
    const s = Math.max(0, Math.floor(Date.now() / 1000) - latestTs);
    let text = s + " s";
    if (s >= 5400) text = Math.round(s / 3600) + " h";
    else if (s >= 90) text = Math.round(s / 60) + " min";
    $("updated").textContent = "updated " + text + " ago";
  }

  async function loadDevice() {
    const d = await dev.device();
    if (!d) {
      $("name").textContent = "Unknown room";
      return;
    }
    $("name").textContent = d.name || d.id;
    document.title = (d.name || d.id) + " · What's the Temperature";
    $("badge").textContent = d.online ? "online" : "offline";
    $("badge").classList.toggle("online", !!d.online);
    if (!d.logged_in) {
      $("back").textContent = "Log in";
      $("back").href = "/login?next=" + encodeURIComponent(location.pathname);
    }
  }

  async function loadLatest() {
    const l = await dev.latest();
    $("now-temperature").textContent = fmt(l && l.temperature, 1, " °C");
    $("now-humidity").textContent = fmt(l && l.humidity, 0, " %");
    $("now-abs-humidity").textContent = fmt(l && wtt.absHumidity(l.temperature, l.humidity), 1, " g/m³");
    latestTs = l ? l.ts : null;
    renderUpdated();
  }

  function timeLabel(ts) {
    const d = new Date(ts * 1000);
    const time = d.toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" });
    return range.hours > 24 ? d.toLocaleDateString([], { weekday: "short", day: "numeric", month: "short" }) + " " + time : time;
  }

  function tooltipPlugin(s) {
    let tip;
    return {
      hooks: {
        init: (u) => {
          tip = document.createElement("div");
          tip.className = "chart-tip";
          tip.hidden = true;
          u.over.appendChild(tip);
        },
        setCursor: (u) => {
          const i = u.cursor.idx;
          const v = i == null ? null : u.data[1][i];
          if (v == null) {
            tip.hidden = true;
            return;
          }
          tip.innerHTML =
            `<div class="chart-tip-time">${timeLabel(u.data[0][i])}</div>` +
            `<div><i style="background:${s.color}"></i>${s.label} <b>${fmt(v, s.digits, s.unit)}</b></div>`;
          tip.hidden = false;
          const left = u.cursor.left;
          const flip = left > u.over.clientWidth / 2;
          tip.style.left = flip ? "" : left + 12 + "px";
          tip.style.right = flip ? u.over.clientWidth - left + 12 + "px" : "";
          const top = u.valToPos(v, "y");
          tip.style.top = Math.max(0, Math.min(top - 20, u.over.clientHeight - tip.offsetHeight)) + "px";
        },
      },
    };
  }

  function width(el) {
    return Math.max(200, el.clientWidth);
  }

  // withGaps inserts an empty point where readings are missing, so uPlot breaks the line instead of bridging it.
  function withGaps(pts) {
    const maxGap = 3 * Math.max(range.step, 60);
    const out = [];
    for (const p of pts) {
      const prev = out[out.length - 1];
      if (prev && p.ts - prev.ts > maxGap) out.push({ ts: prev.ts + 1, temperature: null, humidity: null, abs_humidity: null });
      out.push(p);
    }
    return out;
  }

  function draw() {
    charts.forEach((c) => c.destroy());
    charts = [];
    const pts = data ? withGaps(data.points) : [];
    $("empty").hidden = pts.length > 0;
    $("charts").hidden = pts.length === 0;
    if (!pts.length) return;

    const xs = pts.map((p) => p.ts);
    const axis = { stroke: cssVar("--muted"), grid: { stroke: cssVar("--border") }, ticks: { stroke: cssVar("--border") } };
    for (const s of series) {
      const host = $(s.el);
      const opts = {
        width: width(host),
        height: 180,
        legend: { show: false },
        cursor: { sync: { key: "wtt", setSeries: false } },
        plugins: [tooltipPlugin(s)],
        scales: { x: { time: true, range: () => [data.from, data.to] } },
        axes: [axis, Object.assign({ size: 50 }, axis)],
        series: [
          {},
          {
            label: s.label,
            stroke: s.color,
            width: 2,
            fill: s.color + "22",
          },
        ],
      };
      charts.push(new uPlot(opts, [xs, pts.map((p) => p[s.key])], host));
    }
  }

  async function loadSamples() {
    data = await dev.range(range.hours, range.step);
    if (data) data.points.forEach((p) => (p.abs_humidity = wtt.absHumidity(p.temperature, p.humidity)));
    draw();
  }

  function safe(fn) {
    return () => fn().catch((err) => console.error(err));
  }

  $("ranges").addEventListener("click", (e) => {
    const b = e.target.closest("button");
    if (!b) return;
    for (const other of $("ranges").querySelectorAll("button")) other.setAttribute("aria-pressed", String(other === b));
    range = { hours: Number(b.dataset.hours), step: Number(b.dataset.step) };
    safe(loadSamples)();
  });

  let resizeTimer;
  window.addEventListener("resize", () => {
    clearTimeout(resizeTimer);
    resizeTimer = setTimeout(() => {
      for (const [i, c] of charts.entries()) c.setSize({ width: width($(series[i].el)), height: 180 });
    }, 150);
  });
  window.matchMedia("(prefers-color-scheme: dark)").addEventListener("change", draw);

  safe(loadDevice)();
  safe(loadLatest)();
  safe(loadSamples)();
  setInterval(safe(loadDevice), 60000);
  setInterval(safe(loadLatest), 60000);
  setInterval(safe(loadSamples), 300000);
  setInterval(renderUpdated, 1000);
})();
