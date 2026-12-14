package sqlite

import (
	"encoding/json"

	"github.com/CKopoer/BiliSail/backend/sourceapi"
)

// Discovery provenance belongs to the persisted task, including when an
// extension reconnects after the in-memory bridge has been replaced.
func discoveryTaskCandidates(task sourceapi.Task, items []sourceapi.CandidateInput) ([]sourceapi.CandidateInput, error) {
	var provenance struct {
		Pipeline bool   `json:"pipeline"`
		Strategy string `json:"discoveryStrategy"`
		Query    string `json:"query"`
	}
	if err := json.Unmarshal(task.Payload, &provenance); err != nil {
		return nil, err
	}
	if !provenance.Pipeline || task.TaskType != "search" {
		return items, nil
	}
	strategy := "search"
	if provenance.Strategy == "explore" {
		strategy = "explore"
	}
	items = append([]sourceapi.CandidateInput(nil), items...)
	for i := range items {
		fields := make(map[string]any)
		if len(items[i].Metadata) > 0 {
			if err := json.Unmarshal(items[i].Metadata, &fields); err != nil {
				return nil, err
			}
		}
		fields["discoveryStrategy"] = strategy
		fields["sourceQuery"] = provenance.Query
		fields["sourceTaskId"] = task.TaskID
		raw, err := json.Marshal(fields)
		if err != nil {
			return nil, err
		}
		items[i].Metadata = raw
	}
	return items, nil
}
