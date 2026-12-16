package hub

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"

	"freewhatsapp/gateway/store"
	"freewhatsapp/protocol"
)

type Enroller interface {
	EnrollNewDevice(ctx context.Context, token, os, arch, version string) (string, string, store.Connection, error)
}

type enrollRequest struct {
	Token        string `json:"token"`
	OS           string `json:"os"`
	Arch         string `json:"arch"`
	AgentVersion string `json:"agent_version"`
}

type enrollResponse struct {
	DeviceID     string `json:"device_id"`
	Credential   string `json:"credential"`
	ConnectionID string `json:"connection_id"`
}

// EnrollHandler serves POST /agent/enroll: a first install trades its activation token for a device credential.
func EnrollHandler(e Enroller) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		var req enrollRequest
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil || req.Token == "" {
			writeJSON(w, http.StatusBadRequest, errorBody(protocol.ErrCodeBadRequest))
			return
		}
		devID, cred, conn, err := e.EnrollNewDevice(r.Context(), req.Token, req.OS, req.Arch, req.AgentVersion)
		switch {
		case errors.Is(err, store.ErrTokenInvalid):
			writeJSON(w, http.StatusGone, errorBody("token_invalid"))
		case err != nil:
			log.Printf("hub: enroll: %v", err)
			writeJSON(w, http.StatusInternalServerError, errorBody(protocol.ErrCodeInternal))
		default:
			writeJSON(w, http.StatusOK, enrollResponse{DeviceID: devID, Credential: cred, ConnectionID: conn.ID})
		}
	})
}

func errorBody(code string) any {
	return map[string]map[string]string{"error": {"code": code}}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
