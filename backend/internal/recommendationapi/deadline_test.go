package recommendationapi_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/CKopoer/BiliSail/backend/internal/auth"
	"github.com/CKopoer/BiliSail/backend/internal/profile"
	rec "github.com/CKopoer/BiliSail/backend/internal/recommendation"
	api "github.com/CKopoer/BiliSail/backend/internal/recommendationapi"
	"github.com/CKopoer/BiliSail/backend/sourceapi"
)

type deadlineService struct {
	api.Service
	remaining time.Duration
}

func (s *deadlineService) observe(ctx context.Context) {
	deadline, _ := ctx.Deadline()
	s.remaining = time.Until(deadline)
}

func (s *deadlineService) Start(ctx context.Context, _ sourceapi.Principal, _ profile.Scope, _ rec.StartInput) (rec.Run, error) {
	s.observe(ctx)
	return rec.Run{}, nil
}

func (s *deadlineService) Profile(ctx context.Context, _ sourceapi.Principal, _ profile.Scope) (profile.View, error) {
	s.observe(ctx)
	return profile.View{}, nil
}

func (s *deadlineService) Rebuild(ctx context.Context, _ sourceapi.Principal, _ profile.Scope, _ bool) (profile.View, error) {
	s.observe(ctx)
	return profile.View{}, nil
}

func (s *deadlineService) GenerateProbes(ctx context.Context, _ sourceapi.Principal, _ profile.Scope) (profile.View, error) {
	s.observe(ctx)
	return profile.View{}, nil
}

func (s *deadlineService) GenerateProbesWithModel(ctx context.Context, _ sourceapi.Principal, _ profile.Scope, _ bool) (profile.View, error) {
	s.observe(ctx)
	return profile.View{}, nil
}

func TestModelRoutesReceiveTheirOwnBudget(t *testing.T) {
	const account = "/api/v1/sources/demo/accounts/reader"
	const token = "test-recommendation-route-deadlines-credentials"
	authenticator, err := auth.NewStaticTokenAuthenticator(token, sourceapi.Principal{
		ID: "owner", AllowedSources: []string{"demo"}, RecommendationProfile: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	service := &deadlineService{}
	handler := api.NewHandler(service, authenticator)
	for _, test := range []struct {
		method  string
		path    string
		body    string
		seconds int
		status  int
	}{
		{http.MethodPost, "/recommendations", `{}`, 100, http.StatusCreated},
		{http.MethodPost, "/profile/rebuild", `{"model":true}`, 65, http.StatusOK},
		{http.MethodPost, "/profile/rebuild", `{}`, 10, http.StatusOK},
		{http.MethodPost, "/profile/probes:generate", `{"mode":"model"}`, 65, http.StatusOK},
		{http.MethodPost, "/profile/probes:generate", `{}`, 10, http.StatusOK},
		{http.MethodPost, "/profile/probes:generate", "", 10, http.StatusOK},
		{http.MethodGet, "/profile", "", 10, http.StatusOK},
	} {
		request := httptest.NewRequest(test.method, account+test.path, strings.NewReader(test.body))
		request.Header.Set("Authorization", "Bearer "+token)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		want := time.Duration(test.seconds) * time.Second
		if response.Code != test.status || service.remaining > want || service.remaining < want-2*time.Second {
			t.Errorf("%s %s %s: HTTP %d, budget %s; want HTTP %d, %s", test.method, test.path, test.body, response.Code, service.remaining, test.status, want)
		}
	}
}
