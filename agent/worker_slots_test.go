package agent

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestPlannerWorkerSlotsExposeAndEnforceLiveCapacity(t *testing.T) {
	store := guardTaskStore(t)
	first, err := store.AddIntent(map[string]any{"summary": "already ready"}, 5, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	second, err := store.AddIntent(map[string]any{"summary": "already running"}, 5, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SetNodeState(second, "running"); err != nil {
		t.Fatal(err)
	}

	tools := NewToolSet(store, "planner")
	tools.SetWorkerCapacity(func() int { return 4 })
	overview := tools.graphOverviewDataFor(t.Context(), true)
	slots, ok := overview["worker_slots"].(workerSlotUsage)
	if !ok || slots.Capacity != 4 || slots.Running != 1 || slots.Ready != 1 || slots.Available != 2 {
		t.Fatalf("worker_slots=%#v", overview["worker_slots"])
	}

	tooMany := callGuardTool(t, tools.addIntent(), `{"intents":[{"summary":"new A"},{"summary":"new B"},{"summary":"new C"}]}`)
	if !tooMany.IsError || !strings.Contains(tooMany.Flatten(), "available=2") {
		t.Fatalf("over-cap batch was not refused atomically: %s", tooMany.Flatten())
	}
	ready, err := store.CountReadyIntents()
	if err != nil || ready != 1 {
		t.Fatalf("refused batch changed ready intents: ready=%d err=%v", ready, err)
	}

	accepted := callGuardTool(t, tools.addIntent(), `{"intents":[{"summary":"materially distinct A"},{"summary":"materially distinct B"}]}`)
	if accepted.IsError {
		t.Fatal(accepted.Flatten())
	}
	var out struct {
		IDs []int64 `json:"ids"`
	}
	if err := json.Unmarshal([]byte(accepted.Flatten()), &out); err != nil || len(out.IDs) != 2 || out.IDs[0] <= 0 || out.IDs[1] <= 0 {
		t.Fatalf("accepted batch=%s err=%v", accepted.Flatten(), err)
	}

	// Future work does not occupy a live slot until it becomes claimable.
	future := time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	scheduled := callGuardTool(t, tools.addIntent(), `{"summary":"scheduled checkpoint","not_before":"`+future+`"}`)
	if scheduled.IsError {
		t.Fatal(scheduled.Flatten())
	}

	_ = first
}
