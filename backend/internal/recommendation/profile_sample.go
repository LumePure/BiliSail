package recommendation

import (
	"slices"
	"sort"

	"github.com/CKopoer/BiliSail/backend/internal/profile"
)

const profileSampleLimit = 100
const profileTimeBuckets = 6

// The upstream ProfileBuilder reserves 40% of its input for explicit actions,
// then selects across the full history instead of taking its newest tail.
func sampleProfileEvidence(evidence []profile.Evidence) []profile.Evidence {
	active := make([]profile.Evidence, 0, len(evidence))
	for _, item := range evidence {
		if item.RetractedAtMs == 0 && profile.Weight(item.Kind) != 0 {
			item.Topics = slices.Clone(item.Topics)
			active = append(active, item)
		}
	}
	if len(active) <= profileSampleLimit {
		return active
	}
	weight := func(item profile.Evidence) float64 {
		switch item.Kind {
		case "favorite", "like", "coin", "dislike", "comment", "hide":
			return 3
		case "watch.completed":
			return 2
		case "watch.quick":
			return 0.3
		default:
			return 1
		}
	}
	ranked := func(items []profile.Evidence) {
		sort.SliceStable(items, func(i, j int) bool {
			return weight(items[i]) > weight(items[j])
		})
	}
	ordered := slices.Clone(active)
	ranked(ordered)
	sample := make([]profile.Evidence, 0, profileSampleLimit)
	chosen := make(map[string]bool, profileSampleLimit)
	pick := func(item profile.Evidence) {
		chosen[item.ID] = true
		sample = append(sample, item)
	}
	for _, item := range ordered {
		if len(sample) == profileSampleLimit*4/10 || weight(item) < 3 {
			break
		}
		pick(item)
	}
	remaining := slices.DeleteFunc(active, func(item profile.Evidence) bool { return chosen[item.ID] })
	var buckets [profileTimeBuckets][]profile.Evidence
	for i, item := range remaining {
		bucket := i * profileTimeBuckets / len(remaining)
		buckets[bucket] = append(buckets[bucket], item)
	}
	for i, bucket := range buckets {
		ranked(bucket)
		share := (profileSampleLimit - len(sample)) / (profileTimeBuckets - i)
		for _, item := range bucket[:min(share, len(bucket))] {
			pick(item)
		}
	}
	for _, item := range ordered {
		if len(sample) == profileSampleLimit {
			break
		}
		if !chosen[item.ID] {
			pick(item)
		}
	}
	sort.SliceStable(sample, func(i, j int) bool {
		if sample[i].AtMs == sample[j].AtMs {
			return sample[i].LedgerID < sample[j].LedgerID
		}
		return sample[i].AtMs < sample[j].AtMs
	})
	return sample
}
