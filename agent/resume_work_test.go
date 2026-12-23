package agent

import (
	"strconv"
	"strings"
	"testing"
)

func TestResumeWorkReusesTerminalIntentAndRespectsPlannerSlots(t *testing.T) {
	store := guardTaskStore(t)
	intentID, err := store.AddIntent(map[string]any{"summary": "continue the interrupted request"}, 5, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SetIntentBlockedReason(intentID, "model_error"); err != nil {
		t.Fatal(err)
	}

	tools := NewToolSet(store, "planner")
	tools.SetWorkerCapacity(func() int { return 1 })
	called := int64(0)
	tools.resumeWork = func(id int64) error {
		called = id
		return nil
	}
	res := callGuardTool(t, tools.resumeWorkTool(), `{"intent_id":`+strconv.FormatInt(intentID, 10)+`}`)
	if res.IsError || called != intentID {
		t.Fatalf("resume result=%q called=%d", res.Flatten(), called)
	}

	otherID, err := store.AddIntent(map[string]any{"summary": "occupy the sole live slot"}, 5, nil, "planner")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SetNodeState(otherID, "running"); err != nil {
		t.Fatal(err)
	}
	if err := store.SetIntentState(intentID, "blocked"); err != nil {
		t.Fatal(err)
	}
	called = 0
	res = callGuardTool(t, tools.resumeWorkTool(), `{"intent_id":`+strconv.FormatInt(intentID, 10)+`}`)
	if !res.IsError || called != 0 || !strings.Contains(res.Flatten(), "no live worker slot") {
		t.Fatalf("full-slot resume result=%q called=%d", res.Flatten(), called)
	}
}
