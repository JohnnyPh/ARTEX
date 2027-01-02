package agent

import (
	"net/http"
	"sync"
	"sync/atomic"
)

type idleConnectionCloser interface {
	CloseIdleConnections()
}

// llmConnectionPoolCloner is implemented by application transports that wrap
// an owned connection pool. Closing idle connections is not sufficient at an
// egress generation change because a live HTTP/2 connection may still accept
// new streams. A clone gives the next request a wholly independent pool while
// already-running requests finish on the retired one.
type llmConnectionPoolCloner interface {
	CloneForLLMConnectionGeneration() http.RoundTripper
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
	clone      func() (http.RoundTripper, idleConnectionCloser)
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
	wrapped := &llmConnectionGenerationTransport{
		base:       base,
		closer:     closer,
		generation: generation,
		seen:       generation.Load(),
	}
	// A fresh Transport has a fresh HTTP/1 keep-alive pool and HTTP/2 client
	// connection set. Merely closing idle connections is insufficient when an
	// old HTTP/2 connection is still unwinding a cancelled stream during an
	// egress cutover: the next stream can otherwise be multiplexed onto that
	// old-public-IP connection. Clone the exported configuration once and swap
	// to a new pool whenever the network generation changes.
	if transport, ok := base.(*http.Transport); ok {
		template := transport.Clone()
		wrapped.clone = func() (http.RoundTripper, idleConnectionCloser) {
			next := template.Clone()
			return next, next
		}
	} else if cloner, ok := base.(llmConnectionPoolCloner); ok {
		wrapped.clone = func() (http.RoundTripper, idleConnectionCloser) {
			next := cloner.CloneForLLMConnectionGeneration()
			closer, _ := next.(idleConnectionCloser)
			return next, closer
		}
	}
	return wrapped
}

func (t *llmConnectionGenerationTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	t.mu.Lock()
	current := t.generation.Load()
	var retired idleConnectionCloser
	if current != t.seen {
		retired = t.closer
		if t.clone != nil {
			if next, closer := t.clone(); next != nil && closer != nil {
				t.base, t.closer = next, closer
			}
		}
		t.seen = current
	}
	base := t.base
	t.mu.Unlock()
	if retired != nil {
		retired.CloseIdleConnections()
	}
	return base.RoundTrip(req)
}

func (t *llmConnectionGenerationTransport) CloseIdleConnections() {
	t.mu.Lock()
	t.closer.CloseIdleConnections()
	t.seen = t.generation.Load()
	t.mu.Unlock()
}
