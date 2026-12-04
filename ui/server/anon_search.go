package server

import (
	"net/http"
	"sync"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/clientip"
)

// The bar's search endpoints answer signed-out visitors on the demo repo
// (navSearchViewer). Signed-out traffic is gated twice before it reaches
// the code search engine, so it can never crowd out signed-in searches:
//
//   - a token bucket per client IP (an IPv6 client's whole /64, clientip.Key)
//     bounds how fast one visitor searches (anonSearchPerSecond,
//     anonSearchBurst; 429 past it);
//   - every signed-out search shares anonSearchSlots of the engine's
//     concurrent-search slots, however many IPs send them; a search that
//     cannot get one within anonSearchWait answers 503, as a busy engine
//     does.
//
// Signed-in requests pass straight through.
const (
	// The homepage's tour types one query a loop and a visitor a few a
	// minute; 30 at once, one more each second, is far past either.
	anonSearchBurst     = 30
	anonSearchPerSecond = 1.0
	anonSearchSlots     = 1
	anonSearchWait      = 2 * time.Second
	// anonSearchMaxKeys bounds the limiter's own per-IP state; past it
	// the idlest bucket goes (resetting one IP's budget).
	anonSearchMaxKeys = 10000
)

// anonSearchGate holds the signed-out search budget. Its zero value is
// ready to use.
type anonSearchGate struct {
	once  sync.Once
	slots chan struct{}
	now   func() time.Time

	mu      sync.Mutex
	buckets map[string]*anonBucket
}

type anonBucket struct {
	tokens float64
	last   time.Time
}

func (g *anonSearchGate) init() {
	g.once.Do(func() {
		g.slots = make(chan struct{}, anonSearchSlots)
		g.buckets = map[string]*anonBucket{}
		if g.now == nil {
			g.now = time.Now
		}
	})
}

// allow spends one of key's tokens, reporting whether it had one.
func (g *anonSearchGate) allow(key string) bool {
	g.init()
	now := g.now()
	g.mu.Lock()
	defer g.mu.Unlock()
	b, ok := g.buckets[key]
	if !ok {
		if len(g.buckets) >= anonSearchMaxKeys {
			g.evictLocked()
		}
		b = &anonBucket{tokens: anonSearchBurst, last: now}
		g.buckets[key] = b
	} else {
		b.tokens = min(anonSearchBurst, b.tokens+now.Sub(b.last).Seconds()*anonSearchPerSecond)
		b.last = now
	}
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}

// evictLocked drops the least recently used bucket. Caller holds mu.
func (g *anonSearchGate) evictLocked() {
	oldest := ""
	var at time.Time
	for k, b := range g.buckets {
		if oldest == "" || b.last.Before(at) {
			oldest, at = k, b.last
		}
	}
	delete(g.buckets, oldest)
}

// acquire takes the signed-out searches' slot, waiting up to
// anonSearchWait (or until the request goes away). release gives it back.
func (g *anonSearchGate) acquire(r *http.Request) (release func(), ok bool) {
	g.init()
	t := time.NewTimer(anonSearchWait)
	defer t.Stop()
	select {
	case g.slots <- struct{}{}:
		return func() { <-g.slots }, true
	case <-t.C:
		return nil, false
	case <-r.Context().Done():
		return nil, false
	}
}

// anonSearchLimited wraps a bar search endpoint with the signed-out gate.
func (s *Server) anonSearchLimited(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if _, _, signedIn := s.currentUser(r); signedIn {
			next(w, r)
			return
		}
		if !s.anonSearch.allow(clientip.RateKey(r)) {
			w.Header().Set("Retry-After", "1")
			http.Error(w, "too many searches", http.StatusTooManyRequests)
			return
		}
		release, ok := s.anonSearch.acquire(r)
		if !ok {
			http.Error(w, "search is busy", http.StatusServiceUnavailable)
			return
		}
		defer release()
		next(w, r)
	}
}

// requestIP is the client's IP, read the same way as httpapi's clientIP
// (clientip.From).
func requestIP(r *http.Request) string { return clientip.From(r) }
