(function () {
  "use strict";

  function toLogin() {
    window.location.href = "/login?next=" + encodeURIComponent(location.pathname + location.search);
  }

  // get fetches JSON. With soft set, 401 and 404 resolve to null instead of redirecting.
  async function get(url, soft) {
    const res = await fetch(url, { credentials: "same-origin", headers: { Accept: "application/json" } });
    if (soft && (res.status === 401 || res.status === 404)) return null;
    if (res.status === 401) {
      toLogin();
      throw new Error("unauthorized");
    }
    if (!res.ok) throw new Error(url + ": HTTP " + res.status);
    return res.json();
  }

  function now() {
    return Math.floor(Date.now() / 1000);
  }

  function of(id) {
    const base = "/api/devices/" + encodeURIComponent(id);
    return {
      device: () => get(base, true),
      latest: () => get(base + "/latest", true),
      samples({ from, to, step } = {}) {
        const q = new URLSearchParams({ from: String(from), to: String(to ?? now()) });
        if (step) q.set("step", String(step));
        return get(base + "/samples?" + q, true);
      },
      range(hoursBack, step) {
        const to = now();
        return this.samples({ from: to - Math.round(hoursBack * 3600), to, step });
      },
    };
  }

  // absHumidity returns the water vapour density in g/m³ for a temperature in °C and a
  // relative humidity in % (Magnus formula), or null when humidity is missing.
  function absHumidity(temperature, humidity) {
    if (temperature == null || humidity == null) return null;
    const saturation = 6.112 * Math.exp((17.67 * temperature) / (temperature + 243.5)); // hPa
    return (saturation * humidity * 2.1674) / (273.15 + temperature);
  }

  window.wtt = {
    absHumidity,
    dashboards: () => get("/api/dashboards"),
    session: () => get("/api/session"),
    me: () => get("/api/me"),
    of,
  };
})();
