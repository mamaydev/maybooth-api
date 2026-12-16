package httpapi

import (
	"math"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

const (
	defaultFeedbackRateLimit  = 5
	defaultFeedbackRateWindow = 10 * time.Minute
)

type rateEntry struct {
	start time.Time
	count int
}

type rateLimiter struct {
	mu      sync.Mutex
	limit   int
	window  time.Duration
	now     func() time.Time
	entries map[string]*rateEntry
}

func newRateLimiter(limit int, window time.Duration, now func() time.Time) *rateLimiter {
	return &rateLimiter{
		limit:   limit,
		window:  window,
		now:     now,
		entries: make(map[string]*rateEntry),
	}
}

func (l *rateLimiter) retryAfter(entry *rateEntry, now time.Time) int {
	remaining := entry.start.Add(l.window).Sub(now)
	seconds := int(math.Ceil(remaining.Seconds()))
	if seconds < 1 {
		seconds = 1
	}
	if maxSeconds := int(l.window / time.Second); seconds > maxSeconds {
		seconds = maxSeconds
	}
	return seconds
}

func (l *rateLimiter) pruneLocked(now time.Time) {
	if len(l.entries) <= 1024 {
		return
	}
	for k, entry := range l.entries {
		if now.Sub(entry.start) >= l.window {
			delete(l.entries, k)
		}
	}
}

// allow mengembalikan apakah permintaan boleh lanjut dan Retry-After (detik) bila ditolak.
func (l *rateLimiter) allow(key string) (bool, int) {
	now := l.now()

	l.mu.Lock()
	defer l.mu.Unlock()

	l.pruneLocked(now)
	entry := l.entries[key]
	if entry == nil || now.Sub(entry.start) >= l.window {
		l.entries[key] = &rateEntry{start: now, count: 1}
		return true, 0
	}
	if entry.count >= l.limit {
		return false, l.retryAfter(entry, now)
	}
	entry.count++
	return true, 0
}

// peek memeriksa kuota tanpa menambah hitungan.
func (l *rateLimiter) peek(key string) (bool, int) {
	now := l.now()
	l.mu.Lock()
	defer l.mu.Unlock()
	l.pruneLocked(now)
	entry := l.entries[key]
	if entry == nil || now.Sub(entry.start) >= l.window {
		return true, 0
	}
	if entry.count >= l.limit {
		return false, l.retryAfter(entry, now)
	}
	return true, 0
}

// consume menambah hitungan tanpa menolak permintaan.
func (l *rateLimiter) consume(key string) {
	now := l.now()
	l.mu.Lock()
	defer l.mu.Unlock()
	l.pruneLocked(now)
	entry := l.entries[key]
	if entry == nil || now.Sub(entry.start) >= l.window {
		l.entries[key] = &rateEntry{start: now, count: 1}
		return
	}
	entry.count++
}

// ParseTrustedProxyCIDRs membaca daftar CIDR atau alamat IP dipisahkan koma.
func ParseTrustedProxyCIDRs(raw string) ([]*net.IPNet, error) {
	var networks []*net.IPNet
	for _, part := range strings.Split(raw, ",") {
		value := strings.TrimSpace(part)
		if value == "" {
			continue
		}
		if strings.Contains(value, "/") {
			_, network, err := net.ParseCIDR(value)
			if err != nil {
				return nil, err
			}
			networks = append(networks, network)
			continue
		}
		ip := net.ParseIP(value)
		if ip == nil {
			return nil, &net.ParseError{Type: "IP address", Text: value}
		}
		bits := 128
		if ip4 := ip.To4(); ip4 != nil {
			ip = ip4
			bits = 32
		}
		networks = append(networks, &net.IPNet{IP: ip, Mask: net.CIDRMask(bits, bits)})
	}
	return networks, nil
}

func ipTrusted(ip net.IP, trusted []*net.IPNet) bool {
	if ip == nil {
		return false
	}
	for _, network := range trusted {
		if network.Contains(ip) {
			return true
		}
	}
	return false
}

func clientIP(r *http.Request, trusted []*net.IPNet) string {
	host := strings.TrimSpace(r.RemoteAddr)
	if parsedHost, _, err := net.SplitHostPort(host); err == nil {
		host = parsedHost
	}
	remoteIP := net.ParseIP(host)
	if !ipTrusted(remoteIP, trusted) {
		if remoteIP != nil {
			return remoteIP.String()
		}
		return host
	}

	parts := strings.Split(r.Header.Get("X-Forwarded-For"), ",")
	for i := len(parts) - 1; i >= 0; i-- {
		candidate := strings.TrimSpace(parts[i])
		if candidate == "" {
			continue
		}
		parsed := net.ParseIP(candidate)
		if parsed == nil {
			break
		}
		if !ipTrusted(parsed, trusted) {
			return parsed.String()
		}
		remoteIP = parsed
	}
	if remoteIP != nil {
		return remoteIP.String()
	}
	return host
}
