package backend

import (
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

// RateLimiter tracks requests per IP
type RateLimiter struct {
	mu      sync.RWMutex
	clients map[string]*ClientRateLimit
}

// ClientRateLimit tracks rate limit info for a single IP
type ClientRateLimit struct {
	requests  []time.Time
	lastCheck time.Time
}

var rateLimiter = &RateLimiter{
	clients: make(map[string]*ClientRateLimit),
}

// GetClientIP extracts client IP from request. Header values are validated
// as IP addresses so a misconfigured proxy that forwards a literal
// placeholder (e.g. "{remote_ip}") doesn't poison the result; we fall
// through to the next source instead.
func GetClientIP(r *http.Request) string {
	// Check X-Forwarded-For first (proxy/reverse proxy)
	if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
		if first := strings.TrimSpace(strings.Split(xff, ",")[0]); net.ParseIP(first) != nil {
			return xff
		}
	}
	// Check X-Real-IP
	if xri := r.Header.Get("X-Real-IP"); xri != "" {
		if net.ParseIP(strings.TrimSpace(xri)) != nil {
			return xri
		}
	}
	// Fall back to RemoteAddr
	return r.RemoteAddr
}

// IsAllowed checks if IP is within rate limit
// Returns true if request is allowed, false if rate limited
func (rl *RateLimiter) IsAllowed(ip string, requestsPerMinute int) bool {
	return rl.IsAllowedInWindow(ip, requestsPerMinute, 2*time.Minute)
}

// IsAllowedInWindow checks if a key is within a rate limit measured over an
// explicit sliding window. Returns true if the request is allowed.
func (rl *RateLimiter) IsAllowedInWindow(key string, limit int, window time.Duration) bool {
	rl.mu.Lock()
	defer rl.mu.Unlock()

	now := time.Now()
	client, exists := rl.clients[key]

	// Clean up entries outside the window
	if exists {
		cutoff := now.Add(-window)
		validRequests := []time.Time{}
		for _, req := range client.requests {
			if req.After(cutoff) {
				validRequests = append(validRequests, req)
			}
		}
		client.requests = validRequests
	}

	// Create new entry if doesn't exist
	if !exists {
		rl.clients[key] = &ClientRateLimit{
			requests:  []time.Time{now},
			lastCheck: now,
		}
		return true
	}

	// Check if within limit
	if len(client.requests) < limit {
		client.requests = append(client.requests, now)
		return true
	}

	return false
}

// RateLimitMiddleware enforces per-IP rate limiting
// Use with: rateLimitedHandler := RateLimitMiddleware(myHandler, 60) // 60 req/min
func RateLimitMiddleware(handler http.Handler, requestsPerMinute int) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		clientIP := GetClientIP(r)

		if !rateLimiter.IsAllowed(clientIP, requestsPerMinute) {
			MetricsRateLimited()
			w.Header().Set("Retry-After", "60")
			http.Error(w, "Rate limit exceeded", http.StatusTooManyRequests)
			return
		}

		handler.ServeHTTP(w, r)
	})
}

// MaxBodySizeMiddleware enforces maximum request body size
// Use with: sizedHandler := MaxBodySizeMiddleware(myHandler, 1024*100) // 100 KB
func MaxBodySizeMiddleware(handler http.Handler, maxBytes int64) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(w, r.Body, maxBytes)

		handler.ServeHTTP(w, r)
	})
}
