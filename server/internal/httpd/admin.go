package httpd

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/Woife5/whats-the-temperature/server/internal/auth"
	"github.com/Woife5/whats-the-temperature/server/internal/store"
)

const maxAdminBody = 4096

// requireAdmin answers like an unknown route unless the session user is an admin:
// logged out gets the usual login redirect or 401, other users get a 404.
func (s *Server) requireAdmin(h http.HandlerFunc) http.Handler {
	return s.requireSession(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		admin, err := s.store.IsAdmin(r.Context(), actor(r))
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			s.internalError(w, "admin lookup", err)
			return
		}
		if !admin {
			http.NotFound(w, r)
			return
		}
		h(w, r)
	}))
}

func actor(r *http.Request) string {
	u, _ := r.Context().Value(userKey).(string)
	return u
}

func (s *Server) audit(r *http.Request, action, target string, attrs ...any) {
	s.log.Info("admin action", append([]any{"actor", actor(r), "action", action, "target", target}, attrs...)...)
}

// decodeBody decodes a small JSON body and writes a 400 on failure.
func decodeBody(w http.ResponseWriter, r *http.Request, v any) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxAdminBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json")
		return false
	}
	return true
}

func (s *Server) adminPage(w http.ResponseWriter, r *http.Request) {
	s.serveFile(w, r, "admin/"+r.PathValue("path"))
}

type meJSON struct {
	Username string `json:"username"`
	Admin    bool   `json:"admin"`
}

func (s *Server) apiMe(w http.ResponseWriter, r *http.Request) {
	admin, err := s.store.IsAdmin(r.Context(), actor(r))
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		s.internalError(w, "admin lookup", err)
		return
	}
	writeJSON(w, http.StatusOK, meJSON{Username: actor(r), Admin: admin})
}

type adminDeviceJSON struct {
	deviceListItem
	Public    bool    `json:"public"`
	FW        *string `json:"fw"`
	CreatedAt int64   `json:"created_at"`
}

func (s *Server) adminDeviceJSON(ctx context.Context, d store.Device) (adminDeviceJSON, error) {
	l, err := s.latest(ctx, d)
	return adminDeviceJSON{
		deviceListItem: deviceListItem{deviceJSON: s.deviceJSON(d), Latest: l},
		Public:         d.Public,
		FW:             d.FWVersion,
		CreatedAt:      d.CreatedAt,
	}, err
}

func (s *Server) adminDevices(w http.ResponseWriter, r *http.Request) {
	devices, err := s.store.Devices(r.Context())
	if err != nil {
		s.internalError(w, "list devices", err)
		return
	}
	out := make([]adminDeviceJSON, 0, len(devices))
	for _, d := range devices {
		j, err := s.adminDeviceJSON(r.Context(), d)
		if err != nil {
			s.internalError(w, "latest", err)
			return
		}
		out = append(out, j)
	}
	writeJSON(w, http.StatusOK, out)
}

type createDeviceBody struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Public bool   `json:"public"`
}

type secretJSON struct {
	adminDeviceJSON
	Secret string `json:"secret"`
}

func validName(n string) bool {
	return strings.TrimSpace(n) != "" && len(n) <= 100
}

func (s *Server) adminCreateDevice(w http.ResponseWriter, r *http.Request) {
	var in createDeviceBody
	if !decodeBody(w, r, &in) {
		return
	}
	in.Name = strings.TrimSpace(in.Name)
	if !store.ValidDeviceID(in.ID) {
		validationError(w, "id")
		return
	}
	if !validName(in.Name) {
		validationError(w, "name")
		return
	}
	d := store.Device{ID: in.ID, Name: in.Name, IngestSecret: auth.GenerateSecret(), Public: in.Public, CreatedAt: s.Now().Unix()}
	err := s.store.CreateDevice(r.Context(), d)
	if errors.Is(err, store.ErrConflict) {
		writeError(w, http.StatusConflict, "conflict")
		return
	}
	if err != nil {
		s.internalError(w, "create device", err)
		return
	}
	s.audit(r, "device.create", d.ID, "public", d.Public)
	j, err := s.adminDeviceJSON(r.Context(), d)
	if err != nil {
		s.internalError(w, "latest", err)
		return
	}
	writeJSON(w, http.StatusCreated, secretJSON{adminDeviceJSON: j, Secret: d.IngestSecret})
}

type patchDeviceBody struct {
	Name   *string `json:"name"`
	Public *bool   `json:"public"`
}

// storeErr writes the response for a store error; ErrNotFound becomes a 404.
func (s *Server) storeErr(w http.ResponseWriter, msg string, err error) {
	switch {
	case errors.Is(err, store.ErrNotFound):
		writeError(w, http.StatusNotFound, "not_found")
	case errors.Is(err, store.ErrLastAdmin):
		writeError(w, http.StatusConflict, "last_admin")
	default:
		s.internalError(w, msg, err)
	}
}

func (s *Server) adminPatchDevice(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var in patchDeviceBody
	if !decodeBody(w, r, &in) {
		return
	}
	if in.Name != nil {
		*in.Name = strings.TrimSpace(*in.Name)
		if !validName(*in.Name) {
			validationError(w, "name")
			return
		}
	}
	ctx := r.Context()
	if in.Name != nil {
		if err := s.store.SetName(ctx, id, *in.Name); err != nil {
			s.storeErr(w, "set name", err)
			return
		}
		s.audit(r, "device.rename", id)
	}
	if in.Public != nil {
		if err := s.store.SetPublic(ctx, id, *in.Public); err != nil {
			s.storeErr(w, "set public", err)
			return
		}
		s.audit(r, "device.set_public", id, "public", *in.Public)
	}
	d, err := s.store.Device(ctx, id)
	if err != nil {
		s.storeErr(w, "device", err)
		return
	}
	j, err := s.adminDeviceJSON(ctx, d)
	if err != nil {
		s.internalError(w, "latest", err)
		return
	}
	writeJSON(w, http.StatusOK, j)
}

func (s *Server) adminDeleteDevice(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := s.store.DeleteDevice(r.Context(), id); err != nil {
		s.storeErr(w, "delete device", err)
		return
	}
	s.audit(r, "device.delete", id)
	w.WriteHeader(http.StatusNoContent)
}

type sampleRangeJSON struct {
	From  int64       `json:"from"`
	To    int64       `json:"to"`
	Count int64       `json:"count"`
	First *latestJSON `json:"first"`
	Last  *latestJSON `json:"last"`
}

func sampleJSON(sm store.Sample) *latestJSON {
	return &latestJSON{
		TS:          sm.TS,
		Temperature: sm.Temperature,
		Humidity:    sm.Humidity,
		AbsHumidity: store.AbsoluteHumidity(sm.Temperature, sm.Humidity),
		RSSI:        sm.RSSI,
	}
}

// sampleRange reads ?from&to (unix seconds, half-open) and checks the device exists.
func (s *Server) sampleRange(w http.ResponseWriter, r *http.Request) (id string, from, to int64, ok bool) {
	id = r.PathValue("id")
	from, ok = queryInt(r, "from", true)
	if !ok {
		validationError(w, "from")
		return
	}
	to, ok = queryInt(r, "to", true)
	if !ok || to <= from {
		validationError(w, "to")
		return id, from, to, false
	}
	if _, err := s.store.Device(r.Context(), id); err != nil {
		s.storeErr(w, "device", err)
		return id, from, to, false
	}
	return id, from, to, true
}

func (s *Server) adminSampleRange(w http.ResponseWriter, r *http.Request) {
	id, from, to, ok := s.sampleRange(w, r)
	if !ok {
		return
	}
	n, first, last, err := s.store.SampleRange(r.Context(), id, from, to)
	if err != nil {
		s.internalError(w, "sample range", err)
		return
	}
	out := sampleRangeJSON{From: from, To: to, Count: n}
	if n > 0 {
		out.First, out.Last = sampleJSON(first), sampleJSON(last)
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) adminDeleteSamples(w http.ResponseWriter, r *http.Request) {
	id, from, to, ok := s.sampleRange(w, r)
	if !ok {
		return
	}
	n, err := s.store.DeleteSamples(r.Context(), id, from, to)
	if err != nil {
		s.internalError(w, "delete samples", err)
		return
	}
	s.audit(r, "samples.delete", id, "from", from, "to", to, "deleted", n)
	writeJSON(w, http.StatusOK, map[string]int64{"deleted": n})
}

type userJSON struct {
	Username  string `json:"username"`
	Admin     bool   `json:"admin"`
	CreatedAt int64  `json:"created_at"`
}

func (s *Server) adminUsers(w http.ResponseWriter, r *http.Request) {
	users, err := s.store.Users(r.Context())
	if err != nil {
		s.internalError(w, "list users", err)
		return
	}
	out := make([]userJSON, 0, len(users))
	for _, u := range users {
		out = append(out, userJSON{Username: u.Username, Admin: u.Admin, CreatedAt: u.CreatedAt})
	}
	writeJSON(w, http.StatusOK, out)
}

type passwordJSON struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

func (s *Server) adminCreateUser(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Username string `json:"username"`
		Admin    bool   `json:"admin"`
	}
	if !decodeBody(w, r, &in) {
		return
	}
	in.Username = strings.ToLower(strings.TrimSpace(in.Username))
	if !store.ValidUsername(in.Username) {
		validationError(w, "username")
		return
	}
	password := auth.GeneratePassword()
	hash, err := auth.HashPassword(password)
	if err != nil {
		s.internalError(w, "hash password", err)
		return
	}
	err = s.store.CreateUser(r.Context(), in.Username, hash, in.Admin, s.Now().Unix())
	if errors.Is(err, store.ErrConflict) {
		writeError(w, http.StatusConflict, "conflict")
		return
	}
	if err != nil {
		s.internalError(w, "create user", err)
		return
	}
	s.audit(r, "user.create", in.Username, "admin", in.Admin)
	writeJSON(w, http.StatusCreated, passwordJSON{Username: in.Username, Password: password})
}

func (s *Server) adminResetPassword(w http.ResponseWriter, r *http.Request) {
	username := r.PathValue("username")
	password := auth.GeneratePassword()
	hash, err := auth.HashPassword(password)
	if err != nil {
		s.internalError(w, "hash password", err)
		return
	}
	if err := s.store.SetPasswordHash(r.Context(), username, hash); err != nil {
		s.storeErr(w, "set password", err)
		return
	}
	s.audit(r, "user.reset_password", username)
	writeJSON(w, http.StatusOK, passwordJSON{Username: username, Password: password})
}

func (s *Server) adminLogoutUser(w http.ResponseWriter, r *http.Request) {
	username := r.PathValue("username")
	if _, err := s.store.IsAdmin(r.Context(), username); err != nil {
		s.storeErr(w, "user", err)
		return
	}
	n, err := s.store.DeleteUserSessions(r.Context(), username)
	if err != nil {
		s.internalError(w, "delete sessions", err)
		return
	}
	s.audit(r, "user.logout_all", username, "sessions", n)
	writeJSON(w, http.StatusOK, map[string]int64{"deleted": n})
}

func (s *Server) adminPatchUser(w http.ResponseWriter, r *http.Request) {
	username := r.PathValue("username")
	var in struct {
		Admin *bool `json:"admin"`
	}
	if !decodeBody(w, r, &in) {
		return
	}
	if in.Admin == nil {
		validationError(w, "admin")
		return
	}
	if err := s.store.SetAdmin(r.Context(), username, *in.Admin, true); err != nil {
		s.storeErr(w, "set admin", err)
		return
	}
	s.audit(r, "user.set_admin", username, "admin", *in.Admin)
	writeJSON(w, http.StatusOK, meJSON{Username: username, Admin: *in.Admin})
}

func (s *Server) adminDeleteUser(w http.ResponseWriter, r *http.Request) {
	username := r.PathValue("username")
	if err := s.store.DeleteUser(r.Context(), username, true); err != nil {
		s.storeErr(w, "delete user", err)
		return
	}
	s.audit(r, "user.delete", username)
	w.WriteHeader(http.StatusNoContent)
}
