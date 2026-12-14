package profile

import (
	"slices"
	"testing"
)

func TestFeedbackDeltaSurvivesRetractedOriginalInterest(t *testing.T) {
	state := State{
		ModelInterests:  []InferredInterest{{Name: "模型部署", Polarity: "prefer", EvidenceIDs: []string{"old"}}},
		FeedbackUpdates: []FeedbackUpdate{{Interests: []InferredInterest{{Name: "模型部署", Polarity: "prefer", EvidenceIDs: []string{"new"}}}}},
	}
	evidence := []Evidence{{ID: "old", Kind: "like", AtMs: 1, RetractedAtMs: 3}, {ID: "new", Kind: "like", AtMs: 2}}
	view := state.Project(evidence, 0, 3)
	if len(view.Interests) != 1 || view.Interests[0].Name != "模型部署" || view.Interests[0].Count != 1 ||
		!slices.Equal(view.Awareness[0].EvidenceIDs, []string{"new"}) {
		t.Fatalf("revoked original evidence suppressed independent new feedback: %+v", view)
	}
}

func TestFeedbackLayerUndoRestoresPreviousInference(t *testing.T) {
	state := State{
		Inferred: Edit{Surface: &Surface{Context: "原有描述"}}, ModelEvidence: map[string][]string{"surface": {"old"}},
		FeedbackUpdates: []FeedbackUpdate{{Layers: Edit{Surface: &Surface{Context: "本轮描述"}}, EvidenceIDs: map[string][]string{"surface": {"new"}}}},
	}
	evidence := []Evidence{{ID: "old", Kind: "like", AtMs: 1}, {ID: "new", Kind: "like", AtMs: 2}}
	if view := state.Project(evidence, 0, 3); view.Surface.Context != "本轮描述" {
		t.Fatalf("delta was not applied: %+v", view)
	}
	evidence[1].RetractedAtMs = 3
	view := state.Project(evidence, 0, 3)
	if view.Surface.Context != "原有描述" || !slices.Equal(view.LayerEvidence["surface"], []string{"old"}) {
		t.Fatalf("undo did not restore independent previous layer: %+v", view)
	}
	if state.ModelEvidence["surface"][0] != "old" {
		t.Fatal("projection mutated stored provenance")
	}
}
