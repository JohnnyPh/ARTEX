package agent

import (
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

func TestLLMConnectionGenerationDropsIdleKeepAliveBeforeNextRequest(t *testing.T) {
	var connections atomic.Int64
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "ok")
	}))
	srv.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			connections.Add(1)
		}
	}
	srv.Start()
	defer srv.Close()

	var generation atomic.Uint64
	pool := &http.Transport{}
	wrapped := newLLMConnectionGenerationTransport(pool, pool, &generation)
	client := &http.Client{Transport: wrapped}
	t.Cleanup(client.CloseIdleConnections)
	get := func() {
		t.Helper()
		resp, err := client.Get(srv.URL)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.Copy(io.Discard, resp.Body); err != nil {
			t.Fatal(err)
		}
		if err := resp.Body.Close(); err != nil {
			t.Fatal(err)
		}
	}

	get()
	get()
	if got := connections.Load(); got != 1 {
		t.Fatalf("requests before the egress change used %d connections, want one keep-alive connection", got)
	}
	generation.Add(1)
	get()
	if got := connections.Load(); got != 2 {
		t.Fatalf("request after the egress change used %d connections, want a fresh connection", got)
	}
	generationTransport := wrapped.(*llmConnectionGenerationTransport)
	if generationTransport.base == pool {
		t.Fatal("egress generation change retained the old transport pool")
	}
}

type testPoolWrapper struct{ base *http.Transport }

func (t *testPoolWrapper) RoundTrip(req *http.Request) (*http.Response, error) {
	return t.base.RoundTrip(req)
}
func (t *testPoolWrapper) CloseIdleConnections() { t.base.CloseIdleConnections() }
func (t *testPoolWrapper) CloneForLLMConnectionGeneration() http.RoundTripper {
	return &testPoolWrapper{base: t.base.Clone()}
}

func TestLLMConnectionGenerationClonesWrappedPool(t *testing.T) {
	var connections atomic.Int64
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "ok")
	}))
	srv.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			connections.Add(1)
		}
	}
	srv.Start()
	defer srv.Close()

	var generation atomic.Uint64
	pool := &testPoolWrapper{base: &http.Transport{}}
	wrapped := newLLMConnectionGenerationTransport(pool, pool, &generation)
	client := &http.Client{Transport: wrapped}
	t.Cleanup(client.CloseIdleConnections)
	get := func() {
		resp, err := client.Get(srv.URL)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
	}
	get()
	generation.Add(1)
	get()
	if got := connections.Load(); got != 2 {
		t.Fatalf("wrapped pool used %d connections, want a fresh one after generation change", got)
	}
	current := wrapped.(*llmConnectionGenerationTransport).base
	if current == pool {
		t.Fatal("wrapped transport retained the pre-cutover pool")
	}
}
