package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"mime"
	"net/http"
	"strings"
	"time"
)

const (
	sessionHeader   = "X-Edu-Session"
	loginModeHeader = "X-Edu-Login-Mode"
	maxRequestBody  = 8 << 10
)

type chatServer struct {
	assistant *assistant
	sample    bool
	examModes map[string]bool
	timeout   time.Duration
	inFlight  chan struct{}
}

func (s *chatServer) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	mux.HandleFunc("POST /v1/chat", s.chat)
	mux.HandleFunc("/v1/chat", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Allow", http.MethodPost)
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed")
	})
	return mux
}

func (s *chatServer) chat(w http.ResponseWriter, r *http.Request) {
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/json" {
		writeError(w, http.StatusUnsupportedMediaType, "unsupported_media_type")
		return
	}
	select {
	case s.inFlight <- struct{}{}:
		defer func() { <-s.inFlight }()
	default:
		w.Header().Set("Retry-After", "1")
		writeError(w, http.StatusTooManyRequests, "busy")
		return
	}

	var input chatInput
	r.Body = http.MaxBytesReader(w, r.Body, maxRequestBody)
	if err := decodeJSON(r.Body, &input, true); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeError(w, http.StatusRequestEntityTooLarge, "request_too_large")
			return
		}
		writeError(w, http.StatusBadRequest, "invalid_request")
		return
	}
	if !validText(input.Message, 1000) ||
		(strings.TrimSpace(input.Context.WikiTopic) != "" && !validText(input.Context.WikiTopic, 64)) {
		writeError(w, http.StatusBadRequest, "invalid_request")
		return
	}

	session := strings.TrimSpace(r.Header.Get(sessionHeader))
	if len(r.Header.Values(sessionHeader)) > 1 || len(session) > 4096 {
		writeError(w, http.StatusBadRequest, "invalid_session_header")
		return
	}
	if !s.sample && session != "" && r.TLS == nil {
		writeError(w, http.StatusBadRequest, "secure_transport_required")
		return
	}
	modes := r.Header.Values(loginModeHeader)
	allowed := s.sample || (len(modes) == 1 && s.examModes[modes[0]])
	if len(modes) == 0 && session == "" && len(s.examModes) > 0 {
		// Let an unauthenticated caller reach the sign-in prompt.
		allowed = true
	}

	ctx, cancel := context.WithTimeout(r.Context(), s.timeout)
	defer cancel()
	out := s.assistant.respond(ctx, input, session, allowed)
	if r.Context().Err() != nil {
		return
	}
	if ctx.Err() != nil {
		out = reply{Code: "timeout", Text: "校园助手响应超时，请稍后重试。"}
	}

	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store, no-transform")
	w.Header().Set("X-Accel-Buffering", "no")
	if err := writeEvent(w, "text", map[string]string{"text": out.Text}); err != nil {
		return
	}
	if out.Component != nil {
		if err := writeEvent(w, "component", out.Component); err != nil {
			return
		}
	}
	_ = writeEvent(w, "done", struct {
		Code      string `json:"code"`
		WikiTopic string `json:"wikiTopic,omitempty"`
	}{Code: out.Code, WikiTopic: out.WikiTopic})
}

func writeEvent(w http.ResponseWriter, event string, payload any) error {
	data, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, data); err != nil {
		return err
	}
	return http.NewResponseController(w).Flush()
}

func writeError(w http.ResponseWriter, status int, code string) {
	writeJSON(w, status, map[string]string{"code": code})
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}
