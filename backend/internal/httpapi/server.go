package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/CKopoer/BiliSail/backend/sourceapi"
)

type Options struct {
	Now                func() time.Time
	Version            string
	MaxBodyBytes       int64
	StreamPollInterval time.Duration
	StreamHeartbeat    time.Duration
}

type Server struct {
	repository sourceapi.Repository
	auth       sourceapi.Authenticator
	options    Options
}

func NewHandler(repository sourceapi.Repository, auth sourceapi.Authenticator, options Options) *http.ServeMux {
	if options.Now == nil {
		options.Now = time.Now
	}
	if options.Version == "" {
		options.Version = "dev"
	}
	if options.MaxBodyBytes <= 0 {
		options.MaxBodyBytes = 1 << 20
	}
	if options.StreamPollInterval <= 0 {
		options.StreamPollInterval = 500 * time.Millisecond
	}
	if options.StreamHeartbeat <= 0 {
		options.StreamHeartbeat = 15 * time.Second
	}
	s := &Server{repository: repository, auth: auth, options: options}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", s.health)
	mux.HandleFunc("GET /api/v1", s.apiInfo)
	mux.HandleFunc("GET /api/v1/{$}", s.apiInfo)
	mux.Handle("GET /api/v1/sources", s.authorized(false, s.listSources))
	mux.Handle("PUT /api/v1/sources/{source}/capabilities", s.authorized(true, s.upsertCapabilities))
	mux.Handle("GET /api/v1/sources/{source}/capabilities", s.authorized(true, s.getCapabilities))
	mux.Handle("PUT /api/v1/sources/{source}/accounts/{account}", s.authorized(true, s.upsertAccount))
	mux.Handle("GET /api/v1/sources/{source}/accounts/{account}", s.authorized(true, s.getAccount))
	mux.Handle("POST /api/v1/sources/{source}/accounts/{account}/candidates:batch", s.authorized(true, s.ingestCandidates))
	mux.Handle("GET /api/v1/sources/{source}/accounts/{account}/candidates", s.authorized(true, s.listCandidates))
	mux.Handle("POST /api/v1/sources/{source}/accounts/{account}/events:batch", s.authorized(true, s.ingestEvents))
	mux.Handle("GET /api/v1/sources/{source}/accounts/{account}/events", s.authorized(true, s.listEvents))
	mux.Handle("POST /api/v1/sources/{source}/accounts/{account}/tasks", s.authorized(true, s.enqueueTask))
	mux.Handle("POST /api/v1/sources/{source}/accounts/{account}/tasks:claim", s.authorized(true, s.claimTask))
	mux.Handle("POST /api/v1/sources/{source}/accounts/{account}/tasks/{task}/renew", s.authorized(true, s.renewTaskLease))
	mux.Handle("POST /api/v1/sources/{source}/accounts/{account}/tasks/{task}/result", s.authorized(true, s.recordTaskResult))
	mux.Handle("GET /api/v1/sources/{source}/accounts/{account}/tasks/{task}", s.authorized(true, s.getTask))
	mux.Handle("POST /api/v1/sources/{source}/accounts/{account}/tasks/{task}/cancel", s.authorized(true, s.cancelTask))
	mux.Handle("GET /api/v1/sources/{source}/accounts/{account}/stream", s.authorized(true, s.stream))
	mux.HandleFunc("/api/", s.apiNotFound)
	mux.HandleFunc("/api", s.apiNotFound)
	return mux
}

type authorizedHandler func(http.ResponseWriter, *http.Request, sourceapi.Principal) error

func (s *Server) authorized(sourceRequired bool, next authorizedHandler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token, ok := bearerToken(r.Header.Get("Authorization"))
		if !ok {
			w.Header().Set("WWW-Authenticate", `Bearer realm="BiliSail API"`)
			s.writeError(w, sourceapi.Error(http.StatusUnauthorized, "unauthenticated", "a bearer token is required"))
			return
		}
		principal, err := s.auth.Authenticate(r.Context(), token)
		if err != nil || strings.TrimSpace(principal.ID) == "" {
			s.writeError(w, sourceapi.Error(http.StatusUnauthorized, "unauthenticated", "bearer token is invalid"))
			return
		}
		if sourceRequired {
			sourceID := r.PathValue("source")
			if !validSourceID(sourceID) {
				s.writeError(w, sourceapi.Error(http.StatusBadRequest, "invalid_source_id", "source ID is invalid"))
				return
			}
			if !principal.AllowsSource(sourceID) {
				s.writeError(w, sourceapi.Error(http.StatusForbidden, "source_scope_denied", "principal is not authorized for this source"))
				return
			}
			if accountID := r.PathValue("account"); accountID != "" && !validAccountID(accountID) {
				s.writeError(w, sourceapi.Error(http.StatusBadRequest, "invalid_account_id", "account ID is invalid"))
				return
			}
		}
		if !strings.HasSuffix(r.URL.Path, "/stream") {
			ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
			defer cancel()
			r = r.WithContext(ctx)
		}
		if err := next(w, r, principal); err != nil {
			s.writeError(w, err)
		}
	})
}

func bearerToken(value string) (string, bool) {
	if len(value) < 7 || !strings.EqualFold(value[:7], "Bearer ") {
		return "", false
	}
	token := strings.TrimSpace(value[7:])
	return token, token != "" && !strings.ContainsAny(token, " \t\r\n")
}

func (s *Server) health(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), time.Second)
	defer cancel()
	if err := s.repository.Ping(ctx); err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{
			"status": "unavailable", "version": s.options.Version,
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "version": s.options.Version})
}

func (s *Server) apiInfo(w http.ResponseWriter, r *http.Request) {
	s.writeData(w, http.StatusOK, map[string]any{
		"apiVersion":       sourceapi.ProtocolVersion,
		"capabilitiesPath": "/api/v1/sources",
		"streamTransport":  "server-sent-events",
	})
}

func (s *Server) apiNotFound(w http.ResponseWriter, r *http.Request) {
	if strings.HasPrefix(r.URL.Path, "/api/v") {
		version := strings.Split(strings.TrimPrefix(r.URL.Path, "/api/"), "/")[0]
		if version != "v1" {
			s.writeError(w, sourceapi.Error(http.StatusNotFound, "unsupported_api_version", "API version is not supported"))
			return
		}
	}
	s.writeError(w, sourceapi.Error(http.StatusNotFound, "not_found", "API route was not found"))
}

func (s *Server) writeData(w http.ResponseWriter, status int, data any) {
	writeJSON(w, status, map[string]any{"apiVersion": sourceapi.ProtocolVersion, "data": data})
}

func (s *Server) writeError(w http.ResponseWriter, err error) {
	apiErr, ok := sourceapi.AsAPIError(err)
	if !ok {
		apiErr = sourceapi.Error(http.StatusInternalServerError, "internal_error", "internal server error")
		if errors.Is(err, context.DeadlineExceeded) {
			apiErr = sourceapi.Error(http.StatusServiceUnavailable, "deadline_exceeded", "request deadline exceeded")
		}
	}
	writeJSON(w, apiErr.Status, map[string]any{
		"apiVersion": sourceapi.ProtocolVersion,
		"error":      map[string]string{"code": apiErr.Code, "message": apiErr.Message},
	})
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func (s *Server) decodeJSON(w http.ResponseWriter, r *http.Request, target any) error {
	r.Body = http.MaxBytesReader(w, r.Body, s.options.MaxBodyBytes)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		var maxBytes *http.MaxBytesError
		if errors.As(err, &maxBytes) {
			return sourceapi.Error(http.StatusRequestEntityTooLarge, "payload_too_large", "request body exceeds the 1 MiB limit")
		}
		return sourceapi.Error(http.StatusBadRequest, "invalid_json", "request body must be one valid JSON object")
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return sourceapi.Error(http.StatusBadRequest, "invalid_json", "request body must contain exactly one JSON value")
	}
	return nil
}

func (s *Server) nowMs() int64 {
	return s.options.Now().UTC().UnixMilli()
}

func validSourceID(value string) bool {
	return validToken(value, 64) && !strings.ContainsRune("._-", rune(value[0]))
}

func validAccountID(value string) bool {
	if len(value) == 0 || len(value) > 128 || strings.ContainsRune("._:-", rune(value[0])) {
		return false
	}
	for _, r := range value {
		if !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || strings.ContainsRune("._:-", r)) {
			return false
		}
	}
	return true
}

func validToken(value string, max int) bool {
	if len(value) == 0 || len(value) > max {
		return false
	}
	for _, r := range value {
		if !((r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || strings.ContainsRune("._-", r)) {
			return false
		}
	}
	return true
}

func validSourceType(value string) bool {
	return validToken(value, 64)
}

func parseLimit(value string, fallback int) (int, error) {
	if value == "" {
		return fallback, nil
	}
	limit, err := strconv.Atoi(value)
	if err != nil || limit < 1 || limit > 100 {
		return 0, sourceapi.Error(http.StatusBadRequest, "invalid_limit", "limit must be between 1 and 100")
	}
	return limit, nil
}
