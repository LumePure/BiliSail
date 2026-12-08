package ai

import (
	"context"
	"crypto/rand"
	"net/http"
	"time"

	"github.com/CKopoer/BiliSail/backend/internal/profile"
	rec "github.com/CKopoer/BiliSail/backend/internal/recommendation"
	"github.com/CKopoer/BiliSail/backend/internal/sqlite"
	"github.com/CKopoer/BiliSail/backend/sourceapi"
)

func currentVector(candidate sourceapi.Candidate, record sqlite.CandidateEmbedding) bool {
	return record.Dimensions > 0 && record.ContentFingerprint == contentFingerprint(candidateText(candidate))
}

func (s *Service) readCoverage(ctx context.Context, scope profile.Scope, fingerprint string, includePrivate bool) (rec.EmbeddingCoverage, int, error) {
	var coverage rec.EmbeddingCoverage
	var dimensions int
	_, err := s.store.VisitCandidateEmbeddings(ctx, scope, fingerprint, "", -1, false, includePrivate, func(candidate sourceapi.Candidate, record sqlite.CandidateEmbedding) error {
		coverage.Total++
		if currentVector(candidate, record) {
			coverage.Indexed++
			if dimensions > 0 && dimensions != record.Dimensions {
				return dimensionMismatch()
			}
			dimensions = record.Dimensions
		}
		return nil
	})
	coverage.Pending = coverage.Total - coverage.Indexed
	return coverage, dimensions, err
}

func indexKey(scope profile.Scope, fingerprint string) string {
	return streamKey(scope, fingerprint)
}

func (s *Service) indexStatus(ctx context.Context, scope profile.Scope, client *openAIClient, fingerprint string, start, retryFailed bool) (rec.EmbeddingCoverage, sqlite.EmbeddingJob, error) {
	key := indexKey(scope, fingerprint)
	s.mu.Lock()
	if s.config.Embedding != client.config {
		s.mu.Unlock()
		return rec.EmbeddingCoverage{}, sqlite.EmbeddingJob{}, sourceapi.Error(409, "embedding_configuration_changed", "embedding configuration changed; retry")
	}
	if s.jobs[key] != nil {
		job, _, err := s.store.EmbeddingJob(ctx, scope, fingerprint)
		s.mu.Unlock()
		return jobCoverage(job, "indexing"), job, err
	}
	s.mu.Unlock()

	coverage, dimensions, err := s.readCoverage(ctx, scope, fingerprint, client.local)
	if err != nil {
		return rec.EmbeddingCoverage{}, sqlite.EmbeddingJob{}, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.config.Embedding != client.config {
		return rec.EmbeddingCoverage{}, sqlite.EmbeddingJob{}, sourceapi.Error(409, "embedding_configuration_changed", "embedding configuration changed; retry")
	}
	job, found, err := s.store.EmbeddingJob(ctx, scope, fingerprint)
	if err != nil {
		return rec.EmbeddingCoverage{}, job, err
	}
	if s.jobs[key] != nil {
		return jobCoverage(job, "indexing"), job, nil
	}
	if found {
		coverage.JobID = job.JobID
	}
	switch {
	case coverage.Pending == 0:
		coverage.State = "completed"
		return coverage, job, nil
	case job.State == "failed" && !retryFailed:
		coverage.State = "failed"
		return coverage, job, nil
	case !start:
		coverage.State = "idle"
		return coverage, job, nil
	}
	now := s.now().UnixMilli()
	if !found || (job.State != "queued" && job.State != "running") {
		job = sqlite.EmbeddingJob{JobID: newJobID(), StartedAtMs: now, Model: client.config.Model}
	}
	job.State, job.Total, job.Processed, job.UpdatedAtMs = "queued", coverage.Total, coverage.Indexed, now
	if err := s.store.SaveEmbeddingJob(ctx, scope, fingerprint, job); err != nil {
		return rec.EmbeddingCoverage{}, job, err
	}
	jobCtx, cancel := context.WithCancel(context.Background())
	s.jobs[key] = cancel
	go s.buildIndex(jobCtx, cancel, key, scope, client, fingerprint, dimensions, job)
	return jobCoverage(job, "indexing"), job, nil
}

func jobCoverage(job sqlite.EmbeddingJob, state string) rec.EmbeddingCoverage {
	return rec.EmbeddingCoverage{
		JobID: job.JobID, State: state, Total: job.Total, Indexed: job.Processed,
		Pending: max(0, job.Total-job.Processed),
	}
}

func (s *Service) buildIndex(ctx context.Context, cancel context.CancelFunc, key string, scope profile.Scope, client *openAIClient, fingerprint string, dimensions int, job sqlite.EmbeddingJob) {
	defer func() {
		cancel()
		s.mu.Lock()
		delete(s.jobs, key)
		s.mu.Unlock()
	}()
	fail := func(err error) {
		if ctx.Err() == context.Canceled {
			return
		}
		job.State = "failed"
		job.Failed = max(1, job.Total-job.Processed)
		job.LastError = "embedding_index_failed"
		if apiErr, ok := sourceapi.AsAPIError(err); ok {
			job.LastError = apiErr.Code
		}
		job.UpdatedAtMs = s.now().UnixMilli()
		writeCtx, done := context.WithTimeout(context.Background(), 5*time.Second)
		defer done()
		_ = s.store.SaveEmbeddingJob(writeCtx, scope, fingerprint, job)
		s.setError("embedding", sourceapi.Error(http.StatusBadGateway, job.LastError, "embedding index failed"))
	}
	job.State = "running"
	if err := s.store.SaveEmbeddingJob(ctx, scope, fingerprint, job); err != nil {
		fail(err)
		return
	}
	if client.config.Dimensions > 0 {
		dimensions = client.config.Dimensions
	}
	for {
		after := ""
		for {
			type missingVector struct{ id, text string }
			pending := make([]missingVector, 0, 100)
			last, err := s.store.VisitCandidateEmbeddings(ctx, scope, fingerprint, after, 100, false, client.local, func(candidate sourceapi.Candidate, record sqlite.CandidateEmbedding) error {
				if !currentVector(candidate, record) {
					pending = append(pending, missingVector{candidate.CandidateID, candidateText(candidate)})
				}
				return nil
			})
			if err != nil {
				fail(err)
				return
			}
			if last == "" {
				break
			}
			after = last
			for offset := 0; offset < len(pending); offset += embeddingBatchSize {
				batch := pending[offset:min(offset+embeddingBatchSize, len(pending))]
				texts := make([]string, len(batch))
				for i, candidate := range batch {
					texts[i] = candidate.text
				}
				vectors, err := client.embed(ctx, texts)
				if err != nil {
					fail(err)
					return
				}
				records := make([]sqlite.CandidateEmbedding, 0, len(vectors))
				for i, vector := range vectors {
					if dimensions == 0 {
						dimensions = len(vector)
					} else if dimensions != len(vector) {
						fail(dimensionMismatch())
						return
					}
					records = append(records, sqlite.CandidateEmbedding{
						CandidateID: batch[i].id, ModelFingerprint: fingerprint,
						ContentFingerprint: contentFingerprint(texts[i]), Dimensions: dimensions,
						Vector: vector, UpdatedAtMs: s.now().UnixMilli(),
					})
				}
				if err := s.store.SaveCandidateEmbeddings(ctx, scope, records); err != nil {
					fail(err)
					return
				}
				job.Processed += len(records)
				job.Total = max(job.Total, job.Processed)
				job.UpdatedAtMs = s.now().UnixMilli()
				if err := s.store.SaveEmbeddingJob(ctx, scope, fingerprint, job); err != nil {
					fail(err)
					return
				}
			}
		}
		coverage, _, err := s.readCoverage(ctx, scope, fingerprint, client.local)
		if err != nil {
			fail(err)
			return
		}
		job.Total, job.Processed, job.UpdatedAtMs = coverage.Total, coverage.Indexed, s.now().UnixMilli()
		if coverage.Pending == 0 {
			break
		}
	}
	job.State = "completed"
	if err := s.store.SaveEmbeddingJob(ctx, scope, fingerprint, job); err != nil {
		fail(err)
		return
	}
	s.setError("embedding", nil)
}

func dimensionMismatch() error {
	return sourceapi.Error(502, "embedding_invalid_vector", "embedding dimensions changed; configure the current embedding model or dimensions")
}

func newJobID() string {
	return rand.Text()
}
