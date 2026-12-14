package ai

import (
	"regexp"
	"strings"
	"time"

	rec "github.com/CKopoer/BiliSail/backend/internal/recommendation"
)

var (
	discoveryTimestamp = regexp.MustCompile(`\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:\d{2})`)
	uncertainState     = regexp.MustCompile(`(?i)如果|若|可能|预计|计划|尚未|还未|仍未|没有|仍然|仍在|\b(?:if|unless|may|might|could|would|will|not|still|planned|expected)\b|n['’]t`)
	endedEvent         = regexp.MustCompile(`(?i)(?:已经|现已|已)(?:正式)?(?:结束|截止|到期|失效|取消|关闭)|\b(?:has ended|is over|has closed|has expired|was cancelled|was canceled)\b`)
	replacedVersion    = regexp.MustCompile(`(?i)(?:已经|现已|已)(?:被)?(?:替代|取代|淘汰|弃用|废弃|停止支持)|(?:不再|终止)支持|\b(?:has been superseded|was replaced by|no longer supported)\b`)
)

func applyDiscoveryTemporal(result *rec.DiscoveryAssessment, raw discoveryResponse, item discoveryItem, now time.Time) {
	switch raw.TemporalClass {
	case "breaking", "current", "versioned", "evergreen", "historical":
		result.TemporalClass = raw.TemporalClass
	default:
		result.TemporalClass = "unknown"
		return
	}
	if raw.Confidence < 0.8 || raw.Confidence > 1 || raw.Scope != "core" {
		return
	}
	evidence := strings.TrimSpace(raw.Evidence)
	if evidence == "" || !strings.Contains(item.Title, evidence) && !strings.Contains(item.Description, evidence) {
		return
	}
	switch raw.Validity {
	case "explicit_deadline":
		if raw.State != "unknown" {
			return
		}
		deadline, err := time.Parse(time.RFC3339, raw.Until)
		if err != nil {
			return
		}
		for _, stamp := range discoveryTimestamp.FindAllString(evidence, -1) {
			if anchor, err := time.Parse(time.RFC3339, stamp); err == nil && anchor.Equal(deadline) {
				result.ValidUntilMs = deadline.UnixMilli()
				return
			}
		}
		return
	case "event_state", "version_state":
		if raw.Until != "" || uncertainState.MatchString(evidence) {
			return
		}
		if raw.Validity == "event_state" && raw.State == "expired" && endedEvent.MatchString(evidence) ||
			raw.Validity == "version_state" && raw.State == "superseded" && replacedVersion.MatchString(evidence) {
			result.Expired = true
		}
		return
	case "freshness_only":
		if raw.State != "unknown" || raw.Until != "" {
			return
		}
	default:
		return
	}
	switch result.TemporalClass {
	case "breaking":
		result.ReviewAtMs = now.Add(24 * time.Hour).UnixMilli()
	case "current":
		result.ReviewAtMs = now.Add(14 * 24 * time.Hour).UnixMilli()
	case "versioned":
		result.ReviewAtMs = now.Add(60 * 24 * time.Hour).UnixMilli()
	}
}
