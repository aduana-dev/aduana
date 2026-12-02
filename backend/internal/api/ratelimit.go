package api

import (
	"net/http"
	"strconv"
	"sync"
	"time"

	"golang.org/x/time/rate"
)

// Rate limits for the endpoints anyone can reach without a session: MCP clients' OAuth
// endpoints and /mcp itself. They're per client IP (behind a proxy, set
// ADUANA_TRUST_PROXY_HEADERS so that's the caller's) and per replica, so a cluster of n
// replicas allows up to n times as much. They stop floods, not a determined attacker.

type ipLimiter struct {
	mu    sync.Mutex
	every rate.Limit
	burst int
	ips   map[string]*ipEntry
}

type ipEntry struct {
	lim  *rate.Limiter
	seen time.Time
}

func newIPLimiter(perMinute, burst int) *ipLimiter {
	return &ipLimiter{every: rate.Limit(float64(perMinute) / 60), burst: burst, ips: map[string]*ipEntry{}}
}

func (l *ipLimiter) allow(ip string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	if len(l.ips) > 10_000 {
		for k, e := range l.ips {
			if now.Sub(e.seen) > 10*time.Minute {
				delete(l.ips, k)
			}
		}
	}
	e := l.ips[ip]
	if e == nil {
		e = &ipEntry{lim: rate.NewLimiter(l.every, l.burst)}
		l.ips[ip] = e
	}
	e.seen = now
	return e.lim.Allow()
}

// limits are the buckets a Route can name.
type limits struct {
	register, token, revoke, mcp *ipLimiter
}

func newLimits() *limits {
	return &limits{
		register: newIPLimiter(10, 10), // A client registers once per sign-in
		token:    newIPLimiter(60, 30), // Code exchanges and hourly refreshes
		revoke:   newIPLimiter(30, 10),
		mcp:      newIPLimiter(600, 120), // Tool calls; a busy conversation makes a few a second
	}
}

func (s *Server) tooMany(w http.ResponseWriter) {
	w.Header().Set("Retry-After", strconv.Itoa(10))
	writeError(w, http.StatusTooManyRequests, "rate_limited", "too many requests from this address; try again in a few seconds")
}

// limitMCP applies the /mcp limit before the bearer check, so a flood of bad tokens costs
// no database reads.
func (s *Server) limitMCP(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !s.limits.mcp.allow(s.clientIP(r)) {
			s.tooMany(w)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) limitAllows(kind string, r *http.Request) bool {
	var l *ipLimiter
	switch kind {
	case "register":
		l = s.limits.register
	case "token":
		l = s.limits.token
	case "revoke":
		l = s.limits.revoke
	default:
		return true
	}
	return l.allow(s.clientIP(r))
}
