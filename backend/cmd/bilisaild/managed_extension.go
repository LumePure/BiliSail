package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/CKopoer/BiliSail/backend/extensionbridge"
	"github.com/CKopoer/BiliSail/backend/internal/auth"
	"github.com/CKopoer/BiliSail/backend/platform/bilibili"
	"github.com/CKopoer/BiliSail/backend/sourceapi"
)

const (
	managedExtensionAddress = "127.0.0.1:18420"
	managedExtensionOrigin  = "chrome-extension://hnmohbjlmecmednhblnfcjdhiadapdbf"
	pairingProposalLifetime = 2 * time.Minute
)

type managedExtensionRepository interface {
	extensionbridge.Repository
	BindBilibiliExtensionDevice(ctx context.Context, principalID, accountID, fingerprint string, nowMs int64) error
}

type extensionPairingRequest struct {
	MID          string `json:"mid"`
	DeviceRecord string `json:"deviceRecord"`
}

type extensionProposal struct {
	request extensionPairingRequest
	expires time.Time
}

type localExtensionBinding struct {
	request extensionPairingRequest
	pairing *auth.Extension
	cookie  *managedCookieImport
	handler http.Handler
	context context.Context
	cancel  context.CancelFunc
}

type managedExtension struct {
	context       context.Context
	repository    managedExtensionRepository
	authenticator sourceapi.Authenticator
	principalID   string
	token         string
	stdout        io.Writer

	mu       sync.Mutex
	binding  *localExtensionBinding
	proposal extensionProposal
}

func newManagedExtension(ctx context.Context, repository managedExtensionRepository, authenticator sourceapi.Authenticator, principalID, token string, stdout io.Writer) *managedExtension {
	return &managedExtension{
		context: ctx, repository: repository, authenticator: authenticator,
		principalID: principalID, token: token, stdout: stdout,
	}
}

func (m *managedExtension) register(mux *http.ServeMux) {
	mux.HandleFunc("POST /api/local-extension/pairing", m.propose)
	mux.HandleFunc("OPTIONS /api/local-extension/pairing", m.proposalPreflight)
	mux.HandleFunc("GET /api/v1/local-extension/pairing", m.authorized(m.pending))
	mux.HandleFunc("PUT /api/v1/local-extension/pairing", m.authorized(m.configure))
	mux.HandleFunc("DELETE /api/v1/local-extension/pairing", m.authorized(m.remove))
}

func (m *managedExtension) withBridge(main http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/ping", "/api/auth/status", "/api/auth/extension-token", "/api/runtime-stream",
			"/api/bilibili/session", "/api/bilibili/cookie", "/api/sources/bili/next-task",
			"/api/sources/bili/task-result", "/api/events":
		default:
			main.ServeHTTP(w, r)
			return
		}

		// Some extension GET requests omit Origin. These remain authenticated
		// by the bridge if they require privileges. Mutations must carry it.
		if !allowedLocalRequest(r, r.Method == http.MethodGet) {
			localExtensionError(w, sourceapi.Error(403, "origin_denied", "local BiliSail extension origin required"))
			return
		}
		if r.Header.Get("Origin") == managedExtensionOrigin {
			localExtensionCORS(w)
		}

		if r.Method == http.MethodGet && r.URL.Path == "/api/ping" {
			localExtensionJSON(w, 200, map[string]string{"status": "ok", "service": "openbiliclaw-api"})
			return
		}
		if r.Method == http.MethodOptions && r.URL.Path == "/api/ping" {
			w.Header().Set("Access-Control-Allow-Methods", "GET, OPTIONS")
			w.WriteHeader(http.StatusNoContent)
			return
		}
		m.mu.Lock()
		binding := m.binding
		m.mu.Unlock()
		if binding == nil {
			if r.Method == http.MethodGet && r.URL.Path == "/api/auth/status" {
				localExtensionJSON(w, 200, map[string]bool{
					"enabled": true, "authenticated": false, "trust_loopback": false,
					"env_managed": true, "can_manage": false,
				})
			} else {
				localExtensionJSON(w, 403, map[string]string{"error": "extension_access_disabled"})
			}
			return
		}

		// Retiring a binding also cancels requests already dispatched to it.
		ctx, cancel := context.WithCancel(binding.context)
		stop := context.AfterFunc(r.Context(), cancel)
		defer cancel()
		defer stop()
		binding.handler.ServeHTTP(w, r.WithContext(ctx))
	})
}

func (m *managedExtension) proposalPreflight(w http.ResponseWriter, r *http.Request) {
	if !allowedLocalRequest(r, false) {
		localExtensionError(w, sourceapi.Error(403, "origin_denied", "local BiliSail extension origin required"))
		return
	}
	localExtensionCORS(w)
	w.Header().Set("Access-Control-Allow-Methods", "POST, OPTIONS")
	w.Header().Set("Access-Control-Allow-Headers", "Content-Type")
	w.WriteHeader(http.StatusNoContent)
}

func (m *managedExtension) propose(w http.ResponseWriter, r *http.Request) {
	if !allowedLocalRequest(r, false) {
		localExtensionError(w, sourceapi.Error(403, "origin_denied", "local BiliSail extension origin required"))
		return
	}
	localExtensionCORS(w)
	request, err := decodeExtensionPairingRequest(w, r)
	if err != nil {
		localExtensionError(w, err)
		return
	}

	now := time.Now()
	m.mu.Lock()
	approved := false
	if m.binding != nil && m.binding.request == request {
		approved = m.binding.pairing.CanExchange()
	} else if !now.Before(m.proposal.expires) || m.proposal.request == request {
		m.proposal = extensionProposal{request: request, expires: now.Add(pairingProposalLifetime)}
	}
	m.mu.Unlock()

	status := http.StatusAccepted
	if approved {
		status = http.StatusOK
	}
	localExtensionData(w, status, map[string]bool{"approved": approved})
}

func (m *managedExtension) authorized(handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !localExtensionRequest(r) || r.Header.Get("Origin") != "" {
			localExtensionError(w, sourceapi.Error(403, "local_app_required", "local BiliSail app required"))
			return
		}
		scheme, token, ok := strings.Cut(r.Header.Get("Authorization"), " ")
		if !ok || !strings.EqualFold(scheme, "Bearer") || token == "" {
			localExtensionError(w, sourceapi.Error(401, "unauthenticated", "application bearer required"))
			return
		}
		p, err := m.authenticator.Authenticate(r.Context(), token)
		if err != nil || p.ID == "" {
			localExtensionError(w, sourceapi.Error(401, "unauthenticated", "application bearer required"))
			return
		}
		if p.ID != m.principalID || !p.RecommendationProfile || !p.AllowsSource(bilibili.SourceID) {
			localExtensionError(w, sourceapi.Error(403, "pairing_scope_denied", "application pairing permission required"))
			return
		}
		handler(w, r)
	}
}

func (m *managedExtension) pending(w http.ResponseWriter, _ *http.Request) {
	m.mu.Lock()
	var proposal *extensionPairingRequest
	if time.Now().Before(m.proposal.expires) {
		request := m.proposal.request
		proposal = &request
	}
	m.mu.Unlock()
	localExtensionData(w, 200, struct {
		Proposal *extensionPairingRequest `json:"proposal"`
	}{proposal})
}

func (m *managedExtension) configure(w http.ResponseWriter, r *http.Request) {
	request, err := decodeExtensionPairingRequest(w, r)
	if err != nil {
		localExtensionError(w, err)
		return
	}
	accountID, _, _ := bilibili.StableAccountAlias(request.MID)
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	account, err := m.repository.GetAccount(ctx, m.principalID, bilibili.SourceID, accountID)
	if err != nil {
		localExtensionError(w, err)
		return
	}
	if account.PlatformAccountID != request.MID {
		localExtensionError(w, sourceapi.Error(409, "bilibili_account_mismatch", "local account mapping does not match the proposed MID"))
		return
	}
	if err := m.bind(ctx, request, accountID); err != nil {
		localExtensionError(w, err)
		return
	}
	localExtensionData(w, 200, struct{}{})
}

func (m *managedExtension) bind(requestContext context.Context, request extensionPairingRequest, accountID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.binding != nil && m.binding.request == request {
		return nil
	}

	var nonce [32]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return err
	}
	pairing, err := auth.NewExtension(auth.ExtensionConfig{
		Record: request.DeviceRecord, Origin: managedExtensionOrigin, PrincipalID: m.principalID,
		SourceID: bilibili.SourceID, AccountID: accountID, SessionEpoch: hex.EncodeToString(nonce[:]),
		RequireActivation: true,
	}, m.token, time.Now)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(m.context)
	cookie := newManagedCookieImport(pairing, accountID, m.stdout)
	mux := http.NewServeMux()
	if err := registerLegacyExtensionBridge(mux, &extensionbridge.Options{
		Pairing: pairing, Repository: m.repository, Origin: managedExtensionOrigin, Context: ctx,
		CookieHandoff: cookie, CookieRequests: cookie.requests,
	}); err != nil {
		cancel()
		return err
	}
	m.retireBinding()
	// Retain a device identity for epoch continuity without storing the
	// browser's key or its verifier in the account database.
	fingerprint := sha256.Sum256([]byte(request.DeviceRecord))
	if err := m.repository.BindBilibiliExtensionDevice(requestContext, m.principalID, accountID, hex.EncodeToString(fingerprint[:]), time.Now().UnixMilli()); err != nil {
		cancel()
		return err
	}
	m.binding = &localExtensionBinding{request: request, pairing: pairing, cookie: cookie, handler: mux, context: ctx, cancel: cancel}
	m.proposal = extensionProposal{}
	return nil
}

func (m *managedExtension) remove(w http.ResponseWriter, _ *http.Request) {
	m.close()
	localExtensionData(w, 200, struct{}{})
}

func (m *managedExtension) close() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.retireBinding()
	m.proposal = extensionProposal{}
}

// retireBinding runs with mu held, so the private desktop command cannot
// reactivate or open an import window on a retired binding.
func (m *managedExtension) retireBinding() {
	if m.binding != nil {
		m.binding.pairing.Deactivate()
		m.binding.cookie.cancelWindow()
		m.binding.cancel()
		m.binding = nil
	}
}

func (m *managedExtension) command(command, arguments string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	binding := m.binding
	if binding == nil {
		return
	}
	switch command {
	case "BILISAIL_ACTIVATE_EXTENSION":
		if arguments == binding.request.MID+" "+binding.request.DeviceRecord {
			binding.pairing.Activate()
		}
	case "BILISAIL_DEACTIVATE_EXTENSION":
		binding.pairing.Deactivate()
		binding.cookie.cancelWindow()
	default:
		binding.cookie.command(command, arguments)
	}
}

func localExtensionRequest(r *http.Request) bool {
	peer, _, err := net.SplitHostPort(r.RemoteAddr)
	return err == nil && net.ParseIP(peer).IsLoopback() && r.Host == managedExtensionAddress
}

func allowedLocalRequest(r *http.Request, allowNoOrigin bool) bool {
	origin := r.Header.Values("Origin")
	return localExtensionRequest(r) &&
		(len(origin) == 1 && origin[0] == managedExtensionOrigin || allowNoOrigin && len(origin) == 0)
}

func localExtensionCORS(w http.ResponseWriter) {
	w.Header().Add("Vary", "Origin")
	w.Header().Set("Access-Control-Allow-Origin", managedExtensionOrigin)
}

func decodeExtensionPairingRequest(w http.ResponseWriter, r *http.Request) (extensionPairingRequest, error) {
	var request extensionPairingRequest
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024))
	d.DisallowUnknownFields()
	err := d.Decode(&request)
	if err == nil {
		err = d.Decode(new(any))
		if err == io.EOF {
			_, mid, invalid := bilibili.StableAccountAlias(request.MID)
			if invalid == nil && mid == request.MID && auth.ValidExtensionDeviceRecord(request.DeviceRecord) {
				return request, nil
			}
		}
	}
	var large *http.MaxBytesError
	if errors.As(err, &large) {
		return extensionPairingRequest{}, sourceapi.Error(413, "payload_too_large", "pairing request is too large")
	}
	return extensionPairingRequest{}, sourceapi.Error(400, "invalid_pairing_request", "canonical MID and device record required")
}

func localExtensionData(w http.ResponseWriter, status int, data any) {
	localExtensionJSON(w, status, map[string]any{"apiVersion": sourceapi.ProtocolVersion, "data": data})
}

func localExtensionError(w http.ResponseWriter, err error) {
	safe, ok := sourceapi.AsAPIError(err)
	if !ok {
		safe = sourceapi.Error(500, "internal_error", "the service could not complete the request")
	}
	localExtensionJSON(w, safe.Status, map[string]any{
		"apiVersion": sourceapi.ProtocolVersion,
		"error":      map[string]string{"code": safe.Code, "message": safe.Message},
	})
}

func localExtensionJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}
