package server

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestTurnQuiesceWaitsForBoundaryAndReleasesWithReminder(t *testing.T) {
	e := NewEngine(nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	boundary, done := e.registerTurnRun(ctx, "31")
	defer done()
	if got := boundary(); got != "" {
		t.Fatalf("initial reminder = %q", got)
	}

	type result struct {
		h   *TurnQuiesce
		err error
	}
	ready := make(chan result, 1)
	go func() {
		h, err := e.BeginGlobalTurnQuiesce(context.Background(), "pppoe swap")
		ready <- result{h: h, err: err}
	}()
	select {
	case r := <-ready:
		t.Fatalf("quiesce returned before the active turn reached a boundary: %v", r.err)
	case <-time.After(30 * time.Millisecond):
	}

	boundaryDone := make(chan string, 1)
	go func() { boundaryDone <- boundary() }()
	var h *TurnQuiesce
	select {
	case r := <-ready:
		if r.err != nil {
			t.Fatal(r.err)
		}
		h = r.h
		if h.Count("31") != 1 {
			t.Fatalf("quiesced run count = %d, want 1", h.Count("31"))
		}
	case <-time.After(time.Second):
		t.Fatal("quiesce did not observe the safe boundary")
	}
	select {
	case got := <-boundaryDone:
		t.Fatalf("next model turn passed the closed gate with reminder %q", got)
	case <-time.After(30 * time.Millisecond):
	}
	h.End("continue after maintenance")
	select {
	case got := <-boundaryDone:
		if got != "continue after maintenance" {
			t.Fatalf("resume reminder = %q", got)
		}
	case <-time.After(time.Second):
		t.Fatal("model turn did not resume after maintenance")
	}
}

func TestTurnQuiesceTimeoutKeepsGateClosed(t *testing.T) {
	e := NewEngine(nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	_, done := e.registerTurnRun(ctx, "31")
	defer done()

	waitCtx, stop := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer stop()
	h, err := e.BeginTaskTurnQuiesce(waitCtx, "31", "pause")
	if !errors.Is(err, context.DeadlineExceeded) || h == nil {
		t.Fatalf("handle=%v err=%v, want retained gate and deadline", h, err)
	}
	if h.PendingCount("31") != 1 {
		t.Fatalf("pending run count = %d, want 1", h.PendingCount("31"))
	}

	newBoundary, newDone := e.registerTurnRun(ctx, "31")
	defer newDone()
	blocked := make(chan string, 1)
	go func() { blocked <- newBoundary() }()
	select {
	case <-blocked:
		t.Fatal("a run created during timed-out maintenance passed the retained gate")
	case <-time.After(30 * time.Millisecond):
	}
	h.End("resume")
	select {
	case got := <-blocked:
		if got != "resume" {
			t.Fatalf("resume reminder = %q", got)
		}
	case <-time.After(time.Second):
		t.Fatal("retained gate did not release")
	}
}

func TestSteerHooksAddsPlatformContinuationWithoutSteeringState(t *testing.T) {
	h := steerHooks{turnBoundary: func() string { return "continue from the last tool result" }}
	if got := h.SystemReminder(); got != "continue from the last tool result" {
		t.Fatalf("reminder = %q", got)
	}
}
