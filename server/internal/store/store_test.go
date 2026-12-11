package store

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strconv"
	"testing"
)

var ctx = context.Background()

func openTest(t *testing.T) (*Store, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "test.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s, path
}

func ptr[T any](v T) *T { return &v }

func addDevice(t *testing.T, s *Store, id string) {
	t.Helper()
	if err := s.CreateDevice(ctx, Device{ID: id, Name: id, IngestSecret: "secret", CreatedAt: 1}); err != nil {
		t.Fatal(err)
	}
}

func TestMigrateEmpty(t *testing.T) {
	s, _ := openTest(t)
	v, err := s.Version(ctx)
	if err != nil || v != len(migrations) {
		t.Fatalf("version = %d, %v", v, err)
	}
}

func TestMigrateExisting(t *testing.T) {
	s, path := openTest(t)
	addDevice(t, s, "wtt-1")
	s.Close()

	s2, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	if _, err := s2.Device(ctx, "wtt-1"); err != nil {
		t.Fatalf("device lost after reopen: %v", err)
	}
	v, _ := s2.Version(ctx)
	if v != len(migrations) {
		t.Fatalf("version = %d", v)
	}
}

func TestMigrateFromVersionZeroWithPartialSchema(t *testing.T) {
	path := filepath.Join(t.TempDir(), "old.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(migrations[0] + "PRAGMA user_version = 1;"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO devices (id, name, ingest_secret, created_at) VALUES ('a','A','s',1)`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.Device(ctx, "a"); err != nil {
		t.Fatal(err)
	}
}

// schemaV1 is the schema as released in 0.4.0; keep it as a literal copy.
const schemaV1 = `
CREATE TABLE devices (
  id            TEXT PRIMARY KEY,
  name          TEXT NOT NULL,
  ingest_secret TEXT NOT NULL,
  fw_version    TEXT,
  last_seen_at  INTEGER,
  public        INTEGER NOT NULL DEFAULT 0,
  created_at    INTEGER NOT NULL
);
CREATE TABLE samples (
  device_id   TEXT NOT NULL REFERENCES devices(id) ON DELETE CASCADE,
  ts          INTEGER NOT NULL,
  temperature REAL NOT NULL,
  humidity    REAL,
  rssi        INTEGER,
  PRIMARY KEY (device_id, ts)
) WITHOUT ROWID;
CREATE TABLE users (
  username      TEXT PRIMARY KEY,
  password_hash TEXT NOT NULL,
  created_at    INTEGER NOT NULL
);
CREATE TABLE sessions (
  id_hash    TEXT PRIMARY KEY,
  username   TEXT NOT NULL REFERENCES users(username) ON DELETE CASCADE,
  expires_at INTEGER NOT NULL
);
CREATE INDEX sessions_username ON sessions(username);
CREATE TABLE meta (
  key   TEXT PRIMARY KEY,
  value TEXT NOT NULL
);
`

func TestMigrateFromVersionOne(t *testing.T) {
	path := filepath.Join(t.TempDir(), "v1.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(schemaV1 + `INSERT INTO users (username, password_hash, created_at) VALUES ('root', 'hash', 1); PRAGMA user_version = 1;`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	users, err := s.Users(ctx)
	if err != nil || len(users) != 1 || users[0].Username != "root" || users[0].Admin {
		t.Fatalf("users = %+v, %v", users, err)
	}
	if err := s.SetAdmin(ctx, "root", true, true); err != nil {
		t.Fatal(err)
	}
	if a, err := s.IsAdmin(ctx, "root"); err != nil || !a {
		t.Fatalf("IsAdmin = %v, %v", a, err)
	}
}

func TestRefuseNewerDatabase(t *testing.T) {
	path := filepath.Join(t.TempDir(), "new.db")
	db, _ := sql.Open("sqlite", path)
	if _, err := db.Exec("PRAGMA user_version = 99"); err != nil {
		t.Fatal(err)
	}
	db.Close()
	if s, err := Open(path); err == nil {
		s.Close()
		t.Fatal("expected error for newer schema")
	}
}

func TestDuplicateSampleIgnored(t *testing.T) {
	s, _ := openTest(t)
	addDevice(t, s, "wtt-1")
	if err := s.InsertSample(ctx, "wtt-1", Sample{TS: 100, Temperature: 20}, ptr("1.0")); err != nil {
		t.Fatal(err)
	}
	if err := s.InsertSample(ctx, "wtt-1", Sample{TS: 100, Temperature: 30}, ptr("1.1")); err != nil {
		t.Fatal(err)
	}
	rows, err := s.Samples(ctx, "wtt-1", 0, 1000, -1)
	if err != nil || len(rows) != 1 || rows[0].Temperature != 20 {
		t.Fatalf("rows = %+v, %v", rows, err)
	}
	d, _ := s.Device(ctx, "wtt-1")
	if *d.FWVersion != "1.1" || *d.LastSeenAt != 100 {
		t.Fatalf("device = %+v", d)
	}
}

func TestBucketAveraging(t *testing.T) {
	s, _ := openTest(t)
	addDevice(t, s, "wtt-1")
	data := []Sample{
		{TS: 0, Temperature: 10, Humidity: ptr(40.0)},
		{TS: 60, Temperature: 20},
		{TS: 240, Temperature: 30, Humidity: ptr(50.0)},
		{TS: 299, Temperature: 31, Humidity: ptr(60.0)},
		{TS: 600, Temperature: 5},
	}
	for _, sm := range data {
		if err := s.InsertSample(ctx, "wtt-1", sm, nil); err != nil {
			t.Fatal(err)
		}
	}
	pts, err := s.Points(ctx, "wtt-1", 0, 1000, 300)
	if err != nil {
		t.Fatal(err)
	}
	if len(pts) != 2 {
		t.Fatalf("pts = %+v", pts)
	}
	if pts[0].TS != 0 || pts[0].Temperature != 22.75 || *pts[0].Humidity != 50 || *pts[0].AbsHumidity != 10.13 {
		t.Fatalf("bucket 0 = %+v", pts[0])
	}
	if pts[1].TS != 600 || pts[1].Temperature != 5 || pts[1].Humidity != nil || pts[1].AbsHumidity != nil {
		t.Fatalf("bucket 1 = %+v", pts[1])
	}

	raw, _ := s.Points(ctx, "wtt-1", 60, 299, 0)
	if len(raw) != 3 || raw[0].TS != 60 || raw[2].TS != 299 {
		t.Fatalf("raw = %+v", raw)
	}
}

func TestCascadeDeletes(t *testing.T) {
	s, _ := openTest(t)
	addDevice(t, s, "wtt-1")
	s.InsertSample(ctx, "wtt-1", Sample{TS: 1, Temperature: 20}, nil)
	if err := s.DeleteDevice(ctx, "wtt-1"); err != nil {
		t.Fatal(err)
	}
	var n int
	s.db.QueryRow(`SELECT COUNT(*) FROM samples`).Scan(&n)
	if n != 0 {
		t.Fatalf("samples left: %d", n)
	}

	s.CreateUser(ctx, "alice", "hash", false, 1)
	s.CreateSession(ctx, "h1", "alice", 100)
	if err := s.DeleteUser(ctx, "alice", false); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SessionUser(ctx, "h1", 0); !errors.Is(err, ErrNotFound) {
		t.Fatalf("session survived user delete: %v", err)
	}
}

func TestSessions(t *testing.T) {
	s, _ := openTest(t)
	s.CreateUser(ctx, "alice", "hash", false, 1)
	s.CreateSession(ctx, "h1", "alice", 100)
	s.CreateSession(ctx, "h2", "alice", 50)
	if u, err := s.SessionUser(ctx, "h1", 99); err != nil || u != "alice" {
		t.Fatalf("u=%q err=%v", u, err)
	}
	if _, err := s.SessionUser(ctx, "h1", 100); !errors.Is(err, ErrNotFound) {
		t.Fatal("expired session accepted")
	}
	s.DeleteExpiredSessions(ctx, 60)
	if _, err := s.SessionUser(ctx, "h2", 0); !errors.Is(err, ErrNotFound) {
		t.Fatal("expired session not deleted")
	}
	if n, _ := s.DeleteUserSessions(ctx, "alice"); n != 1 {
		t.Fatalf("deleted %d", n)
	}
}

func TestDeviceConflictAndName(t *testing.T) {
	s, _ := openTest(t)
	addDevice(t, s, "wtt-1")
	if err := s.CreateDevice(ctx, Device{ID: "wtt-1", Name: "x", IngestSecret: "s", CreatedAt: 1}); !errors.Is(err, ErrConflict) {
		t.Fatalf("err = %v", err)
	}
	if err := s.SetName(ctx, "nope", "x"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v", err)
	}
	if err := s.SetName(ctx, "wtt-1", "Kitchen"); err != nil {
		t.Fatal(err)
	}
	if d, _ := s.Device(ctx, "wtt-1"); d.Name != "Kitchen" {
		t.Fatalf("name = %q", d.Name)
	}
}

func TestBackup(t *testing.T) {
	s, _ := openTest(t)
	addDevice(t, s, "wtt-1")
	dst := filepath.Join(t.TempDir(), "backup.db")
	if err := s.Backup(ctx, dst); err != nil {
		t.Fatal(err)
	}
	b, err := Open(dst)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	if _, err := b.Device(ctx, "wtt-1"); err != nil {
		t.Fatal(err)
	}
}

func TestBucketAlignment(t *testing.T) {
	s, _ := openTest(t)
	addDevice(t, s, "wtt-1")
	for _, sm := range []Sample{
		{TS: 3599, Temperature: 1, Humidity: ptr(10.0)},
		{TS: 3600, Temperature: 2},
		{TS: 7199, Temperature: 4},
		{TS: 7200, Temperature: 8, Humidity: ptr(30.0)},
	} {
		if err := s.InsertSample(ctx, "wtt-1", sm, nil); err != nil {
			t.Fatal(err)
		}
	}
	pts, err := s.Points(ctx, "wtt-1", 3000, 8000, 3600)
	if err != nil || len(pts) != 3 {
		t.Fatalf("pts = %+v, %v", pts, err)
	}
	if pts[0].TS != 0 || pts[0].Temperature != 1 || *pts[0].Humidity != 10 ||
		pts[1].TS != 3600 || pts[1].Temperature != 3 || pts[1].Humidity != nil ||
		pts[2].TS != 7200 || pts[2].Temperature != 8 || *pts[2].Humidity != 30 {
		t.Fatalf("pts = %+v", pts)
	}
}

func allSamples(t *testing.T, s *Store, id string) []Sample {
	t.Helper()
	rows, err := s.Samples(ctx, id, -1<<62, 1<<62, -1)
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

func compactedUntil(t *testing.T, s *Store) string {
	t.Helper()
	var v string
	if err := s.db.QueryRow(`SELECT value FROM meta WHERE key = 'compacted_until'`).Scan(&v); err != nil {
		t.Fatal(err)
	}
	return v
}

func TestCompact(t *testing.T) {
	s, _ := openTest(t)
	addDevice(t, s, "wtt-1")
	addDevice(t, s, "wtt-2")
	const day = 86400
	base := int64(1000 * day)
	rssi := ptr(int64(-60))
	insert := func(id string, sm Sample) {
		t.Helper()
		sm.RSSI = rssi
		if err := s.InsertSample(ctx, id, sm, nil); err != nil {
			t.Fatal(err)
		}
	}
	// Day 0, device 1: one block with mixed humidity, one all-null block.
	insert("wtt-1", Sample{TS: base + 60, Temperature: 10, Humidity: ptr(40.0)})
	insert("wtt-1", Sample{TS: base + 120, Temperature: 20})
	insert("wtt-1", Sample{TS: base + 299, Temperature: 30, Humidity: ptr(60.0)})
	insert("wtt-1", Sample{TS: base + 300, Temperature: 5})
	insert("wtt-1", Sample{TS: base + 360, Temperature: 7})
	// Day 3 (gap of two days), device 2.
	for i := int64(0); i < 10; i++ {
		insert("wtt-2", Sample{TS: base + 3*day + 600 + i*60, Temperature: float64(i), Humidity: ptr(50.0)})
	}
	// Day 5: newer than cutoff, must stay raw.
	insert("wtt-1", Sample{TS: base + 5*day + 60, Temperature: 1})
	insert("wtt-1", Sample{TS: base + 5*day + 120, Temperature: 2})

	days, removed, err := s.Compact(ctx, base+5*day+3600)
	if err != nil || days != 2 || removed != 3+8 {
		t.Fatalf("days = %d, removed = %d, %v", days, removed, err)
	}
	if v := compactedUntil(t, s); v != strconv.FormatInt(base+5*day, 10) {
		t.Fatalf("compacted_until = %s", v)
	}

	got := allSamples(t, s, "wtt-1")
	if len(got) != 4 {
		t.Fatalf("wtt-1 = %+v", got)
	}
	if got[0].TS != base || got[0].Temperature != 20 || *got[0].Humidity != 50 || got[0].RSSI != nil {
		t.Fatalf("block 0 = %+v", got[0])
	}
	if got[1].TS != base+300 || got[1].Temperature != 6 || got[1].Humidity != nil || got[1].RSSI != nil {
		t.Fatalf("block 1 = %+v", got[1])
	}
	if got[2].TS != base+5*day+60 || got[3].TS != base+5*day+120 || got[2].RSSI == nil {
		t.Fatalf("recent = %+v", got[2:])
	}
	got2 := allSamples(t, s, "wtt-2")
	if len(got2) != 2 || got2[0].TS != base+3*day+600 || got2[0].Temperature != 2 ||
		got2[1].TS != base+3*day+900 || got2[1].Temperature != 7 || *got2[1].Humidity != 50 {
		t.Fatalf("wtt-2 = %+v", got2)
	}

	days, removed, err = s.Compact(ctx, base+5*day+3600)
	if err != nil || days != 0 || removed != 0 {
		t.Fatalf("rerun: days = %d, removed = %d, %v", days, removed, err)
	}
	if again := allSamples(t, s, "wtt-1"); len(again) != 4 || again[0].TS != base || again[0].Temperature != 20 || *again[0].Humidity != 50 {
		t.Fatalf("rerun changed data: %+v", again)
	}

	// Later cutoff compacts the remaining day.
	days, removed, err = s.Compact(ctx, base+6*day)
	if err != nil || days != 1 || removed != 1 {
		t.Fatalf("days = %d, removed = %d, %v", days, removed, err)
	}
	if got := allSamples(t, s, "wtt-1"); len(got) != 3 || got[2].TS != base+5*day || got[2].Temperature != 1.5 {
		t.Fatalf("wtt-1 = %+v", got)
	}
}

func TestCompactEmpty(t *testing.T) {
	s, _ := openTest(t)
	days, removed, err := s.Compact(ctx, 100*86400)
	if err != nil || days != 0 || removed != 0 {
		t.Fatalf("days = %d, removed = %d, %v", days, removed, err)
	}
	if v := compactedUntil(t, s); v != strconv.FormatInt(100*86400, 10) {
		t.Fatalf("compacted_until = %s", v)
	}
}

func TestLastAdmin(t *testing.T) {
	s, _ := openTest(t)
	s.CreateUser(ctx, "root", "hash", true, 1)
	s.CreateUser(ctx, "anna", "hash", false, 1)
	if err := s.SetAdmin(ctx, "root", false, true); !errors.Is(err, ErrLastAdmin) {
		t.Fatalf("demote last admin: %v", err)
	}
	if err := s.DeleteUser(ctx, "root", true); !errors.Is(err, ErrLastAdmin) {
		t.Fatalf("delete last admin: %v", err)
	}
	if err := s.SetAdmin(ctx, "nope", false, true); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown user: %v", err)
	}
	if err := s.DeleteUser(ctx, "anna", true); err != nil {
		t.Fatal(err)
	}
	s.CreateUser(ctx, "anna", "hash", false, 1)
	if err := s.SetAdmin(ctx, "anna", true, true); err != nil {
		t.Fatal(err)
	}
	if err := s.SetAdmin(ctx, "root", false, true); err != nil {
		t.Fatal(err)
	}
	if a, _ := s.IsAdmin(ctx, "root"); a {
		t.Fatal("root still admin")
	}
	if err := s.DeleteUser(ctx, "anna", false); err != nil {
		t.Fatalf("forced delete of last admin: %v", err)
	}
	users, _ := s.Users(ctx)
	if len(users) != 1 || users[0].Admin {
		t.Fatalf("users = %+v", users)
	}
}
