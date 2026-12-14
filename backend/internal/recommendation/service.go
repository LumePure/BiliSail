package recommendation

import (
	"container/heap"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/CKopoer/BiliSail/backend/internal/profile"
	"github.com/CKopoer/BiliSail/backend/sourceapi"
)

const (
	maxPage                   = 100
	maxAccounts               = 8
	maxRun                    = 200
	maxRankPoolPerAccount     = 400
	maxCandidatesPerAccount   = 2000
	maxCandidateSnapshotBytes = 16 * 1024 * 1024
	embeddingSignalBudget     = 25 * time.Second
	DirectorBudget            = 60 * time.Second
	ModelInferenceBudget      = 55 * time.Second
)

var sourcePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)
var accountPattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._:-]{0,127}$`)
var requestKeyPattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._:-]{0,127}$`)

type Service struct {
	sources    Sources
	store      Store
	now        func() time.Time
	config     atomic.Pointer[serviceConfig]
	background BackgroundRepository
	poolMu     sync.Mutex
	refreshMu  sync.Mutex
}

type serviceConfig struct {
	features  Features
	providers Providers
}

func New(sources Sources, store Store, o Options) *Service {
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Features.DirectorMode == "" {
		o.Features.DirectorMode = "off"
	}
	if o.Features.DirectorStrategy == "" {
		o.Features.DirectorStrategy = "agent_jev"
	}
	service := &Service{sources: sources, store: store, now: o.Now, background: o.Background}
	service.config.Store(&serviceConfig{features: o.Features, providers: o.Providers})
	return service
}

func (s *Service) ConfigureAI(features Features, providers Providers) {
	s.config.Store(&serviceConfig{features: features, providers: providers})
}

func (s *Service) Features() Features { return s.config.Load().features }

func bad(code, message string) error      { return sourceapi.Error(http.StatusBadRequest, code, message) }
func conflict(code, message string) error { return sourceapi.Error(http.StatusConflict, code, message) }
func unavailable(name string) error {
	return sourceapi.Error(http.StatusServiceUnavailable, "provider_unavailable", name+" is enabled but no provider was configured")
}
func failed(name string) error {
	return sourceapi.Error(http.StatusBadGateway, "provider_failed", name+" did not complete")
}

func providerOutcome(ctx context.Context, name string, err error) error {
	if errors.Is(ctx.Err(), context.Canceled) || errors.Is(err, context.Canceled) {
		return context.Canceled
	}
	if e, ok := sourceapi.AsAPIError(err); ok {
		return e
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) || errors.Is(err, context.DeadlineExceeded) {
		return sourceapi.Error(http.StatusGatewayTimeout, "ai_provider_timeout", name+" exceeded its deadline")
	}
	if err != nil {
		return failed(name)
	}
	return nil
}
func invalidProvider(name string) error {
	return sourceapi.Error(http.StatusBadGateway, "invalid_provider_result", name+" returned an invalid result")
}
func randomID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}
func validLimit(n int) bool { return n > 0 && n <= maxPage }

// RequireProfileAccess gates both HTTP dispatch and direct service calls.
func RequireProfileAccess(p sourceapi.Principal) error {
	if !p.RecommendationProfile {
		return sourceapi.Error(http.StatusForbidden, "recommendation_profile_denied", "this bearer is not authorized for recommendations and profiles")
	}
	return nil
}

func (s *Service) authorize(ctx context.Context, p sourceapi.Principal, scope profile.Scope) error {
	if err := RequireProfileAccess(p); err != nil {
		return err
	}
	if p.ID == "" || p.ID != scope.Principal {
		return sourceapi.Error(403, "account_scope_denied", "account is not owned by this principal")
	}
	if !sourcePattern.MatchString(scope.Source) || !accountPattern.MatchString(scope.Account) {
		return bad("invalid_scope", "source or account ID is invalid")
	}
	if !p.AllowsSource(scope.Source) {
		return sourceapi.Error(403, "source_scope_denied", "source is not authorized")
	}
	_, err := s.sources.GetAccount(ctx, scope.Principal, scope.Source, scope.Account)
	return err
}
func (s *Service) prepare(ctx context.Context, p sourceapi.Principal, scope profile.Scope) error {
	if err := s.authorize(ctx, p, scope); err != nil {
		return err
	}
	return s.syncEvents(ctx, scope)
}
func scopesFor(s profile.Scope, accounts []Account) ([]profile.Scope, error) {
	if len(accounts) > maxAccounts {
		return nil, bad("invalid_accounts", "at most eight accounts per run")
	}
	scopes := []profile.Scope{s}
	used := map[string]bool{s.Source: true}
	for _, a := range accounts {
		if a.Source == s.Source && a.Account == s.Account {
			continue
		}
		if used[a.Source] {
			return nil, bad("invalid_accounts", "select at most one account per source")
		}
		used[a.Source] = true
		scopes = append(scopes, profile.Scope{Principal: s.Principal, Source: a.Source, Account: a.Account})
	}
	if len(scopes) > maxAccounts {
		return nil, bad("invalid_accounts", "at most eight accounts per run")
	}
	return scopes, nil
}
func (s *Service) prepareScopes(ctx context.Context, p sourceapi.Principal, scopes []profile.Scope) error {
	for _, scope := range scopes {
		if err := s.authorize(ctx, p, scope); err != nil {
			return err
		}
	}
	for _, scope := range scopes {
		if err := s.syncEvents(ctx, scope); err != nil {
			return err
		}
	}
	return nil
}
func (s *Service) snapshots(ctx context.Context, tx Tx, scopes []profile.Scope, exceptRun string, now int64) (map[Account]accountSnapshot, error) {
	result := make(map[Account]accountSnapshot, len(scopes))
	for _, scope := range scopes {
		snap, err := readSnapshot(ctx, tx, scope, now)
		if err != nil {
			return nil, err
		}
		recent, err := tx.RecentImpressions(ctx, scope, exceptRun, now-7*profile.DayMs)
		if err != nil {
			return nil, err
		}
		for id := range recent {
			snap.seen[id] = true
		}
		result[Account{Source: scope.Source, Account: scope.Account}] = snap
	}
	return result, nil
}

func (s *Service) Start(ctx context.Context, p sourceapi.Principal, scope profile.Scope, input StartInput) (Run, error) {
	config := s.config.Load()
	if input.IdempotencyKey != "" && !requestKeyPattern.MatchString(input.IdempotencyKey) {
		return Run{}, bad("invalid_idempotency_key", "use a 1 to 128 character request key")
	}
	if input.Mode == "" {
		input.Mode = "ranked"
	}
	if input.Mode != "ranked" && input.Mode != "surprise" {
		return Run{}, bad("invalid_mode", "use ranked or surprise")
	}
	scopes, err := scopesFor(scope, input.Accounts)
	if err != nil {
		return Run{}, err
	}
	accounts := make([]Account, 0, len(scopes))
	for _, sc := range scopes {
		if err := s.authorize(ctx, p, sc); err != nil {
			return Run{}, err
		}
		accounts = append(accounts, Account{Source: sc.Source, Account: sc.Account})
	}
	var replay Run
	lookup := func(tx Tx) error {
		existing, found, err := tx.RunForRequest(ctx, scope, input.IdempotencyKey)
		if err != nil || !found {
			return err
		}
		if existing.Mode != input.Mode || existing.Discovery != input.Discovery || !slices.Equal(existing.Accounts, accounts) {
			return conflict("idempotency_conflict", "this request key was used with different accounts or options")
		}
		existing.Replayed = true
		replay = existing
		return nil
	}
	if input.IdempotencyKey != "" {
		if err := s.store.LearningTx(ctx, lookup); err != nil || replay.Replayed {
			return replay, err
		}
	}
	if err := s.checkProviders(config); err != nil {
		return Run{}, err
	}
	if input.Discovery {
		if err := s.activatePipeline(ctx, scope); err != nil {
			return Run{}, err
		}
	}
	for _, sc := range scopes {
		if err := s.syncEvents(ctx, sc); err != nil {
			return Run{}, err
		}
	}
	id, err := randomID()
	if err != nil {
		return Run{}, err
	}
	now := s.now().UnixMilli()
	run := Run{ID: id, Accounts: accounts, Mode: input.Mode, Discovery: input.Discovery, CreatedAtMs: now, DirectorMode: config.features.DirectorMode, DirectorStrategy: config.features.DirectorStrategy}
	if config.features.Embeddings {
		run.SemanticStatus = "indexing"
	} else {
		run.SemanticStatus = "disabled"
	}
	var entries []Entry
	var snapshots map[Account]accountSnapshot
	err = s.store.LearningTx(ctx, func(tx Tx) error {
		var err error
		snapshots, err = s.snapshots(ctx, tx, scopes, "", now)
		return err
	})
	if err != nil {
		return Run{}, err
	}
	remainingBytes := maxCandidateSnapshotBytes
	for _, sc := range scopes {
		acc := Account{Source: sc.Source, Account: sc.Account}
		pool := make(entryPool, 0, maxRankPoolPerAccount)
		retain := func(candidate sourceapi.Candidate, assessment *DiscoveryAssessment) error {
			e, ok := score(candidate, acc, snapshots[acc], now)
			if ok && assessment != nil {
				e.Discovery = &assessment.DiscoveryMatch
				e.Score += assessment.Score
				e.Expression = assessment.Expression
				e.TopicLabel = assessment.TopicLabel
			}
			if !ok || (input.Mode == "surprise" && !surpriseEligible(e, snapshots[acc])) {
				return nil
			}
			size := candidatePayloadBytes(candidate)
			atCapacity := len(pool) == maxRankPoolPerAccount
			if atCapacity {
				if !ranksBefore(e, pool[0]) {
					return nil
				}
				size -= candidatePayloadBytes(pool[0].Candidate)
			}
			if size > remainingBytes {
				return sourceapi.Error(http.StatusRequestEntityTooLarge, "candidate_snapshot_too_large", "eligible candidate data exceeds 16 MiB")
			}
			remainingBytes -= size
			if atCapacity {
				pool[0] = e
				heap.Fix(&pool, 0)
			} else {
				heap.Push(&pool, e)
			}
			return nil
		}
		var err error
		if input.Discovery {
			var ready []ExpressionCandidate
			ready, err = s.readyDiscoveryPool(ctx, sc, snapshots[acc], now)
			if err == nil && len(ready) > 0 {
				for _, item := range ready {
					if err = retain(item.Candidate, &item.Assessment); err != nil {
						break
					}
				}
			} else if err == nil {
				err = s.discoveryPool(ctx, sc, snapshots[acc], now, config.providers.Discovery, config.providers.Expressions, retain)
			}
		} else {
			_, err = s.walkCandidatePages(ctx, sc, 0, func(c sourceapi.Candidate) error { return retain(c, nil) })
		}
		if err != nil {
			return Run{}, err
		}
		entries = append(entries, pool...)
	}
	entries, err = s.rank(ctx, scope, entries, snapshots, input.Mode, &run, config)
	if err != nil {
		return Run{}, err
	}
	run.Count = len(entries)
	if err := s.store.LearningTx(ctx, func(tx Tx) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := lookup(tx); err != nil || replay.Replayed {
			return err
		}
		return tx.InsertRun(ctx, scope, input.IdempotencyKey, run, entries)
	}); err != nil {
		return Run{}, err
	}
	if replay.Replayed {
		return replay, nil
	}
	return run, nil
}

// Fixed-size fields and per-entry overhead are bounded by the ranking pool.
func candidatePayloadBytes(c sourceapi.Candidate) int {
	return len(c.CandidateID) + len(c.PlatformItemID) + len(c.Kind) + len(c.Visibility) +
		len(c.URL) + len(c.Title) + len(c.Description) + len(c.Metadata)
}

type entryPool []Entry

func (p entryPool) Len() int           { return len(p) }
func (p entryPool) Less(i, j int) bool { return ranksBefore(p[j], p[i]) }
func (p entryPool) Swap(i, j int)      { p[i], p[j] = p[j], p[i] }
func (p *entryPool) Push(value any)    { *p = append(*p, value.(Entry)) }
func (p *entryPool) Pop() any {
	last := len(*p) - 1
	entry := (*p)[last]
	(*p)[last] = Entry{}
	*p = (*p)[:last]
	return entry
}

func (s *Service) scanCandidates(ctx context.Context, scope profile.Scope, visit func(sourceapi.Candidate) error) (bool, error) {
	return s.walkCandidatePages(ctx, scope, maxCandidatesPerAccount, visit)
}

// A zero budget traverses the full source; the caller owns its retained pool.
func (s *Service) walkCandidatePages(ctx context.Context, scope profile.Scope, budget int, visit func(sourceapi.Candidate) error) (bool, error) {
	after := ""
	remaining := budget
	for budget == 0 || remaining > 0 {
		limit := maxPage
		if budget != 0 {
			limit = min(remaining, maxPage)
		}
		page, err := s.sources.ListCandidates(ctx, scope.Principal, scope.Source, scope.Account, after, limit)
		if err != nil {
			return false, err
		}
		if len(page.Items) > limit {
			return false, sourceapi.Error(502, "invalid_candidate_page", "source returned more candidates than requested")
		}
		for _, candidate := range page.Items {
			if err := visit(candidate); err != nil {
				return false, err
			}
		}
		if budget != 0 {
			remaining -= len(page.Items)
		}
		if page.NextCursor == "" {
			return true, nil
		}
		if page.NextCursor <= after || len(page.Items) == 0 {
			return false, sourceapi.Error(502, "source_cursor_stalled", "candidate cursor did not advance")
		}
		after = page.NextCursor
	}
	return false, nil
}

func (s *Service) ownedRun(ctx context.Context, p sourceapi.Principal, scope profile.Scope, id string) (Run, error) {
	if err := s.authorize(ctx, p, scope); err != nil {
		return Run{}, err
	}
	var run Run
	err := s.store.LearningTx(ctx, func(tx Tx) error {
		var err error
		run, err = tx.RecommendationRun(ctx, scope, id)
		return err
	})
	if err != nil {
		return Run{}, err
	}
	for _, a := range run.Accounts {
		if !p.AllowsSource(a.Source) {
			return Run{}, sourceapi.Error(403, "source_scope_denied", "a source in this run is no longer authorized")
		}
	}
	return run, nil
}

func (s *Service) Page(ctx context.Context, p sourceapi.Principal, scope profile.Scope, id, cursor string, limit int) (Page, error) {
	if !validLimit(limit) {
		return Page{}, bad("invalid_page", "limit must be 1 to 100")
	}
	after := 0
	if cursor != "" {
		run, key, ok := strings.Cut(cursor, ".")
		rank, err := strconv.Atoi(key)
		if !ok || err != nil || run != id || rank < 1 || rank > maxRun || strconv.Itoa(rank) != key {
			return Page{}, bad("invalid_cursor", "cursor does not belong to this run")
		}
		after = rank
	}
	run, err := s.ownedRun(ctx, p, scope, id)
	if err != nil {
		return Page{}, err
	}
	if after > run.Count {
		return Page{}, bad("invalid_cursor", "cursor position is outside the run")
	}
	scopes, err := scopesFor(scope, run.Accounts)
	if err != nil {
		return Page{}, err
	}
	if err := s.prepareScopes(ctx, p, scopes); err != nil {
		return Page{}, err
	}
	page := Page{Items: []Entry{}}
	var entries []Entry
	var snapshots map[Account]accountSnapshot
	now := s.now().UnixMilli()
	err = s.store.LearningTx(ctx, func(tx Tx) error {
		var err error
		snapshots, err = s.snapshots(ctx, tx, scopes, id, now)
		if err != nil {
			return err
		}
		entries, err = tx.Entries(ctx, scope, id, after, maxRun)
		return err
	})
	if err != nil {
		return Page{}, err
	}
	for _, entry := range entries {
		snap := snapshots[entry.Account]
		if snap.view.Preferences.Exploration == 0 && (run.Mode == "surprise" ||
			slices.ContainsFunc(entry.Reasons, func(r Reason) bool { return r.Code == "exploration" })) {
			continue
		}
		candidate, err := s.sources.SourceCandidate(ctx, profile.Scope{Principal: scope.Principal, Source: entry.Account.Source, Account: entry.Account.Account}, entry.Candidate.CandidateID)
		if e, ok := sourceapi.AsAPIError(err); ok && e.Code == "candidate_not_found" {
			continue
		}
		if err != nil {
			return Page{}, err
		}
		if blocked(candidate, metadata(candidate.Metadata), snap, now) ||
			blocked(entry.Candidate, metadata(entry.Candidate.Metadata), snap, now) {
			continue
		}
		if entry.Discovery != nil && (entry.Discovery.ValidUntilMs > 0 && entry.Discovery.ValidUntilMs <= now ||
			entry.Discovery.ReviewAtMs > 0 && entry.Discovery.ReviewAtMs <= now) {
			continue
		}
		if len(page.Items) == limit {
			page.NextCursor = id + "." + strconv.Itoa(page.Items[limit-1].Rank)
			break
		}
		page.Items = append(page.Items, entry)
	}
	return page, nil
}

func (s *Service) History(ctx context.Context, p sourceapi.Principal, scope profile.Scope, id string, after, limit int) ([]Entry, error) {
	if after < 0 || !validLimit(limit) {
		return nil, bad("invalid_page", "invalid history page")
	}
	if _, err := s.ownedRun(ctx, p, scope, id); err != nil {
		return nil, err
	}
	var entries []Entry
	err := s.store.LearningTx(ctx, func(tx Tx) error {
		var err error
		entries, err = tx.Entries(ctx, scope, id, after, limit)
		return err
	})
	return entries, err
}
func (s *Service) Runs(ctx context.Context, p sourceapi.Principal, scope profile.Scope, before string, limit int) ([]Run, error) {
	if !validLimit(limit) {
		return nil, bad("invalid_page", "limit must be 1 to 100")
	}
	if err := s.authorize(ctx, p, scope); err != nil {
		return nil, err
	}
	result := make([]Run, 0, limit)
	err := s.store.LearningTx(ctx, func(tx Tx) error {
		for len(result) < limit {
			batch, err := tx.RecommendationRuns(ctx, scope, before, maxPage)
			if err != nil {
				return err
			}
			for _, run := range batch {
				if slices.ContainsFunc(run.Accounts, func(a Account) bool { return !p.AllowsSource(a.Source) }) {
					continue
				}
				result = append(result, run)
				if len(result) == limit {
					return nil
				}
			}
			if len(batch) < maxPage {
				return nil
			}
			before = batch[len(batch)-1].ID
		}
		return nil
	})
	return result, err
}
func (s *Service) Impress(ctx context.Context, p sourceapi.Principal, scope profile.Scope, id string, ranks []int) error {
	if len(ranks) == 0 || len(ranks) > maxPage {
		return bad("invalid_impressions", "supply one to 100 ranks")
	}
	run, err := s.ownedRun(ctx, p, scope, id)
	if err != nil {
		return err
	}
	now := s.now().UnixMilli()
	return s.store.LearningTx(ctx, func(tx Tx) error {
		for _, rank := range ranks {
			if rank < 1 || rank > run.Count {
				return sourceapi.Error(404, "entry_not_found", "recommendation rank was not found")
			}
			if err := tx.Impress(ctx, scope, id, rank, now); err != nil {
				return err
			}
		}
		return nil
	})
}
func (s *Service) Feedback(ctx context.Context, p sourceapi.Principal, scope profile.Scope, id string, rank int, kind string) error {
	if !slices.Contains([]string{"", "click", "like", "dislike", "hide", "comment", "skip"}, kind) {
		return bad("invalid_feedback", "unknown feedback kind")
	}
	run, err := s.ownedRun(ctx, p, scope, id)
	if err != nil {
		return err
	}
	if rank < 1 || rank > run.Count {
		return sourceapi.Error(404, "entry_not_found", "recommendation rank was not found")
	}
	return s.store.LearningTx(ctx, func(tx Tx) error {
		entries, err := tx.Entries(ctx, scope, id, rank-1, 1)
		if err != nil {
			return err
		}
		if len(entries) != 1 || entries[0].Rank != rank {
			return sourceapi.Error(404, "entry_not_found", "recommendation rank was not found")
		}
		e := entries[0]
		return tx.RecordFeedback(ctx, scope, id, rank, profile.Evidence{Kind: kind, CandidateID: e.Candidate.CandidateID, Topics: metadata(e.Candidate.Metadata).topics(), AtMs: s.now().UnixMilli()})
	})
}
