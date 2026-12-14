package sourceapi

import "context"

type Repository interface {
	Ping(ctx context.Context) error
	UpsertCapabilities(ctx context.Context, principalID, sourceID string, capabilities Capabilities, nowMs int64) (Source, error)
	ListSources(ctx context.Context, principalID string, allowedSources []string) ([]Source, error)
	GetCapabilities(ctx context.Context, principalID, sourceID string) (Source, error)
	UpsertAccount(ctx context.Context, principalID, sourceID, accountID, platformAccountID, displayName string, nowMs int64) (Account, error)
	GetAccount(ctx context.Context, principalID, sourceID, accountID string) (Account, error)
	IngestCandidates(ctx context.Context, principalID, sourceID, accountID string, batch CandidateBatch, nowMs int64) (BatchReceipt, error)
	ListCandidates(ctx context.Context, principalID, sourceID, accountID, after string, limit int) (CandidatePage, error)
	IngestEvents(ctx context.Context, principalID, sourceID, accountID string, batch EventBatch, nowMs int64) (BatchReceipt, error)
	IngestExtensionEventsForSession(ctx context.Context, principalID, sourceID, accountID string, sessionEpoch int64, batch EventBatch, nowMs int64) (BatchReceipt, error)
	ListEvents(ctx context.Context, principalID, sourceID, accountID string, afterID int64, limit int) (EventPage, error)
	EnqueueTask(ctx context.Context, principalID, sourceID, accountID string, input TaskInput, nowMs int64) (Task, bool, error)
	ClaimTask(ctx context.Context, principalID, sourceID, accountID string, leaseDurationMs, nowMs int64) (*TaskLease, error)
	ClaimDiscoveryTask(ctx context.Context, principalID, sourceID, accountID string, leaseDurationMs, nowMs int64) (*TaskLease, error)
	ClaimExtensionTask(ctx context.Context, principalID, sourceID, accountID, taskType string, leaseDurationMs, nowMs int64) (*TaskLease, error)
	ClaimExtensionTaskForSession(ctx context.Context, principalID, sourceID, accountID, taskType string, leaseDurationMs, sessionEpoch, nowMs int64) (*TaskLease, error)
	RenewTaskLease(ctx context.Context, principalID, sourceID, accountID, taskID string, input TaskLeaseRenewalInput, nowMs int64) (TaskLeaseRenewal, error)
	RecordTaskResult(ctx context.Context, principalID, sourceID, accountID, taskID string, input TaskResultInput, nowMs int64) (TaskResultReceipt, error)
	// RecordExtensionTaskResult is for authenticated, account-bound legacy adapters
	// whose wire protocol echoes an attempt ID instead of a lease token.
	RecordExtensionTaskResult(ctx context.Context, principalID, sourceID, accountID, attemptID string, outcome TaskOutcome, nowMs int64) (TaskResultReceipt, error)
	RecordExtensionTaskResultForSession(ctx context.Context, principalID, sourceID, accountID, attemptID string, sessionEpoch int64, outcome TaskOutcome, candidates CandidateBatch, nowMs int64) (TaskResultReceipt, error)
	IngestExtensionPartialCandidates(ctx context.Context, principalID, sourceID, accountID, attemptID string, sessionEpoch int64, batch CandidateBatch, nowMs int64) (BatchReceipt, error)
	ObserveBilibiliSession(ctx context.Context, principalID, sourceID, accountID, mid string, sessionEpoch, nowMs int64) (bool, int64, error)
	GetTask(ctx context.Context, principalID, sourceID, accountID, taskID string, nowMs int64) (Task, error)
	CancelTask(ctx context.Context, principalID, sourceID, accountID, taskID string, nowMs int64) (Task, error)
	ListStreamEvents(ctx context.Context, principalID, sourceID, accountID string, afterID int64, limit int) ([]StreamEvent, error)
}
