package httpapi

import (
	"net/http"
	"strings"

	"github.com/CKopoer/BiliSail/backend/sourceapi"
)

func (s *Server) enqueueTask(w http.ResponseWriter, r *http.Request, principal sourceapi.Principal) error {
	var input sourceapi.TaskInput
	if err := s.decodeJSON(w, r, &input); err != nil {
		return err
	}
	if err := validateBatch(input.IdempotencyKey, 1); err != nil {
		return err
	}
	if !validSourceType(input.TaskType) {
		return sourceapi.Error(http.StatusBadRequest, "invalid_task_type", "taskType must be a registered source type")
	}
	if input.MaxAttempts < 0 || input.MaxAttempts > 10 {
		return sourceapi.Error(http.StatusBadRequest, "invalid_max_attempts", "maxAttempts must be between 1 and 10 when provided")
	}
	task, replayed, err := s.repository.EnqueueTask(r.Context(), principal.ID, r.PathValue("source"),
		r.PathValue("account"), input, s.nowMs())
	if err != nil {
		return err
	}
	status := http.StatusAccepted
	if replayed {
		status = http.StatusOK
	}
	s.writeData(w, status, map[string]any{"task": task, "replayed": replayed})
	return nil
}

func (s *Server) claimTask(w http.ResponseWriter, r *http.Request, principal sourceapi.Principal) error {
	var input struct {
		LeaseDurationMs int64 `json:"leaseDurationMs"`
		DiscoveryOnly   bool  `json:"discoveryOnly,omitempty"`
	}
	if err := s.decodeJSON(w, r, &input); err != nil {
		return err
	}
	claim := s.repository.ClaimTask
	if input.DiscoveryOnly {
		claim = s.repository.ClaimDiscoveryTask
	}
	lease, err := claim(r.Context(), principal.ID, r.PathValue("source"),
		r.PathValue("account"), input.LeaseDurationMs, s.nowMs())
	if err != nil {
		return err
	}
	if lease == nil {
		s.writeData(w, http.StatusOK, map[string]any{"task": nil})
		return nil
	}
	s.writeData(w, http.StatusOK, lease)
	return nil
}

func (s *Server) renewTaskLease(w http.ResponseWriter, r *http.Request, principal sourceapi.Principal) error {
	var input sourceapi.TaskLeaseRenewalInput
	if err := s.decodeJSON(w, r, &input); err != nil {
		return err
	}
	switch {
	case input.LeaseToken != "" && input.AttemptID != "":
		return sourceapi.Error(http.StatusBadRequest, "invalid_lease_identity", "provide either leaseToken or attemptId, not both")
	case input.LeaseToken != "":
		if len(input.LeaseToken) != 64 || strings.TrimSpace(input.LeaseToken) != input.LeaseToken {
			return sourceapi.Error(http.StatusBadRequest, "invalid_lease_token", "leaseToken has an invalid format")
		}
	case input.AttemptID != "":
		if strings.TrimSpace(input.AttemptID) != input.AttemptID || len(input.AttemptID) > 128 {
			return sourceapi.Error(http.StatusBadRequest, "invalid_attempt_id", "attemptId has an invalid format")
		}
	default:
		return sourceapi.Error(http.StatusBadRequest, "invalid_lease_identity", "leaseToken or attemptId is required")
	}
	renewal, err := s.repository.RenewTaskLease(r.Context(), principal.ID, r.PathValue("source"),
		r.PathValue("account"), r.PathValue("task"), input, s.nowMs())
	if err != nil {
		return err
	}
	s.writeData(w, http.StatusOK, renewal)
	return nil
}

func (s *Server) recordTaskResult(w http.ResponseWriter, r *http.Request, principal sourceapi.Principal) error {
	var input sourceapi.TaskResultInput
	if err := s.decodeJSON(w, r, &input); err != nil {
		return err
	}
	if len(input.LeaseToken) != 64 || strings.TrimSpace(input.LeaseToken) != input.LeaseToken {
		return sourceapi.Error(http.StatusBadRequest, "invalid_lease_token", "leaseToken has an invalid format")
	}
	if strings.TrimSpace(input.ResultID) != input.ResultID || len(input.ResultID) == 0 || len(input.ResultID) > 128 {
		return sourceapi.Error(http.StatusBadRequest, "invalid_result_id", "resultId must contain 1 to 128 non-trimmed characters")
	}
	if input.Status != "succeeded" && input.Status != "failed" {
		return sourceapi.Error(http.StatusBadRequest, "invalid_task_result_status", "status must be succeeded or failed")
	}
	if input.Error != nil && (!validSourceType(input.Error.Code) || len(input.Error.Message) > 512) {
		return sourceapi.Error(http.StatusBadRequest, "invalid_task_error", "error.code must be a short type name and error.message at most 512 characters")
	}
	receipt, err := s.repository.RecordTaskResult(r.Context(), principal.ID, r.PathValue("source"),
		r.PathValue("account"), r.PathValue("task"), input, s.nowMs())
	if err != nil {
		return err
	}
	s.writeData(w, http.StatusOK, receipt)
	return nil
}

func (s *Server) getTask(w http.ResponseWriter, r *http.Request, principal sourceapi.Principal) error {
	task, err := s.repository.GetTask(r.Context(), principal.ID, r.PathValue("source"),
		r.PathValue("account"), r.PathValue("task"), s.nowMs())
	if err != nil {
		return err
	}
	s.writeData(w, http.StatusOK, task)
	return nil
}

func (s *Server) cancelTask(w http.ResponseWriter, r *http.Request, principal sourceapi.Principal) error {
	task, err := s.repository.CancelTask(r.Context(), principal.ID, r.PathValue("source"),
		r.PathValue("account"), r.PathValue("task"), s.nowMs())
	if err != nil {
		return err
	}
	s.writeData(w, http.StatusOK, task)
	return nil
}
