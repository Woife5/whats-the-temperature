# What's the Temperature — Plan

## 1. Goal

About 10–15 ESP8266 "collectors", one per friend, each measuring temperature and humidity in that person's room and posting a sample every 60 s to a small self-hosted Go server. All friends can log in and see every room's dashboard; nobody outside the group can. Friends may contribute a custom dashboard (HTML/CSS/JS) via pull request.

Load is tiny. Maintainability, ease of use and easy extension (new sensors, new dashboards) matter more than performance.

### Decisions

- **One device per friend**, addressed by its fixed id with an automatic standard view: `https://<domain>/device/wtt-a3f9/`.
- **Viewer auth: one login per friend** (username + password, set by the owner via CLI), long-lived session cookie. Every logged-in user sees every device. No roles, no per-device permissions.
- **Public flags:** devices have a public flag (CLI); a dashboard is public if its folder contains a `PUBLIC` file. A public device's view and data work without login; a public dashboard only makes the page public, its data still follows each device's flag. Unknown and private devices/dashboards look the same without a session.
- **Device auth: HMAC-SHA256 over the request body**, keyed with a per-device ingest secret compiled into the firmware. The secret never travels. The **server stamps each sample with its own clock on receipt**, so the device needs no NTP.
- **Device transport: plain HTTP.** TLS on the ESP8266 is not worth the heap and trust-anchor trouble for room temperatures. Readings are tamper-proof but not confidential on the wire, and could be replayed. Accepted. Everything else is HTTPS-only (§4.3).
- **One container, one SQLite file.** nginx-proxy serves the host on HTTP and HTTPS (`HTTPS_METHOD=noredirect`), both forwarded to the same app.
- **Custom dashboards live in the repo**, one folder each, served at `/d/<folder>/`, decoupled from devices (a dashboard can show any devices). Friends open PRs; the owner reviews that they only touch their own directory. Merged dashboards go live with the next image build/deploy.
- **Storage: SQLite**, versioned migrations applied at startup.
- **Frontend: vanilla HTML/CSS/JS**, no build step, no CDN; vendored uPlot; everything embedded in the Go binary.
- **WiFi compiled in** at flash time: the friend's network plus the owner's guest network as fallback. Changing WiFi = reflash.
- **Devices are USB-powered and always on.** No deep sleep.
- **Further sensors** (e.g. a real CO₂ sensor like the SCD41) can be added later: a nullable column, a JSON field and a dashboard tile.
- **Admin via CLI** run inside the container over SSH (§7), plus an admin web area at `/admin/` for users with the admin flag (bootstrap the first admin via CLI).
- **Out of scope (v1):** runtime WiFi provisioning, offline buffering, OTA, alerts, rate limiting (except login), TLS on the device, replay protection, self-service password reset.

---

## 2. Repository layout

Delete `api/` (Rust prototype, nothing to keep).

```
.
├── README.md                 # overview, quickstart, deployment, admin ops
├── PLAN.md
├── Dockerfile                # Go build -> distroless, non-root, /data owned by that user
├── docker-compose.yml
├── .env.example              # DOMAIN, PROXY_NETWORK
├── scripts/sign.sh           # sign + curl a sample body (openssl), for testing without firmware
├── server/                   # Go module
│   ├── cmd/wtt/              # single binary: serve + admin subcommands
│   ├── internal/             # config, store (+ migrations), auth, http handlers, hmac
│   └── web/                  # embedded frontend
│       ├── login.html, index.html   # login page, landing page (dashboards)
│       ├── admin/            # admin area: device overview + device/user management
│       ├── api.js            # tiny fetch helper shared by all dashboards
│       ├── lib/              # vendored uPlot
│       ├── device/           # standard device view, served at /device/<id>/
│       ├── dashboards/<name>/ # custom dashboards: index.html + assets, served at /d/<name>/
│       └── DASHBOARD_API.md  # the contract friends code against
└── collector/                # PlatformIO project (Wemos D1 mini)
    ├── include/secrets.h.example
    ├── src/
    └── README.md             # wiring, enclosure, flashing, provisioning, LED meanings
```

---

## 3. Data model

```sql
CREATE TABLE devices (
  id            TEXT PRIMARY KEY,      -- e.g. "wtt-a3f9", fixed, compiled into firmware
  name          TEXT NOT NULL,         -- "Wolfgang's office", changeable
  ingest_secret TEXT NOT NULL,
  fw_version    TEXT,                  -- from the last sample
  last_seen_at  INTEGER,               -- unix seconds
  public        INTEGER NOT NULL DEFAULT 0,  -- 1 = view + data without login
  created_at    INTEGER NOT NULL
);

CREATE TABLE samples (
  device_id   TEXT NOT NULL REFERENCES devices(id) ON DELETE CASCADE,
  ts          INTEGER NOT NULL,        -- unix seconds, server receipt time
  temperature REAL NOT NULL,           -- °C
  humidity    REAL,                    -- %RH
  rssi        INTEGER,                 -- dBm
  PRIMARY KEY (device_id, ts)
) WITHOUT ROWID;

CREATE TABLE users (
  username      TEXT PRIMARY KEY,
  password_hash TEXT NOT NULL,         -- PBKDF2-SHA256, salted (stdlib crypto/pbkdf2)
  created_at    INTEGER NOT NULL
);

CREATE TABLE sessions (
  id_hash    TEXT PRIMARY KEY,         -- SHA-256 of the random cookie value
  username   TEXT NOT NULL REFERENCES users(username) ON DELETE CASCADE,
  expires_at INTEGER NOT NULL
);
```

- **Migrations:** numbered SQL steps embedded in the binary, tracked via `PRAGMA user_version`, applied at startup. A new sensor = a new migration adding a nullable column.
- Ingest secrets are plaintext (needed for HMAC); the database file is the trust boundary. Passwords and session ids are only stored hashed.
- WAL mode and `busy_timeout`, so the server and an occasional CLI invocation can share the file.
- Retention: raw 1-minute samples are kept for a year, then replaced by 5-minute averages (daily background job, or `wtt samples compact`). Expired sessions are deleted at startup.

---

## 4. Server

### 4.1 Config

| Env           | Default        |                                                          |
| ------------- | -------------- | -------------------------------------------------------- |
| `WTT_LISTEN`  | `:8080`        |                                                          |
| `WTT_DB_PATH` | `/data/wtt.db` |                                                          |
| `WTT_DEV`     | `false`        | local dev over plain HTTP: no redirect, no `Secure` flag |

### 4.2 Ingest (the only unauthenticated data route)

```
POST /api/v1/ingest
Content-Type: application/json
X-Device-Id:  wtt-a3f9
X-Signature:  lowercase hex HMAC-SHA256(key = ingest_secret, msg = raw body bytes)

{"temperature":22.41,"humidity":47.2,"rssi":-61,"fw":"1.0.0"}
```

- Allowed over HTTP and HTTPS. Never returns data: only `204` or an error.
- Body limit 1 KiB → `413`. Unknown device or bad signature → identical `401`; constant-time compare.
- Only `temperature` is required. Range checks (temperature [-40, 85], humidity [0, 100], rssi [-127, 0]) → `400 {"error":"validation","field":...}`. Unknown fields are ignored (lets newer firmware talk to older servers).
- Insert with `ts = now` (duplicate `(device_id, ts)` ignored), update `last_seen_at` and `fw_version` → `204`.

### 4.3 Login and HTTP/HTTPS rules

nginx-proxy forwards HTTP and HTTPS to the same app; the app sees the scheme in `X-Forwarded-Proto` (trustworthy because nginx-proxy runs with `TRUST_DOWNSTREAM_PROXY=false`, §7).

- **Everything requires a session** except `POST /api/v1/ingest`, `GET /healthz`, `GET /login`, `POST /login`, the static assets of the login page, `/api.js`, `/lib/*`, `/api/session`, public devices' `/device/<id>/…` and `/api/devices/<id>/…`, and public dashboards' `/d/<name>/…`. Missing/invalid session: API → `401`, pages → redirect to `/login`. This check is the actual protection, independent of the scheme.
- **HTTP requests** to anything other than ingest and healthz → `301` to HTTPS. `POST /login` over HTTP is rejected.
- **Session cookie:** random 32 bytes, `HttpOnly; Secure; SameSite=Lax; Path=/`, valid 1 year. Because of `Secure` the browser never sends it over HTTP, so no HTTP request is ever authenticated.
- **Login:** form on `/login`, password checked against the PBKDF2 hash. Failed attempts are throttled in memory per username and per IP (e.g. 5 per 15 min). `POST /logout` deletes the session. State-changing POSTs check the `Origin` header.
- **Headers everywhere:** `Content-Security-Policy: default-src 'self'; img-src 'self' data:; style-src 'self' 'unsafe-inline'`, `X-Content-Type-Options: nosniff`, `X-Frame-Options: DENY`, `Referrer-Policy: same-origin`; `Strict-Transport-Security` on HTTPS (nginx-proxy disables its own in `noredirect` mode); `Cache-Control: no-store` on authenticated responses. No inline scripts in dashboards.

### 4.4 View API and dashboards

```
GET /                               -> landing page: hello, dashboards, admin link     (session)
GET /api/me                         -> {"username","admin"}                             (session)
GET /api/dashboards                 -> [{"name","public"}]                              (session)
GET /api/session                    -> {"logged_in"}                                    (always)
GET /device/<id>/[<asset>]          -> standard device view                  (session or public device)
GET /api/devices/<id>               -> {"id","name","last_seen_at","online","public","logged_in"}
GET /api/devices/<id>/latest        -> {"ts","temperature","humidity","rssi"} | 404 {"error":"no_data"}
GET /api/devices/<id>/samples?from=&to=&step=
                                    -> {"from","to","step","points":[{"ts","temperature","humidity"},...]}
GET /d/<name>/[<asset>]             -> files of web/dashboards/<name>/       (session or public dashboard)
GET /api.js, /lib/**                -> shared static assets
```

Admin routes (admin flag required, checked on every request; logged out → `401`/login redirect, logged-in non-admins → `404` like an unknown route). Every action logs one `admin action` line with actor, action and target, never secrets:

```
GET  /admin/[<asset>]                                     -> admin page
GET  /api/admin/devices                                   -> [{"id","name","last_seen_at","online","latest","public","fw","created_at"}]
POST /api/admin/devices {"id","name","public"}            -> 201 device + "secret" (shown once)
PATCH /api/admin/devices/<id> {"name"?,"public"?}         -> device
DELETE /api/admin/devices/<id>                            -> 204
GET|DELETE /api/admin/devices/<id>/samples?from=&to=      -> {"count","first","last"} | {"deleted"}   ([from,to), unix s)
GET  /api/admin/users                                     -> [{"username","admin","created_at"}]
POST /api/admin/users {"username","admin"}                -> 201 {"username","password"} (shown once)
PATCH /api/admin/users/<u> {"admin"}                      -> {"username","admin"} | 409 {"error":"last_admin"}
DELETE /api/admin/users/<u>                               -> 204 | 409 {"error":"last_admin"}
POST /api/admin/users/<u>/reset-password                  -> {"username","password"}
POST /api/admin/users/<u>/logout                          -> {"deleted"}
```

- `online` = seen within 180 s. Unknown device/dashboard with a session → `404`; without a session identical to a private one (`401` / redirect to login).
- `samples`: `from < to`; at most 10 000 points per response, else `400`. `step` absent or ≤ 60 → raw rows; larger → averages per `step`-second bucket (done in Go). Ascending by `ts`.
- **Dashboards:** every `web/dashboards/<name>/` with `index.html` and a name matching `[a-z0-9-]{2,32}` is a dashboard; others are ignored. A `PUBLIC` file in the folder makes it public (never served); otherwise private.

### 4.5 CLI

```
wtt serve
wtt healthcheck                                          # for the compose healthcheck (distroless has no curl)

wtt device create --id wtt-a3f9 --name "Wolfgang's office"   # prints firmware #defines
wtt device list                                          # incl. last seen, fw
wtt device set-name --id wtt-a3f9 --name "Wolf's den"
wtt device set-public --id wtt-a3f9 --public true        # view + data without login
wtt device delete --id wtt-a3f9
wtt device rotate-secret --id wtt-a3f9                   # reflash required

wtt dashboard list                                       # embedded dashboards + public flag

wtt user create --username alice [--admin]               # prints a generated password
wtt user list
wtt user set-admin --username alice --admin true|false   # may remove the last admin (recovery)
wtt user set-password --username alice                   # prints a new generated password
wtt user logout-all --username alice                     # deletes all of alice's sessions
wtt user delete --username alice

wtt samples seed --device wtt-a3f9 --days 7              # dev only; refuses paths under /data
wtt backup <path>                                        # consistent copy while serving
```

All changes take effect immediately on the running server (same DB file).

### 4.6 Operational

- Structured request logging; never log secrets, passwords, session ids or signatures.
- Graceful shutdown on SIGTERM.
- Only dependency: `modernc.org/sqlite` (no cgo). Stdlib `net/http` routing, stdlib crypto.

### 4.7 Tests

- Ingest: valid; wrong secret; tampered body; unknown device → same `401`; oversized → `413`; validation → `400`; missing optional fields accepted.
- Store: migrations on empty and on existing DB; duplicate sample ignored; bucket averaging on a fixed dataset; cascade deletes.
- Auth: every registered route without a session → `401`/redirect, except the allow-list in §4.3; login over HTTP rejected; wrong password → no cookie; throttling kicks in; logout and `logout-all` invalidate sessions; expired session rejected; cookie always has `Secure`, `HttpOnly`, `SameSite`.
- HTTP end to end: ingest → `latest`/`samples`; ingest never returns sample data; HTTP → `301` except ingest/healthz; public/private/unknown devices and dashboards behave as in §4.4; dashboard folders not served directly.

---

## 5. Frontend

- **Login page** and **landing page** (`/`): "Hi <username>", list of dashboards, logout button, link to `/admin/` for admins.
- **Admin area** (`/admin/`, admins only): one tile per device with name, online badge and current values, linking to `/device/<id>/`; device management (create, rename, public, delete a UTC sample range with preview, delete) and user management (create, reset password, log out everywhere, admin flag, delete). Secrets and generated passwords are shown once. Rotating a device secret is CLI-only. The web never removes the last admin.
- **`api.js`**: `wtt.dashboards()`, `wtt.session()`, `wtt.of(id)` → `device()`, `latest()`, `samples({from,to,step})`, `range(hoursBack, step)`; `of` returns `null` on 401/404.
- **Device view:** device name + online badge, two "now" tiles with "updated N s ago", ranges `1h / 24h / 7d / 30d` (raw / 300 / 1800 / 3600 s), two uPlot charts with shared x-axis, auto-refresh, empty state, link back to the overview (or "Log in" when not logged in). Dark/light via `prefers-color-scheme`. Works at 375 px.
- **`DASHBOARD_API.md`**: directory contract, JSON shapes, limits, local dev with `WTT_DEV=true` and `samples seed`, PR process (only touch your own directory; live after next deploy), a minimal example.

---

## 6. Collector firmware

### 6.1 Hardware

- Wemos D1 mini (ESP8266), USB powered.
- GY-21 (HTU21D/SHT21) on I2C (D2 = SDA, D1 = SCL, 3.3 V).
- **Enclosure (TBD, 3D-printed):** small vented case; keep the GY-21 a few cm away from (ideally below) the D1 mini, which warms slightly. Document the final layout in `collector/README.md`.
- Only output: on-board LED.

### 6.2 Configuration (`include/secrets.h`, gitignored)

`DEVICE_ID`, `DEVICE_SECRET`, `WIFI_NETWORKS` (SSID/password pairs, friend's first, owner's fallback last), `API_HOST`, optional `API_PORT` (default 80). Build fails clearly without `secrets.h`. The owner keeps one `secrets.h` per device outside the repo.

### 6.3 Behaviour

```
BOOT        serial log (incl. reset reason), sensors init, register WIFI_NETWORKS with ESP8266WiFiMulti, radio off
CYCLE       every 60 s:
              read GY-21 while the radio is off (skip cycle on NaN), clamp humidity to [0,100]
              radio on, connect (strongest known network wins, 15 s timeout; none -> skip cycle)
              build JSON with snprintf, sign the exact bytes (`experimental::crypto::SHA256::hmac` from the core's `Crypto.h`), POST
              204           -> failures = 0
              otherwise     -> up to 3 quick retries (within the cycle), then failures++
              radio off (keeps the ESP8266 from heating the sensor)
            failures >= 6 or uptime >= 24 h -> ESP.restart()
LED         slow blink = looking for WiFi; off = OK; double blink = uploads or sensor failing
```

- Nothing is buffered, so a restart is always safe.
- Serial prints state changes, readings and upload results; never the secret or signature.
- `API_HOST` can be a LAN IP and `API_PORT` 8080 for end-to-end tests against a laptop.

### 6.4 `collector/README.md`

Parts and wiring, enclosure layout, PlatformIO flash/monitor, provisioning (`wtt device create` → `secrets.h` → flash → hand over), placement advice, LED meanings for friends, "if your WiFi changes, tell the owner".

---

## 7. Deployment

- Existing VPS with Docker and nginx-proxy + acme-companion. This repo ships no proxy and publishes no host ports.
- **nginx-proxy (one-time):** set `TRUST_DOWNSTREAM_PROXY=false` on the proxy container, so clients cannot spoof `X-Forwarded-Proto`.
- **`docker-compose.yml`** (sketch):

  ```yaml
  services:
    wtt:
      build: .
      restart: unless-stopped
      expose: ["8080"]
      environment:
        VIRTUAL_HOST: ${DOMAIN}
        VIRTUAL_PORT: "8080"
        HTTPS_METHOD: noredirect      # HTTP (devices) and HTTPS (browsers) to the same app
        LETSENCRYPT_HOST: ${DOMAIN}
      volumes: ["wtt-data:/data"]
      networks: [proxy]
      healthcheck:
        test: ["CMD", "/wtt", "healthcheck"]
  volumes:
    wtt-data:
  networks:
    proxy:
      external: true
      name: ${PROXY_NETWORK}
  ```

- One DNS record. `.env`: `DOMAIN`, `PROXY_NETWORK`.
- **Admin:** SSH into the VPS, then `docker compose exec wtt /wtt <command>` (distroless has no shell; the binary is run directly). From the laptop as a one-liner: `ssh vps 'cd <dir> && docker compose exec -T wtt /wtt device list'`.
- **Backup:** `wtt backup /data/backup.db`, then `docker compose cp`. Restore: stop, replace DB (and `-wal`/`-shm`), start. Rolling back to 0.4.0 needs a backup from before the 0.5.0 upgrade: 0.4.0 refuses the schema version 2 database.
- **Local dev:** `WTT_DEV=true WTT_DB_PATH=./dev.db go run ./cmd/wtt serve` in `server/`, create a user with the CLI, browse `http://localhost:8080`.

---

## 8. Implementation order

Each step leaves the repo building and tests passing.

1. Delete `api/`; root `.gitignore` (`.env`, `*.db*`, `collector/include/secrets.h`, `.pio/`); README skeleton.
2. Server core: config, store + migrations, `serve` + `/healthz`, CLI `device *`, `samples seed`, `backup`; store tests.
3. Ingest + HMAC, tests, `scripts/sign.sh`.
4. Auth: users, sessions, login/logout, HTTP/HTTPS rules, CLI `user *`; auth tests.
5. View API, dashboards, static serving, headers; overview, `api.js`, device view; `DASHBOARD_API.md`.
6. Firmware against the local dev server; force failures and confirm restart/recovery; run overnight.
7. `Dockerfile`, `docker-compose.yml`, `.env.example`; deploy; verify (§9); point one real collector at the server.

---

## 9. Acceptance criteria

- `go vet ./... && go test ./...` clean; `pio run` succeeds with `secrets.h`, fails clearly without it.
- A fresh device with a known network uploads its first sample within 90 s of power-on; with no known network it blinks slowly and starts uploading once one appears, without a power cycle.
- One changed byte in a signed body → `401`, nothing stored.
- Server down ~10 min: device logs errors, restarts, resumes within ~90 s of the server returning.
- Without a session, no route returns sample data or dashboards (over HTTP or HTTPS); with a session, every device is visible.
- `curl -i http://<domain>/device/wtt-a3f9/` → `301` to HTTPS; `curl -i -X POST http://<domain>/api/v1/ingest` → `4xx` from `wtt`, not a redirect; `curl -i http://<domain>/device/wtt-a3f9/ -H 'X-Forwarded-Proto: https'` still → `301`.
- `wtt user create` / `device set-public` via `docker compose exec` take effect without a restart.
- `docker compose up -d` on an empty volume starts healthy with no manual steps.
- Overview and device view usable at 375 px without horizontal scrolling.
- Free heap on Serial does not trend down over 24 h.
