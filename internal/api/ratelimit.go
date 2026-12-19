package api

import (
	"math"
	"net/http"
	"strconv"
	"sync"
	"time"
)

// RateLimit configures token buckets for the API server. Nil disables
// limiting. Join* applies to /bootstrap/join keyed by source address; zero
// falls back to the API bucket's values while staying a separate bucket.
type RateLimit struct {
	RequestsPerSecond     float64
	Burst                 int
	JoinRequestsPerSecond float64
	JoinBurst             int
}

type tokenBucket struct {
	tokens float64
	last   time.Time
}

type rateLimiter struct {
	cfg   *RateLimit
	now   func() time.Time
	mu    sync.Mutex
	api   map[string]*tokenBucket
	join  map[string]*tokenBucket
	onHit func(endpoint string)
}

func newRateLimiter(cfg *RateLimit, now func() time.Time) *rateLimiter {
	if now == nil {
		now = time.Now
	}
	l := &rateLimiter{cfg: cfg, now: now}
	if cfg != nil {
		l.api = map[string]*tokenBucket{}
		l.join = map[string]*tokenBucket{}
	}
	return l
}

func (l *rateLimiter) middleware(next http.Handler) http.Handler {
	if l == nil || l.cfg == nil {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		isJoin := r.URL.Path == "/bootstrap/join"
		var (
			allowed  bool
			retry    time.Duration
			endpoint string
		)
		if isJoin {
			endpoint = "join"
			rps, burst := l.cfg.JoinRequestsPerSecond, l.cfg.JoinBurst
			if rps <= 0 {
				rps = l.cfg.RequestsPerSecond
			}
			if burst <= 0 {
				burst = l.cfg.Burst
			}
			allowed, retry = l.allow(l.join, sourceAddress(r.RemoteAddr), rps, burst)
		} else {
			endpoint = "api"
			identity := userFromRequest(r).Name
			if identity == "" || identity == Anonymous.Name {
				identity = "addr:" + sourceAddress(r.RemoteAddr)
			}
			allowed, retry = l.allow(l.api, identity, l.cfg.RequestsPerSecond, l.cfg.Burst)
		}
		if allowed {
			next.ServeHTTP(w, r)
			return
		}
		seconds := max(int(math.Ceil(retry.Seconds())), 1)
		w.Header().Set("Retry-After", strconv.Itoa(seconds))
		if l.onHit != nil {
			l.onHit(endpoint)
		}
		writeError(w, newError(http.StatusTooManyRequests, reasonTooManyRequests,
			"rate limit exceeded; retry after "+strconv.Itoa(seconds)+"s", nil))
	})
}

func (l *rateLimiter) allow(buckets map[string]*tokenBucket, key string, rps float64, burst int) (bool, time.Duration) {
	if rps <= 0 || burst <= 0 {
		return true, 0
	}
	now := l.now()
	l.mu.Lock()
	defer l.mu.Unlock()
	bucket, ok := buckets[key]
	if !ok {
		bucket = &tokenBucket{tokens: float64(burst), last: now}
		buckets[key] = bucket
	}
	elapsed := now.Sub(bucket.last).Seconds()
	if elapsed < 0 {
		elapsed = 0
	}
	bucket.last = now
	bucket.tokens = math.Min(float64(burst), bucket.tokens+elapsed*rps)
	if bucket.tokens >= 1 {
		bucket.tokens--
		return true, 0
	}
	wait := time.Duration((1 - bucket.tokens) / rps * float64(time.Second))
	return false, wait
}
