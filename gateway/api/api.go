// Package api is the REST API the CRM uses to manage connections and send messages.
package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"freewhatsapp/gateway/conns"
	"freewhatsapp/gateway/router"
	"freewhatsapp/gateway/store"
	"freewhatsapp/protocol"
)

// Caller sends a request to a device's agent and waits for the response.
type Caller interface {
	Call(ctx context.Context, deviceID string, req protocol.Envelope) (protocol.Envelope, error)
}

type handler struct {
	mux     *http.ServeMux
	st      *store.Store
	svc     *conns.Service
	rt      Caller
	timeout time.Duration
}

type ctxKey struct{}

func New(st *store.Store, svc *conns.Service, rt Caller) http.Handler {
	h := &handler{mux: http.NewServeMux(), st: st, svc: svc, rt: rt, timeout: 30 * time.Second}
	h.mux.HandleFunc("POST /v1/connections", h.auth(h.create))
	h.mux.HandleFunc("GET /v1/connections", h.auth(h.list))
	h.mux.HandleFunc("GET /v1/connections/{id}", h.auth(h.get))
	h.mux.HandleFunc("POST /v1/connections/{id}/installer", h.auth(h.installer))
	h.mux.HandleFunc("DELETE /v1/connections/{id}", h.auth(h.revoke))
	h.mux.HandleFunc("POST /v1/connections/{id}/messages", h.auth(h.send))
	h.mux.HandleFunc("POST /v1/connections/{id}/check-number", h.auth(h.checkNumber))
	return h
}

func (h *handler) ServeHTTP(w http.ResponseWriter, r *http.Request) { h.mux.ServeHTTP(w, r) }

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, map[string]any{"error": map[string]string{"code": code, "message": msg}})
}

func (h *handler) auth(next func(http.ResponseWriter, *http.Request, store.Account)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		key, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok || key == "" {
			writeErr(w, 401, "unauthorized", "missing or invalid API key")
			return
		}
		acc, err := h.st.AccountByAPIKey(r.Context(), key)
		if errors.Is(err, store.ErrNotFound) {
			writeErr(w, 401, "unauthorized", "missing or invalid API key")
			return
		} else if err != nil {
			writeErr(w, 500, "internal", "internal error")
			return
		}
		next(w, r, acc)
	}
}

// fail maps store errors: not found -> 404, anything else -> 500.
func fail(w http.ResponseWriter, err error) {
	if errors.Is(err, store.ErrNotFound) {
		writeErr(w, 404, "not_found", "connection not found")
		return
	}
	writeErr(w, 500, "internal", "internal error")
}

func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(v); err != nil {
		writeErr(w, 400, "bad_request", "invalid JSON body")
		return false
	}
	return true
}

type connView struct {
	ID           string     `json:"id"`
	Name         string     `json:"name"`
	Status       string     `json:"status"`
	JID          string     `json:"jid"`
	DeviceOS     string     `json:"device_os"`
	AgentVersion string     `json:"agent_version"`
	LastSeen     *time.Time `json:"last_seen"`
}

func (h *handler) view(ctx context.Context, c store.Connection) connView {
	v := connView{ID: c.ID, Name: c.Name, Status: c.Status, JID: c.JID}
	if c.DeviceID != "" {
		if d, err := h.st.GetDevice(ctx, c.DeviceID); err == nil {
			v.DeviceOS, v.AgentVersion = d.OS, d.AgentVersion
			if !d.LastSeen.IsZero() {
				v.LastSeen = &d.LastSeen
			}
		}
	}
	return v
}

func (h *handler) create(w http.ResponseWriter, r *http.Request, acc store.Account) {
	var b struct{ Name string }
	if !decode(w, r, &b) {
		return
	}
	if strings.TrimSpace(b.Name) == "" {
		writeErr(w, 400, "bad_request", "name is required")
		return
	}
	c, url, err := h.svc.Create(r.Context(), acc.ID, b.Name)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, 201, map[string]string{"id": c.ID, "name": c.Name, "status": c.Status, "installer_url": url})
}

func (h *handler) list(w http.ResponseWriter, r *http.Request, acc store.Account) {
	cs, err := h.st.ListConnections(r.Context(), acc.ID)
	if err != nil {
		fail(w, err)
		return
	}
	out := make([]connView, 0, len(cs))
	for _, c := range cs {
		out = append(out, h.view(r.Context(), c))
	}
	writeJSON(w, 200, out)
}

func (h *handler) get(w http.ResponseWriter, r *http.Request, acc store.Account) {
	c, err := h.st.GetConnection(r.Context(), acc.ID, r.PathValue("id"))
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, 200, h.view(r.Context(), c))
}

func (h *handler) installer(w http.ResponseWriter, r *http.Request, acc store.Account) {
	url, err := h.svc.Reissue(r.Context(), acc.ID, r.PathValue("id"))
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, 200, map[string]string{"installer_url": url})
}

func (h *handler) revoke(w http.ResponseWriter, r *http.Request, acc store.Account) {
	if err := h.svc.Revoke(r.Context(), acc.ID, r.PathValue("id")); err != nil {
		fail(w, err)
		return
	}
	w.WriteHeader(204)
}

type sendBody struct {
	To       string `json:"to"`
	Type     string `json:"type"`
	Text     string `json:"text"`
	URL      string `json:"url"`
	Caption  string `json:"caption"`
	FileName string `json:"file_name"`
	MimeType string `json:"mime_type"`
}

func (h *handler) send(w http.ResponseWriter, r *http.Request, acc store.Account) {
	var b sendBody
	if !decode(w, r, &b) {
		return
	}
	var reqType string
	var payload any
	switch b.Type {
	case "text":
		if b.Text == "" {
			writeErr(w, 400, "bad_request", "text is required")
			return
		}
		reqType, payload = protocol.TypeSendText, protocol.SendText{To: b.To, Text: b.Text}
	case "image", "audio", "video", "document":
		if b.URL == "" {
			writeErr(w, 400, "bad_request", "url is required")
			return
		}
		reqType = protocol.TypeSendMedia
		payload = protocol.SendMedia{To: b.To, Kind: b.Type, URL: b.URL, Caption: b.Caption, FileName: b.FileName, MimeType: b.MimeType}
	default:
		writeErr(w, 400, "bad_request", "type must be text, image, audio, video or document")
		return
	}
	if b.To == "" {
		writeErr(w, 400, "bad_request", "to is required")
		return
	}
	h.call(w, r, acc, reqType, payload)
}

func (h *handler) checkNumber(w http.ResponseWriter, r *http.Request, acc store.Account) {
	var b protocol.CheckNumber
	if !decode(w, r, &b) {
		return
	}
	if b.Phone == "" {
		writeErr(w, 400, "bad_request", "phone is required")
		return
	}
	h.call(w, r, acc, protocol.TypeCheckNumber, b)
}

// call forwards a request to the connection's agent and relays the response payload.
func (h *handler) call(w http.ResponseWriter, r *http.Request, acc store.Account, typ string, payload any) {
	c, err := h.st.GetConnection(r.Context(), acc.ID, r.PathValue("id"))
	if err != nil {
		fail(w, err)
		return
	}
	if c.DeviceID == "" || c.Status != protocol.StatusConnected {
		writeErr(w, 409, protocol.ErrCodeOffline, "connection is not online")
		return
	}
	req, err := protocol.NewRequest(typ, c.ID, payload)
	if err != nil {
		writeErr(w, 500, "internal", "internal error")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), h.timeout)
	defer cancel()
	resp, err := h.rt.Call(ctx, c.DeviceID, req)
	switch {
	case errors.Is(err, router.ErrOffline):
		writeErr(w, 409, protocol.ErrCodeOffline, "connection is not online")
	case errors.Is(err, context.DeadlineExceeded):
		writeErr(w, 504, protocol.ErrCodeTimeout, "agent did not respond in time")
	case err != nil:
		writeErr(w, 502, "agent_error", "agent call failed")
	case resp.Error != nil:
		status, code := 502, "agent_error"
		switch resp.Error.Code {
		case protocol.ErrCodeNotOnWhatsApp:
			status, code = 422, protocol.ErrCodeNotOnWhatsApp
		case protocol.ErrCodeBadRequest:
			status, code = 400, protocol.ErrCodeBadRequest
		case protocol.ErrCodeOffline, protocol.ErrCodeUnknownConnection:
			status, code = 409, protocol.ErrCodeOffline
		}
		writeErr(w, status, code, resp.Error.Message)
	default:
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(resp.Payload)
	}
}
