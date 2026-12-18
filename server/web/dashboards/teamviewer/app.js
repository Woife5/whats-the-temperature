(function () {
  "use strict";

  // ---- Settings: change freely ------------------------------------------
  const DEVICES = [
    { id: "teamviewer", label: "Alpha", floor: "2nd floor", color: "#0e8ee9" },
    { id: "teamviewer-beta", label: "Bravo", floor: "2nd floor", color: "#cf56c2" },
    { id: "teamviewer-gamma", label: "Charlie", floor: "1st floor", color: "#e8862a" },
  ];
  const COMFORT = { tempMin: 19, tempMax: 25, humMin: 40, humMax: 70 }; // Austrian workplace regulation (AStV)
  const OFFICE_HOURS = { days: [1, 2, 3, 4, 5], from: 7.5, to: 17 }; // Mon–Fri, 07:30–17:00 (hours, 7.5 = 07:30)
  const SCALE = { temp: [15, 29], hum: [20, 90] }; // ranges of the bars in the tiles
  const BLOCK = 900; // comfort strip resolution in seconds
  const PAST_DAYS = 5; // office days shown under "Past days"
  // ------------------------------------------------------------------------

  const STATES = {
    ok: "Comfortable",
    temp: "Too warm / cold",
    air: "Too dry / humid",
  };

  const $ = (id) => document.getElementById(id);
  const el = (tag, cls, text) => {
    const e = document.createElement(tag);
    if (cls) e.className = cls;
    if (text != null) e.textContent = text;
    return e;
  };
  const DAY = 86400;
  const OFFLINE_AFTER = 180;
  const sensors = DEVICES.map((d) => Object.assign({ api: wtt.of(d.id), latest: null, tile: null }, d));
  const charts = [];
  let dayData = null; // { today, points: 5-minute points per sensor }
  let weekPoints = null; // BLOCK points per sensor before today
  let monthPoints = null; // hourly points per sensor, loaded when the 30-day view is opened
  let view = "today";

  const fmt = (v, d) => (v == null ? "–" : v.toFixed(d));
  const nowSec = () => Math.floor(Date.now() / 1000);
  const timeOf = (ts) => new Date(ts * 1000).toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" });
  const dayOf = (ts) => new Date(ts * 1000).toLocaleDateString([], { weekday: "short", day: "numeric" });
  const clamp01 = (x) => Math.min(1, Math.max(0, x));

  function midnight(offsetDays) {
    const d = new Date();
    d.setHours(0, 0, 0, 0);
    d.setDate(d.getDate() + (offsetDays || 0));
    return Math.floor(d.getTime() / 1000);
  }

  const isOfficeDay = (dayStart) => OFFICE_HOURS.days.includes(new Date(dayStart * 1000).getDay());

  // Status sentences: the first entry whose `when` matches is shown.
  // t = temperature (°C), h = humidity (%, may be null).
  const MOODS = [
    { when: (t) => t < COMFORT.tempMin - 2, text: "Brrr. Hoodie weather — maybe close the windows?" },
    { when: (t) => t < COMFORT.tempMin, text: "A bit chilly. Hot coffee recommended. ☕" },
    { when: (t) => t > COMFORT.tempMax + 2, text: "It's a sauna in here. Windows open, everyone! 🥵" },
    { when: (t) => t > COMFORT.tempMax, text: "Getting warm — maybe open a window." },
    { when: (t, h) => h != null && h < 30, text: "Desert mode: very dry air. Grab some water. 💧" },
    { when: (t, h) => h != null && h < COMFORT.humMin, text: "A little dry. Stay hydrated!" },
    { when: (t, h) => h != null && h > COMFORT.humMax, text: "Pretty humid. Time for some fresh air." },
    { when: () => true, text: "Perfect office climate — good time to focus. ✨" },
  ];

  // Compare what is displayed: temperature to 0.1 °C, humidity to 1 %.
  const roundT = (t) => (t == null ? null : Math.round(t * 10) / 10);
  const roundH = (h) => (h == null ? null : Math.round(h));

  function state(t, h) {
    t = roundT(t);
    h = roundH(h);
    if (t == null) return null;
    if (t < COMFORT.tempMin || t > COMFORT.tempMax) return "temp";
    if (h != null && (h < COMFORT.humMin || h > COMFORT.humMax)) return "air";
    return "ok";
  }

  function statusText(t, h) {
    t = roundT(t);
    h = roundH(h);
    if (t == null) return "No readings from this sensor yet.";
    return MOODS.find((m) => m.when(t, h)).text;
  }

  // ---- Tiles ----------------------------------------------------------------
  function buildTiles() {
    const box = $("tiles");
    for (const s of sensors) {
      const tile = el("div", "card tile");
      tile.style.setProperty("--dev", s.color);
      const name = el("div", "tile-name", s.label);
      if (s.floor) name.append(el("span", "tile-floor", s.floor));
      const values = el("div", "tile-values");
      const temp = el("span", "tile-temp", "–");
      const hum = el("span", "tile-hum", "–");
      const abs = el("span", "tile-abs");
      values.append(temp, hum, abs);
      const status = el("div", "tile-status", "Loading…");
      const tempScale = buildScale("Temperature", SCALE.temp, COMFORT.tempMin, COMFORT.tempMax, "°");
      const humScale = buildScale("Humidity", SCALE.hum, COMFORT.humMin, COMFORT.humMax, " %");
      const seen = el("div", "tile-seen muted");
      tile.append(name, values, status, tempScale.root, humScale.root, seen);
      box.append(tile);
      s.tile = { root: tile, temp, hum, abs, status, tempScale, humScale, seen };
    }
  }

  function buildScale(label, range, lo, hi, unit) {
    const pos = (v) => clamp01((v - range[0]) / (range[1] - range[0])) * 100 + "%";
    const root = el("div", "scale-row");
    const bar = el("div", "scale");
    const band = el("div", "scale-band");
    band.style.left = pos(lo);
    band.style.width = ((hi - lo) / (range[1] - range[0])) * 100 + "%";
    const dot = el("div", "scale-dot");
    dot.hidden = true;
    bar.append(band, dot);
    const ends = el("div", "scale-ends");
    ends.append(el("span", null, range[0] + unit), el("span", null, label + " " + lo + "–" + hi + unit), el("span", null, range[1] + unit));
    root.append(bar, ends);
    return {
      root,
      set(v) {
        dot.hidden = v == null;
        if (v != null) dot.style.left = pos(v);
      },
    };
  }

  async function loadLatest() {
    await Promise.all(
      sensors.map(async (s) => {
        s.latest = await s.api.latest().catch(() => null);
      }),
    );
    for (const s of sensors) {
      const l = s.latest;
      const t = l && l.temperature;
      const h = l && l.humidity;
      s.tile.temp.textContent = fmt(t, 1) + "°";
      s.tile.hum.textContent = h == null ? "" : fmt(h, 0) + " %";
      const ah = wtt.absHumidity(t, h);
      s.tile.abs.textContent = ah == null ? "" : fmt(ah, 1) + " g/m³";
      s.tile.status.textContent = statusText(t, h);
      s.tile.tempScale.set(t);
      s.tile.humScale.set(h);
    }
    renderUpdated();
  }

  function renderUpdated() {
    let newest = null;
    for (const s of sensors) {
      const ts = s.latest ? s.latest.ts : null;
      const offline = ts == null || nowSec() - ts > OFFLINE_AFTER;
      s.tile.root.classList.toggle("offline", offline);
      if (ts == null) {
        s.tile.seen.textContent = "No data yet";
      } else if (offline) {
        s.tile.seen.textContent = "Offline since " + new Date(ts * 1000).toLocaleString([], { weekday: "short", hour: "2-digit", minute: "2-digit" });
      } else {
        s.tile.seen.textContent = "";
      }
      if (ts != null && (newest == null || ts > newest)) newest = ts;
    }
    const u = $("updated");
    if (newest == null) {
      u.textContent = "No data yet";
      return;
    }
    const sec = Math.max(0, nowSec() - newest);
    u.textContent = "Updated " + (sec < 90 ? sec + " s" : Math.round(sec / 60) + " min") + " ago";
  }

  function renderClock() {
    $("clock").textContent = new Date().toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" });
  }

  // ---- Comfort strips -------------------------------------------------------
  // Returns one state per office-hours block of the given day (null = no data, "future" = not yet).
  function blocksFor(points, dayStart) {
    const byTs = new Map(points.map((p) => [p.ts, p]));
    const from = dayStart + OFFICE_HOURS.from * 3600;
    const to = dayStart + OFFICE_HOURS.to * 3600;
    const out = [];
    for (let t = from; t < to; t += BLOCK) {
      if (t > nowSec()) {
        out.push("future");
        continue;
      }
      const p = byTs.get(t);
      out.push(p ? state(p.temperature, p.humidity) : null);
    }
    return out;
  }

  function share(blocks) {
    const known = blocks.filter((b) => b && b !== "future");
    return known.length ? Math.round((known.filter((b) => b === "ok").length / known.length) * 100) : null;
  }

  function strip(blocks, thin) {
    const s = el("div", "strip" + (thin ? " thin" : ""));
    s.style.gridTemplateColumns = "repeat(" + blocks.length + ", 1fr)";
    for (const b of blocks) {
      s.append(el("i", b ? "b-" + b : "b-none"));
    }
    return s;
  }

  function renderStrips(today, perSensor) {
    const box = $("strips");
    box.replaceChildren();
    const totals = $("comfort-totals");
    totals.replaceChildren();
    if (!isOfficeDay(today)) {
      box.append(el("div", "muted", "No office hours today."));
      return;
    }
    const axis = el("div", "strip-axis");
    for (let h = Math.ceil(OFFICE_HOURS.from); h < OFFICE_HOURS.to; h += 2) {
      const tick = el("span", null, String(h).padStart(2, "0") + ":00");
      tick.style.left = ((h - OFFICE_HOURS.from) / (OFFICE_HOURS.to - OFFICE_HOURS.from)) * 100 + "%";
      axis.append(tick);
    }
    for (const { s, blocks } of perSensor) {
      const pct = share(blocks);
      const row = el("div", "strip-row");
      const name = el("span", "strip-name", s.label);
      name.style.setProperty("--dev", s.color);
      row.append(name, strip(blocks));
      box.append(row);
      const t = el("span", "total");
      t.append(el("b", null, pct == null ? "–" : pct + " %"), document.createTextNode(" " + s.label));
      totals.append(t);
    }
    const axisRow = el("div", "strip-row");
    axisRow.append(el("span"), axis);
    box.append(axisRow);
  }

  function renderStripLegend() {
    const box = $("strip-legend");
    for (const [state, label] of Object.entries(STATES)) {
      box.append(el("span", "key b-" + state, label));
    }
  }

  // ---- Today ----------------------------------------------------------------
  async function loadDay() {
    const today = midnight(0);
    const res = await Promise.all(sensors.map((s) => s.api.samples({ from: today, to: nowSec(), step: 300 }).catch(() => null)));
    dayData = { today, points: res.map((r) => withAbs(r ? r.points : [])) };
    renderStrips(
      today,
      sensors.map((s, i) => ({ s, blocks: blocksFor(toBlocks(dayData.points[i]), today) })),
    );
    drawCharts();
  }

  function withAbs(points) {
    points.forEach((p) => (p.abs_humidity = wtt.absHumidity(p.temperature, p.humidity)));
    return points;
  }

  // Averages 5-minute points into BLOCK points, like the server does with step=BLOCK.
  function toBlocks(points) {
    const groups = new Map();
    for (const p of points) {
      const ts = p.ts - (p.ts % BLOCK);
      if (!groups.has(ts)) groups.set(ts, []);
      groups.get(ts).push(p);
    }
    const avg = (vals) => (vals.length ? vals.reduce((a, b) => a + b, 0) / vals.length : null);
    return [...groups].map(([ts, ps]) => {
      const temperature = avg(ps.map((p) => p.temperature));
      const humidity = avg(ps.map((p) => p.humidity).filter((h) => h != null));
      return { ts, temperature, humidity, abs_humidity: wtt.absHumidity(temperature, humidity) };
    });
  }

  function cssVar(name) {
    return getComputedStyle(document.documentElement).getPropertyValue(name).trim();
  }

  function officeHoursPlugin(days) {
    return {
      hooks: {
        drawClear: (u) => {
          u.ctx.save();
          u.ctx.fillStyle = "rgba(14, 142, 233, 0.12)";
          for (const day of days) {
            if (!isOfficeDay(day)) continue;
            const x0 = u.valToPos(day + OFFICE_HOURS.from * 3600, "x", true);
            const x1 = u.valToPos(day + OFFICE_HOURS.to * 3600, "x", true);
            u.ctx.fillRect(x0, u.bbox.top, x1 - x0, u.bbox.height);
          }
          u.ctx.restore();
        },
      },
    };
  }

  function tooltipPlugin(unit, digits, tipTime) {
    let tip;
    return {
      hooks: {
        init: (u) => {
          tip = el("div", "chart-tip");
          tip.hidden = true;
          u.over.appendChild(tip);
        },
        setCursor: (u) => {
          const i = u.cursor.idx;
          const vals = sensors.map((s, k) => u.data[k + 1][i]);
          if (i == null || u.cursor.left < 0 || vals.every((v) => v == null)) {
            tip.hidden = true;
            return;
          }
          tip.innerHTML =
            `<div class="chart-tip-time">${tipTime(u.data[0][i])}</div>` +
            sensors
              .map((s, k) => (vals[k] == null ? "" : `<div><i style="background:${s.color}"></i>${s.label} <b>${vals[k].toFixed(digits)} ${unit}</b></div>`))
              .join("");
          tip.hidden = false;
          const left = u.cursor.left;
          const flip = left > u.over.clientWidth / 2;
          tip.style.left = flip ? "" : left + 12 + "px";
          tip.style.right = flip ? u.over.clientWidth - left + 12 + "px" : "";
          tip.style.top = "4px";
        },
      },
    };
  }

  function chartWidth() {
    return Math.max(260, $("chart-temp").clientWidth);
  }

  function drawCharts() {
    while (charts.length) charts.pop().destroy();
    if (!dayData) return;
    const today = dayData.today;
    const week = view === "week";
    const month = view === "month";
    if ((week && !weekPoints) || (month && !monthPoints)) return;
    const pastDays = month ? 30 : week ? 7 : 0;
    const step = month ? 3600 : week ? BLOCK : 300;
    const from = midnight(-pastDays);
    const to = today + DAY;
    const points = month ? monthPoints : week ? weekPoints.map((pts, i) => pts.concat(toBlocks(dayData.points[i]))) : dayData.points;
    const days = [];
    for (let d = -pastDays; d <= 0; d++) days.push(midnight(d));
    const xs = [];
    for (let t = from; t < to; t += step) xs.push(t);
    const multiDay = pastDays > 0;
    const mondays = days.filter((d) => new Date(d * 1000).getDay() === 1);
    const tipTime = multiDay ? (ts) => dayOf(ts) + " " + timeOf(ts) : timeOf;
    const xValues = multiDay ? (u, ticks) => ticks.map((t) => dayOf(t)) : (u, ticks) => ticks.map((t) => timeOf(t));
    const series = (key) =>
      points.map((pts) => {
        const m = new Map(pts.map((p) => [p.ts, p[key]]));
        return xs.map((t) => (m.has(t) ? m.get(t) : null));
      });

    const axis = { stroke: cssVar("--muted"), grid: { stroke: cssVar("--border") }, ticks: { stroke: cssVar("--border") } };
    const make = (target, key, unit, digits, fallback, pad, height, clampTo) => {
      const data = series(key);
      const opts = {
        width: chartWidth(),
        height,
        legend: { show: false },
        cursor: { sync: { key: "tv-today" }, drag: { x: false, y: false }, points: { size: 7 } },
        plugins: [officeHoursPlugin(days), tooltipPlugin(unit, digits, tipTime)],
        scales: {
          x: { time: true, range: [from, to] },
          y: {
            range: (u, dmin, dmax) => {
              let a = (dmin == null ? fallback[0] : dmin) - pad;
              let b = (dmax == null ? fallback[1] : dmax) + pad;
              if (clampTo) {
                a = Math.max(clampTo[0], a);
                b = Math.min(clampTo[1], b);
              }
              return [Math.floor(a), Math.ceil(b)];
            },
          },
        },
        axes: [
          Object.assign({ values: xValues }, multiDay ? { splits: () => (month ? mondays : days) } : {}, axis),
          Object.assign({ size: 64, values: (u, ticks) => ticks.map((t) => t + unit) }, axis),
        ],
        series: [{}].concat(sensors.map((s) => ({ label: s.label, stroke: s.color, width: key === "temperature" ? 2.5 : 2 }))),
      };
      charts.push(new uPlot(opts, [xs].concat(data), $(target)));
    };
    make("chart-temp", "temperature", "°", 1, [COMFORT.tempMin, COMFORT.tempMax], 1, 220);
    make("chart-hum", "humidity", "%", 0, [COMFORT.humMin, COMFORT.humMax], 5, 160, [0, 100]);
    make("chart-abs", "abs_humidity", " g/m³", 1, [6, 10], 0.5, 160);
  }

  function initChartViews() {
    const buttons = $("chart-views").querySelectorAll("button");
    for (const b of buttons) {
      b.addEventListener("click", () => {
        view = b.dataset.view;
        buttons.forEach((x) => x.setAttribute("aria-pressed", String(x === b)));
        drawCharts();
        if (view === "month" && !monthPoints) safe(loadMonth)();
      });
    }
  }

  function renderChartLegend() {
    const box = $("chart-legend");
    for (const s of sensors) {
      const key = el("span", "key", s.label);
      key.style.setProperty("--k", s.color);
      box.append(key);
    }
    box.append(el("span", "key key-hours", "Office hours"));
  }

  // ---- Past days --------------------------------------------------------------
  async function loadWeek() {
    // The last PAST_DAYS office days before today, newest first.
    const days = [];
    for (let i = 1; days.length < PAST_DAYS && i <= 31; i++) {
      const start = midnight(-i);
      if (isOfficeDay(start)) days.push(start);
    }
    const from = Math.min(days[days.length - 1], midnight(-7)); // also covers the "Last 7 days" chart
    const to = midnight(0);
    const res = await Promise.all(sensors.map((s) => s.api.samples({ from, to, step: BLOCK }).catch(() => null)));
    weekPoints = res.map((r) => withAbs(r ? r.points : []));
    if (view === "week") drawCharts();
    if (view === "month") await loadMonth();
    else monthPoints = null; // reloaded when the 30-day view is opened again
    const box = $("week");
    box.replaceChildren();
    for (const start of days) {
      const row = el("div", "week-row");
      const name = el("span", "week-day", new Date(start * 1000).toLocaleDateString([], { weekday: "short", day: "numeric", month: "numeric" }));
      const stack = el("div", "week-stack");
      const pcts = el("div", "week-pcts");
      sensors.forEach((s, i) => {
        const blocks = blocksFor(res[i] ? res[i].points : [], start);
        stack.append(strip(blocks, true));
        const p = share(blocks);
        const pe = el("span", null, p == null ? "–" : p + " %");
        pe.title = s.label;
        pe.style.setProperty("--dev", s.color);
        pcts.append(pe);
      });
      row.append(name, stack, pcts);
      box.append(row);
    }
  }

  async function loadMonth() {
    const res = await Promise.all(sensors.map((s) => s.api.samples({ from: midnight(-30), to: nowSec(), step: 3600 }).catch(() => null)));
    monthPoints = res.map((r) => withAbs(r ? r.points : []));
    if (view === "month") drawCharts();
  }

  async function loadSession() {
    const s = await wtt.session().catch(() => null);
    $("login").hidden = !!(s && s.logged_in);
    $("login").href = "/login?next=" + encodeURIComponent(location.pathname);
  }

  const safe = (fn) => () => fn().catch((err) => console.error(err));

  let resizeTimer;
  window.addEventListener("resize", () => {
    clearTimeout(resizeTimer);
    resizeTimer = setTimeout(() => charts.forEach((c) => c.setSize({ width: chartWidth(), height: c.height })), 150);
  });
  window.matchMedia("(prefers-color-scheme: dark)").addEventListener("change", drawCharts);

  buildTiles();
  renderStripLegend();
  renderChartLegend();
  initChartViews();
  renderClock();
  safe(loadSession)();
  safe(loadLatest)();
  safe(loadDay)();
  safe(loadWeek)();
  setInterval(safe(loadLatest), 60 * 1000);
  setInterval(safe(loadDay), 5 * 60 * 1000);
  setInterval(safe(loadWeek), 15 * 60 * 1000);
  setInterval(() => {
    renderUpdated();
    renderClock();
  }, 1000);
})();
