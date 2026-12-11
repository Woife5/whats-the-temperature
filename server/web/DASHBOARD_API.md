# Writing a custom dashboard

Every device already has a standard view at `https://<domain>/device/<id>/`. A custom dashboard is a separate page that can show any devices you like, e.g. two rooms side by side. It is plain HTML/CSS/JS: no build step, no CDN, no frameworks pulled from the internet.

## Directory contract

```
server/web/dashboards/<name>/
├── index.html       # served at /d/<name>/
└── ...              # any other assets, served at /d/<name>/<file>
```

- The folder name is the URL. It must match `[a-z0-9-]{2,32}` and contain an `index.html`, otherwise it is ignored.
- Reference your own files with **relative** paths (`app.js`, `style.css`).
- Ask the owner for the ids of the devices you want to show (e.g. `wtt-a3f9`).
- Shared files you may use: `/api.js` (fetch helper), `/style.css` (base styles, dark/light), `/lib/uPlot.iife.min.js` and `/lib/uPlot.min.css` (charts, [uPlot docs](https://github.com/leeoniya/uPlot)).
- Every page is served with this Content-Security-Policy:

  ```
  default-src 'self'; img-src 'self' data:; style-src 'self' 'unsafe-inline'
  ```

  So: **no inline `<script>`**, no `onclick="..."` attributes, no `eval`/`new Function`, no external scripts, fonts, images or API calls. Inline `style` attributes and `<style>` blocks are fine. Put JavaScript in separate files.

## Who can see what

There are two independent flags:

- **Dashboard public:** an empty file named `PUBLIC` in your folder (`server/web/dashboards/<name>/PUBLIC`) makes the page itself (`/d/<name>/…`) load without login. Without it the page needs a session. The file is never served. Adding or removing it needs the owner's approval in the PR.
- **Device public:** set by the owner via CLI; the device's data and standard view load without login.

A public dashboard does **not** make data public. Every data call is checked against the device's own flag, so a private device on a public dashboard returns `401` to visitors who aren't logged in.

## API

The browser sends the session cookie automatically. Timestamps are unix seconds.

| Request | Response |
| --- | --- |
| `GET /api/devices/<id>` | `{"id":"wtt-a3f9","name":"Wolfgang's office","last_seen_at":1762700000,"online":true,"public":false,"logged_in":true}` |
| `GET /api/devices/<id>/latest` | `{"ts":1762700000,"temperature":22.4,"humidity":47.2,"abs_humidity":9.37,"rssi":-61}` or `404 {"error":"no_data"}` |
| `GET /api/devices/<id>/samples?from=&to=&step=` | `{"from":…,"to":…,"step":300,"points":[{"ts":…,"temperature":22.4,"humidity":47.2,"abs_humidity":9.37}, …]}` |
| `GET /api/dashboards` | `[{"name":"alice","public":true}, …]` (login required) |
| `GET /api/session` | `{"logged_in":false}` (always allowed) |

- `online` means a sample arrived within the last 180 s.
- `humidity` can be `null` (sensor missing). `temperature` is always present.
- `abs_humidity` is the absolute humidity in g/m³, calculated by the server from `temperature` and `humidity` (`null` when `humidity` is). For bucketed samples it is calculated from the bucket averages.
- `samples`: `from < to` is required. `step` absent or ≤ 60 returns raw rows (one per minute); larger values return averages per `step`-second bucket. Points are ascending by `ts`; gaps mean no data.
- **Limit: at most 10 000 points per response**, otherwise `400`. Pick a `step` so that `(to - from) / max(step, 60) ≤ 10000` (e.g. 30 days need `step ≥ 300`).
- Private and unknown devices look the same without login (`401`).

### `/api.js`

Include `<script src="/api.js" defer></script>` and use `window.wtt`:

```js
const kitchen = wtt.of("wtt-a3f9");
await kitchen.device();                      // device info
await kitchen.latest();                      // latest sample
await kitchen.samples({ from, to, step });   // `to` defaults to now
await kitchen.range(24, 300);                // last 24 h, 5-min averages
await wtt.session();                         // {logged_in}
await wtt.me();                              // {username, admin} (login required)
await wtt.dashboards();                      // all dashboards (login required)
```

- `wtt.of(id)` helpers return **`null`** on `401`, `404` or `no_data`, so a private device just shows as "–" for visitors instead of redirecting them. Other errors throw.
- `wtt.dashboards()` redirects to `/login` on `401`.
- On a public dashboard, use `wtt.session()` to show a link to `/login?next=…` for visitors who aren't logged in.

## Minimal example

`dashboards/alice/index.html`:

```html
<!doctype html>
<html lang="en">
<head>
  <meta charset="utf-8">
  <meta name="viewport" content="width=device-width, initial-scale=1">
  <title>Alice's rooms</title>
  <link rel="stylesheet" href="/style.css">
  <script src="/api.js" defer></script>
  <script src="app.js" defer></script>
</head>
<body>
  <main>
    <h1>Alice's rooms</h1>
    <p>Living room: <strong id="living">–</strong></p>
    <p>Bedroom: <strong id="bedroom">–</strong></p>
  </main>
</body>
</html>
```

`dashboards/alice/app.js`:

```js
(async () => {
  for (const [el, id] of [["living", "wtt-b71c"], ["bedroom", "wtt-c2d4"]]) {
    const l = await wtt.of(id).latest();
    document.getElementById(el).textContent = l ? l.temperature.toFixed(1) + " °C" : "–";
  }
})();
```

## Local development

```sh
cd server
export WTT_DEV=true WTT_DB_PATH=./dev.db
go run ./cmd/wtt device create --id wtt-b71c --name "Living room"
go run ./cmd/wtt user create --username alice        # prints a password
go run ./cmd/wtt samples seed --device wtt-b71c --days 7
go run ./cmd/wtt serve
```

Open `http://localhost:8080`, log in, go to `/d/alice/`. Dashboards are embedded in the binary, so restart `serve` after editing files. `wtt dashboard list` shows all dashboards and whether they are public.

## Getting it live

1. Open a pull request that **only touches your own folder** `server/web/dashboards/<name>/`. PRs changing anything else (including other dashboards or shared files) will not be merged.
2. The owner reviews and merges it. A `PUBLIC` file is only merged if the owner agrees to make the page public.
3. It goes live with the next deploy.
