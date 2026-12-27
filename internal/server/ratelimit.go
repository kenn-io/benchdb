package server

import (
	"encoding/json/v2"
	"math"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/danielgtaylor/huma/v2"
)

const (
	// DefaultRateLimitRPS is the default sustained per-IP request rate for
	// `benchdb serve`.
	DefaultRateLimitRPS = 20.0
	// DefaultRateLimitBurst is the default per-IP burst size for `benchdb serve`.
	DefaultRateLimitBurst = 100
	// defaultRateLimitMaxEntries bounds memory for tracked client IP buckets.
	defaultRateLimitMaxEntries = 10_000
	// minHeavyRateLimitRPS keeps default heavy analytical reads responsive for
	// dashboard browsing and CI bursts while stopping a single IP from holding
	// all heavy read slots indefinitely.
	minHeavyRateLimitRPS = 2.0
	// rateLimitSweepInterval bounds how often a full bucket table is scanned
	// for replenished entries, preventing O(maxEntries) work on every untracked
	// request during an active high-cardinality flood.
	rateLimitSweepInterval = 5 * time.Second
)

// RateLimitConfig configures per-client-IP HTTP rate limiting.
type RateLimitConfig struct {
	// RequestsPerSecond is the sustained rate per client IP. Zero or negative
	// disables rate limiting.
	RequestsPerSecond float64
	// Burst is the maximum burst per client IP. When RequestsPerSecond > 0 and
	// Burst <= 0, it defaults to max(ceil(RequestsPerSecond*5), 1).
	Burst int
	// TrustedProxies lists proxy IP prefixes whose X-Forwarded-For header is
	// trusted to identify the client IP. When empty, X-Forwarded-For is ignored
	// and RemoteAddr is used directly.
	TrustedProxies []netip.Prefix
	// MaxEntries caps tracked per-IP buckets in memory. Zero uses
	// defaultRateLimitMaxEntries.
	MaxEntries int
}

type tokenBucket struct {
	tokens float64
	last   time.Time
}

func newTokenBucket(burst int, now time.Time) tokenBucket {
	return tokenBucket{tokens: float64(burst), last: now}
}

func (b *tokenBucket) tokensAt(rps float64, burst int, now time.Time) float64 {
	if !now.After(b.last) {
		return b.tokens
	}
	return min(float64(burst), b.tokens+now.Sub(b.last).Seconds()*rps)
}

func (b *tokenBucket) refill(rps float64, burst int, now time.Time) {
	if now.After(b.last) {
		b.tokens = b.tokensAt(rps, burst, now)
		b.last = now
	}
}

func (b *tokenBucket) retryAfter(rps float64) time.Duration {
	if b.tokens >= 1 {
		return 0
	}
	const maxRetrySeconds = 3600.0
	seconds := math.Ceil((1 - b.tokens) / rps)
	if seconds < 1 {
		seconds = 1
	} else if seconds > maxRetrySeconds {
		seconds = maxRetrySeconds
	}
	return time.Duration(seconds) * time.Second
}

type clientBuckets struct {
	general  tokenBucket
	heavy    tokenBucket
	lastSeen time.Time
}

type ipRateLimiter struct {
	mu             sync.Mutex
	rps            float64
	burst          int
	heavyRPS       float64
	heavyBurst     int
	trustedProxies []netip.Prefix
	maxEntries     int
	lastSweep      time.Time
	sweeps         int
	buckets        map[netip.Addr]*clientBuckets
	overflow       *clientBuckets
}

func newIPRateLimiter(cfg RateLimitConfig) *ipRateLimiter {
	burst := cfg.Burst
	if burst <= 0 {
		burst = max(int(math.Ceil(cfg.RequestsPerSecond*5)), 1)
	}
	heavyRPS := min(cfg.RequestsPerSecond, max(minHeavyRateLimitRPS, cfg.RequestsPerSecond/10))
	heavyBurst := min(burst, max(int(math.Ceil(heavyRPS*5)), 1))
	maxEntries := cfg.MaxEntries
	if maxEntries <= 0 {
		maxEntries = defaultRateLimitMaxEntries
	}
	return &ipRateLimiter{
		rps:            cfg.RequestsPerSecond,
		burst:          burst,
		heavyRPS:       heavyRPS,
		heavyBurst:     heavyBurst,
		trustedProxies: cfg.TrustedProxies,
		maxEntries:     maxEntries,
		buckets:        make(map[netip.Addr]*clientBuckets),
	}
}

func (l *ipRateLimiter) allow(key netip.Addr, heavy bool, now time.Time) (bool, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()

	entry := l.entryFor(key, now)
	entry.lastSeen = now
	entry.general.refill(l.rps, l.burst, now)
	if !heavy {
		if entry.general.tokens >= 1 {
			entry.general.tokens--
			return true, 0
		}
		return false, entry.general.retryAfter(l.rps)
	}

	entry.heavy.refill(l.heavyRPS, l.heavyBurst, now)
	if entry.general.tokens >= 1 && entry.heavy.tokens >= 1 {
		entry.general.tokens--
		entry.heavy.tokens--
		return true, 0
	}
	return false, max(entry.general.retryAfter(l.rps), entry.heavy.retryAfter(l.heavyRPS))
}

func (l *ipRateLimiter) entryFor(key netip.Addr, now time.Time) *clientBuckets {
	if entry, ok := l.buckets[key]; ok {
		return entry
	}
	if len(l.buckets) >= l.maxEntries && now.Sub(l.lastSweep) >= rateLimitSweepInterval {
		l.lastSweep = now
		l.sweeps++
		for k, e := range l.buckets {
			if e.general.tokensAt(l.rps, l.burst, now) >= float64(l.burst) &&
				e.heavy.tokensAt(l.heavyRPS, l.heavyBurst, now) >= float64(l.heavyBurst) {
				delete(l.buckets, k)
			}
		}
	}
	if len(l.buckets) >= l.maxEntries {
		if l.overflow == nil {
			l.overflow = l.newClientBuckets(now)
		}
		return l.overflow
	}
	entry := l.newClientBuckets(now)
	if l.overflow != nil {
		// The client may have just used the shared allowance, so moving to its
		// own must not hand it a second burst.
		*entry = *l.overflow
	}
	l.buckets[key] = entry
	return entry
}

func (l *ipRateLimiter) newClientBuckets(now time.Time) *clientBuckets {
	return &clientBuckets{
		general:  newTokenBucket(l.burst, now),
		heavy:    newTokenBucket(l.heavyBurst, now),
		lastSeen: now,
	}
}

func limitRequestRate(next http.Handler, basePath string, cfg RateLimitConfig) http.Handler {
	if cfg.RequestsPerSecond <= 0 {
		return next
	}
	limiter := newIPRateLimiter(cfg)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isRateLimitExempt(r, basePath) {
			next.ServeHTTP(w, r)
			return
		}
		key := clientBucketKey(r, limiter.trustedProxies)
		ok, retryAfter := limiter.allow(key, isHeavyRead(r, basePath), time.Now())
		if !ok {
			retrySeconds := max(int(math.Ceil(retryAfter.Seconds())), 1)
			w.Header().Set("Content-Type", "application/problem+json")
			w.Header().Set("Retry-After", strconv.Itoa(retrySeconds))
			w.WriteHeader(http.StatusTooManyRequests)
			_ = json.MarshalWrite(w, huma.ErrorModel{
				Title:  "Too Many Requests",
				Status: http.StatusTooManyRequests,
				Detail: "rate limit exceeded; try again shortly",
			})
			return
		}
		next.ServeHTTP(w, r)
	})
}

func isRateLimitExempt(r *http.Request, basePath string) bool {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		return false
	}
	return r.URL.Path == basePath+"/api/ping" || r.URL.EscapedPath() == basePath+"/metrics"
}

// clientBucketKey identifies the caller's rate-limit bucket key. X-Forwarded-For
// is honored only when RemoteAddr is inside trustedProxies, walking from right
// to left until the first untrusted hop. IPv6 addresses are normalized to /64
// so one /64 allocation cannot create unbounded buckets.
func clientBucketKey(r *http.Request, trustedProxies []netip.Prefix) netip.Addr {
	peer, ok := parseRemoteAddr(r.RemoteAddr)
	if !ok {
		return netip.Addr{}
	}
	addr := peer
	if len(trustedProxies) > 0 && isTrustedProxy(peer, trustedProxies) {
		if forwarded, found := rightmostUntrustedForwardedIP(r.Header.Values("X-Forwarded-For"), trustedProxies); found {
			addr = forwarded
		}
	}
	return normalizeBucketAddr(addr)
}

func parseRemoteAddr(remoteAddr string) (netip.Addr, bool) {
	host := remoteAddr
	if h, _, err := net.SplitHostPort(remoteAddr); err == nil {
		host = h
	}
	addr, err := netip.ParseAddr(strings.TrimSpace(host))
	if err != nil {
		return netip.Addr{}, false
	}
	return addr.Unmap(), true
}

func rightmostUntrustedForwardedIP(headerValues []string, trustedProxies []netip.Prefix) (netip.Addr, bool) {
	var hops []string
	for _, value := range headerValues {
		for part := range strings.SplitSeq(value, ",") {
			hops = append(hops, strings.TrimSpace(part))
		}
	}
	for _, hop := range slices.Backward(hops) {
		if hop == "" {
			return netip.Addr{}, false
		}
		addr, err := netip.ParseAddr(hop)
		if err != nil {
			return netip.Addr{}, false
		}
		addr = addr.Unmap()
		if !isTrustedProxy(addr, trustedProxies) {
			return addr, true
		}
	}
	return netip.Addr{}, false
}

func isTrustedProxy(addr netip.Addr, trusted []netip.Prefix) bool {
	for _, prefix := range trusted {
		if prefix.Contains(addr) {
			return true
		}
	}
	return false
}

func normalizeBucketAddr(addr netip.Addr) netip.Addr {
	addr = addr.Unmap()
	if addr.Is6() {
		return netip.PrefixFrom(addr, 64).Masked().Addr()
	}
	return addr
}
