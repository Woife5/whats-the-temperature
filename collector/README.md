# Collector

ESP8266 firmware that measures temperature and humidity and POSTs a signed sample to the server every 60 s (plain HTTP, HMAC-SHA256 over the body, see `PLAN.md` §4.2). WiFi is only switched on for the upload, so the board doesn't warm up the sensor.

## Parts

- Wemos D1 mini (ESP8266) + USB power supply (always on)
- GY-21 (HTU21D/SHT21) temperature/humidity module
- Enclosure (see below)

## Wiring

| From      | To  |
| --------- | --- |
| GY-21 VIN | 3V3 |
| GY-21 GND | GND |
| GY-21 SDA | D2  |
| GY-21 SCL | D1  |

## Enclosure

3D-printed, TBD after the prototype. A small vented case; keep the GY-21 a few cm away from (ideally below) the D1 mini, since the ESP8266 warms slightly.

Placement (tell friends): at table height, away from radiators, windows, direct sun and electronics.

## Build, flash, monitor

Needs [PlatformIO](https://platformio.org/) and `include/secrets.h` (the build fails with a clear error without it).

```sh
pio run                    # build
pio run -t upload          # flash over USB
pio device monitor         # serial log, 115200 baud
```

## Provisioning a device (owner)

1. On the server: `wtt device create --id wtt-a3f9 --name "Alice's room"`. It prints the `DEVICE_ID`/`DEVICE_SECRET` defines.
2. `cp include/secrets.h.example include/secrets.h`, paste the defines, set `API_HOST` (and `API_PORT` if not 80), and fill `WIFI_NETWORKS`: the friend's network first, the owner's guest network last.
3. Flash. Keep a copy of that `secrets.h` per device outside the repo (`include/secrets.h` is gitignored).
4. Hand over. Values are correct from the first minute.

## LED (for friends)

| LED                            | Meaning                                    |
| ------------------------------ | ------------------------------------------ |
| Slow blink (1 s)               | No WiFi found (retries every minute)       |
| Off                            | All good                                   |
| Double blink per minute        | Connected, but uploads (or sensor) failing |

The device restarts by itself after repeated failures and once a day. Unplugging it is always safe.

**If your WiFi changes (new router, SSID or password), tell the owner.** The WiFi is compiled into the firmware, so the device has to be reflashed.

## Testing against a laptop

Run the server locally (`WTT_DEV=true WTT_DB_PATH=./dev.db go run ./cmd/wtt serve` in `server/`), create the device in that DB, and set `API_HOST` to the laptop's LAN IP and `API_PORT` to `8080`. The serial monitor shows every sample body and the upload result (never the secret or the signature).
