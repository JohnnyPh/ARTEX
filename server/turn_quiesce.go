package server

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"strings"
)

const taskResumeReminderPrefix = "task_resume_reminder_v1:"

type turnRunState struct {
	taskID string
	active bool
}

type turnGate struct {
	reason  string
	release chan struct{}
	resume  string
}

// TurnQuiesce owns one installed maintenance gate. End must be called exactly
// once. A timed-out wait deliberately leaves the gate installed so the caller
// can cancel the lagging run and still perform maintenance without admitting a
// new model turn in the gap.
type TurnQuiesce struct {
	e       *Engine
	gate    *turnGate
	taskID  string
	tasks   []string
	counts  map[string]int
	pending map[string]int
	ended   bool
}

func (e *Engine) signalTurnChangedLocked() {
	close(e.turnChanged)
	e.turnChanged = make(chan struct{})
}

func (e *Engine) gateForTaskLocked(taskID string) *turnGate {
	if e.turnGlobal != nil {
		return e.turnGlobal
	}
	return e.turnTasks[taskID]
}

// registerTurnRun returns the callback wired into Norma's per-turn system
// reminder plus a completion callback. The first callback invocation is the
// first safe boundary; subsequent invocations prove the previous model/tool
// turn, including every tool_result, has been persisted.
func (e *Engine) registerTurnRun(ctx context.Context, taskID string) (func() string, func()) {
	if e == nil {
		return func() string { return "" }, func() {}
	}
	e.turnMu.Lock()
	e.turnSeq++
	id := e.turnSeq
	// A run created behind an existing gate has not made a model request yet and
	// is already safe. Otherwise count it active until its first boundary call.
	e.turnRuns[id] = &turnRunState{taskID: taskID, active: e.gateForTaskLocked(taskID) == nil}
	e.signalTurnChangedLocked()
	e.turnMu.Unlock()

	persistedDelivered := false
	boundary := func() string {
		e.turnMu.Lock()
		state := e.turnRuns[id]
		if state == nil {
			e.turnMu.Unlock()
			return ""
		}
		state.active = false
		e.signalTurnChangedLocked()
		gate := e.gateForTaskLocked(taskID)
		if gate == nil {
			state.active = true
			e.signalTurnChangedLocked()
			e.turnMu.Unlock()
			if persistedDelivered {
				return ""
			}
			persistedDelivered = true
			return e.takeTaskResumeReminder(taskID)
		}
		release := gate.release
		e.turnMu.Unlock()

		select {
		case <-release:
		case <-ctx.Done():
			return ""
		}
		if ctx.Err() != nil {
			return ""
		}

		e.turnMu.Lock()
		if state = e.turnRuns[id]; state != nil {
			state.active = true
			e.signalTurnChangedLocked()
		}
		resume := gate.resume
		e.turnMu.Unlock()
		persisted := ""
		if !persistedDelivered {
			persistedDelivered = true
			persisted = e.takeTaskResumeReminder(taskID)
		}
		if persisted != "" {
			if resume != "" {
				resume += "\n\n"
			}
			resume += persisted
		}
		return resume
	}
	done := func() {
		e.turnMu.Lock()
		if _, ok := e.turnRuns[id]; ok {
			delete(e.turnRuns, id)
			e.signalTurnChangedLocked()
		}
		e.turnMu.Unlock()
	}
	return boundary, done
}

func (e *Engine) quiesceSafeLocked(taskID string) bool {
	for _, run := range e.turnRuns {
		if run == nil || !run.active {
			continue
		}
		if taskID == "" || run.taskID == taskID {
			return false
		}
	}
	return true
}

func (e *Engine) quiesceTasksLocked(taskID string) []string {
	counts := e.quiesceCountsLocked(taskID, false)
	out := make([]string, 0, len(counts))
	for id := range counts {
		out = append(out, id)
	}
	return out
}

func (e *Engine) quiesceCountsLocked(taskID string, activeOnly bool) map[string]int {
	counts := map[string]int{}
	for _, run := range e.turnRuns {
		if run == nil || run.taskID == "" || (activeOnly && !run.active) || (taskID != "" && run.taskID != taskID) {
			continue
		}
		counts[run.taskID]++
	}
	return counts
}

func (e *Engine) beginTurnQuiesce(ctx context.Context, taskID, reason string) (*TurnQuiesce, error) {
	if e == nil {
		return &TurnQuiesce{}, nil
	}
	gate := &turnGate{reason: strings.TrimSpace(reason), release: make(chan struct{})}
	e.turnMu.Lock()
	if e.turnGlobal != nil || (taskID != "" && e.turnTasks[taskID] != nil) || (taskID == "" && len(e.turnTasks) > 0) {
		e.turnMu.Unlock()
		return nil, fmt.Errorf("agent turn maintenance is already in progress")
	}
	if taskID == "" {
		e.turnGlobal = gate
	} else {
		e.turnTasks[taskID] = gate
	}
	h := &TurnQuiesce{e: e, gate: gate, taskID: taskID, tasks: e.quiesceTasksLocked(taskID), counts: e.quiesceCountsLocked(taskID, false)}
	e.signalTurnChangedLocked()
	for !e.quiesceSafeLocked(taskID) {
		changed := e.turnChanged
		e.turnMu.Unlock()
		select {
		case <-changed:
		case <-ctx.Done():
			e.turnMu.Lock()
			h.pending = e.quiesceCountsLocked(taskID, true)
			e.turnMu.Unlock()
			return h, ctx.Err()
		}
		e.turnMu.Lock()
	}
	e.turnMu.Unlock()
	return h, nil
}

func (e *Engine) BeginGlobalTurnQuiesce(ctx context.Context, reason string) (*TurnQuiesce, error) {
	return e.beginTurnQuiesce(ctx, "", reason)
}

func (e *Engine) BeginTaskTurnQuiesce(ctx context.Context, taskID, reason string) (*TurnQuiesce, error) {
	return e.beginTurnQuiesce(ctx, strings.TrimSpace(taskID), reason)
}

func (e *Engine) beginDrain() {
	if e == nil {
		return
	}
	e.runtimeMu.Lock()
	e.draining = true
	e.runtimeMu.Unlock()
}

func (h *TurnQuiesce) Tasks() []string {
	if h == nil {
		return nil
	}
	return append([]string(nil), h.tasks...)
}

func (h *TurnQuiesce) Count(taskID string) int {
	if h == nil {
		return 0
	}
	return h.counts[taskID]
}

func (h *TurnQuiesce) PendingCount(taskID string) int {
	if h == nil {
		return 0
	}
	return h.pending[taskID]
}

// End releases model turns after successful maintenance. The reminder is
// request-local trusted context and is not appended as a fake user message.
func (h *TurnQuiesce) End(reminder string) {
	if h == nil || h.e == nil || h.gate == nil {
		return
	}
	h.e.turnMu.Lock()
	if h.ended {
		h.e.turnMu.Unlock()
		return
	}
	h.ended = true
	h.gate.resume = strings.TrimSpace(reminder)
	if h.taskID == "" {
		if h.e.turnGlobal == h.gate {
			h.e.turnGlobal = nil
		}
	} else if h.e.turnTasks[h.taskID] == h.gate {
		delete(h.e.turnTasks, h.taskID)
	}
	close(h.gate.release)
	h.e.signalTurnChangedLocked()
	h.e.turnMu.Unlock()
}

type taskResumeReminder struct {
	Message   string `json:"message"`
	Remaining int    `json:"remaining"`
}

func (e *Engine) queueTaskResumeReminder(taskID, reminder string, count int) {
	if e == nil || e.m == nil || e.m.pg == nil || strings.TrimSpace(taskID) == "" || strings.TrimSpace(reminder) == "" || count <= 0 {
		return
	}
	e.resumeMu.Lock()
	defer e.resumeMu.Unlock()
	key := taskResumeReminderPrefix + taskID
	value := taskResumeReminder{Message: strings.TrimSpace(reminder), Remaining: count}
	if old, ok, err := e.m.pg.GetSetting(key); err == nil && ok && strings.TrimSpace(old) != "" {
		var prior taskResumeReminder
		if json.Unmarshal([]byte(old), &prior) == nil && prior.Remaining > 0 {
			value.Message = strings.TrimSpace(prior.Message) + "\n\n" + value.Message
			value.Remaining += prior.Remaining
		}
	}
	raw, _ := json.Marshal(value)
	if err := e.m.pg.SetSetting(key, string(raw)); err != nil {
		log.Printf("[maintenance] task %s: save resume reminder: %v", taskID, err)
	}
}

func (e *Engine) takeTaskResumeReminder(taskID string) string {
	if e == nil || e.m == nil || e.m.pg == nil || strings.TrimSpace(taskID) == "" {
		return ""
	}
	e.resumeMu.Lock()
	defer e.resumeMu.Unlock()
	key := taskResumeReminderPrefix + taskID
	value, ok, err := e.m.pg.GetSetting(key)
	if err != nil || !ok {
		if err != nil {
			log.Printf("[maintenance] task %s: load resume reminder: %v", taskID, err)
		}
		return ""
	}
	var reminder taskResumeReminder
	if json.Unmarshal([]byte(value), &reminder) != nil || reminder.Remaining <= 0 || strings.TrimSpace(reminder.Message) == "" {
		_, _ = e.m.pg.Exec(`DELETE FROM settings WHERE key=$1`, key)
		return ""
	}
	reminder.Remaining--
	if reminder.Remaining == 0 {
		if _, err := e.m.pg.Exec(`DELETE FROM settings WHERE key=$1`, key); err != nil {
			log.Printf("[maintenance] task %s: clear resume reminder: %v", taskID, err)
			return ""
		}
	} else {
		raw, _ := json.Marshal(reminder)
		if err := e.m.pg.SetSetting(key, string(raw)); err != nil {
			log.Printf("[maintenance] task %s: update resume reminder: %v", taskID, err)
			return ""
		}
	}
	return strings.TrimSpace(reminder.Message)
}
