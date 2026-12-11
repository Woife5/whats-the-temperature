package httpd

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	wtt "github.com/Woife5/whats-the-temperature/server"
	"github.com/Woife5/whats-the-temperature/server/internal/auth"
	"github.com/Woife5/whats-the-temperature/server/internal/store"
)

const (
	secret   = "s3cret-s3cret-s3cret"
	password = "correct horse"
)

var ctx = context.Background()

func init() { auth.Iterations = 1000 }

func testFS() fstest.MapFS {
	login, err := os.ReadFile("../../web/login.html")
	if err != nil {
		panic(err)
	}
	return fstest.MapFS{
		"login.html":                        {Data: login},
		"style.css":                         {Data: []byte("body{}")},
		"login.css":                         {Data: []byte("form{}")},
		"index.html":                        {Data: []byte("OVERVIEW")},
		"api.js":                            {Data: []byte("API")},
		"lib/uPlot.js":                      {Data: []byte("UPLOT")},
		"DASHBOARD_API.md":                  {Data: []byte("DOCS")},
		"device/index.html":                 {Data: []byte("DEVICE")},
		"device/device.js":                  {Data: []byte("DEVICEJS")},
		"admin/index.html":                  {Data: []byte("ADMIN")},
		"admin/admin.js":                    {Data: []byte("ADMINJS")},
		"dashboards/alice/index.html":       {Data: []byte("ALICE")},
		"dashboards/alice/dashboard.json":   {Data: []byte(`{"devices":["wtt-a"]}`)},
		"dashboards/alice/assets/style.css": {Data: []byte("ALICECSS")},
		"dashboards/bob/index.html":         {Data: []byte("BOB")},
		"dashboards/bob/PUBLIC":             {},
		"dashboards/carol/index.html":       {Data: []byte("CAROL")},
		"dashboards/Bad_Name/index.html":    {Data: []byte("BAD")},
		"dashboards/noindex/readme.txt":     {Data: []byte("x")},
	}
}

type env struct {
	t   *testing.T
	st  *store.Store
	srv *Server
	h   http.Handler
	now time.Time
}

func newEnv(t *testing.T, dev bool) *env {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	srv, err := New(st, testFS(), dev, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	e := &env{t: t, st: st, srv: srv, now: time.Unix(1_800_000_000, 0)}
	srv.Now = func() time.Time { return e.now }
	e.h = srv.Handler()
	for _, d := range []store.Device{
		{ID: "wtt-a", Name: "Alice", IngestSecret: secret, CreatedAt: 1},
		{ID: "wtt-b", Name: "Bob", IngestSecret: secret, CreatedAt: 1},
	} {
		if err := st.CreateDevice(ctx, d); err != nil {
			t.Fatal(err)
		}
	}
	hash, _ := auth.HashPassword(password)
	if err := st.CreateUser(ctx, "alice", hash, false, 1); err != nil {
		t.Fatal(err)
	}
	return e
}

type req struct {
	method, path, body string
	https              bool
	cookie             string
	header             map[string]string
}

func (e *env) do(r req) *httptest.ResponseRecorder {
	e.t.Helper()
	if r.method == "" {
		r.method = http.MethodGet
	}
	hr := httptest.NewRequest(r.method, r.path, strings.NewReader(r.body))
	if r.https {
		hr.Header.Set("X-Forwarded-Proto", "https")
	}
	if r.cookie != "" {
		hr.AddCookie(&http.Cookie{Name: sessionCookie, Value: r.cookie})
	}
	for k, v := range r.header {
		hr.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	e.h.ServeHTTP(w, hr)
	return w
}

func (e *env) ingest(device, key, body string) *httptest.ResponseRecorder {
	return e.do(req{method: "POST", path: "/api/v1/ingest", body: body, header: map[string]string{
		"Content-Type": "application/json",
		"X-Device-Id":  device,
		"X-Signature":  auth.Sign(key, []byte(body)),
	}})
}

func (e *env) loginReq(user, pass string, https bool) *httptest.ResponseRecorder {
	form := url.Values{"username": {user}, "password": {pass}, "next": {"/d/alice/"}}
	return e.do(req{method: "POST", path: "/login", body: form.Encode(), https: https,
		header: map[string]string{"Content-Type": "application/x-www-form-urlencoded"}})
}

func sessionFrom(w *httptest.ResponseRecorder) *http.Cookie {
	for _, c := range w.Result().Cookies() {
		if c.Name == sessionCookie && c.Value != "" {
			return c
		}
	}
	return nil
}

func (e *env) login() string {
	e.t.Helper()
	w := e.loginReq("alice", password, true)
	c := sessionFrom(w)
	if w.Code != http.StatusSeeOther || c == nil {
		e.t.Fatalf("login failed: %d %s", w.Code, w.Body)
	}
	return c.Value
}

func decode[T any](t *testing.T, w *httptest.ResponseRecorder) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil {
		t.Fatalf("decode %q: %v", w.Body, err)
	}
	return v
}

func TestIngest(t *testing.T) {
	e := newEnv(t, false)
	valid := `{"temperature":22.41,"humidity":47.2,"rssi":-61,"fw":"1.0.0","future":1}`

	if w := e.ingest("wtt-a", secret, valid); w.Code != http.StatusNoContent || w.Body.Len() != 0 {
		t.Fatalf("valid: %d %q", w.Code, w.Body)
	}
	d, _ := e.st.Device(ctx, "wtt-a")
	if d.LastSeenAt == nil || *d.LastSeenAt != e.now.Unix() || *d.FWVersion != "1.0.0" {
		t.Fatalf("device not updated: %+v", d)
	}

	wrong := e.ingest("wtt-a", "wrong", valid)
	tampered := e.do(req{method: "POST", path: "/api/v1/ingest", body: strings.Replace(valid, "22.41", "22.42", 1),
		header: map[string]string{"X-Device-Id": "wtt-a", "X-Signature": auth.Sign(secret, []byte(valid))}})
	unknown := e.ingest("wtt-zzz", secret, valid)
	missing := e.do(req{method: "POST", path: "/api/v1/ingest", body: valid})
	for name, w := range map[string]*httptest.ResponseRecorder{"wrong": wrong, "tampered": tampered, "unknown": unknown, "missing": missing} {
		if w.Code != http.StatusUnauthorized || w.Body.String() != wrong.Body.String() {
			t.Errorf("%s: %d %q", name, w.Code, w.Body)
		}
	}

	big := `{"temperature":20,"fw":"` + strings.Repeat("x", 1100) + `"}`
	if w := e.ingest("wtt-a", secret, big); w.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("oversized: %d", w.Code)
	}

	for field, body := range map[string]string{
		"temperature": `{"humidity":40}`,
		"humidity":    `{"temperature":20,"humidity":101}`,
		"rssi":        `{"temperature":20,"rssi":5}`,
	} {
		w := e.ingest("wtt-a", secret, body)
		got := decode[map[string]string](t, w)
		if w.Code != http.StatusBadRequest || got["error"] != "validation" || got["field"] != field {
			t.Errorf("%s: %d %v", field, w.Code, got)
		}
	}
	if w := e.ingest("wtt-a", secret, `{"temperature":-41}`); w.Code != http.StatusBadRequest {
		t.Errorf("low temperature: %d", w.Code)
	}

	e.now = e.now.Add(time.Minute)
	if w := e.ingest("wtt-b", secret, `{"temperature":19.5}`); w.Code != http.StatusNoContent {
		t.Fatalf("minimal: %d %s", w.Code, w.Body)
	}
	sm, err := e.st.LatestSample(ctx, "wtt-b")
	if err != nil || sm.Temperature != 19.5 || sm.Humidity != nil || sm.RSSI != nil {
		t.Fatalf("minimal stored: %+v %v", sm, err)
	}

	rows, _ := e.st.Samples(ctx, "wtt-a", 0, e.now.Unix()+10, -1)
	if len(rows) != 1 {
		t.Fatalf("rejected bodies were stored: %d rows", len(rows))
	}
}

func TestIngestAndViewEndToEnd(t *testing.T) {
	e := newEnv(t, false)
	c := e.login()

	w := e.do(req{path: "/api/devices/wtt-a/latest", https: true, cookie: c})
	if w.Code != http.StatusNotFound || decode[map[string]string](t, w)["error"] != "no_data" {
		t.Fatalf("latest without data: %d %s", w.Code, w.Body)
	}

	start := e.now.Unix()
	for i := range 3 {
		body := `{"temperature":2` + string(rune('0'+i)) + `,"humidity":47.2,"rssi":-61}`
		if w := e.ingest("wtt-a", secret, body); w.Code != http.StatusNoContent || w.Body.Len() != 0 {
			t.Fatalf("ingest: %d %q", w.Code, w.Body)
		}
		e.now = e.now.Add(time.Minute)
	}

	l := decode[latestJSON](t, e.do(req{path: "/api/devices/wtt-a/latest", https: true, cookie: c}))
	if l.TS != start+120 || l.Temperature != 22 || *l.Humidity != 47.2 || *l.AbsHumidity != 9.16 || *l.RSSI != -61 {
		t.Fatalf("latest = %+v", l)
	}

	q := "/api/devices/wtt-a/samples?from=" + itoa(start) + "&to=" + itoa(start+3600)
	s := decode[samplesJSON](t, e.do(req{path: q, https: true, cookie: c}))
	if s.From != start || s.Step != 0 || len(s.Points) != 3 || s.Points[0].Temperature != 20 || s.Points[2].TS != start+120 {
		t.Fatalf("samples = %+v", s)
	}
	s = decode[samplesJSON](t, e.do(req{path: q + "&step=3600", https: true, cookie: c}))
	if len(s.Points) != 1 || s.Points[0].Temperature != 21 {
		t.Fatalf("bucketed = %+v", s)
	}

	for _, bad := range []string{
		"/api/devices/wtt-a/samples?from=10&to=5",
		"/api/devices/wtt-a/samples?from=x&to=5",
		"/api/devices/wtt-a/samples?to=5",
		"/api/devices/wtt-a/samples?from=0&to=700000",
	} {
		if w := e.do(req{path: bad, https: true, cookie: c}); w.Code != http.StatusBadRequest {
			t.Errorf("%s: %d", bad, w.Code)
		}
	}
	if w := e.do(req{path: "/api/devices/wtt-a/samples?from=0&to=700000&step=300", https: true, cookie: c}); w.Code != http.StatusOK {
		t.Errorf("30d at step 300: %d", w.Code)
	}

	dev := decode[deviceJSON](t, e.do(req{path: "/api/devices/wtt-a", https: true, cookie: c}))
	if dev.ID != "wtt-a" || dev.Name != "Alice" || !dev.Online || *dev.LastSeenAt != start+120 {
		t.Fatalf("device = %+v", dev)
	}
	e.now = e.now.Add(10 * time.Minute)
	dev = decode[deviceJSON](t, e.do(req{path: "/api/devices/wtt-a", https: true, cookie: c}))
	if dev.Online {
		t.Fatal("device still online after 10 min")
	}

	e.st.SetAdmin(ctx, "alice", true, false)
	list := decode[[]map[string]any](t, e.do(req{path: "/api/admin/devices", https: true, cookie: c}))
	if len(list) != 2 || list[0]["id"] != "wtt-a" || list[0]["latest"] == nil || list[1]["latest"] != nil {
		t.Fatalf("devices = %v", list)
	}
	if _, ok := list[1]["latest"]; !ok {
		t.Fatal("latest key missing for device without data")
	}
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

func TestHTTPRedirects(t *testing.T) {
	e := newEnv(t, false)
	for _, p := range []string{"/", "/login", "/device/wtt-a/", "/d/alice/", "/api/dashboards", "/api/devices/wtt-a/latest", "/api/session", "/style.css", "/api.js"} {
		w := e.do(req{path: p + "?x=1"})
		if w.Code != http.StatusMovedPermanently || w.Header().Get("Location") != "https://example.com"+p+"?x=1" {
			t.Errorf("%s: %d %q", p, w.Code, w.Header().Get("Location"))
		}
	}
	for _, p := range []string{"/d/alice/", "/api/dashboards"} {
		w := e.do(req{path: p, header: map[string]string{"X-Forwarded-Proto": "http"}})
		if w.Code != http.StatusMovedPermanently {
			t.Errorf("%s with proto http: %d", p, w.Code)
		}
	}
	if w := e.do(req{path: "/healthz"}); w.Code != http.StatusOK {
		t.Errorf("healthz over http: %d", w.Code)
	}
	if w := e.do(req{method: "POST", path: "/api/v1/ingest"}); w.Code != http.StatusUnauthorized {
		t.Errorf("ingest over http: %d", w.Code)
	}
	if w := e.loginReq("alice", password, false); w.Code != http.StatusForbidden || sessionFrom(w) != nil {
		t.Errorf("login over http: %d", w.Code)
	}
	if w := e.do(req{path: "/d/alice/", https: true}); w.Header().Get("Strict-Transport-Security") == "" {
		t.Error("HSTS missing on https")
	}

	dev := newEnv(t, true)
	if w := dev.do(req{path: "/login"}); w.Code != http.StatusOK {
		t.Errorf("dev mode /login over http: %d", w.Code)
	}
	w := dev.loginReq("alice", password, false)
	if c := sessionFrom(w); c == nil || c.Secure {
		t.Errorf("dev login: %d %+v", w.Code, c)
	}
}

func TestEveryRouteNeedsSession(t *testing.T) {
	e := newEnv(t, false)
	pages := []string{"/", "/device/wtt-a", "/device/wtt-a/", "/device/wtt-a/device.js", "/device/nope/", "/d/alice", "/d/alice/",
		"/d/alice/assets/style.css", "/d/carol/", "/d/carol/PUBLIC", "/d/nope/", "/index.html", "/home.js", "/whatever",
		"/admin", "/admin/", "/admin/admin.js", "/admin/nope"}
	apis := []string{"/api/dashboards", "/api/devices/wtt-a", "/api/devices/wtt-a/latest", "/api/devices/wtt-a/samples?from=0&to=10", "/api/devices/nope",
		"/api/me", "/api/admin/devices", "/api/admin/users", "/api/admin/devices/wtt-a/samples?from=0&to=10", "/api/admin/nope"}
	expired := "expired-token"
	e.st.CreateSession(ctx, auth.HashToken(expired), "alice", e.now.Unix()-1)
	for _, cookie := range []string{"", "garbage", expired} {
		for _, p := range pages {
			w := e.do(req{path: p, https: true, cookie: cookie})
			if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/login?next="+url.QueryEscape(p) {
				t.Errorf("page %s cookie %q: %d %q", p, cookie, w.Code, w.Header().Get("Location"))
			}
		}
		for _, p := range apis {
			if w := e.do(req{path: p, https: true, cookie: cookie}); w.Code != http.StatusUnauthorized {
				t.Errorf("api %s cookie %q: %d", p, cookie, w.Code)
			}
		}
	}
	for _, p := range []string{"/login", "/style.css", "/login.css", "/api.js", "/lib/uPlot.js", "/healthz", "/api/session"} {
		if w := e.do(req{path: p, https: true}); w.Code != http.StatusOK {
			t.Errorf("public %s: %d", p, w.Code)
		}
	}
}

func TestSession(t *testing.T) {
	e := newEnv(t, false)
	type session struct {
		LoggedIn bool `json:"logged_in"`
	}
	if s := decode[session](t, e.do(req{path: "/api/session", https: true})); s.LoggedIn {
		t.Error("anonymous logged_in")
	}
	if s := decode[session](t, e.do(req{path: "/api/session", https: true, cookie: "garbage"})); s.LoggedIn {
		t.Error("garbage cookie logged_in")
	}
	if s := decode[session](t, e.do(req{path: "/api/session", https: true, cookie: e.login()})); !s.LoggedIn {
		t.Error("session not logged_in")
	}
}

func TestAuthenticatedResponses(t *testing.T) {
	e := newEnv(t, false)
	c := e.login()
	cases := map[string]string{
		"/":                         "OVERVIEW",
		"/api.js":                   "API",
		"/lib/uPlot.js":             "UPLOT",
		"/device/wtt-a/":            "DEVICE",
		"/device/wtt-b/device.js":   "DEVICEJS",
		"/d/alice/":                 "ALICE",
		"/d/alice/assets/style.css": "ALICECSS",
		"/d/bob/":                   "BOB",
	}
	for p, want := range cases {
		w := e.do(req{path: p, https: true, cookie: c})
		if w.Code != http.StatusOK || w.Body.String() != want {
			t.Errorf("%s: %d %q", p, w.Code, w.Body)
		}
		h := w.Header()
		if h.Get("Cache-Control") != "no-store" || h.Get("X-Frame-Options") != "DENY" || h.Get("X-Content-Type-Options") != "nosniff" ||
			h.Get("Referrer-Policy") != "same-origin" || !strings.Contains(h.Get("Content-Security-Policy"), "default-src 'self'") {
			t.Errorf("%s: headers %v", p, h)
		}
	}
	for _, p := range []string{"/d/nope/", "/d/Bad_Name/", "/d/noindex/", "/device/nope/", "/api/devices/nope", "/api/devices/nope/latest",
		"/dashboards/alice/index.html", "/dashboards/alice/dashboard.json", "/device/index.html", "/device/", "/dashboards",
		"/DASHBOARD_API.md", "/login.html", "/d/bob/missing.js", "/d/bob/PUBLIC", "/d/alice/PUBLIC", "/device/wtt-a/missing.js"} {
		if w := e.do(req{path: p, https: true, cookie: c}); w.Code != http.StatusNotFound {
			t.Errorf("%s: %d", p, w.Code)
		}
	}
	for from, to := range map[string]string{"/d/alice": "/d/alice/", "/device/wtt-a": "/device/wtt-a/"} {
		if w := e.do(req{path: from, https: true, cookie: c}); w.Code != http.StatusMovedPermanently || w.Header().Get("Location") != to {
			t.Errorf("%s: %d %q", from, w.Code, w.Header().Get("Location"))
		}
	}
	if w := e.do(req{path: "/login", https: true, cookie: c}); w.Code != http.StatusSeeOther {
		t.Errorf("/login with session: %d", w.Code)
	}

	list := decode[[]dashboardJSON](t, e.do(req{path: "/api/dashboards", https: true, cookie: c}))
	if len(list) != 3 || list[0] != (dashboardJSON{"alice", false}) || list[1] != (dashboardJSON{"bob", true}) || list[2] != (dashboardJSON{"carol", false}) {
		t.Errorf("dashboards = %+v", list)
	}
}

// sameAnon checks that a private and an unknown resource look identical without a session.
func sameAnon(t *testing.T, e *env, priv, unknown, privName, unknownName string) {
	t.Helper()
	p := e.do(req{path: priv, https: true})
	u := e.do(req{path: unknown, https: true})
	pl := strings.ReplaceAll(p.Header().Get("Location"), privName, unknownName)
	if p.Code != u.Code || pl != u.Header().Get("Location") || strings.ReplaceAll(p.Body.String(), privName, unknownName) != u.Body.String() ||
		(p.Code != http.StatusSeeOther && p.Code != http.StatusUnauthorized) {
		t.Errorf("%s: %d %q vs %s: %d %q", priv, p.Code, p.Header().Get("Location"), unknown, u.Code, u.Header().Get("Location"))
	}
}

func TestPublicDevice(t *testing.T) {
	e := newEnv(t, false)
	if err := e.st.SetPublic(ctx, "wtt-b", true); err != nil {
		t.Fatal(err)
	}
	for p, want := range map[string]string{"/device/wtt-b/": "DEVICE", "/device/wtt-b/device.js": "DEVICEJS", "/api.js": "API", "/lib/uPlot.js": "UPLOT"} {
		w := e.do(req{path: p, https: true})
		if w.Code != http.StatusOK || w.Body.String() != want || w.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("%s: %d %q", p, w.Code, w.Body)
		}
	}
	if w := e.do(req{path: "/api/devices/wtt-b/latest", https: true}); w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), "no_data") {
		t.Errorf("latest: %d %s", w.Code, w.Body)
	}
	if w := e.do(req{path: "/api/devices/wtt-b/samples?from=0&to=10", https: true}); w.Code != http.StatusOK {
		t.Errorf("samples: %d %s", w.Code, w.Body)
	}
	if w := e.do(req{path: "/device/wtt-b", https: true}); w.Code != http.StatusMovedPermanently || w.Header().Get("Location") != "/device/wtt-b/" {
		t.Errorf("/device/wtt-b: %d %q", w.Code, w.Header().Get("Location"))
	}
	if w := e.do(req{path: "/device/wtt-b/", https: false}); w.Code != http.StatusMovedPermanently {
		t.Errorf("public over http: %d", w.Code)
	}
	type detail struct {
		ID       string `json:"id"`
		Public   bool   `json:"public"`
		LoggedIn bool   `json:"logged_in"`
	}
	if d := decode[detail](t, e.do(req{path: "/api/devices/wtt-b", https: true})); d.ID != "wtt-b" || !d.Public || d.LoggedIn {
		t.Errorf("device anon: %+v", d)
	}
	if d := decode[detail](t, e.do(req{path: "/api/devices/wtt-b", https: true, cookie: e.login()})); !d.Public || !d.LoggedIn {
		t.Errorf("device logged in: %+v", d)
	}

	for _, sub := range []string{"", "/", "/device.js"} {
		sameAnon(t, e, "/device/wtt-a"+sub, "/device/wtt-z"+sub, "wtt-a", "wtt-z")
	}
	for _, sub := range []string{"", "/latest", "/samples?from=0&to=10"} {
		sameAnon(t, e, "/api/devices/wtt-a"+sub, "/api/devices/wtt-z"+sub, "wtt-a", "wtt-z")
	}
	for _, p := range []string{"/", "/api/admin/devices", "/api/dashboards", "/overview.js"} {
		if w := e.do(req{path: p, https: true}); w.Code == http.StatusOK {
			t.Errorf("%s reachable without login", p)
		}
	}

	if err := e.st.SetPublic(ctx, "wtt-b", false); err != nil {
		t.Fatal(err)
	}
	if w := e.do(req{path: "/api/devices/wtt-b", https: true}); w.Code != http.StatusUnauthorized {
		t.Errorf("after set private: %d", w.Code)
	}
	if err := e.st.SetPublic(ctx, "wtt-a", true); err != nil {
		t.Fatal(err)
	}
	if w := e.do(req{path: "/device/wtt-a/", https: true}); w.Code != http.StatusOK || w.Body.String() != "DEVICE" {
		t.Errorf("after set public: %d", w.Code)
	}
	if err := e.st.SetPublic(ctx, "nope", true); err != store.ErrNotFound {
		t.Errorf("unknown device: %v", err)
	}
}

func TestPublicDashboard(t *testing.T) {
	e := newEnv(t, false)
	w := e.do(req{path: "/d/bob/", https: true})
	if w.Code != http.StatusOK || w.Body.String() != "BOB" || w.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("/d/bob/: %d %q", w.Code, w.Body)
	}
	if w := e.do(req{path: "/d/bob", https: true}); w.Code != http.StatusMovedPermanently || w.Header().Get("Location") != "/d/bob/" {
		t.Errorf("/d/bob: %d %q", w.Code, w.Header().Get("Location"))
	}
	for _, p := range []string{"/d/bob/missing.js", "/d/bob/PUBLIC"} {
		if w := e.do(req{path: p, https: true}); w.Code != http.StatusNotFound {
			t.Errorf("%s: %d", p, w.Code)
		}
	}
	// A public dashboard does not make its devices' data public.
	for _, p := range []string{"/api/devices/wtt-a", "/api/devices/wtt-a/latest", "/api/devices/wtt-a/samples?from=0&to=10"} {
		if w := e.do(req{path: p, https: true}); w.Code != http.StatusUnauthorized {
			t.Errorf("%s: %d", p, w.Code)
		}
	}
	for _, p := range []string{"/api/admin/devices", "/device/wtt-a/"} {
		if w := e.do(req{path: p, https: true}); w.Code == http.StatusOK {
			t.Errorf("%s reachable via public dashboard", p)
		}
	}
	for _, sub := range []string{"", "/", "/index.html", "/assets/style.css", "/PUBLIC"} {
		sameAnon(t, e, "/d/alice"+sub, "/d/nope"+sub, "alice", "nope")
	}
}

func TestLogin(t *testing.T) {
	e := newEnv(t, false)

	w := e.loginReq("alice", "wrong", true)
	if w.Code != http.StatusUnauthorized || sessionFrom(w) != nil {
		t.Fatalf("wrong password: %d", w.Code)
	}

	w = e.loginReq("Alice", password, true)
	c := sessionFrom(w)
	if c == nil || !c.Secure || !c.HttpOnly || c.SameSite != http.SameSiteLaxMode || c.Path != "/" || c.MaxAge < 364*86400 {
		t.Fatalf("cookie = %+v", c)
	}
	if w.Header().Get("Location") != "/d/alice/" {
		t.Errorf("redirect = %q", w.Header().Get("Location"))
	}
	if u, err := e.st.SessionUser(ctx, auth.HashToken(c.Value), e.now.Unix()); err != nil || u != "alice" {
		t.Fatalf("session not stored hashed: %v", err)
	}
	if _, err := e.st.SessionUser(ctx, c.Value, e.now.Unix()); err == nil {
		t.Fatal("raw token stored")
	}

	w = e.do(req{method: "POST", path: "/logout", https: true, cookie: c.Value,
		header: map[string]string{"Origin": "https://example.com", "Sec-Fetch-Site": "same-origin"}})
	if w.Code != http.StatusSeeOther {
		t.Fatalf("logout: %d", w.Code)
	}
	if w := e.do(req{path: "/api/me", https: true, cookie: c.Value}); w.Code != http.StatusUnauthorized {
		t.Fatalf("session valid after logout: %d", w.Code)
	}

	c1, c2 := e.login(), e.login()
	if n, _ := e.st.DeleteUserSessions(ctx, "alice"); n != 2 {
		t.Fatalf("logout-all deleted %d", n)
	}
	for _, c := range []string{c1, c2} {
		if w := e.do(req{path: "/api/me", https: true, cookie: c}); w.Code != http.StatusUnauthorized {
			t.Fatalf("session valid after logout-all: %d", w.Code)
		}
	}

	c3 := e.login()
	e.now = e.now.Add(sessionLifetime + time.Second)
	if w := e.do(req{path: "/api/me", https: true, cookie: c3}); w.Code != http.StatusUnauthorized {
		t.Fatalf("expired session accepted: %d", w.Code)
	}
}

func TestLoginRejectsCrossOrigin(t *testing.T) {
	e := newEnv(t, false)
	form := url.Values{"username": {"alice"}, "password": {password}}
	w := e.do(req{method: "POST", path: "/login", body: form.Encode(), https: true, header: map[string]string{
		"Content-Type": "application/x-www-form-urlencoded", "Origin": "https://evil.example", "Sec-Fetch-Site": "cross-site"}})
	if w.Code != http.StatusForbidden || sessionFrom(w) != nil {
		t.Fatalf("cross-origin login: %d", w.Code)
	}
	c := e.login()
	w = e.do(req{method: "POST", path: "/logout", https: true, cookie: c, header: map[string]string{"Origin": "https://evil.example"}})
	if w.Code != http.StatusForbidden {
		t.Fatalf("cross-origin logout: %d", w.Code)
	}
}

func TestLoginThrottle(t *testing.T) {
	e := newEnv(t, false)
	for range 5 {
		e.loginReq("alice", "wrong", true)
	}
	w := e.loginReq("alice", password, true)
	if w.Code != http.StatusTooManyRequests || sessionFrom(w) != nil {
		t.Fatalf("throttled login: %d", w.Code)
	}
	e.now = e.now.Add(16 * time.Minute)
	if w := e.loginReq("alice", password, true); w.Code != http.StatusSeeOther {
		t.Fatalf("after window: %d", w.Code)
	}

	for i := range 5 {
		e.loginReq("nobody"+string(rune('a'+i)), "x", true)
	}
	if w := e.loginReq("alice", password, true); w.Code != http.StatusTooManyRequests {
		t.Fatalf("ip throttle: %d", w.Code)
	}
}

func TestLoadDashboards(t *testing.T) {
	names, err := LoadDashboards(testFS())
	if err != nil || !slices.Equal(names, []Dashboard{{"alice", false}, {"bob", true}, {"carol", false}}) {
		t.Fatalf("names = %v, %v", names, err)
	}
	fsys := testFS()
	delete(fsys, "device/index.html")
	if _, err := New(nil, fsys, false, slog.Default()); err == nil {
		t.Fatal("server started without device view")
	}
}

func TestEmbeddedWeb(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if _, err := New(st, wtt.Web(), false, slog.Default()); err != nil {
		t.Fatal(err)
	}
}
