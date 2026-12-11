package store

import (
	"context"
	"database/sql"
	"errors"
)

type Sample struct {
	TS          int64
	Temperature float64
	Humidity    *float64
	RSSI        *int64
}

type Point struct {
	TS          int64    `json:"ts"`
	Temperature float64  `json:"temperature"`
	Humidity    *float64 `json:"humidity"`
	AbsHumidity *float64 `json:"abs_humidity"`
}

// MaxPoints is the maximum number of points returned by Points.
const MaxPoints = 10000

var ErrTooManyPoints = errors.New("too many points")

// InsertSample stores a sample (duplicates per device and second are ignored)
// and updates the device's last_seen_at and fw_version.
func (s *Store) InsertSample(ctx context.Context, deviceID string, sm Sample, fw *string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx,
		`INSERT OR IGNORE INTO samples (device_id, ts, temperature, humidity, rssi) VALUES (?, ?, ?, ?, ?)`,
		deviceID, sm.TS, sm.Temperature, sm.Humidity, sm.RSSI); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE devices SET last_seen_at = ?, fw_version = COALESCE(?, fw_version) WHERE id = ?`,
		sm.TS, fw, deviceID); err != nil {
		return err
	}
	return tx.Commit()
}

func scanSample(row interface{ Scan(...any) error }) (Sample, error) {
	var sm Sample
	var h sql.NullFloat64
	var r sql.NullInt64
	if err := row.Scan(&sm.TS, &sm.Temperature, &h, &r); err != nil {
		return sm, err
	}
	if h.Valid {
		sm.Humidity = &h.Float64
	}
	if r.Valid {
		sm.RSSI = &r.Int64
	}
	return sm, nil
}

func (s *Store) LatestSample(ctx context.Context, deviceID string) (Sample, error) {
	sm, err := scanSample(s.db.QueryRowContext(ctx,
		`SELECT ts, temperature, humidity, rssi FROM samples WHERE device_id = ? ORDER BY ts DESC LIMIT 1`, deviceID))
	if errors.Is(err, sql.ErrNoRows) {
		return sm, ErrNotFound
	}
	return sm, err
}

// Samples returns raw samples with from <= ts <= to in ascending order, at most limit rows.
func (s *Store) Samples(ctx context.Context, deviceID string, from, to int64, limit int) ([]Sample, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT ts, temperature, humidity, rssi FROM samples
		 WHERE device_id = ? AND ts >= ? AND ts <= ? ORDER BY ts LIMIT ?`, deviceID, from, to, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Sample
	for rows.Next() {
		sm, err := scanSample(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, sm)
	}
	return out, rows.Err()
}

// Points returns samples in [from, to], raw for step <= 60, otherwise averaged
// per step-second bucket (bucket ts = start of the bucket, aligned to the epoch).
// Null humidity is ignored; a bucket without any humidity stays null.
// Absolute humidity of a bucket is derived from its averaged temperature and humidity.
func (s *Store) Points(ctx context.Context, deviceID string, from, to, step int64) ([]Point, error) {
	var pts []Point
	if step <= 60 {
		rows, err := s.Samples(ctx, deviceID, from, to, MaxPoints+1)
		if err != nil {
			return nil, err
		}
		pts = make([]Point, len(rows))
		for i, sm := range rows {
			pts[i] = Point{TS: sm.TS, Temperature: sm.Temperature, Humidity: sm.Humidity}
			pts[i].AbsHumidity = AbsoluteHumidity(sm.Temperature, sm.Humidity)
		}
	} else {
		rows, err := s.db.QueryContext(ctx,
			`SELECT ts - ((ts % ?1) + ?1) % ?1 AS b, AVG(temperature), AVG(humidity) FROM samples
			 WHERE device_id = ?2 AND ts >= ?3 AND ts <= ?4 GROUP BY b ORDER BY b LIMIT ?5`,
			step, deviceID, from, to, MaxPoints+1)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		for rows.Next() {
			var p Point
			var h sql.NullFloat64
			if err := rows.Scan(&p.TS, &p.Temperature, &h); err != nil {
				return nil, err
			}
			if h.Valid {
				p.Humidity = &h.Float64
			}
			p.AbsHumidity = AbsoluteHumidity(p.Temperature, p.Humidity)
			pts = append(pts, p)
		}
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	if len(pts) > MaxPoints {
		return nil, ErrTooManyPoints
	}
	return pts, nil
}

// SampleRange returns the number of samples with from <= ts < to and the first and last of them.
func (s *Store) SampleRange(ctx context.Context, deviceID string, from, to int64) (n int64, first, last Sample, err error) {
	if err = s.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM samples WHERE device_id = ? AND ts >= ? AND ts < ?`, deviceID, from, to).Scan(&n); err != nil || n == 0 {
		return
	}
	const q = `SELECT ts, temperature, humidity, rssi FROM samples WHERE device_id = ? AND ts >= ? AND ts < ? ORDER BY ts `
	if first, err = scanSample(s.db.QueryRowContext(ctx, q+"LIMIT 1", deviceID, from, to)); err != nil {
		return
	}
	last, err = scanSample(s.db.QueryRowContext(ctx, q+"DESC LIMIT 1", deviceID, from, to))
	return
}

// DeleteSamples deletes the samples with from <= ts < to and returns how many were removed.
func (s *Store) DeleteSamples(ctx context.Context, deviceID string, from, to int64) (int64, error) {
	res, err := s.db.ExecContext(ctx, `DELETE FROM samples WHERE device_id = ? AND ts >= ? AND ts < ?`, deviceID, from, to)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

func mod(a, b int64) int64 {
	m := a % b
	if m < 0 {
		m += b
	}
	return m
}
