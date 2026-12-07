// Package bilibili normalizes Bilibili account and extension data into Source API v1.
package bilibili

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/CKopoer/BiliSail/backend/sourceapi"
)

const (
	SourceID       = "bilibili"
	SourceVersion  = "1.0.0"
	SearchTaskType = "search"
)

type CandidateInput = sourceapi.CandidateInput
type EventInput = sourceapi.EventInput

type RegistrationRepository interface {
	UpsertCapabilities(ctx context.Context, principalID, sourceID string, capabilities sourceapi.Capabilities, nowMs int64) (sourceapi.Source, error)
	UpsertAccount(ctx context.Context, principalID, sourceID, accountID, platformAccountID, displayName string, nowMs int64) (sourceapi.Account, error)
}

var (
	errInvalidAccountID       = errors.New("Bilibili account ID must be a positive decimal string")
	errInvalidCandidate       = errors.New("Bilibili candidate is missing a valid video identity or title")
	ErrUnsupportedPlatform    = errors.New("event does not belong to the Bilibili source")
	credentialHeaderPattern   = regexp.MustCompile(`(?i)\b(authorization|cookie|set-cookie)\s*[:=]\s*[^\r\n]*`)
	credentialValuePattern    = regexp.MustCompile(`(?i)\b(sessdata|bili[_-]?jct|csrf(?:token)?|(?:access|refresh|id)[_-]?token|token|sign(?:ature)?)\s*[:=]\s*[^\s&;,]+`)
	bearerValuePattern        = regexp.MustCompile(`(?i)\bbearer\s+[^\s,;]+`)
	videoIDPattern            = regexp.MustCompile(`^(?:BV[A-Za-z0-9]{10}|av[0-9]{1,20})$`)
	episodeIDPattern          = regexp.MustCompile(`^ep[1-9][0-9]{0,19}$`)
	seasonIDPattern           = regexp.MustCompile(`^ss[1-9][0-9]{0,19}$`)
	videoPathPattern          = regexp.MustCompile(`^/video/(BV[A-Za-z0-9]{10}|av[0-9]{1,20})/?$`)
	episodePathPattern        = regexp.MustCompile(`^/bangumi/play/(ep[1-9][0-9]{0,19})/?$`)
	seasonPathPattern         = regexp.MustCompile(`^/bangumi/play/(ss[1-9][0-9]{0,19})/?$`)
	plainDecimalPattern       = regexp.MustCompile(`^[0-9]{1,20}$`)
	allowedEventActionPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)
	safePlatformIDPattern     = regexp.MustCompile(`^[A-Za-z0-9._:-]+$`)
)

// StableAccountAlias derives a local Source API account ID from the verified
// Bilibili MID without storing or exposing any session credential.
func StableAccountAlias(mid string) (accountID, platformAccountID string, err error) {
	value, parseErr := strconv.ParseUint(strings.TrimSpace(mid), 10, 64)
	if parseErr != nil || value == 0 {
		return "", "", errInvalidAccountID
	}
	platformAccountID = strconv.FormatUint(value, 10)
	return "bilibili-" + platformAccountID, platformAccountID, nil
}

// Capabilities returns the stable Bilibili capabilities advertised to Source API v1.
func Capabilities() sourceapi.Capabilities {
	return sourceapi.Capabilities{
		SourceVersion:  SourceVersion,
		CandidateTypes: []string{"video", "bangumi", "live", "dynamic", "article", "creator", "course"},
		EventTypes:     []string{"interaction"},
		TaskTypes:      []string{SearchTaskType},
		Operations:     []string{"home.read", "search.read", "ranking.read", "related.read", "history.read", "favorites.read", "following.read"},
	}
}

// RegisterAccount advertises the Bilibili adapter and binds the already
// verified BiliSail session MID to its stable local source-account alias.
// The caller supplies the MID obtained through the existing SessionRepository
// login/nav validation; this function never accepts or persists credentials.
func RegisterAccount(ctx context.Context, repository RegistrationRepository, principalID, verifiedMID, displayName string, nowMs int64) (sourceapi.Account, error) {
	if repository == nil || strings.TrimSpace(principalID) == "" || nowMs <= 0 {
		return sourceapi.Account{}, errors.New("Bilibili account registration requires a principal and current timestamp")
	}
	accountID, platformID, err := StableAccountAlias(verifiedMID)
	if err != nil {
		return sourceapi.Account{}, err
	}
	if _, err := repository.UpsertCapabilities(ctx, principalID, SourceID, Capabilities(), nowMs); err != nil {
		return sourceapi.Account{}, err
	}
	return repository.UpsertAccount(ctx, principalID, SourceID, accountID, platformID, redactCredentialText(displayName), nowMs)
}

// NormalizeCandidate keeps the public Bilibili fields needed by the shared
// candidate pool. It constructs the item URL from its stable ID and allowlists
// metadata, so arbitrary extension fields and credential-shaped keys are never
// forwarded to Source API.
func NormalizeCandidate(raw json.RawMessage) (CandidateInput, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil || fields == nil {
		return CandidateInput{}, errInvalidCandidate
	}

	platformItemID := ""
	kind := "video"
	if epid := decimalField(fields, "epid"); epid != "" && epid != "0" {
		platformItemID = "ep" + epid
		kind = "bangumi"
	} else {
		platformItemID = firstString(fields, "bvid", "id")
		if !videoIDPattern.MatchString(platformItemID) {
			platformItemID = ""
		}
		if platformItemID == "" {
			if aid := decimalField(fields, "aid"); aid != "" {
				platformItemID = "av" + aid
			}
		}
		if !videoIDPattern.MatchString(platformItemID) {
			return CandidateInput{}, errInvalidCandidate
		}
	}

	title := boundedText(firstString(fields, "title"), 512)
	if title == "" {
		return CandidateInput{}, errInvalidCandidate
	}
	description := boundedText(firstString(fields, "description", "desc"), 8192)

	metadata := map[string]any{}
	if author := firstString(fields, "author", "up_name"); author != "" {
		metadata["authorName"] = redactCredentialText(author)
	}
	authorMID := firstString(fields, "mid", "author_mid")
	if plainDecimalPattern.MatchString(authorMID) {
		metadata["authorMid"] = authorMID
	}
	if authorMID == "" {
		if owner := objectField(fields, "owner"); owner != nil {
			if author := firstString(owner, "name"); author != "" {
				metadata["authorName"] = redactCredentialText(author)
			}
			if authorMID := firstString(owner, "mid"); plainDecimalPattern.MatchString(authorMID) {
				metadata["authorMid"] = authorMID
			}
		}
	}
	if durationMs, ok := durationMillis(fields); ok {
		metadata["durationMs"] = durationMs
	}
	if stat := objectField(fields, "stat"); stat != nil {
		if count := decimalField(stat, "view", "play"); count != "" {
			metadata["playCount"] = json.Number(count)
		}
		if count := decimalField(stat, "danmaku"); count != "" {
			metadata["danmakuCount"] = json.Number(count)
		}
	} else if count := decimalField(fields, "view", "view_count", "play_count"); count != "" {
		metadata["playCount"] = json.Number(count)
	}
	if count := decimalField(fields, "like_count"); count != "" {
		metadata["likeCount"] = json.Number(count)
	}
	if label := firstString(fields, "published_label"); label != "" {
		metadata["publishedLabel"] = redactCredentialText(label)
	}
	if cover := safePublicBilibiliURL(firstString(fields, "pic", "cover", "cover_url")); cover != "" {
		metadata["coverUrl"] = cover
	}
	metadataJSON, err := sourceapi.NormalizeJSONObject(mustJSON(metadata))
	if err != nil {
		return CandidateInput{}, err
	}

	publishedAtMs := publishedAtMillis(fields)
	var published *int64
	if publishedAtMs > 0 {
		published = &publishedAtMs
	}

	return CandidateInput{
		PlatformItemID: platformItemID,
		Kind:           kind,
		Visibility:     "public",
		URL:            candidateURL(platformItemID),
		Title:          title,
		Description:    description,
		PublishedAtMs:  published,
		Metadata:       metadataJSON,
	}, nil
}

// NormalizeEvent converts the extension's legacy behavior event into the
// Source API event shape. Only Bilibili source events and a small public-field
// allowlist survive normalization; candidate linkage stays empty unless the
// caller has separately verified the candidate is already present.
func NormalizeEvent(raw json.RawMessage) (EventInput, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil || fields == nil {
		return EventInput{}, errors.New("invalid legacy event")
	}
	source := strings.ToLower(firstString(fields, "source_platform", "sourcePlatform"))
	if source != SourceID && source != "bili" {
		return EventInput{}, ErrUnsupportedPlatform
	}
	eventID := firstString(fields, "event_id", "eventId")
	action := strings.ToLower(strings.TrimSpace(firstString(fields, "type")))
	if !safePlatformID(eventID) || !allowedEventActionPattern.MatchString(action) {
		return EventInput{}, errors.New("legacy event requires an ID and action")
	}
	occurredAtMs, ok := integerField(fields, "timestamp", "occurredAtMs")
	if !ok || occurredAtMs <= 0 {
		return EventInput{}, errors.New("legacy event requires a millisecond timestamp")
	}

	metadata := map[string]any{"action": action}
	if title := redactCredentialText(firstString(fields, "title")); title != "" {
		metadata["title"] = title
	}
	legacyMetadata := objectField(fields, "metadata")
	if feedback := firstString(legacyMetadata, "feedback_type"); allowedEventActionPattern.MatchString(feedback) {
		metadata["feedbackType"] = feedback
	}
	if reaction := firstString(legacyMetadata, "reaction"); allowedEventActionPattern.MatchString(reaction) {
		metadata["reaction"] = reaction
	}
	if retracted := firstString(legacyMetadata, "retracted_action"); allowedEventActionPattern.MatchString(retracted) {
		metadata["retractedAction"] = retracted
	}
	if kind := firstString(legacyMetadata, "comment_kind"); kind == "danmaku" || kind == "comment" {
		metadata["commentKind"] = kind
	}
	if itemID := bilibiliItemIDFromURL(firstString(fields, "url")); itemID != "" {
		metadata["platformItemId"] = itemID
	}
	if watchSeconds, ok := secondsField(fields, legacyMetadata, "watch_seconds", "watchSeconds", "progress_seconds", "progressSeconds"); ok {
		metadata["watchSeconds"] = watchSeconds
	}
	if durationSeconds, ok := secondsField(fields, legacyMetadata, "video_duration_seconds", "videoDurationSeconds", "duration_seconds", "durationSeconds"); ok {
		metadata["videoDurationSeconds"] = durationSeconds
	}
	if seek, ok := boolField(fields, legacyMetadata, "seek", "is_seek", "isSeek"); ok && seek {
		metadata["seek"] = true
	}
	if pageType := firstString(objectField(fields, "context"), "pageType", "page_type"); allowedEventActionPattern.MatchString(pageType) {
		metadata["pageType"] = pageType
	}
	if pageURL := safePublicBilibiliURL(firstString(fields, "url")); pageURL != "" {
		metadata["url"] = pageURL
	}
	metadataJSON, err := sourceapi.NormalizeJSONObject(mustJSON(metadata))
	if err != nil {
		return EventInput{}, err
	}
	return EventInput{
		PlatformEventID: eventID,
		EventType:       "interaction",
		OccurredAtMs:    occurredAtMs,
		Metadata:        metadataJSON,
	}, nil
}

// CandidateBatchIdempotencyKey remains stable for a replay of the same
// normalized batch and differs across extension task attempts.
func CandidateBatchIdempotencyKey(attemptID string, items []CandidateInput) string {
	encoded, _ := json.Marshal(items)
	digest := sha256.Sum256(append(append([]byte(attemptID), 0), encoded...))
	return "bilibili-extension-candidates-" + hex.EncodeToString(digest[:])
}

// EventBatchIdempotencyKey remains stable for an identical normalized event batch.
func EventBatchIdempotencyKey(items []EventInput) string {
	encoded, _ := json.Marshal(items)
	digest := sha256.Sum256(encoded)
	return "bilibili-extension-events-" + hex.EncodeToString(digest[:])
}

func objectField(fields map[string]json.RawMessage, key string) map[string]json.RawMessage {
	if len(fields) == 0 {
		return nil
	}
	var value map[string]json.RawMessage
	if json.Unmarshal(fields[key], &value) != nil {
		return nil
	}
	return value
}

func firstString(fields map[string]json.RawMessage, keys ...string) string {
	for _, key := range keys {
		if len(fields[key]) == 0 {
			continue
		}
		var value string
		if json.Unmarshal(fields[key], &value) == nil && strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
		var number json.Number
		decoder := json.NewDecoder(strings.NewReader(string(fields[key])))
		decoder.UseNumber()
		if decoder.Decode(&number) == nil && number.String() != "" {
			return number.String()
		}
	}
	return ""
}

func decimalField(fields map[string]json.RawMessage, keys ...string) string {
	for _, key := range keys {
		value := firstString(fields, key)
		if plainDecimalPattern.MatchString(value) {
			canonical := strings.TrimLeft(value, "0")
			if canonical == "" {
				return "0"
			}
			return canonical
		}
	}
	return ""
}

func integerField(fields map[string]json.RawMessage, keys ...string) (int64, bool) {
	for _, key := range keys {
		value := firstString(fields, key)
		if value == "" {
			continue
		}
		parsed, err := strconv.ParseInt(value, 10, 64)
		if err == nil {
			return parsed, true
		}
	}
	return 0, false
}

func durationMillis(fields map[string]json.RawMessage) (int64, bool) {
	if value, ok := integerField(fields, "duration_ms"); ok && value >= 0 {
		return value, true
	}
	value := firstString(fields, "duration")
	if seconds, err := strconv.ParseInt(value, 10, 64); err == nil && seconds >= 0 && seconds <= int64(^uint64(0)>>1)/1000 {
		return seconds * 1000, true
	}
	parts := strings.Split(value, ":")
	if len(parts) < 2 || len(parts) > 3 {
		return 0, false
	}
	var seconds int64
	for _, part := range parts {
		parsed, err := strconv.ParseInt(part, 10, 32)
		if err != nil || parsed < 0 {
			return 0, false
		}
		seconds = seconds*60 + parsed
	}
	return seconds * 1000, true
}

func publishedAtMillis(fields map[string]json.RawMessage) int64 {
	if millis, ok := integerField(fields, "published_at_ms", "publishedAtMs"); ok && millis > 0 {
		return millis
	}
	seconds, ok := integerField(fields, "pubdate", "publish_time", "published_at")
	if value := firstString(fields, "published_at"); value != "" {
		if moment, err := time.Parse(time.RFC3339, value); err == nil {
			return moment.UnixMilli()
		}
		if seconds >= 1_000_000_000_000 {
			return seconds
		}
	}
	if !ok || seconds <= 0 || seconds > int64(^uint64(0)>>1)/1000 {
		return 0
	}
	return seconds * 1000
}

func safePublicBilibiliURL(value string) string {
	parsed, err := url.Parse(strings.TrimSpace(value))
	if err != nil || parsed.User != nil || parsed.Host == "" {
		return ""
	}
	host := strings.ToLower(parsed.Hostname())
	if parsed.Port() != "" || !(host == "bilibili.com" || strings.HasSuffix(host, ".bilibili.com") || host == "hdslb.com" || strings.HasSuffix(host, ".hdslb.com")) {
		return ""
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return ""
	}
	parsed.Scheme = "https"
	parsed.Host = host
	parsed.RawQuery = ""
	parsed.Fragment = ""
	return parsed.String()
}

func candidateURL(platformItemID string) string {
	if episodeIDPattern.MatchString(platformItemID) || seasonIDPattern.MatchString(platformItemID) {
		return "https://www.bilibili.com/bangumi/play/" + platformItemID
	}
	return "https://www.bilibili.com/video/" + platformItemID
}

func bilibiliItemIDFromURL(value string) string {
	safeURL := safePublicBilibiliURL(value)
	if safeURL == "" {
		return ""
	}
	parsed, err := url.Parse(safeURL)
	if err != nil {
		return ""
	}
	for _, pattern := range []*regexp.Regexp{videoPathPattern, episodePathPattern, seasonPathPattern} {
		if match := pattern.FindStringSubmatch(parsed.Path); len(match) == 2 {
			return match[1]
		}
	}
	return ""
}

func secondsField(fields, fallback map[string]json.RawMessage, keys ...string) (json.Number, bool) {
	for _, candidate := range []map[string]json.RawMessage{fields, fallback} {
		value := firstString(candidate, keys...)
		if value == "" {
			continue
		}
		seconds, err := strconv.ParseFloat(value, 64)
		if err == nil && !math.IsNaN(seconds) && !math.IsInf(seconds, 0) && seconds >= 0 && seconds <= 7*24*60*60 {
			if math.Trunc(seconds) == seconds {
				return json.Number(strconv.FormatInt(int64(seconds), 10)), true
			}
			return json.Number(strconv.FormatFloat(seconds, 'f', -1, 64)), true
		}
	}
	return "", false
}

func boolField(fields, fallback map[string]json.RawMessage, keys ...string) (bool, bool) {
	for _, candidate := range []map[string]json.RawMessage{fields, fallback} {
		for _, key := range keys {
			if len(candidate[key]) == 0 {
				continue
			}
			var value bool
			if json.Unmarshal(candidate[key], &value) == nil {
				return value, true
			}
		}
	}
	return false, false
}

func safePlatformID(value string) bool {
	return len(value) <= 128 && safePlatformIDPattern.MatchString(value)
}

func redactCredentialText(value string) string {
	value = credentialHeaderPattern.ReplaceAllString(value, "$1=[redacted]")
	value = bearerValuePattern.ReplaceAllString(value, "Bearer [redacted]")
	value = credentialValuePattern.ReplaceAllString(value, "$1=[redacted]")
	return strings.TrimSpace(value)
}

func boundedText(value string, limit int) string {
	value = redactCredentialText(value)
	if len(value) <= limit {
		return value
	}
	for !utf8.RuneStart(value[limit]) {
		limit--
	}
	return value[:limit]
}

func mustJSON(value any) json.RawMessage {
	encoded, err := json.Marshal(value)
	if err != nil {
		panic(fmt.Sprintf("marshal normalized Bilibili data: %v", err))
	}
	return encoded
}
