package sqlite

import (
	"context"
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"errors"
	"math"
	"strconv"

	"github.com/CKopoer/BiliSail/backend/internal/profile"
	"github.com/CKopoer/BiliSail/backend/sourceapi"
)

type CandidateEmbedding struct {
	CandidateID        string
	ModelFingerprint   string
	ContentFingerprint string
	Dimensions         int
	Vector             []float32
	UpdatedAtMs        int64
}

type ProfileEmbedding struct {
	ModelFingerprint   string
	ProfileFingerprint string
	Dimensions         int
	Vector             []float32
	UpdatedAtMs        int64
}

func (s *Store) CandidateEmbeddings(ctx context.Context, scope profile.Scope, modelFingerprint string) ([]CandidateEmbedding, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT candidate_id, model_fingerprint, content_fingerprint, dimensions, vector, updated_at_ms
FROM candidate_embeddings
WHERE principal_id = ? AND source_id = ? AND account_id = ? AND model_fingerprint = ?
ORDER BY candidate_id, updated_at_ms DESC`,
		scope.Principal, scope.Source, scope.Account, modelFingerprint)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	records := make([]CandidateEmbedding, 0)
	for rows.Next() {
		var record CandidateEmbedding
		var raw []byte
		if err := rows.Scan(&record.CandidateID, &record.ModelFingerprint, &record.ContentFingerprint,
			&record.Dimensions, &raw, &record.UpdatedAtMs); err != nil {
			return nil, err
		}
		if record.Dimensions < 1 || record.Dimensions > 8192 || len(raw) != record.Dimensions*4 {
			continue
		}
		record.Vector = make([]float32, record.Dimensions)
		for i := range record.Vector {
			record.Vector[i] = math.Float32frombits(binary.LittleEndian.Uint32(raw[i*4:]))
			if math.IsNaN(float64(record.Vector[i])) || math.IsInf(float64(record.Vector[i]), 0) {
				record.Vector = nil
				break
			}
		}
		if record.Vector != nil {
			records = append(records, record)
		}
	}
	return records, rows.Err()
}

func (s *Store) SaveCandidateEmbedding(ctx context.Context, scope profile.Scope, record CandidateEmbedding) error {
	return s.SaveCandidateEmbeddings(ctx, scope, []CandidateEmbedding{record})
}

func (s *Store) SaveCandidateEmbeddings(ctx context.Context, scope profile.Scope, records []CandidateEmbedding) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, record := range records {
		if err := saveCandidateEmbedding(ctx, tx, scope, record); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func saveCandidateEmbedding(ctx context.Context, tx *sql.Tx, scope profile.Scope, record CandidateEmbedding) error {
	if record.CandidateID == "" || record.ModelFingerprint == "" || record.ContentFingerprint == "" ||
		record.Dimensions < 1 || record.Dimensions > 8192 || len(record.Vector) != record.Dimensions {
		return sourceapi.Error(400, "embedding_invalid_vector", "embedding result is invalid")
	}
	raw := make([]byte, len(record.Vector)*4)
	for i, value := range record.Vector {
		if math.IsNaN(float64(value)) || math.IsInf(float64(value), 0) {
			return sourceapi.Error(400, "embedding_invalid_vector", "embedding result is invalid")
		}
		binary.LittleEndian.PutUint32(raw[i*4:], math.Float32bits(value))
	}
	_, err := tx.ExecContext(ctx, `
INSERT INTO candidate_embeddings (
    principal_id, source_id, account_id, candidate_id, model_fingerprint,
    content_fingerprint, dimensions, vector, updated_at_ms
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(principal_id, source_id, account_id, candidate_id, model_fingerprint) DO UPDATE SET
    content_fingerprint = excluded.content_fingerprint,
    dimensions = excluded.dimensions,
    vector = excluded.vector,
    updated_at_ms = excluded.updated_at_ms`,
		scope.Principal, scope.Source, scope.Account, record.CandidateID,
		record.ModelFingerprint, record.ContentFingerprint, record.Dimensions, raw, record.UpdatedAtMs)
	return err
}

// VisitCandidateEmbeddings walks one consistent SQLite read snapshot. A page
// limit of -1 walks the entire account while retaining only the current row.
func (s *Store) VisitCandidateEmbeddings(ctx context.Context, scope profile.Scope, model, after string, limit int, vectors, includePrivate bool, visit func(sourceapi.Candidate, CandidateEmbedding) error) (string, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT c.candidate_id, c.platform_item_id, c.kind, c.visibility, c.url, c.title, c.description,
       c.published_at_ms, c.metadata_json, c.received_at_ms,
       coalesce(e.content_fingerprint, ''), coalesce(e.dimensions, 0),
       CASE WHEN ? THEN e.vector ELSE NULL END
FROM candidates c
LEFT JOIN candidate_embeddings e
  ON e.principal_id=c.principal_id AND e.source_id=c.source_id AND e.account_id=c.account_id
  AND e.candidate_id=c.candidate_id AND e.model_fingerprint=? AND length(e.vector)=4*e.dimensions
WHERE c.principal_id=? AND c.source_id=? AND c.account_id=? AND c.candidate_id>?
  AND (? OR c.visibility='public')
ORDER BY c.candidate_id LIMIT ?`, vectors, model, scope.Principal, scope.Source, scope.Account, after, includePrivate, limit)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	var last string
	for rows.Next() {
		var candidate sourceapi.Candidate
		var record CandidateEmbedding
		var metadata string
		var raw []byte
		if err := rows.Scan(&candidate.CandidateID, &candidate.PlatformItemID, &candidate.Kind, &candidate.Visibility,
			&candidate.URL, &candidate.Title, &candidate.Description, &candidate.PublishedAtMs, &metadata,
			&candidate.ReceivedAtMs, &record.ContentFingerprint, &record.Dimensions, &raw); err != nil {
			return "", err
		}
		candidate.Metadata = json.RawMessage(metadata)
		record.CandidateID, record.ModelFingerprint = candidate.CandidateID, model
		if vectors && record.Dimensions > 0 {
			record.Vector = decodeVector(raw, record.Dimensions)
			if record.Vector == nil {
				record.ContentFingerprint, record.Dimensions = "", 0
			}
		}
		if err := visit(candidate, record); err != nil {
			return "", err
		}
		last = candidate.CandidateID
	}
	return last, rows.Err()
}

func (s *Store) FindCandidateEmbedding(ctx context.Context, scope profile.Scope, model, id string) (CandidateEmbedding, error) {
	result := CandidateEmbedding{CandidateID: id, ModelFingerprint: model}
	var raw []byte
	err := s.db.QueryRowContext(ctx, `
SELECT content_fingerprint, dimensions, vector
FROM candidate_embeddings
WHERE principal_id=? AND source_id=? AND account_id=? AND model_fingerprint=? AND candidate_id=?`,
		scope.Principal, scope.Source, scope.Account, model, id).Scan(&result.ContentFingerprint, &result.Dimensions, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		return result, nil
	}
	if err != nil {
		return CandidateEmbedding{}, err
	}
	result.Vector = decodeVector(raw, result.Dimensions)
	return result, nil
}

func decodeVector(raw []byte, dimensions int) []float32 {
	if dimensions < 1 || dimensions > 8192 || len(raw) != dimensions*4 {
		return nil
	}
	vector := make([]float32, dimensions)
	for i := range vector {
		value := math.Float32frombits(binary.LittleEndian.Uint32(raw[i*4:]))
		if math.IsNaN(float64(value)) || math.IsInf(float64(value), 0) {
			return nil
		}
		vector[i] = value
	}
	return vector
}

func (s *Store) ProfileEmbedding(ctx context.Context, scope profile.Scope, modelFingerprint, profileFingerprint string) (ProfileEmbedding, bool, error) {
	var result ProfileEmbedding
	var raw []byte
	err := s.db.QueryRowContext(ctx, `
SELECT model_fingerprint, profile_fingerprint, dimensions, vector, updated_at_ms
FROM profile_embeddings
WHERE principal_id = ? AND source_id = ? AND account_id = ? AND model_fingerprint = ? AND profile_fingerprint = ?`,
		scope.Principal, scope.Source, scope.Account, modelFingerprint, profileFingerprint).Scan(
		&result.ModelFingerprint, &result.ProfileFingerprint, &result.Dimensions, &raw, &result.UpdatedAtMs)
	if errors.Is(err, sql.ErrNoRows) {
		return ProfileEmbedding{}, false, nil
	}
	if err != nil {
		return ProfileEmbedding{}, false, err
	}
	if result.Dimensions < 1 || result.Dimensions > 8192 || len(raw) != result.Dimensions*4 {
		return ProfileEmbedding{}, false, nil
	}
	result.Vector = make([]float32, result.Dimensions)
	for i := range result.Vector {
		result.Vector[i] = math.Float32frombits(binary.LittleEndian.Uint32(raw[i*4:]))
		if math.IsNaN(float64(result.Vector[i])) || math.IsInf(float64(result.Vector[i]), 0) {
			return ProfileEmbedding{}, false, nil
		}
	}
	return result, true, nil
}

func (s *Store) SaveProfileEmbedding(ctx context.Context, scope profile.Scope, record ProfileEmbedding) error {
	if record.ModelFingerprint == "" || record.ProfileFingerprint == "" ||
		record.Dimensions < 1 || record.Dimensions > 8192 || len(record.Vector) != record.Dimensions {
		return sourceapi.Error(400, "embedding_invalid_vector", "profile embedding is invalid")
	}
	raw := make([]byte, len(record.Vector)*4)
	for i, value := range record.Vector {
		if math.IsNaN(float64(value)) || math.IsInf(float64(value), 0) {
			return sourceapi.Error(400, "embedding_invalid_vector", "profile embedding is invalid")
		}
		binary.LittleEndian.PutUint32(raw[i*4:], math.Float32bits(value))
	}
	_, err := s.db.ExecContext(ctx, `
INSERT INTO profile_embeddings (
    principal_id, source_id, account_id, model_fingerprint, profile_fingerprint,
    dimensions, vector, updated_at_ms
) VALUES (?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(principal_id, source_id, account_id, model_fingerprint, profile_fingerprint) DO UPDATE SET
    dimensions = excluded.dimensions, vector = excluded.vector, updated_at_ms = excluded.updated_at_ms`,
		scope.Principal, scope.Source, scope.Account, record.ModelFingerprint,
		record.ProfileFingerprint, record.Dimensions, raw, record.UpdatedAtMs)
	return err
}

type EmbeddingJob struct {
	JobID       string `json:"jobId"`
	State       string `json:"state"`
	Total       int    `json:"total"`
	Processed   int    `json:"processed"`
	Failed      int    `json:"failed"`
	LastError   string `json:"lastErrorCode,omitempty"`
	StartedAtMs int64  `json:"startedAtMs"`
	UpdatedAtMs int64  `json:"updatedAtMs"`
	Model       string `json:"model"`
}

func (s *Store) EmbeddingJob(ctx context.Context, scope profile.Scope, modelFingerprint string) (EmbeddingJob, bool, error) {
	var job EmbeddingJob
	err := s.db.QueryRowContext(ctx, `
SELECT job_id, state, total, processed, failed, last_error_code, started_at_ms, updated_at_ms, model
FROM ai_embedding_jobs
WHERE principal_id = ? AND source_id = ? AND account_id = ? AND model_fingerprint = ?`,
		scope.Principal, scope.Source, scope.Account, modelFingerprint).Scan(
		&job.JobID, &job.State, &job.Total, &job.Processed, &job.Failed, &job.LastError,
		&job.StartedAtMs, &job.UpdatedAtMs, &job.Model)
	if errors.Is(err, sql.ErrNoRows) {
		return EmbeddingJob{}, false, nil
	}
	return job, err == nil, err
}

func (s *Store) SaveEmbeddingJob(ctx context.Context, scope profile.Scope, fingerprint string, job EmbeddingJob) error {
	_, err := s.db.ExecContext(ctx, `
INSERT INTO ai_embedding_jobs (
    principal_id, source_id, account_id, model_fingerprint, model, job_id, state, total,
    processed, failed, last_error_code, started_at_ms, updated_at_ms
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(principal_id, source_id, account_id, model_fingerprint) DO UPDATE SET
    model = excluded.model, job_id = excluded.job_id, state = excluded.state, total = excluded.total,
    processed = excluded.processed, failed = excluded.failed,
    last_error_code = excluded.last_error_code, started_at_ms = excluded.started_at_ms,
    updated_at_ms = excluded.updated_at_ms`,
		scope.Principal, scope.Source, scope.Account, fingerprint, job.Model, job.JobID, job.State,
		job.Total, job.Processed, job.Failed, job.LastError, job.StartedAtMs, job.UpdatedAtMs)
	return err
}

type AIChatResult struct {
	ConversationID string          `json:"conversationId"`
	Message        AIChatMessage   `json:"message"`
	RelatedItems   json.RawMessage `json:"relatedItems"`
}

type AIChatMessage struct {
	ID           string          `json:"id"`
	Role         string          `json:"role"`
	Content      string          `json:"content"`
	RelatedItems json.RawMessage `json:"relatedItems,omitempty"`
	CreatedAtMs  int64           `json:"createdAtMs"`
}

type AIChatConversation struct {
	ConversationID string `json:"conversationId"`
	CreatedAtMs    int64  `json:"createdAtMs"`
	UpdatedAtMs    int64  `json:"updatedAtMs"`
	LastMessage    string `json:"lastMessage"`
}

func (s *Store) AIChatRequest(ctx context.Context, scope profile.Scope, requestID string) (string, AIChatResult, bool, error) {
	var fingerprint, raw string
	err := s.db.QueryRowContext(ctx, `
SELECT request_fingerprint, result_json FROM ai_chat_requests
WHERE principal_id = ? AND source_id = ? AND account_id = ? AND request_id = ?`,
		scope.Principal, scope.Source, scope.Account, requestID).Scan(&fingerprint, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		return "", AIChatResult{}, false, nil
	}
	if err != nil {
		return "", AIChatResult{}, false, err
	}
	var result AIChatResult
	if err := json.Unmarshal([]byte(raw), &result); err != nil {
		return "", AIChatResult{}, false, err
	}
	return fingerprint, result, true, nil
}

func (s *Store) CommitAIChatTurn(
	ctx context.Context,
	scope profile.Scope,
	requestID, requestFingerprint, conversationID, userMessageID, assistantMessageID, title string,
	createConversation bool,
	userContent, assistantContent string,
	relatedItems json.RawMessage,
	nowMs int64,
	externalContext bool,
) (AIChatResult, bool, error) {
	if len(relatedItems) == 0 {
		relatedItems = json.RawMessage("[]")
	}
	if !json.Valid(relatedItems) {
		return AIChatResult{}, false, sourceapi.Error(400, "invalid_chat_result", "chat result is invalid")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return AIChatResult{}, false, err
	}
	defer tx.Rollback()

	var existingFingerprint, existingRaw string
	err = tx.QueryRowContext(ctx, `
SELECT request_fingerprint, result_json FROM ai_chat_requests
WHERE principal_id = ? AND source_id = ? AND account_id = ? AND request_id = ?`,
		scope.Principal, scope.Source, scope.Account, requestID).Scan(&existingFingerprint, &existingRaw)
	if err == nil {
		if existingFingerprint != requestFingerprint {
			return AIChatResult{}, false, sourceapi.Error(409, "chat_idempotency_conflict", "requestId was already used with a different message")
		}
		var result AIChatResult
		if err := json.Unmarshal([]byte(existingRaw), &result); err != nil {
			return AIChatResult{}, false, err
		}
		return result, true, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return AIChatResult{}, false, err
	}

	var next int64
	err = tx.QueryRowContext(ctx, `
SELECT next_sequence FROM ai_chat_conversations
WHERE principal_id = ? AND source_id = ? AND account_id = ? AND conversation_id = ?`,
		scope.Principal, scope.Source, scope.Account, conversationID).Scan(&next)
	if errors.Is(err, sql.ErrNoRows) {
		if !createConversation {
			return AIChatResult{}, false, sourceapi.Error(404, "chat_conversation_not_found", "conversation was not found in this account")
		}
		if _, err := tx.ExecContext(ctx, `
INSERT INTO ai_chat_conversations (
    principal_id, source_id, account_id, conversation_id, title, created_at_ms, updated_at_ms, next_sequence
) VALUES (?, ?, ?, ?, ?, ?, ?, 1)`,
			scope.Principal, scope.Source, scope.Account, conversationID, title, nowMs, nowMs); err != nil {
			return AIChatResult{}, false, err
		}
		next = 1
	} else if err != nil {
		return AIChatResult{}, false, err
	}

	userRelated := json.RawMessage("[]")
	if _, err := tx.ExecContext(ctx, `
INSERT INTO ai_chat_messages (
    principal_id, source_id, account_id, conversation_id, sequence, message_id, role, content,
    related_items_json, created_at_ms, external_context
) VALUES (?, ?, ?, ?, ?, ?, 'user', ?, ?, ?, ?)`,
		scope.Principal, scope.Source, scope.Account, conversationID, next, userMessageID, userContent, string(userRelated), nowMs, externalContext); err != nil {
		return AIChatResult{}, false, err
	}
	if _, err := tx.ExecContext(ctx, `
INSERT INTO ai_chat_messages (
    principal_id, source_id, account_id, conversation_id, sequence, message_id, role, content,
    related_items_json, created_at_ms, external_context
) VALUES (?, ?, ?, ?, ?, ?, 'assistant', ?, ?, ?, ?)`,
		scope.Principal, scope.Source, scope.Account, conversationID, next+1, assistantMessageID,
		assistantContent, string(relatedItems), nowMs, externalContext); err != nil {
		return AIChatResult{}, false, err
	}
	if _, err := tx.ExecContext(ctx, `
UPDATE ai_chat_conversations SET updated_at_ms = ?, next_sequence = ?
WHERE principal_id = ? AND source_id = ? AND account_id = ? AND conversation_id = ?`,
		nowMs, next+2, scope.Principal, scope.Source, scope.Account, conversationID); err != nil {
		return AIChatResult{}, false, err
	}

	result := AIChatResult{
		ConversationID: conversationID,
		Message: AIChatMessage{ID: assistantMessageID, Role: "assistant", Content: assistantContent,
			RelatedItems: relatedItems, CreatedAtMs: nowMs},
		RelatedItems: relatedItems,
	}
	raw, err := json.Marshal(result)
	if err != nil {
		return AIChatResult{}, false, err
	}
	if _, err := tx.ExecContext(ctx, `
INSERT INTO ai_chat_requests (
    principal_id, source_id, account_id, request_id, request_fingerprint, conversation_id, result_json, created_at_ms
) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		scope.Principal, scope.Source, scope.Account, requestID, requestFingerprint, conversationID, string(raw), nowMs); err != nil {
		return AIChatResult{}, false, err
	}
	if err := tx.Commit(); err != nil {
		return AIChatResult{}, false, err
	}
	return result, false, nil
}

func (s *Store) AIChatMessages(ctx context.Context, scope profile.Scope, conversationID string, before int64, limit int) ([]AIChatMessage, string, error) {
	if limit < 1 || limit > 100 {
		return nil, "", sourceapi.Error(400, "invalid_parameter", "limit must be between 1 and 100")
	}
	if err := s.RequireAIChatConversation(ctx, scope, conversationID); err != nil {
		return nil, "", err
	}
	rows, err := s.db.QueryContext(ctx, `
SELECT message_id, role, content, related_items_json, created_at_ms, sequence
FROM ai_chat_messages
WHERE principal_id = ? AND source_id = ? AND account_id = ? AND conversation_id = ? AND (? = 0 OR sequence < ?)
ORDER BY sequence DESC LIMIT ?`, scope.Principal, scope.Source, scope.Account, conversationID, before, before, limit+1)
	if err != nil {
		return nil, "", err
	}
	defer rows.Close()
	items := make([]AIChatMessage, 0, limit)
	var next string
	for rows.Next() {
		var item AIChatMessage
		var raw string
		var sequence int64
		if err := rows.Scan(&item.ID, &item.Role, &item.Content, &raw, &item.CreatedAtMs, &sequence); err != nil {
			return nil, "", err
		}
		if len(items) == limit {
			next = items[len(items)-1].ID
			_ = sequence
			break
		}
		item.RelatedItems = json.RawMessage(raw)
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, "", err
	}
	for left, right := 0, len(items)-1; left < right; left, right = left+1, right-1 {
		items[left], items[right] = items[right], items[left]
	}
	if next != "" {
		var sequence int64
		if err := s.db.QueryRowContext(ctx, `SELECT sequence FROM ai_chat_messages WHERE principal_id=? AND source_id=? AND account_id=? AND conversation_id=? AND message_id=?`,
			scope.Principal, scope.Source, scope.Account, conversationID, next).Scan(&sequence); err != nil {
			return nil, "", err
		}
		next = strconv.FormatInt(sequence, 10)
	}
	return items, next, nil
}

func (s *Store) AIChatContext(ctx context.Context, scope profile.Scope, conversationID string, limit int, includeLocalTurns bool) ([]AIChatMessage, error) {
	if err := s.RequireAIChatConversation(ctx, scope, conversationID); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `
SELECT message_id, role, content, related_items_json, created_at_ms
FROM ai_chat_messages
WHERE principal_id = ? AND source_id = ? AND account_id = ? AND conversation_id = ?
  AND (? OR external_context=1)
ORDER BY sequence DESC LIMIT ?`, scope.Principal, scope.Source, scope.Account, conversationID, includeLocalTurns, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := make([]AIChatMessage, 0, limit)
	for rows.Next() {
		var item AIChatMessage
		var raw string
		if err := rows.Scan(&item.ID, &item.Role, &item.Content, &raw, &item.CreatedAtMs); err != nil {
			return nil, err
		}
		item.RelatedItems = json.RawMessage(raw)
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for left, right := 0, len(items)-1; left < right; left, right = left+1, right-1 {
		items[left], items[right] = items[right], items[left]
	}
	return items, nil
}

func (s *Store) RequireAIChatConversation(ctx context.Context, scope profile.Scope, conversationID string) error {
	var exists int
	err := s.db.QueryRowContext(ctx, `SELECT 1 FROM ai_chat_conversations WHERE principal_id=? AND source_id=? AND account_id=? AND conversation_id=?`,
		scope.Principal, scope.Source, scope.Account, conversationID).Scan(&exists)
	if errors.Is(err, sql.ErrNoRows) {
		return sourceapi.Error(404, "chat_conversation_not_found", "conversation was not found in this account")
	}
	return err
}

func (s *Store) AIChatConversations(ctx context.Context, scope profile.Scope, before string, limit int) ([]AIChatConversation, string, error) {
	if limit < 1 || limit > 100 {
		return nil, "", sourceapi.Error(400, "invalid_parameter", "limit must be between 1 and 100")
	}
	var cursorAt int64
	if before != "" {
		if err := s.db.QueryRowContext(ctx, `SELECT updated_at_ms FROM ai_chat_conversations WHERE principal_id=? AND source_id=? AND account_id=? AND conversation_id=?`,
			scope.Principal, scope.Source, scope.Account, before).Scan(&cursorAt); errors.Is(err, sql.ErrNoRows) {
			return nil, "", sourceapi.Error(400, "invalid_cursor", "conversation cursor was not found")
		} else if err != nil {
			return nil, "", err
		}
	}
	rows, err := s.db.QueryContext(ctx, `
SELECT c.conversation_id, c.created_at_ms, c.updated_at_ms,
       coalesce((SELECT content FROM ai_chat_messages m WHERE m.principal_id=c.principal_id AND m.source_id=c.source_id
           AND m.account_id=c.account_id AND m.conversation_id=c.conversation_id ORDER BY sequence DESC LIMIT 1), '')
FROM ai_chat_conversations c
WHERE c.principal_id=? AND c.source_id=? AND c.account_id=?
  AND (? = '' OR c.updated_at_ms < ? OR (c.updated_at_ms = ? AND c.conversation_id < ?))
ORDER BY c.updated_at_ms DESC, c.conversation_id DESC LIMIT ?`,
		scope.Principal, scope.Source, scope.Account, before, cursorAt, cursorAt, before, limit+1)
	if err != nil {
		return nil, "", err
	}
	defer rows.Close()
	items := make([]AIChatConversation, 0, limit)
	for rows.Next() {
		var item AIChatConversation
		if err := rows.Scan(&item.ConversationID, &item.CreatedAtMs, &item.UpdatedAtMs, &item.LastMessage); err != nil {
			return nil, "", err
		}
		if len(items) == limit {
			return items, items[len(items)-1].ConversationID, nil
		}
		items = append(items, item)
	}
	return items, "", rows.Err()
}

func (s *Store) DeleteAIChatConversation(ctx context.Context, scope profile.Scope, conversationID string) error {
	result, err := s.db.ExecContext(ctx, `DELETE FROM ai_chat_conversations WHERE principal_id=? AND source_id=? AND account_id=? AND conversation_id=?`,
		scope.Principal, scope.Source, scope.Account, conversationID)
	if err != nil {
		return err
	}
	rows, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if rows == 0 {
		return sourceapi.Error(404, "chat_conversation_not_found", "conversation was not found in this account")
	}
	return nil
}
