package recommendationapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/CKopoer/BiliSail/backend/internal/profile"
	rec "github.com/CKopoer/BiliSail/backend/internal/recommendation"
	"github.com/CKopoer/BiliSail/backend/sourceapi"
)

type Service interface {
	Features() rec.Features
	Start(context.Context, sourceapi.Principal, profile.Scope, rec.StartInput) (rec.Run, error)
	Page(context.Context, sourceapi.Principal, profile.Scope, string, string, int) (rec.Page, error)
	Runs(context.Context, sourceapi.Principal, profile.Scope, string, int) ([]rec.Run, error)
	History(context.Context, sourceapi.Principal, profile.Scope, string, int, int) ([]rec.Entry, error)
	Impress(context.Context, sourceapi.Principal, profile.Scope, string, []int) error
	Feedback(context.Context, sourceapi.Principal, profile.Scope, string, int, string) error
	Open(context.Context, sourceapi.Principal, profile.Scope, string, int) error
	SavedItems(context.Context, sourceapi.Principal, profile.Scope, string, string, int) ([]rec.SavedItem, string, error)
	ChangeSaved(context.Context, sourceapi.Principal, profile.Scope, string, string, rec.SavedChange) (rec.SavedItem, error)
	LibraryHistory(context.Context, sourceapi.Principal, profile.Scope, string, string, int) ([]rec.HistoryItem, string, error)
	Profile(context.Context, sourceapi.Principal, profile.Scope) (profile.View, error)
	Edit(context.Context, sourceapi.Principal, profile.Scope, profile.Edit) (profile.View, error)
	Correct(context.Context, sourceapi.Principal, profile.Scope, profile.Correction) (profile.View, error)
	Rebuild(context.Context, sourceapi.Principal, profile.Scope, bool) (profile.View, error)
	Evidence(context.Context, sourceapi.Principal, profile.Scope, int64, int) ([]profile.Evidence, error)
	RetractEvent(context.Context, sourceapi.Principal, profile.Scope, int64) error
	Propose(context.Context, sourceapi.Principal, profile.Scope, string, string) (profile.Probe, error)
	GenerateProbes(context.Context, sourceapi.Principal, profile.Scope) (profile.View, error)
	GenerateProbesWithModel(context.Context, sourceapi.Principal, profile.Scope, bool) (profile.View, error)
	Discovery(context.Context, sourceapi.Principal, profile.Scope) (rec.DiscoveryHints, error)
	Pipeline(context.Context, sourceapi.Principal, profile.Scope) (rec.PipelineStatus, error)
	Refresh(context.Context, sourceapi.Principal, profile.Scope) (rec.PipelineStatus, error)
	ProbeAction(context.Context, sourceapi.Principal, profile.Scope, string, string) (profile.View, error)
}

// NewHandler is standalone. Routes also returns the exact patterns for a
// composition root that shares a mux with the existing source API.
func NewHandler(svc Service, auth sourceapi.Authenticator) *http.ServeMux {
	mux := http.NewServeMux()
	for pattern, handler := range Routes(svc, auth) {
		mux.Handle(pattern, handler)
	}
	return mux
}

type request struct {
	*http.Request
	p     sourceapi.Principal
	scope profile.Scope
}
type action func(http.ResponseWriter, request) (any, error)

const accountPath = "/api/v1/sources/{source}/accounts/{account}"
const recommendations = accountPath + "/recommendations"
const runPath = recommendations + "/{run}"
const profilePath = accountPath + "/profile"

const (
	requestBudget   = 10 * time.Second
	rankingBudget   = 100 * time.Second
	inferenceBudget = 65 * time.Second
)

func Routes(s Service, auth sourceapi.Authenticator) map[string]http.Handler {
	routes := make(map[string]http.Handler)
	routeWithBudget := func(pattern string, status int, budget time.Duration, f action) {
		routes[pattern] = authorized(auth, status, budget, f)
	}
	route := func(pattern string, status int, f action) { routeWithBudget(pattern, status, requestBudget, f) }
	route("GET /api/v1/recommendation-features", 200, func(_ http.ResponseWriter, _ request) (any, error) { return s.Features(), nil })
	routeWithBudget("POST "+recommendations, 201, rankingBudget, func(w http.ResponseWriter, r request) (any, error) {
		input, err := decode[rec.StartInput](w, r)
		if err != nil {
			return nil, err
		}
		return s.Start(r.Context(), r.p, r.scope, input)
	})
	route("GET "+recommendations, 200, func(_ http.ResponseWriter, r request) (any, error) {
		q := r.URL.Query()
		n, err := limit(q.Get("limit"))
		if err != nil {
			return nil, err
		}
		items, err := s.Runs(r.Context(), r.p, r.scope, q.Get("before"), n)
		if err != nil {
			return nil, err
		}
		next := ""
		if len(items) == n {
			next = items[len(items)-1].ID
		}
		return resultPage[rec.Run]{Items: items, Next: next}, nil
	})
	route("GET "+runPath, 200, func(_ http.ResponseWriter, r request) (any, error) {
		q := r.URL.Query()
		n, err := limit(q.Get("limit"))
		if err != nil {
			return nil, err
		}
		return s.Page(r.Context(), r.p, r.scope, r.PathValue("run"), q.Get("cursor"), n)
	})
	route("GET "+runPath+"/history", 200, func(_ http.ResponseWriter, r request) (any, error) {
		q := r.URL.Query()
		n, err := limit(q.Get("limit"))
		if err != nil {
			return nil, err
		}
		after, err := integer(q.Get("after"), 0, 0, 200)
		if err != nil {
			return nil, err
		}
		items, err := s.History(r.Context(), r.p, r.scope, r.PathValue("run"), int(after), n)
		if err != nil {
			return nil, err
		}
		next := ""
		if len(items) == n {
			next = strconv.Itoa(items[len(items)-1].Rank)
		}
		return resultPage[rec.Entry]{Items: items, Next: next}, nil
	})
	route("POST "+runPath+"/impressions", 200, func(w http.ResponseWriter, r request) (any, error) {
		input, err := decode[struct {
			Ranks []int `json:"ranks"`
		}](w, r)
		if err != nil {
			return nil, err
		}
		return ack(s.Impress(r.Context(), r.p, r.scope, r.PathValue("run"), input.Ranks))
	})
	feedback := func(kind string, r request) (any, error) {
		rank, err := integer(r.PathValue("rank"), 0, 1, 200)
		if err != nil {
			return nil, err
		}
		return ack(s.Feedback(r.Context(), r.p, r.scope, r.PathValue("run"), int(rank), kind))
	}
	route("PUT "+runPath+"/feedback/{rank}", 200, func(w http.ResponseWriter, r request) (any, error) {
		input, err := decode[struct {
			Kind string `json:"kind"`
		}](w, r)
		if err != nil {
			return nil, err
		}
		if input.Kind == "" {
			return nil, sourceapi.Error(400, "invalid_feedback", "kind is required; use DELETE to retract")
		}
		return feedback(input.Kind, r)
	})
	route("DELETE "+runPath+"/feedback/{rank}", 200, func(_ http.ResponseWriter, r request) (any, error) { return feedback("", r) })
	route("POST "+runPath+"/opens/{rank}", 200, func(_ http.ResponseWriter, r request) (any, error) {
		rank, err := integer(r.PathValue("rank"), 0, 1, 200)
		if err != nil {
			return nil, err
		}
		return ack(s.Open(r.Context(), r.p, r.scope, r.PathValue("run"), int(rank)))
	})
	mountLibrary(route, s)
	route("GET "+profilePath, 200, func(_ http.ResponseWriter, r request) (any, error) { return s.Profile(r.Context(), r.p, r.scope) })
	routeWithBudget("GET "+profilePath+"/discovery", 200, 50*time.Second, func(_ http.ResponseWriter, r request) (any, error) {
		return s.Discovery(r.Context(), r.p, r.scope)
	})
	route("GET "+profilePath+"/pipeline", 200, func(_ http.ResponseWriter, r request) (any, error) {
		return s.Pipeline(r.Context(), r.p, r.scope)
	})
	routeWithBudget("POST "+profilePath+"/refresh", 200, rankingBudget, func(w http.ResponseWriter, r request) (any, error) {
		if _, err := decode[struct{}](w, r); err != nil {
			return nil, err
		}
		return s.Refresh(r.Context(), r.p, r.scope)
	})
	route("PATCH "+profilePath, 200, func(w http.ResponseWriter, r request) (any, error) {
		edit, err := decode[profile.Edit](w, r)
		if err != nil {
			return nil, err
		}
		return s.Edit(r.Context(), r.p, r.scope, edit)
	})
	route("PUT "+profilePath+"/corrections", 200, func(w http.ResponseWriter, r request) (any, error) {
		input, err := decode[struct {
			Topic    string  `json:"topic"`
			Polarity *string `json:"polarity"`
		}](w, r)
		if err != nil {
			return nil, err
		}
		if input.Polarity == nil {
			return nil, sourceapi.Error(400, "invalid_correction", "polarity is required")
		}
		return s.Correct(r.Context(), r.p, r.scope, profile.Correction{Topic: input.Topic, Polarity: *input.Polarity})
	})
	routeWithBudget("POST "+profilePath+"/rebuild", 200, inferenceBudget, func(w http.ResponseWriter, r request) (any, error) {
		input, err := decode[struct {
			Model bool `json:"model"`
		}](w, r)
		if err != nil {
			return nil, err
		}
		if input.Model {
			return s.Rebuild(r.Context(), r.p, r.scope, true)
		}
		ctx, cancel := context.WithTimeout(r.Context(), requestBudget)
		defer cancel()
		return s.Rebuild(ctx, r.p, r.scope, false)
	})
	route("GET "+profilePath+"/evidence", 200, func(_ http.ResponseWriter, r request) (any, error) {
		q := r.URL.Query()
		n, err := limit(q.Get("limit"))
		if err != nil {
			return nil, err
		}
		after, err := integer(q.Get("after"), 0, 0, 1<<62)
		if err != nil {
			return nil, err
		}
		items, err := s.Evidence(r.Context(), r.p, r.scope, after, n)
		if err != nil {
			return nil, err
		}
		next := ""
		if len(items) == n {
			next = strconv.FormatInt(items[len(items)-1].LedgerID, 10)
		}
		return resultPage[profile.Evidence]{Items: items, Next: next}, nil
	})
	route("DELETE "+profilePath+"/evidence/{sequence}", 200, func(_ http.ResponseWriter, r request) (any, error) {
		seq, err := integer(r.PathValue("sequence"), 0, 1, 1<<63-1)
		if err != nil {
			return nil, err
		}
		return ack(s.RetractEvent(r.Context(), r.p, r.scope, seq))
	})
	route("POST "+profilePath+"/probes", 201, func(w http.ResponseWriter, r request) (any, error) {
		input, err := decode[struct {
			Topic string `json:"topic"`
			Kind  string `json:"kind"`
		}](w, r)
		if err != nil {
			return nil, err
		}
		return s.Propose(r.Context(), r.p, r.scope, input.Topic, input.Kind)
	})
	routeWithBudget("POST "+profilePath+"/probes:generate", 200, inferenceBudget, func(w http.ResponseWriter, r request) (any, error) {
		if r.ContentLength != 0 {
			input, err := decode[struct {
				Mode string `json:"mode,omitempty"`
			}](w, r)
			if err != nil {
				return nil, err
			}
			if input.Mode == "model" {
				return s.GenerateProbesWithModel(r.Context(), r.p, r.scope, true)
			}
			if input.Mode != "" {
				return nil, sourceapi.Error(400, "invalid_probe_mode", "mode must be model when provided")
			}
		}
		ctx, cancel := context.WithTimeout(r.Context(), requestBudget)
		defer cancel()
		return s.GenerateProbes(ctx, r.p, r.scope)
	})
	route("POST "+profilePath+"/probes/{probe}", 200, func(w http.ResponseWriter, r request) (any, error) {
		input, err := decode[struct {
			Action string `json:"action"`
		}](w, r)
		if err != nil {
			return nil, err
		}
		return s.ProbeAction(r.Context(), r.p, r.scope, r.PathValue("probe"), input.Action)
	})
	return routes
}

type resultPage[T any] struct {
	Items []T    `json:"items"`
	Next  string `json:"nextCursor,omitempty"`
}

func ack(err error) (any, error) {
	return struct {
		OK bool `json:"ok"`
	}{true}, err
}
func limit(value string) (int, error) { n, err := integer(value, 20, 1, 100); return int(n), err }
func integer(value string, def, min, max int64) (int64, error) {
	if value == "" && def >= min {
		return def, nil
	}
	n, err := strconv.ParseInt(value, 10, 64)
	if err != nil || n < min || n > max || strconv.FormatInt(n, 10) != value {
		return 0, sourceapi.Error(400, "invalid_parameter", "an integer parameter is invalid")
	}
	return n, nil
}

func authorized(auth sourceapi.Authenticator, status int, budget time.Duration, run action) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		ctx, cancel := context.WithTimeout(r.Context(), budget)
		defer cancel()
		header := r.Header.Get("Authorization")
		scheme, token, ok := strings.Cut(header, " ")
		token = strings.TrimSpace(token)
		var p sourceapi.Principal
		if ok && strings.EqualFold(scheme, "Bearer") && token != "" && !strings.ContainsAny(token, " \r\n\t") {
			if resolved, err := auth.Authenticate(ctx, token); err == nil {
				p = resolved
			}
		}
		if strings.TrimSpace(p.ID) == "" {
			w.Header().Set("WWW-Authenticate", `Bearer realm="BiliSail API"`)
			respondError(w, sourceapi.Error(401, "unauthenticated", "valid bearer token is required"))
			return
		}
		if err := rec.RequireProfileAccess(p); err != nil {
			respondError(w, err)
			return
		}
		data, err := run(w, request{r.WithContext(ctx), p, profile.Scope{Principal: p.ID, Source: r.PathValue("source"), Account: r.PathValue("account")}})
		if err != nil {
			respondError(w, err)
			return
		}
		writeJSON(w, status, envelope{APIVersion: sourceapi.ProtocolVersion, Data: data})
	})
}
func decode[T any](w http.ResponseWriter, r request) (T, error) {
	var body *T
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	d.DisallowUnknownFields()
	err := d.Decode(&body)
	if err == nil && body != nil {
		if err = d.Decode(new(any)); err == io.EOF {
			return *body, nil
		}
	}
	var zero T
	var large *http.MaxBytesError
	if errors.As(err, &large) {
		return zero, sourceapi.Error(413, "payload_too_large", "body is larger than 1 MiB")
	}
	return zero, sourceapi.Error(400, "invalid_json", "provide one JSON object containing supported fields")
}

type envelope struct {
	APIVersion string     `json:"apiVersion"`
	Data       any        `json:"data,omitempty"`
	Error      *wireError `json:"error,omitempty"`
}
type wireError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func respondError(w http.ResponseWriter, err error) {
	e, ok := sourceapi.AsAPIError(err)
	if !ok {
		e = sourceapi.Error(500, "internal_error", "the service could not complete the request")
		if errors.Is(err, context.DeadlineExceeded) {
			e = sourceapi.Error(503, "deadline_exceeded", "the request deadline expired")
		}
	}
	writeJSON(w, e.Status, envelope{APIVersion: sourceapi.ProtocolVersion, Error: &wireError{Code: e.Code, Message: e.Message}})
}
func writeJSON(w http.ResponseWriter, status int, result envelope) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(result)
}
