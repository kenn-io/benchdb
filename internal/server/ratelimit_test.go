package server

import (
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRateLimitEnforcesPerIPBurstAndRefill(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		handler := limitRequestRate(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusNoContent)
		}), "/base", RateLimitConfig{RequestsPerSecond: 1, Burst: 2})

		do := func(remoteAddr, path string) *httptest.ResponseRecorder {
			req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil)
			req.RemoteAddr = remoteAddr
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			return rec
		}

		assert.Equal(t, http.StatusNoContent, do("203.0.113.10:1234", "/base/api/runs/recent").Code)
		assert.Equal(t, http.StatusNoContent, do("203.0.113.10:1235", "/base/api/runs/recent").Code)

		limited := do("203.0.113.10:1236", "/base/api/runs/recent")
		assert.Equal(t, http.StatusTooManyRequests, limited.Code)
		assert.Equal(t, "application/problem+json", limited.Header().Get("Content-Type"))
		assert.Equal(t, "1", limited.Header().Get("Retry-After"))
		assert.Contains(t, limited.Body.String(), "rate limit exceeded")

		// Another IP has its own bucket.
		assert.Equal(t, http.StatusNoContent, do("203.0.113.11:9999", "/base/api/runs/recent").Code)

		// Health and canonical metrics probes stay exempt even while limited.
		assert.Equal(t, http.StatusNoContent, do("203.0.113.10:1237", "/base/api/ping").Code)
		assert.Equal(t, http.StatusNoContent, do("203.0.113.10:1238", "/base/metrics").Code)
		// Percent-encoded metrics is not exempt.
		assert.Equal(t, http.StatusTooManyRequests, do("203.0.113.10:1239", "/base/%6detrics").Code)

		// Waiting one second refills one token.
		time.Sleep(time.Second)
		assert.Equal(t, http.StatusNoContent, do("203.0.113.10:1240", "/base/api/runs/recent").Code)
		assert.Equal(t, http.StatusTooManyRequests, do("203.0.113.10:1241", "/base/api/runs/recent").Code)
	})
}

func TestRateLimitAppliesTighterBucketToHeavyReads(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		handler := limitRequestRate(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusNoContent)
		}), "", RateLimitConfig{RequestsPerSecond: 20, Burst: 100})

		do := func(path string) int {
			req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil)
			req.RemoteAddr = "203.0.113.20:5000"
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			return rec.Code
		}

		// Heavy burst is 10 at default 20/100 and is shared across heavy endpoints
		// such as /api/history and /api/benchmarks/{benchmark_id}.
		for range 5 {
			assert.Equal(t, http.StatusNoContent, do("/api/history"))
		}
		for range 5 {
			assert.Equal(t, http.StatusNoContent, do("/api/benchmarks/bench-1"))
		}
		assert.Equal(t, http.StatusTooManyRequests, do("/api/history"))
		assert.Equal(t, http.StatusTooManyRequests, do("/api/benchmarks/bench-1"))
		// Lightweight verdict-backed reads like /api/runs/recent and /api/benchmarks
		// still have plenty of general burst left.
		assert.Equal(t, http.StatusNoContent, do("/api/runs/recent"))
		assert.Equal(t, http.StatusNoContent, do("/api/benchmarks"))
	})
}

func TestRateLimitTrustedProxyAndSpoofedForwardedFor(t *testing.T) {
	trusted := []netip.Prefix{netip.MustParsePrefix("192.0.2.10/32")}
	handler := limitRequestRate(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}), "", RateLimitConfig{RequestsPerSecond: 1, Burst: 1, TrustedProxies: trusted})

	do := func(remoteAddr, xff string) int {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/runs/recent", nil)
		req.RemoteAddr = remoteAddr
		if xff != "" {
			req.Header.Set("X-Forwarded-For", xff)
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec.Code
	}

	// Untrusted peer cannot spoof X-Forwarded-For to bypass its own limit.
	assert.Equal(t, http.StatusNoContent, do("198.51.100.1:4000", "203.0.113.1"))
	assert.Equal(t, http.StatusTooManyRequests, do("198.51.100.1:4001", "203.0.113.2"))

	// Trusted proxy forwards real client IP at the right; spoofed leftmost IPs are ignored.
	assert.Equal(t, http.StatusNoContent, do("192.0.2.10:4000", "192.0.2.1, 198.51.100.9"))
	assert.Equal(t, http.StatusTooManyRequests, do("192.0.2.10:4001", "192.0.2.2, 198.51.100.9"))
	// A different real client behind the same proxy gets its own bucket.
	assert.Equal(t, http.StatusNoContent, do("192.0.2.10:4002", "198.51.100.10"))

	// Malformed rightmost X-Forwarded-For falls back to the proxy's RemoteAddr.
	assert.Equal(t, http.StatusNoContent, do("192.0.2.10:4003", "not-an-ip"))
	assert.Equal(t, http.StatusTooManyRequests, do("192.0.2.10:4004", "still-bad"))
}

func TestRateLimitNormalizesIPv6To64AndBoundsMemory(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		limiter := newIPRateLimiter(RateLimitConfig{RequestsPerSecond: 1, Burst: 1, MaxEntries: 2})
		now := time.Now()

		// Two addresses in the same /64 share one bucket.
		req1 := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/runs/recent", nil)
		req1.RemoteAddr = "[2001:db8:abcd:1::1]:1234"
		req2 := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/runs/recent", nil)
		req2.RemoteAddr = "[2001:db8:abcd:1::ffff]:5678"
		ok, _ := limiter.allow(clientBucketKey(req1, nil), false, now)
		require.True(t, ok)
		ok, _ = limiter.allow(clientBucketKey(req2, nil), false, now)
		assert.False(t, ok, "addresses in the same IPv6 /64 must share one bucket")

		// Fill maxEntries (2) with a second distinct IP.
		ip2 := netip.MustParseAddr("198.51.100.2")
		ok, _ = limiter.allow(ip2, false, now)
		require.True(t, ok)
		require.Len(t, limiter.buckets, 2)

		// Additional distinct IPs beyond maxEntries use the shared overflow bucket
		// without growing the map, evicting active empty buckets, or rescanning on
		// every request within rateLimitSweepInterval.
		ip3 := netip.MustParseAddr("198.51.100.3")
		ip4 := netip.MustParseAddr("198.51.100.4")
		ip5 := netip.MustParseAddr("198.51.100.5")
		ok, _ = limiter.allow(ip3, false, now)
		assert.True(t, ok, "overflow bucket starts with one burst")
		assert.Equal(t, 1, limiter.sweeps)
		ok, _ = limiter.allow(ip4, false, now.Add(100*time.Millisecond))
		assert.False(t, ok, "overflow bucket is shared across excess IPs")
		ok, _ = limiter.allow(ip5, false, now.Add(200*time.Millisecond))
		assert.False(t, ok)
		assert.Equal(t, 1, limiter.sweeps, "repeated untracked requests must not rescan within sweep interval")
		assert.Len(t, limiter.buckets, 2, "bucket table stays bounded at MaxEntries")
		// Original active IP's empty bucket was not evicted or reset.
		ok, _ = limiter.allow(ip2, false, now)
		assert.False(t, ok)

		// After both full replenishment and the sweep interval pass, stale entries
		// are evicted for new IPs.
		later := now.Add(rateLimitSweepInterval + time.Second)
		ok, _ = limiter.allow(ip3, false, later)
		assert.True(t, ok)
		assert.Contains(t, limiter.buckets, ip3)
	})
}

func TestRateLimitLeavingSharedAllowanceDoesNotRestoreBurst(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	limiter := newIPRateLimiter(RateLimitConfig{RequestsPerSecond: 1, Burst: 5, MaxEntries: 1})
	tracked := netip.MustParseAddr("198.51.100.1")
	client := netip.MustParseAddr("198.51.100.2")
	burst := func(at time.Time) (allowed int) {
		for range 10 {
			if ok, _ := limiter.allow(client, true, at); ok {
				allowed++
			}
		}
		return allowed
	}

	ok, _ := limiter.allow(tracked, true, now)
	require.True(t, ok)
	// The only slot is taken, so the client uses the shared allowance.
	ok, _ = limiter.allow(client, true, now)
	require.True(t, ok)
	assert.Equal(t, 5, burst(now.Add(4900*time.Millisecond)))
	require.NotContains(t, limiter.buckets, client)
	// The next cleanup frees the slot 100 ms later. The client moves to it with
	// what was left, not with a second burst.
	assert.Equal(t, 0, burst(now.Add(5*time.Second)))
	assert.Contains(t, limiter.buckets, client)
}

func TestRateLimitRetainsEntriesUntilFullReplenishment(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)

	t.Run("slow rate with large replenishment window is not reset after 15 minutes", func(t *testing.T) {
		limiter := newIPRateLimiter(RateLimitConfig{RequestsPerSecond: 0.01, Burst: 36, MaxEntries: 1})
		ip1 := netip.MustParseAddr("198.51.100.1")
		ip2 := netip.MustParseAddr("198.51.100.2")
		for range 36 {
			ok, _ := limiter.allow(ip1, false, now)
			require.True(t, ok)
		}
		// 900s later only 9 tokens have refilled (not full 36), so ip1 stays tracked.
		ok, _ := limiter.allow(ip2, false, now.Add(900*time.Second))
		assert.True(t, ok)
		assert.Contains(t, limiter.buckets, ip1, "partially replenished bucket must not be evicted")

		// After 3600s both buckets are fully replenished, so ip1 can be evicted safely.
		ok, _ = limiter.allow(ip2, false, now.Add(3600*time.Second))
		assert.True(t, ok)
		assert.NotContains(t, limiter.buckets, ip1)
		assert.Contains(t, limiter.buckets, ip2)
	})

	t.Run("sub-1-rps bucket is retained past 900 seconds", func(t *testing.T) {
		limiter := newIPRateLimiter(RateLimitConfig{RequestsPerSecond: 0.0001, Burst: 1, MaxEntries: 1})
		ip1 := netip.MustParseAddr("198.51.100.1")
		ip2 := netip.MustParseAddr("198.51.100.2")
		ok, _ := limiter.allow(ip1, false, now)
		require.True(t, ok)

		// At 900s ip1 has only 0.09 tokens (< 1), so it must not be evicted or allowed.
		_, _ = limiter.allow(ip2, false, now.Add(900*time.Second))
		assert.Contains(t, limiter.buckets, ip1)
		ok, _ = limiter.allow(ip1, false, now.Add(900*time.Second))
		assert.False(t, ok)

		// After 10,000s ip1 has fully replenished to 1 token and may be evicted.
		_, _ = limiter.allow(ip2, false, now.Add(10_000*time.Second))
		assert.NotContains(t, limiter.buckets, ip1)
	})
}
