package server

import (
	"encoding/json"
	"errors"
	"math"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	defaultTrustProxy   = "127.0.0.1,::1"
	maxJSONBodyBytes    = 64 << 10 // 普通 JSON 接口上限 64 KiB
	maxIngestBodyBytes  = 1 << 20  // 采集器上报接口上限 1 MiB
	maxIngestBatchItems = 500      // 单批上报记录上限 500 条

	strictCSPHeader      = "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; connect-src 'self'; font-src 'self'; object-src 'none'; frame-ancestors 'none'; base-uri 'self'; form-action 'self'"
	noCacheControlHeader = "no-store, no-cache, must-revalidate"
)

// setNoCacheHeaders 禁止 CDN（如 Cloudflare）与浏览器缓存前端页面及静态脚本/样式，避免升级后前后端资源版本错配。
func setNoCacheHeaders(w http.ResponseWriter) {
	h := w.Header()
	h.Set("Cache-Control", noCacheControlHeader)
	h.Set("Pragma", "no-cache")
	h.Set("Expires", "0")
}

// securityHeadersMiddleware 为所有响应统一注入防 XSS / 点击劫持 / MIME 嗅探安全头。
func securityHeadersMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", strictCSPHeader)
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=()")
		next.ServeHTTP(w, r)
	})
}

// trustedProxyMatcher 解析并匹配可信反向代理 IP / CIDR 列表。
type trustedProxyMatcher struct {
	prefixes []netip.Prefix
}

func newTrustedProxyMatcher(raw string) *trustedProxyMatcher {
	if strings.TrimSpace(raw) == "" {
		raw = defaultTrustProxy
	}
	m := &trustedProxyMatcher{}
	for _, part := range strings.Split(raw, ",") {
		p := strings.TrimSpace(part)
		if p == "" {
			continue
		}
		if strings.Contains(p, "/") {
			if pref, err := netip.ParsePrefix(p); err == nil {
				m.prefixes = append(m.prefixes, pref)
			}
			continue
		}
		if addr, err := netip.ParseAddr(p); err == nil {
			addr = addr.Unmap()
			bits := addr.BitLen()
			m.prefixes = append(m.prefixes, netip.PrefixFrom(addr, bits))
		}
	}
	return m
}

func parseTrustProxyEnv() string {
	if v, ok := os.LookupEnv("AGY_QUOTA_TRUST_PROXY"); ok {
		return strings.TrimSpace(v)
	}
	return defaultTrustProxy
}

func (m *trustedProxyMatcher) IsTrusted(ipStr string) bool {
	if m == nil || len(m.prefixes) == 0 {
		return false
	}
	addr, err := netip.ParseAddr(strings.TrimSpace(ipStr))
	if err != nil {
		return false
	}
	addr = addr.Unmap()
	for _, pref := range m.prefixes {
		if pref.Contains(addr) {
			return true
		}
	}
	return false
}

func extractPeerIP(remoteAddr string) string {
	host, _, err := net.SplitHostPort(strings.TrimSpace(remoteAddr))
	if err != nil {
		host = strings.TrimSpace(remoteAddr)
	}
	host = strings.Trim(host, "[]")
	if addr, err := netip.ParseAddr(host); err == nil {
		return addr.Unmap().String()
	}
	return host
}

// clientIP 结合可信代理白名单提取真实客户端 IP。
// 若直连来源不在可信代理列表，彻底忽略 X-Forwarded-For / X-Real-IP / CF-Connecting-IP，杜绝伪造头绕过限流。
func (s *Server) clientIP(r *http.Request) string {
	peerIP := extractPeerIP(r.RemoteAddr)
	if !s.trustedProxies.IsTrusted(peerIP) {
		return peerIP
	}

	// 可信代理场景：从右向左扫描 X-Forwarded-For，跳过可信代理节点，取最右侧首个不可信 IP（防左侧伪造）。
	if xff := strings.TrimSpace(r.Header.Get("X-Forwarded-For")); xff != "" {
		parts := strings.Split(xff, ",")
		for i := len(parts) - 1; i >= 0; i-- {
			cand := strings.TrimSpace(parts[i])
			if addr, err := netip.ParseAddr(cand); err == nil {
				norm := addr.Unmap().String()
				if !s.trustedProxies.IsTrusted(norm) {
					return norm
				}
			}
		}
		// 若整条链均为可信节点，取首个有效 IP。
		for _, p := range parts {
			if addr, err := netip.ParseAddr(strings.TrimSpace(p)); err == nil {
				return addr.Unmap().String()
			}
		}
	}
	if cfIP := strings.TrimSpace(r.Header.Get("CF-Connecting-IP")); cfIP != "" {
		if addr, err := netip.ParseAddr(cfIP); err == nil {
			return addr.Unmap().String()
		}
	}
	if xri := strings.TrimSpace(r.Header.Get("X-Real-IP")); xri != "" {
		if addr, err := netip.ParseAddr(xri); err == nil {
			return addr.Unmap().String()
		}
	}
	return peerIP
}

func (s *Server) isHTTPS(r *http.Request) bool {
	if r.TLS != nil {
		return true
	}
	peerIP := extractPeerIP(r.RemoteAddr)
	if s.trustedProxies.IsTrusted(peerIP) && strings.EqualFold(strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")), "https") {
		return true
	}
	return false
}

// verifyCSRF 对浏览器 Cookie 鉴权的写操作强制校验同源 Origin/Referer 与自定义头 X-Requested-With: agy-quota。
func (s *Server) requestScheme(r *http.Request) string {
	if s.isHTTPS(r) {
		return "https"
	}
	return "http"
}
func (s *Server) verifySameOrigin(r *http.Request) bool {
	found := false
	for _, name := range []string{"Origin", "Referer"} {
		for _, value := range r.Header.Values(name) {
			u, err := url.Parse(strings.TrimSpace(value))
			if err != nil || u.Host == "" || u.User != nil || !strings.EqualFold(u.Host, r.Host) || !strings.EqualFold(u.Scheme, s.requestScheme(r)) {
				return false
			}
			found = true
		}
	}
	return found
}
func (s *Server) verifyCSRF(r *http.Request) bool {
	switch r.Method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return true
	}
	if !strings.EqualFold(strings.TrimSpace(r.Header.Get("X-Requested-With")), "agy-quota") {
		return false
	}
	return s.verifySameOrigin(r)
}

// decodeJSONWithLimit 限制最大请求体并解码 JSON，不泄露内部解析错误细节。
func decodeJSONWithLimit(w http.ResponseWriter, r *http.Request, maxBytes int64, dst any) (int, string) {
	r.Body = http.MaxBytesReader(w, r.Body, maxBytes)
	dec := json.NewDecoder(r.Body)
	if err := dec.Decode(dst); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			return http.StatusRequestEntityTooLarge, "请求体过大，已被服务端拒绝"
		}
		return http.StatusBadRequest, "请求参数格式无效"
	}
	return 0, ""
}

// authRateLimiter 基于 IP 的防暴破失败限流器（15 分钟内失败 5 次自动封禁 15 分钟）+ 全局突发令牌桶 + 定期内存清理。
type authRateLimiter struct {
	mu            sync.Mutex
	maxFailures   int
	window        time.Duration
	blockDuration time.Duration
	failures      map[string][]time.Time
	blockedUntil  map[string]time.Time
	opCount       int

	// 全局突发令牌桶（防止分布式高频洪泛）
	burstRate   float64
	burstCap    float64
	burstTokens float64
	lastRefill  time.Time
}

func newAuthRateLimiter(maxFailures int, window, blockDuration time.Duration) *authRateLimiter {
	return &authRateLimiter{
		maxFailures:   maxFailures,
		window:        window,
		blockDuration: blockDuration,
		failures:      make(map[string][]time.Time),
		blockedUntil:  make(map[string]time.Time),
		burstRate:     200,
		burstCap:      400,
		burstTokens:   400,
	}
}

func (l *authRateLimiter) Check(ip string, now time.Time) (allowed bool, retryAfterSec int) {
	l.mu.Lock()
	defer l.mu.Unlock()

	l.maybeCleanupLocked(now)

	// 1. 检查单 IP 封禁态
	if until, ok := l.blockedUntil[ip]; ok {
		if until.After(now) {
			sec := int(math.Ceil(until.Sub(now).Seconds()))
			if sec < 1 {
				sec = 1
			}
			return false, sec
		}
		delete(l.blockedUntil, ip)
	}

	// 2. 检查全局突发令牌桶
	if l.lastRefill.IsZero() {
		l.lastRefill = now
	} else if elapsed := now.Sub(l.lastRefill).Seconds(); elapsed > 0 {
		l.burstTokens = math.Min(l.burstCap, l.burstTokens+elapsed*l.burstRate)
		l.lastRefill = now
	}
	if l.burstTokens < 1 {
		return false, 1
	}
	l.burstTokens -= 1
	return true, 0
}

func (l *authRateLimiter) RecordFailure(ip string, now time.Time) (blocked bool, retryAfterSec int) {
	l.mu.Lock()
	defer l.mu.Unlock()

	l.maybeCleanupLocked(now)

	cutoff := now.Add(-l.window)
	ts := l.failures[ip]
	kept := ts[:0]
	for _, t := range ts {
		if t.After(cutoff) {
			kept = append(kept, t)
		}
	}
	kept = append(kept, now)
	if len(kept) >= l.maxFailures {
		delete(l.failures, ip)
		l.blockedUntil[ip] = now.Add(l.blockDuration)
		return true, int(math.Ceil(l.blockDuration.Seconds()))
	}
	l.failures[ip] = kept
	return false, 0
}

func (l *authRateLimiter) Clear(ip string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.failures, ip)
	delete(l.blockedUntil, ip)
}

func (l *authRateLimiter) maybeCleanupLocked(now time.Time) {
	l.opCount++
	if l.opCount < 64 && len(l.failures) < 256 && len(l.blockedUntil) < 256 {
		return
	}
	l.opCount = 0
	cutoff := now.Add(-l.window)
	for ip, ts := range l.failures {
		kept := ts[:0]
		for _, t := range ts {
			if t.After(cutoff) {
				kept = append(kept, t)
			}
		}
		if len(kept) == 0 {
			delete(l.failures, ip)
		} else {
			l.failures[ip] = kept
		}
	}
	for ip, until := range l.blockedUntil {
		if !until.After(now) {
			delete(l.blockedUntil, ip)
		}
	}
}

func writeRateLimited(w http.ResponseWriter, retryAfterSec int) {
	if retryAfterSec < 1 {
		retryAfterSec = 1
	}
	w.Header().Set("Retry-After", strconv.Itoa(retryAfterSec))
	writeError(w, http.StatusTooManyRequests, "尝试次数过多，当前 IP 已被临时限制，请稍后再试")
}
