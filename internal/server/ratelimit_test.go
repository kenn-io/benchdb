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

		// Heavy burst is 10 at default 20/100.
		for range 10 {
			assert.Equal(t, http.StatusNoContent, do("/api/history"))
		}
		assert.Equal(t, http.StatusTooManyRequests, do("/api/history"))
		// Normal non-heavy reads still have plenty of general burst left.
		assert.Equal(t, http.StatusNoContent, do("/api/runs/recent"))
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
		// without growing the map or evicting active empty buckets.
		ip3 := netip.MustParseAddr("198.51.100.3")
		ip4 := netip.MustParseAddr("198.51.100.4")
		ok, _ = limiter.allow(ip3, false, now)
		assert.True(t, ok, "overflow bucket starts with one burst")
		ok, _ = limiter.allow(ip4, false, now)
		assert.False(t, ok, "overflow bucket is shared across excess IPs")
		assert.Len(t, limiter.buckets, 2, "bucket table stays bounded at MaxEntries")
		// Original active IP's empty bucket was not evicted or reset.
		ok, _ = limiter.allow(ip2, false, now)
		assert.False(t, ok)

		// After the idle eviction window passes, stale entries are evicted for new IPs.
		later := now.Add(limiter.idleEvictAfter + time.Second)
		ok, _ = limiter.allow(ip3, false, later)
		assert.True(t, ok)
		assert.Contains(t, limiter.buckets, ip3)
	})
}
