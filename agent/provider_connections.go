package agent

import (
	"net/http"
	"sync"
	"sync/atomic"
)

type idleConnectionCloser interface {
	CloseIdleConnections()
}

var llmConnectionGeneration atomic.Uint64

// InvalidateLLMIdleConnections advances the network generation for every LLM
// client built by Config.NewProvider. Each client closes its own idle keep-alive
// pool immediately before its next request, so a make-before-break egress swap
// cannot reuse a TCP connection whose NAT mapping belonged to the old public IP.
// Active requests are not interrupted; callers must first establish a safe turn
// boundary before advancing the generation.
func InvalidateLLMIdleConnections() uint64 {
	return llmConnectionGeneration.Add(1)
}

// llmConnectionGenerationTransport lazily flushes one provider's private
// connection pool when the process-wide network generation changes. Lazy
// invalidation avoids retaining every provider/client ever constructed in a
// global registry while still covering inactive profiles when they are used
// again later.
type llmConnectionGenerationTransport struct {
	base       http.RoundTripper
	closer     idleConnectionCloser
	generation *atomic.Uint64

	mu   sync.Mutex
	seen uint64
}

func newLLMConnectionGenerationTransport(base http.RoundTripper, closer idleConnectionCloser, generation *atomic.Uint64) http.RoundTripper {
	if base == nil {
		base = http.DefaultTransport
	}
	if closer == nil || generation == nil {
		return base
	}
	return &llmConnectionGenerationTransport{
		base:       base,
		closer:     closer,
		generation: generation,
		seen:       generation.Load(),
	}
}

func (t *llmConnectionGenerationTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	t.mu.Lock()
	current := t.generation.Load()
	if current != t.seen {
		t.closer.CloseIdleConnections()
		t.seen = current
	}
	t.mu.Unlock()
	return t.base.RoundTrip(req)
}

func (t *llmConnectionGenerationTransport) CloseIdleConnections() {
	t.mu.Lock()
	t.closer.CloseIdleConnections()
	t.seen = t.generation.Load()
	t.mu.Unlock()
}
