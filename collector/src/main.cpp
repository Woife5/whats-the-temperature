// What's the Temperature collector: GY-21 -> signed HTTP POST every 60 s.
// The radio is only on for the upload, so the board stays cool next to the sensor.
// Behaviour: see PLAN.md §6.3 and README.md.

#if !__has_include("secrets.h")
#error "include/secrets.h missing: copy include/secrets.h.example to include/secrets.h and fill it in (see README.md)"
#else  // rest of the file, so a missing secrets.h yields only the message above

#include "secrets.h"

#if !defined(DEVICE_ID) || !defined(DEVICE_SECRET) || !defined(WIFI_NETWORKS) || !defined(API_HOST)
#error "secrets.h must define DEVICE_ID, DEVICE_SECRET, WIFI_NETWORKS and API_HOST"
#endif
#ifndef API_PORT
#define API_PORT 80
#endif

#define FW_VERSION "1.2.0"

#include <Adafruit_HTU21DF.h>
#include <Arduino.h>
#include <Crypto.h>
#include <ESP8266HTTPClient.h>
#include <ESP8266WiFi.h>
#include <ESP8266WiFiMulti.h>
#include <Wire.h>

#include "led.h"
#include "payload.h"

namespace {

constexpr uint32_t kSampleIntervalMs = 60UL * 1000;
constexpr uint32_t kMaxUptimeMs = 24UL * 60 * 60 * 1000;
constexpr uint32_t kWifiConnectTimeoutMs = 15UL * 1000;
constexpr uint16_t kHttpTimeoutMs = 5000;
constexpr uint32_t kRetryDelayMs = 1000;
constexpr int kRetries = 3;
constexpr int kMaxFailures = 6;

struct WifiNetwork {
  const char *ssid;
  const char *password;
};
const WifiNetwork kNetworks[] = WIFI_NETWORKS;

Adafruit_HTU21DF htu;
ESP8266WiFiMulti wifiMulti;
bool sensorOk = false;
uint32_t lastSampleAt = 0;
bool sampledOnce = false;
int failures = 0;

void restart(const char *why) {
  Serial.printf("[restart] %s\n", why);
  Serial.flush();
  ESP.restart();
}

// One POST attempt. Returns the HTTP status code (negative on transport errors).
int post(const char *body, int len, const char *signature) {
  WiFiClient client;
  HTTPClient http;
  http.setTimeout(kHttpTimeoutMs);
  if (!http.begin(client, API_HOST, API_PORT, "/api/v1/ingest")) return -1;
  http.addHeader("Content-Type", "application/json");
  http.addHeader("X-Device-Id", DEVICE_ID);
  http.addHeader("X-Signature", signature);
  int code = http.POST((const uint8_t *)body, len);
  http.end();
  return code;
}

void radioOff() {
  WiFi.disconnect(true);
  WiFi.forceSleepBegin();
}

bool connectWifi() {
  WiFi.mode(WIFI_STA);  // also wakes the modem from forced sleep
  WiFi.hostname(DEVICE_ID);
  if (wifiMulti.run(kWifiConnectTimeoutMs) != WL_CONNECTED) return false;
  Serial.printf("[wifi] connected to %s, ip %s, rssi %d\n", WiFi.SSID().c_str(),
                WiFi.localIP().toString().c_str(), WiFi.RSSI());
  return true;
}

void sampleAndUpload() {
  // Read before the radio is on, while the board is coolest.
  if (!sensorOk) sensorOk = htu.begin();  // sensor may have been missing at boot
  float temperature = htu.readTemperature();
  float humidity = htu.readHumidity();
  if (isnan(temperature) || isnan(humidity)) {
    Serial.println("[sensor] GY-21 read failed, skipping cycle");
    sensorOk = false;
    led::pulse(2);
    return;
  }
  humidity = constrain(humidity, 0.0f, 100.0f);

  Serial.println("[wifi] connecting");
  if (!connectWifi()) {
    Serial.println("[wifi] no known network, skipping cycle");
    led::searching();
    radioOff();
    return;
  }
  led::off();

  int rssi = constrain(WiFi.RSSI(), -127, 0);

  char body[160];
  int len = formatBody(body, sizeof(body), temperature, humidity, rssi, FW_VERSION);
  if (len < 0) {
    Serial.println("[upload] body too long");
    radioOff();
    return;
  }

  uint8_t mac[experimental::crypto::SHA256::NATURAL_LENGTH];
  experimental::crypto::SHA256::hmac(body, len, DEVICE_SECRET, sizeof(DEVICE_SECRET) - 1, mac, sizeof(mac));
  char signature[2 * sizeof(mac) + 1];
  toHex(mac, sizeof(mac), signature);

  Serial.printf("[sample] %s\n", body);

  int code = 0;
  for (int attempt = 0; attempt <= kRetries; attempt++) {
    if (attempt > 0) delay(kRetryDelayMs);
    code = post(body, len, signature);
    if (code == HTTP_CODE_NO_CONTENT) break;
    Serial.printf("[upload] attempt %d failed: %d %s\n", attempt + 1, code,
                  code < 0 ? HTTPClient::errorToString(code).c_str() : "");
  }
  radioOff();

  if (code == HTTP_CODE_NO_CONTENT) {
    failures = 0;
    Serial.printf("[upload] ok, free heap %u\n", ESP.getFreeHeap());
  } else {
    failures++;
    Serial.printf("[upload] cycle failed (%d in a row), free heap %u\n", failures, ESP.getFreeHeap());
    led::pulse(2);
    if (failures >= kMaxFailures) restart("too many failed uploads");
  }
}

}  // namespace

void setup() {
  Serial.begin(115200);
  Serial.println();
  Serial.printf("[boot] wtt collector fw %s, device %s\n", FW_VERSION, DEVICE_ID);
  Serial.printf("[boot] reset reason: %s\n", ESP.getResetReason().c_str());

  led::begin();

  Wire.begin();  // D2 = SDA, D1 = SCL
  sensorOk = htu.begin();
  Serial.printf("[boot] GY-21 %s\n", sensorOk ? "found" : "NOT found");

  WiFi.persistent(false);
  radioOff();
  for (const WifiNetwork &n : kNetworks) {
    wifiMulti.addAP(n.ssid, n.password);
    Serial.printf("[boot] known network: %s\n", n.ssid);
  }

  led::searching();
}

void loop() {
  if (millis() >= kMaxUptimeMs) restart("daily restart");

  if (!sampledOnce || millis() - lastSampleAt >= kSampleIntervalMs) {
    sampledOnce = true;
    lastSampleAt = millis();
    sampleAndUpload();
  }
  delay(100);
}

#endif  // __has_include("secrets.h")
