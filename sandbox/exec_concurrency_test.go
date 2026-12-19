package sandbox

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
)

// A timed-out command removes its task's worker, ending sibling exec streams.
// The sibling is told its worker was replaced, which is not a runner outage.
// An exec in another task must remain live until it finishes independently.
func TestExecTimeoutStopsSiblingsButPreservesOtherTask(t *testing.T) {
	siblingStarted := make(chan struct{})
	otherStarted := make(chan struct{})
	workerRemoved := make(chan struct{})
	finishOther := make(chan struct{})
	var removedOnce sync.Once
	var mu sync.Mutex
	var removed []string
	f := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		switch {
		case r.Method == http.MethodPost && strings.HasPrefix(p, "/containers/") && strings.HasSuffix(p, "/start"):
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodPost && strings.HasPrefix(p, "/containers/") && strings.HasSuffix(p, "/exec"):
			var spec struct{ Cmd []string }
			if err := json.NewDecoder(r.Body).Decode(&spec); err != nil || len(spec.Cmd) == 0 {
				http.Error(w, "missing command", http.StatusBadRequest)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]string{"Id": spec.Cmd[len(spec.Cmd)-1]})
		case p == "/exec/sibling/start" || p == "/exec/other/start":
			w.WriteHeader(http.StatusOK)
			w.(http.Flusher).Flush()
			if p == "/exec/sibling/start" {
				close(siblingStarted)
				select {
				case <-workerRemoved:
				case <-r.Context().Done():
				}
			} else {
				close(otherStarted)
				select {
				case <-finishOther:
				case <-r.Context().Done():
				}
			}
		case p == "/exec/timeout/start":
			time.Sleep(20 * time.Millisecond)
			w.WriteHeader(http.StatusOK)
		case p == "/exec/sibling/json":
			http.Error(w, "worker removed", http.StatusNotFound)
		case p == "/exec/timeout/json":
			_ = json.NewEncoder(w).Encode(map[string]any{"ExitCode": 124, "Running": false})
		case p == "/exec/other/json":
			_ = json.NewEncoder(w).Encode(map[string]any{"ExitCode": 0, "Running": false})
		case r.Method == http.MethodDelete && strings.HasPrefix(p, "/containers/"):
			mu.Lock()
			removed = append(removed, p)
			mu.Unlock()
			if p == "/containers/worker-a" {
				removedOnce.Do(func() { close(workerRemoved) })
			}
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	})
	b := newFakeDockerBackend(t, f)
	a := seedTask(b, "a", "worker-a", "proxy-a", "net-a")
	other := seedTask(b, "b", "worker-b", "proxy-b", "net-b")
	a.scopeHash = scopeFingerprint(nil, nil, nil)
	other.scopeHash = a.scopeHash
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	siblingDone := make(chan error, 1)
	otherDone := make(chan error, 1)
	run := func(task, command string, done chan<- error) {
		res, err := b.Exec(ctx, task, ExecRequest{Argv: []string{command}, TimeoutMS: 1000})
		if err == nil && res.ExitCode != 0 {
			err = errors.New("unexpected nonzero exit")
		}
		done <- err
	}
	go run("a", "sibling", siblingDone)
	waitSignal(t, ctx, siblingStarted)
	go run("b", "other", otherDone)
	waitSignal(t, ctx, otherStarted)
	res, err := b.Exec(ctx, "a", ExecRequest{Argv: []string{"timeout"}, TimeoutMS: 10})
	if err != nil || !res.TimedOut {
		t.Fatalf("timeout response=%+v err=%v", res, err)
	}
	select {
	case err := <-siblingDone:
		if err == nil {
			t.Fatal("sibling reported success after its worker was removed")
		}
		if !errors.Is(err, ErrWorkerReplaced) || IsUnavailable(err) {
			t.Fatalf("sibling error = %v, want ErrWorkerReplaced and no runner outage", err)
		}
	case <-ctx.Done():
		t.Fatal("sibling did not finish after worker removal")
	}
	select {
	case err := <-otherDone:
		t.Fatalf("another task's exec stopped early: %v", err)
	default:
	}
	mu.Lock()
	deletions := append([]string(nil), removed...)
	mu.Unlock()
	for _, path := range deletions {
		if path != "/containers/worker-a" {
			t.Fatalf("removed an unrelated resource: %s", path)
		}
	}
	if a.workerID != "" || other.workerID != "worker-b" {
		t.Fatalf("worker state: task a=%q, task b=%q", a.workerID, other.workerID)
	}
	close(finishOther)
	select {
	case err := <-otherDone:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("other task did not finish")
	}
}

func waitSignal(t *testing.T, ctx context.Context, signal <-chan struct{}) {
	t.Helper()
	select {
	case <-signal:
	case <-ctx.Done():
		t.Fatal("timed out waiting for simulated Docker request")
	}
}

// A dynamic scope refresh replaces the task's shared egress proxy. It must
// wait for commands already using that proxy; ordinary same-scope commands
// still use the read side of the gate and remain concurrent.
func TestScopeRefreshWaitsForInflightExec(t *testing.T) {
	holdStarted := make(chan struct{})
	releaseHold := make(chan struct{})
	proxyDelete := make(chan struct{})
	var startedOnce sync.Once
	var deletedOnce sync.Once
	f := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		switch {
		case r.Method == http.MethodGet && p == "/networks/artex-task-31":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"Internal": true,
				"Driver":   "bridge",
				"Labels":   map[string]string{LabelManagedBy: ManagedByRunner, LabelTask: "31"},
				"Options": map[string]string{
					bridgeIPv4Mode: "isolated", bridgeIPv6Mode: "isolated", bridgeInhibitIPv4: "true",
				},
			})
		case r.Method == http.MethodGet && p == "/networks/egress-net":
			_, _ = w.Write([]byte("{}"))
		case r.Method == http.MethodGet && p == "/networks":
			_ = json.NewEncoder(w).Encode([]map[string]any{{
				"Name": "egress-net", "Driver": "bridge",
				"IPAM": map[string]any{"Config": []map[string]string{{"Subnet": "172.20.0.0/16", "Gateway": "172.20.0.1"}}},
			}})
		case r.Method == http.MethodDelete && p == "/containers/artex-egress-31":
			deletedOnce.Do(func() { close(proxyDelete) })
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodPost && p == "/containers/create" && r.URL.Query().Get("name") == "artex-egress-31":
			_ = json.NewEncoder(w).Encode(map[string]string{"Id": "proxy-new"})
		case r.Method == http.MethodPost && p == "/networks/egress-net/connect":
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodPost && strings.HasPrefix(p, "/containers/") && strings.HasSuffix(p, "/start"):
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodPost && p == "/containers/worker-31/exec":
			var spec struct{ Cmd []string }
			if err := json.NewDecoder(r.Body).Decode(&spec); err != nil || len(spec.Cmd) == 0 {
				http.Error(w, "missing command", http.StatusBadRequest)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]string{"Id": spec.Cmd[len(spec.Cmd)-1]})
		case p == "/exec/hold/start":
			w.WriteHeader(http.StatusOK)
			w.(http.Flusher).Flush()
			startedOnce.Do(func() { close(holdStarted) })
			select {
			case <-releaseHold:
			case <-r.Context().Done():
			}
		case p == "/exec/refresh/start":
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodGet && (p == "/exec/hold/json" || p == "/exec/refresh/json"):
			_ = json.NewEncoder(w).Encode(map[string]any{"ExitCode": 0, "Running": false})
		default:
			http.NotFound(w, r)
		}
	})
	b := newFakeDockerBackend(t, f)
	tc := seedTask(b, "31", "worker-31", "proxy-31", "artex-task-31")
	tc.scopeHash = scopeFingerprint(nil, nil, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	holdDone := make(chan error, 1)
	go func() {
		_, err := b.Exec(ctx, "31", ExecRequest{Argv: []string{"hold"}, TimeoutMS: 1000})
		holdDone <- err
	}()
	waitSignal(t, ctx, holdStarted)

	refreshDone := make(chan error, 1)
	go func() {
		_, err := b.Exec(ctx, "31", ExecRequest{Argv: []string{"refresh"}, TimeoutMS: 1000, ScopeDomains: []string{"example.com"}})
		refreshDone <- err
	}()
	select {
	case <-proxyDelete:
		t.Fatal("scope refresh deleted the shared proxy while a command was still running")
	case <-time.After(100 * time.Millisecond):
	}
	close(releaseHold)
	waitSignal(t, ctx, proxyDelete)
	for name, done := range map[string]<-chan error{"hold": holdDone, "refresh": refreshDone} {
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("%s exec: %v", name, err)
			}
		case <-ctx.Done():
			t.Fatalf("%s exec did not finish", name)
		}
	}
}

// Delete must retain the lifecycle lock until resources and the map entry are
// removed. An exec waiting behind it must not recreate the deleted task.
func TestEnsureTaskDoesNotRecreateDuringDelete(t *testing.T) {
	deleting := make(chan struct{})
	releaseDelete := make(chan struct{})
	creationAttempt := make(chan struct{}, 1)
	f := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			if r.URL.Path == "/containers/worker-1" {
				close(deleting)
				select {
				case <-releaseDelete:
				case <-r.Context().Done():
				}
			}
			w.WriteHeader(http.StatusNoContent)
			return
		}
		select {
		case creationAttempt <- struct{}{}:
		default:
		}
		http.NotFound(w, r)
	})
	b := newFakeDockerBackend(t, f)
	tc := seedTask(b, "t1", "worker-1", "proxy-1", "net-1")
	tc.scopeHash = scopeFingerprint(nil, nil, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(releaseDelete) }) }
	defer release()
	deleteDone := make(chan error, 1)
	go func() { deleteDone <- b.Delete(ctx, "t1") }()
	waitSignal(t, ctx, deleting)
	ensureDone := make(chan error, 1)
	go func() { _, err := b.ensureTask(ctx, "t1", nil, nil, nil); ensureDone <- err }()
	select {
	case <-creationAttempt:
		t.Fatal("ensureTask contacted Docker while Delete held the worker")
	case err := <-ensureDone:
		t.Fatalf("ensureTask returned before Delete completed: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	release()
	select {
	case err := <-deleteDone:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("Delete did not finish")
	}
	select {
	case err := <-ensureDone:
		if !errors.Is(err, ErrNotFound) {
			t.Fatalf("ensureTask after deletion: %v", err)
		}
	case <-ctx.Done():
		t.Fatal("ensureTask did not finish")
	}
	if b.WorkerCount() != 0 {
		t.Fatal("deleted task was re-registered")
	}
}
