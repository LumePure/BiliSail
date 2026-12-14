package recommendation

import (
	"context"
	"time"

	"github.com/CKopoer/BiliSail/backend/internal/profile"
	"github.com/CKopoer/BiliSail/backend/sourceapi"
)

// Sources consumes the v1 account, candidate and event contracts. Candidate
// is the point read of the same record, used without replaying a whole pool.
type Sources interface {
	GetAccount(context.Context, string, string, string) (sourceapi.Account, error)
	ListCandidates(context.Context, string, string, string, string, int) (sourceapi.CandidatePage, error)
	ListEvents(context.Context, string, string, string, int64, int) (sourceapi.EventPage, error)
	SourceCandidate(context.Context, profile.Scope, string) (sourceapi.Candidate, error)
}

type Account struct {
	Source  string `json:"sourceId"`
	Account string `json:"accountId"`
}
type StartInput struct {
	IdempotencyKey string    `json:"idempotencyKey,omitempty"`
	Accounts       []Account `json:"accounts,omitempty"`
	Mode           string    `json:"mode,omitempty"` // ranked (default), surprise
	Discovery      bool      `json:"discovery,omitempty"`
}
type Run struct {
	Replayed          bool               `json:"replayed,omitempty"`
	ID                string             `json:"id"`
	CreatedAtMs       int64              `json:"createdAtMs"`
	Accounts          []Account          `json:"accounts"`
	Mode              string             `json:"mode"`
	Discovery         bool               `json:"discovery,omitempty"`
	Count             int                `json:"count"`
	DirectorMode      string             `json:"directorMode"`
	DirectorStrategy  string             `json:"directorStrategy,omitempty"`
	ShadowOrder       []string           `json:"shadowOrder,omitempty"`
	DecisionOrder     []string           `json:"decisionOrder,omitempty"`
	ShadowError       string             `json:"shadowError,omitempty"` // safe provider error code; baseline used
	SemanticStatus    string             `json:"semanticStatus,omitempty"`
	EmbeddingCoverage *EmbeddingCoverage `json:"embeddingCoverage,omitempty"`
}
type Reason struct {
	Code   string `json:"code"`
	Detail string `json:"detail,omitempty"`
}
type Entry struct {
	Rank          int                 `json:"rank"`
	Account       Account             `json:"account"`
	Candidate     sourceapi.Candidate `json:"candidate"`
	Score         float64             `json:"score"`
	Reasons       []Reason            `json:"reasons"`
	ImpressedAtMs int64               `json:"impressedAtMs,omitempty"`
	OpenedAtMs    int64               `json:"openedAtMs,omitempty"`
	Feedback      string              `json:"feedback,omitempty"`
	Discovery     *DiscoveryMatch     `json:"discovery,omitempty"`
	Expression    string              `json:"expression,omitempty"`
	TopicLabel    string              `json:"topicLabel,omitempty"`
}
type Page struct {
	Items      []Entry `json:"items"`
	NextCursor string  `json:"nextCursor,omitempty"`
}

type Store interface {
	LearningTx(context.Context, func(Tx) error) error
}

// Tx binds learning progress, evidence, the user overlay and recommendation
// writes to the same commit. Implementations must rollback on callback error.
type Tx interface {
	LoadProfile(context.Context, profile.Scope) (profile.State, int64, error)
	SaveProfile(context.Context, profile.Scope, profile.State, int64) error
	SourceReplay(context.Context, profile.Scope) (after, through int64, err error)
	SaveSourceReplay(context.Context, profile.Scope, int64) error
	AppendEvent(context.Context, profile.Scope, profile.Evidence) error
	RetractEvent(context.Context, profile.Scope, int64, int64) error
	Evidence(context.Context, profile.Scope, int64, int) ([]profile.Evidence, error)
	RecentImpressions(context.Context, profile.Scope, string, int64) (map[string]bool, error)
	InsertRun(context.Context, profile.Scope, string, Run, []Entry) error
	RunForRequest(context.Context, profile.Scope, string) (Run, bool, error)
	RecommendationRun(context.Context, profile.Scope, string) (Run, error)
	RecommendationRuns(context.Context, profile.Scope, string, int) ([]Run, error)
	Entries(context.Context, profile.Scope, string, int, int) ([]Entry, error)
	Impress(context.Context, profile.Scope, string, int, int64) error
	RecordFeedback(context.Context, profile.Scope, string, int, profile.Evidence) error
	SavedItems(context.Context, profile.Scope, string, LibraryCursor, int64, int) ([]SavedItem, error)
	ChangeSaved(context.Context, profile.Scope, string, string, sourceapi.Candidate, SavedChange, int64) (SavedItem, error)
	LibraryHistory(context.Context, profile.Scope, string, LibraryCursor, int64, int) ([]HistoryItem, error)
	MarkOpen(context.Context, profile.Scope, string, int, int64) error
	DiscoveryAssessments(context.Context, profile.Scope, string) (map[string]CachedDiscoveryAssessment, error)
	SaveDiscoveryAssessments(context.Context, profile.Scope, string, map[string]CachedDiscoveryAssessment) error
	LoadKeywordPlan(context.Context, profile.Scope) (KeywordPlanCache, bool, error)
	SaveKeywordPlan(context.Context, profile.Scope, KeywordPlanCache) error
	FeedbackLearning(context.Context, profile.Scope) (FeedbackLearningState, error)
	SaveFeedbackLearning(context.Context, profile.Scope, FeedbackLearningState) error
	EnqueueDiscoveryTask(context.Context, profile.Scope, sourceapi.TaskInput, int64) error
}

type Options struct {
	Now        func() time.Time
	Features   Features
	Providers  Providers
	Background BackgroundRepository
}

type Features struct {
	DirectorMode        string `json:"directorMode"`     // off, shadow, enforce
	DirectorStrategy    string `json:"directorStrategy"` // agent_only, agent_jev, jev_recurrent
	Jev                 bool   `json:"jev"`
	Cover               bool   `json:"cover"`
	Keyframes           bool   `json:"keyframes"`
	Embeddings          bool   `json:"embeddings"`
	Danmaku             bool   `json:"danmaku"`
	ChatConfigured      bool   `json:"chatConfigured"`
	EmbeddingConfigured bool   `json:"embeddingConfigured"`
}

// Providers are supplied by the composition root. No provider discovery,
// credentials or network transport are owned by the ranking service.
type Providers struct {
	Profile     ProfileModel
	Probes      ProbeModel
	Agent       Director
	Jev         Director
	Cover       Signals
	Keyframes   Signals
	Embeddings  Signals
	Danmaku     Signals
	Discovery   DiscoveryModel
	Keywords    KeywordPlanner
	Expressions ExpressionModel
	Learning    FeedbackModel
}
type ProfileModel interface {
	Infer(context.Context, InferenceRequest) (Inference, error)
}
type InferenceRequest struct {
	Scope    profile.Scope
	Evidence []profile.Evidence
}
type Inference struct {
	Layers         profile.Edit
	EvidenceIDs    map[string][]string // keyed by layer: core, values, roles, surface, preferences
	Interests      []profile.InferredInterest
	InterestsLocal bool
}
type ProbeInferenceRequest struct {
	Scope    profile.Scope
	Profile  profile.View
	Evidence []profile.Evidence
}
type ProbeProposal struct {
	Topic       string
	Kind        string
	EvidenceIDs []string
}
type ProbeModel interface {
	InferProbes(context.Context, ProbeInferenceRequest) ([]ProbeProposal, error)
}
type Director interface {
	Order(context.Context, DirectorRequest) ([]string, error)
}
type DirectorRequest struct {
	Scope  profile.Scope
	Stage  string // agent_only, agent_jev, jev_recurrent or decision
	Items  []Entry
	Prefix []string // selected candidate IDs, in display order
	Take   int      // number of distinct IDs this call must return
}
type Signals interface {
	Score(context.Context, profile.Scope, []Entry) (map[string]float64, error)
}

type EmbeddingCoverage struct {
	State   string `json:"state"`
	JobID   string `json:"jobId,omitempty"`
	Indexed int    `json:"indexed"`
	Total   int    `json:"total"`
	Pending int    `json:"pending"`
}

type EmbeddingCoverageProvider interface {
	EmbeddingCoverage(context.Context, profile.Scope) (EmbeddingCoverage, error)
}
