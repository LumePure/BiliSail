package httpapi

import (
	"net/http"
	"net/url"
	"sort"
	"strings"

	"github.com/CKopoer/BiliSail/backend/sourceapi"
)

func (s *Server) listSources(w http.ResponseWriter, r *http.Request, principal sourceapi.Principal) error {
	sources, err := s.repository.ListSources(r.Context(), principal.ID, principal.AllowedSources)
	if err != nil {
		return err
	}
	s.writeData(w, http.StatusOK, map[string]any{"sources": sources})
	return nil
}

func (s *Server) upsertCapabilities(w http.ResponseWriter, r *http.Request, principal sourceapi.Principal) error {
	var capabilities sourceapi.Capabilities
	if err := s.decodeJSON(w, r, &capabilities); err != nil {
		return err
	}
	if strings.TrimSpace(capabilities.SourceVersion) == "" || len(capabilities.SourceVersion) > 64 {
		return sourceapi.Error(http.StatusBadRequest, "invalid_source_version", "sourceVersion must contain 1 to 64 characters")
	}
	if err := validateTypeList(capabilities.CandidateTypes); err != nil {
		return err
	}
	if err := validateTypeList(capabilities.EventTypes); err != nil {
		return err
	}
	if err := validateTypeList(capabilities.TaskTypes); err != nil {
		return err
	}
	if err := validateTypeList(capabilities.Operations); err != nil {
		return err
	}
	capabilities.CandidateTypes = sortedUnique(capabilities.CandidateTypes)
	capabilities.EventTypes = sortedUnique(capabilities.EventTypes)
	capabilities.TaskTypes = sortedUnique(capabilities.TaskTypes)
	capabilities.Operations = sortedUnique(capabilities.Operations)
	source, err := s.repository.UpsertCapabilities(r.Context(), principal.ID, r.PathValue("source"), capabilities, s.nowMs())
	if err != nil {
		return err
	}
	s.writeData(w, http.StatusOK, map[string]any{"source": source})
	return nil
}

func (s *Server) getCapabilities(w http.ResponseWriter, r *http.Request, principal sourceapi.Principal) error {
	source, err := s.repository.GetCapabilities(r.Context(), principal.ID, r.PathValue("source"))
	if err != nil {
		return err
	}
	s.writeData(w, http.StatusOK, map[string]any{"source": source})
	return nil
}

func (s *Server) upsertAccount(w http.ResponseWriter, r *http.Request, principal sourceapi.Principal) error {
	var input struct {
		PlatformAccountID string `json:"platformAccountId"`
		DisplayName       string `json:"displayName,omitempty"`
	}
	if err := s.decodeJSON(w, r, &input); err != nil {
		return err
	}
	if strings.TrimSpace(input.PlatformAccountID) == "" || len(input.PlatformAccountID) > 256 {
		return sourceapi.Error(http.StatusBadRequest, "invalid_platform_account_id", "platformAccountId must contain 1 to 256 characters")
	}
	if len(input.DisplayName) > 256 {
		return sourceapi.Error(http.StatusBadRequest, "invalid_display_name", "displayName must be at most 256 characters")
	}
	account, err := s.repository.UpsertAccount(r.Context(), principal.ID, r.PathValue("source"),
		r.PathValue("account"), input.PlatformAccountID, input.DisplayName, s.nowMs())
	if err != nil {
		return err
	}
	s.writeData(w, http.StatusOK, map[string]any{"account": account})
	return nil
}

func (s *Server) getAccount(w http.ResponseWriter, r *http.Request, principal sourceapi.Principal) error {
	account, err := s.repository.GetAccount(r.Context(), principal.ID, r.PathValue("source"), r.PathValue("account"))
	if err != nil {
		return err
	}
	s.writeData(w, http.StatusOK, map[string]any{"account": account})
	return nil
}

func (s *Server) ingestCandidates(w http.ResponseWriter, r *http.Request, principal sourceapi.Principal) error {
	var batch sourceapi.CandidateBatch
	if err := s.decodeJSON(w, r, &batch); err != nil {
		return err
	}
	if err := validateBatch(batch.IdempotencyKey, len(batch.Items)); err != nil {
		return err
	}
	for _, item := range batch.Items {
		if strings.TrimSpace(item.PlatformItemID) == "" || len(item.PlatformItemID) > 256 {
			return sourceapi.Error(http.StatusBadRequest, "invalid_platform_item_id", "platformItemId must contain 1 to 256 characters")
		}
		if !validSourceType(item.Kind) {
			return sourceapi.Error(http.StatusBadRequest, "invalid_candidate_kind", "kind must be a registered source type")
		}
		if len(strings.TrimSpace(item.Title)) == 0 || len(item.Title) > 512 {
			return sourceapi.Error(http.StatusBadRequest, "invalid_candidate_title", "title must contain 1 to 512 characters")
		}
		if len(item.Description) > 8192 {
			return sourceapi.Error(http.StatusBadRequest, "invalid_candidate_description", "description must be at most 8192 characters")
		}
		if !safeSourceURL(item.URL) {
			return sourceapi.Error(http.StatusBadRequest, "invalid_candidate_url", "url must be an absolute HTTP or HTTPS URL without embedded credentials")
		}
		if item.PublishedAtMs != nil && *item.PublishedAtMs <= 0 {
			return sourceapi.Error(http.StatusBadRequest, "invalid_timestamp", "publishedAtMs must be a positive Unix timestamp in milliseconds")
		}
		if len(item.Metadata) > 64*1024 {
			return sourceapi.Error(http.StatusRequestEntityTooLarge, "metadata_too_large", "metadata must be at most 64 KiB")
		}
	}
	receipt, err := s.repository.IngestCandidates(r.Context(), principal.ID, r.PathValue("source"),
		r.PathValue("account"), batch, s.nowMs())
	if err != nil {
		return err
	}
	s.writeData(w, http.StatusOK, receipt)
	return nil
}

func (s *Server) listCandidates(w http.ResponseWriter, r *http.Request, principal sourceapi.Principal) error {
	limit, err := parseLimit(r.URL.Query().Get("limit"), 50)
	if err != nil {
		return err
	}
	after := r.URL.Query().Get("after")
	if len(after) > 512 {
		return sourceapi.Error(http.StatusBadRequest, "invalid_cursor", "after cursor is too long")
	}
	page, err := s.repository.ListCandidates(r.Context(), principal.ID, r.PathValue("source"), r.PathValue("account"), after, limit)
	if err != nil {
		return err
	}
	s.writeData(w, http.StatusOK, page)
	return nil
}

func (s *Server) ingestEvents(w http.ResponseWriter, r *http.Request, principal sourceapi.Principal) error {
	var batch sourceapi.EventBatch
	if err := s.decodeJSON(w, r, &batch); err != nil {
		return err
	}
	if err := validateBatch(batch.IdempotencyKey, len(batch.Items)); err != nil {
		return err
	}
	for _, item := range batch.Items {
		if strings.TrimSpace(item.PlatformEventID) == "" || len(item.PlatformEventID) > 256 {
			return sourceapi.Error(http.StatusBadRequest, "invalid_platform_event_id", "platformEventId must contain 1 to 256 characters")
		}
		if strings.TrimSpace(item.CandidateID) != item.CandidateID || len(item.CandidateID) > 512 {
			return sourceapi.Error(http.StatusBadRequest, "invalid_candidate_id", "candidateId must be at most 512 bytes without surrounding whitespace")
		}
		if !validSourceType(item.EventType) {
			return sourceapi.Error(http.StatusBadRequest, "invalid_event_type", "eventType must be a registered source type")
		}
		if item.OccurredAtMs <= 0 {
			return sourceapi.Error(http.StatusBadRequest, "invalid_timestamp", "occurredAtMs must be a positive Unix timestamp in milliseconds")
		}
		if len(item.Metadata) > 64*1024 {
			return sourceapi.Error(http.StatusRequestEntityTooLarge, "metadata_too_large", "metadata must be at most 64 KiB")
		}
	}
	receipt, err := s.repository.IngestEvents(r.Context(), principal.ID, r.PathValue("source"),
		r.PathValue("account"), batch, s.nowMs())
	if err != nil {
		return err
	}
	s.writeData(w, http.StatusOK, receipt)
	return nil
}

func (s *Server) listEvents(w http.ResponseWriter, r *http.Request, principal sourceapi.Principal) error {
	limit, err := parseLimit(r.URL.Query().Get("limit"), 50)
	if err != nil {
		return err
	}
	after, err := parseSequence(r.URL.Query().Get("after"))
	if err != nil {
		return err
	}
	page, err := s.repository.ListEvents(r.Context(), principal.ID, r.PathValue("source"), r.PathValue("account"), after, limit)
	if err != nil {
		return err
	}
	s.writeData(w, http.StatusOK, page)
	return nil
}

func validateBatch(key string, count int) error {
	if strings.TrimSpace(key) != key || len(key) == 0 || len(key) > 128 {
		return sourceapi.Error(http.StatusBadRequest, "invalid_idempotency_key", "idempotencyKey must contain 1 to 128 non-trimmed characters")
	}
	if count < 1 || count > 100 {
		return sourceapi.Error(http.StatusBadRequest, "invalid_batch_size", "batch must contain between 1 and 100 items")
	}
	return nil
}

func validateTypeList(values []string) error {
	if len(values) > 128 {
		return sourceapi.Error(http.StatusBadRequest, "invalid_capabilities", "each capability list may contain at most 128 entries")
	}
	for _, value := range values {
		if !validSourceType(value) {
			return sourceapi.Error(http.StatusBadRequest, "invalid_capabilities", "capability names must use lowercase letters, digits, dots, underscores, or hyphens")
		}
	}
	return nil
}

func sortedUnique(values []string) []string {
	seen := make(map[string]struct{}, len(values))
	result := make([]string, 0, len(values))
	for _, value := range values {
		if _, exists := seen[value]; exists {
			continue
		}
		seen[value] = struct{}{}
		result = append(result, value)
	}
	sort.Strings(result)
	return result
}

func safeSourceURL(value string) bool {
	parsed, err := url.Parse(value)
	if err != nil || len(value) > 4096 || (parsed.Scheme != "http" && parsed.Scheme != "https") ||
		parsed.Hostname() == "" || parsed.User != nil {
		return false
	}
	query, err := url.ParseQuery(parsed.RawQuery)
	if err != nil {
		return false
	}
	for key := range query {
		if sourceapi.IsCredentialKey(key) || strings.EqualFold(key, "sig") {
			return false
		}
	}
	return true
}
