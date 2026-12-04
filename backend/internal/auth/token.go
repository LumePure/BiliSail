package auth

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"regexp"
	"strings"

	"github.com/CKopoer/BiliSail/backend/sourceapi"
)

var sourcePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)

type StaticTokenAuthenticator struct {
	digest    [sha256.Size]byte
	principal sourceapi.Principal
}

func NewStaticTokenAuthenticator(token string, principal sourceapi.Principal) (*StaticTokenAuthenticator, error) {
	if len(token) < 32 || strings.ContainsAny(token, " \t\n\r") {
		return nil, errors.New("API token must contain at least 32 characters without whitespace")
	}
	if strings.TrimSpace(principal.ID) == "" || len(principal.ID) > 128 {
		return nil, errors.New("principal ID must contain 1 to 128 characters")
	}
	if len(principal.AllowedSources) == 0 {
		return nil, errors.New("at least one source scope is required")
	}
	seen := make(map[string]struct{}, len(principal.AllowedSources))
	for _, sourceID := range principal.AllowedSources {
		if !sourcePattern.MatchString(sourceID) {
			return nil, errors.New("source scope contains an invalid source ID")
		}
		if _, exists := seen[sourceID]; exists {
			return nil, errors.New("source scopes must be unique")
		}
		seen[sourceID] = struct{}{}
	}
	digest := sha256.Sum256([]byte(token))
	principal.AllowedSources = append([]string(nil), principal.AllowedSources...)
	return &StaticTokenAuthenticator{digest: digest, principal: principal}, nil
}

func (a *StaticTokenAuthenticator) Authenticate(_ context.Context, token string) (sourceapi.Principal, error) {
	digest := sha256.Sum256([]byte(token))
	if subtle.ConstantTimeCompare(a.digest[:], digest[:]) != 1 {
		return sourceapi.Principal{}, errors.New("invalid bearer token")
	}
	return a.principal, nil
}
