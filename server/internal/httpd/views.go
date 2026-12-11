package httpd

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/Woife5/whats-the-temperature/server/internal/store"
)

type deviceJSON struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	LastSeenAt *int64 `json:"last_seen_at"`
	Online     bool   `json:"online"`
}

type deviceDetailJSON struct {
	deviceJSON
	Public   bool `json:"public"`
	LoggedIn bool `json:"logged_in"`
}

type latestJSON struct {
	TS          int64    `json:"ts"`
	Temperature float64  `json:"temperature"`
	Humidity    *float64 `json:"humidity"`
	AbsHumidity *float64 `json:"abs_humidity"`
	RSSI        *int64   `json:"rssi"`
}

type deviceListItem struct {
	deviceJSON
	Latest *latestJSON `json:"latest"`
}

type samplesJSON struct {
	From   int64         `json:"from"`
	To     int64         `json:"to"`
	Step   int64         `json:"step"`
	Points []store.Point `json:"points"`
}

func (s *Server) deviceJSON(d store.Device) deviceJSON {
	online := d.LastSeenAt != nil && s.Now().Unix()-*d.LastSeenAt <= onlineWindow
	return deviceJSON{ID: d.ID, Name: d.Name, LastSeenAt: d.LastSeenAt, Online: online}
}

func (s *Server) latest(ctx context.Context, d store.Device) (*latestJSON, error) {
	sm, err := s.store.LatestSample(ctx, d.ID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return sampleJSON(sm), nil
}

func (s *Server) internalError(w http.ResponseWriter, msg string, err error) {
	s.log.Error(msg, "err", err)
	writeError(w, http.StatusInternalServerError, "internal")
}

type dashboardJSON struct {
	Name   string `json:"name"`
	Public bool   `json:"public"`
}

func (s *Server) apiDashboards(w http.ResponseWriter, r *http.Request) {
	out := make([]dashboardJSON, 0, len(s.dashboards))
	for name, public := range s.dashboards {
		out = append(out, dashboardJSON{Name: name, Public: public})
	}
	slices.SortFunc(out, func(a, b dashboardJSON) int { return strings.Compare(a.Name, b.Name) })
	writeJSON(w, http.StatusOK, out)
}

type deviceHandler func(http.ResponseWriter, *http.Request, store.Device)

// withDeviceAccess resolves the device id and requires a session unless the device is public.
// Without a session, unknown and private devices get the same response.
func (s *Server) withDeviceAccess(h deviceHandler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, err := s.sessionUser(r)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			s.internalError(w, "session lookup", err)
			return
		}
		d, derr := s.store.Device(r.Context(), r.PathValue("id"))
		if derr != nil && !errors.Is(derr, store.ErrNotFound) {
			s.internalError(w, "device", derr)
			return
		}
		if err != nil && (derr != nil || !d.Public) {
			unauthorized(w, r)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		if derr != nil {
			if isAPI(r.URL.Path) {
				writeError(w, http.StatusNotFound, "not_found")
			} else {
				http.NotFound(w, r)
			}
			return
		}
		if err == nil {
			r = r.WithContext(context.WithValue(r.Context(), userKey, user))
		}
		h(w, r, d)
	})
}

func (s *Server) apiDevice(w http.ResponseWriter, r *http.Request, d store.Device) {
	writeJSON(w, http.StatusOK, deviceDetailJSON{deviceJSON: s.deviceJSON(d), Public: d.Public, LoggedIn: loggedIn(r)})
}

func (s *Server) apiLatest(w http.ResponseWriter, r *http.Request, d store.Device) {
	l, err := s.latest(r.Context(), d)
	if err != nil {
		s.internalError(w, "latest", err)
		return
	}
	if l == nil {
		writeError(w, http.StatusNotFound, "no_data")
		return
	}
	writeJSON(w, http.StatusOK, l)
}

func queryInt(r *http.Request, name string, required bool) (int64, bool) {
	v := r.URL.Query().Get(name)
	if v == "" {
		return 0, !required
	}
	n, err := strconv.ParseInt(v, 10, 64)
	return n, err == nil
}

func (s *Server) apiSamples(w http.ResponseWriter, r *http.Request, d store.Device) {
	from, ok := queryInt(r, "from", true)
	if !ok {
		validationError(w, "from")
		return
	}
	to, ok := queryInt(r, "to", true)
	if !ok || to <= from {
		validationError(w, "to")
		return
	}
	step, ok := queryInt(r, "step", false)
	if !ok || step < 0 {
		validationError(w, "step")
		return
	}
	if (to-from)/max(step, 60) > store.MaxPoints {
		writeError(w, http.StatusBadRequest, "too_many_points")
		return
	}
	pts, err := s.store.Points(r.Context(), d.ID, from, to, step)
	if errors.Is(err, store.ErrTooManyPoints) {
		writeError(w, http.StatusBadRequest, "too_many_points")
		return
	}
	if err != nil {
		s.internalError(w, "samples", err)
		return
	}
	if pts == nil {
		pts = []store.Point{}
	}
	writeJSON(w, http.StatusOK, samplesJSON{From: from, To: to, Step: step, Points: pts})
}
