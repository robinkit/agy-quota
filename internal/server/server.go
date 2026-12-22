package server

import (
	"encoding/json"
	"io/fs"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/agy-quota/agy-quota/internal/storage"
	"github.com/agy-quota/agy-quota/internal/version"
	"github.com/agy-quota/agy-quota/web"
)

const (
	sessionCookieName = "agy_quota_session"
	sessionTTL        = 30 * 24 * time.Hour
)

// Server 封装服务端 HTTP 路由、鉴权、防暴破限流与业务逻辑。
type Server struct {
	store    *storage.ServerStore
	mux      *http.ServeMux
	limiter  *loginRateLimiter
	loc      *time.Location
	nowFunc  func() time.Time
	staticFS http.FileSystem
}

// New 创建服务端实例。
func New(store *storage.ServerStore) *Server {
	// 优先使用东八区（Asia/Shanghai）作为“今日”自然日口径，缺失 tzdata 时回退固定 UTC+8。
	loc, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		loc = time.FixedZone("CST", 8*3600)
	}
	sub, _ := fs.Sub(web.StaticFiles, "static")

	s := &Server{
		store:    store,
		mux:      http.NewServeMux(),
		limiter:  newLoginRateLimiter(10, 5*time.Minute),
		loc:      loc,
		nowFunc:  func() time.Time { return time.Now().UTC() },
		staticFS: http.FS(sub),
	}
	s.registerRoutes()
	return s
}

// ServeHTTP 实现 http.Handler 接口。
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mux.ServeHTTP(w, r)
}

func (s *Server) registerRoutes() {
	// 健康检查
	s.mux.HandleFunc("GET /api/health", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":      true,
			"version": version.Version,
		})
	})

	// 登录认证
	s.mux.HandleFunc("POST /api/auth/login", s.handleLogin)
	s.mux.HandleFunc("POST /api/auth/logout", s.handleLogout)
	s.mux.HandleFunc("GET /api/auth/me", s.handleMe)

	// 看板与校准（需认证）
	s.mux.HandleFunc("GET /api/dashboard", s.requireAuth(s.handleDashboard))
	s.mux.HandleFunc("POST /api/calibrations", s.requireAuth(s.handleCreateCalibration))
	s.mux.HandleFunc("POST /api/rate-limits/{id}/adopt", s.requireAuth(s.handleAdoptRateLimit))

	// 采集器配置同步与上报（Bearer Token 认证）
	s.mux.HandleFunc("GET /api/agent/config", s.requireBearer(s.handleAgentConfig))
	s.mux.HandleFunc("POST /api/ingest", s.requireBearer(s.handleIngest))

	// 管理员接口（需 admin 角色）
	s.mux.HandleFunc("GET /api/admin/settings", s.requireAdmin(s.handleAdminGetSettings))
	s.mux.HandleFunc("PUT /api/admin/settings", s.requireAdmin(s.handleAdminUpdateSettings))
	s.mux.HandleFunc("POST /api/admin/settings", s.requireAdmin(s.handleAdminUpdateSettings))
	s.mux.HandleFunc("GET /api/admin/members", s.requireAdmin(s.handleAdminListMembers))
	s.mux.HandleFunc("POST /api/admin/members", s.requireAdmin(s.handleAdminCreateMember))
	s.mux.HandleFunc("PUT /api/admin/members/{id}", s.requireAdmin(s.handleAdminUpdateMember))
	s.mux.HandleFunc("DELETE /api/admin/members/{id}", s.requireAdmin(s.handleAdminDeleteMember))
	s.mux.HandleFunc("POST /api/admin/members/{id}/reset-token", s.requireAdmin(s.handleAdminResetToken))
	s.mux.HandleFunc("GET /api/admin/pricing", s.requireAdmin(s.handleAdminListPricing))
	s.mux.HandleFunc("POST /api/admin/pricing", s.requireAdmin(s.handleAdminUpsertPricing))
	s.mux.HandleFunc("DELETE /api/admin/pricing/{id}", s.requireAdmin(s.handleAdminDeletePricing))
	s.mux.HandleFunc("PUT /api/admin/pools/{pool}", s.requireAdmin(s.handleAdminUpdatePool))

	// 内嵌前端静态资源
	s.mux.HandleFunc("GET /favicon.ico", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	fileServer := http.StripPrefix("/static/", http.FileServer(s.staticFS))
	s.mux.Handle("GET /static/", fileServer)
	s.mux.HandleFunc("GET /", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		data, err := web.StaticFiles.ReadFile("static/index.html")
		if err != nil {
			http.Error(w, "前端资源缺失", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write(data)
	})
}

type authedHandler func(w http.ResponseWriter, r *http.Request, member *storage.Member)

func (s *Server) authenticateRequest(r *http.Request) (*storage.Member, error) {
	// 1. 优先检查 Authorization: Bearer <token>
	auth := strings.TrimSpace(r.Header.Get("Authorization"))
	if strings.HasPrefix(strings.ToLower(auth), "bearer ") {
		token := strings.TrimSpace(auth[7:])
		if token == "" {
			return nil, nil
		}
		m, err := s.store.GetMemberByToken(token)
		if err != nil || m == nil || !m.Enabled {
			return nil, err
		}
		return m, nil
	}

	// 2. 其次检查 HttpOnly Session Cookie
	if cookie, err := r.Cookie(sessionCookieName); err == nil && cookie.Value != "" {
		return s.store.GetMemberBySession(cookie.Value)
	}
	return nil, nil
}

func (s *Server) requireAuth(next authedHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		m, err := s.authenticateRequest(r)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "认证校验异常")
			return
		}
		if m == nil {
			writeError(w, http.StatusUnauthorized, "未登录或 Token 已失效")
			return
		}
		next(w, r, m)
	}
}

func (s *Server) requireBearer(next authedHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		auth := strings.TrimSpace(r.Header.Get("Authorization"))
		if !strings.HasPrefix(strings.ToLower(auth), "bearer ") {
			writeError(w, http.StatusUnauthorized, "缺少 Authorization: Bearer <token>")
			return
		}
		token := strings.TrimSpace(auth[7:])
		m, err := s.store.GetMemberByToken(token)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "Token 校验异常")
			return
		}
		if m == nil {
			writeError(w, http.StatusUnauthorized, "无效 Token")
			return
		}
		if !m.Enabled {
			writeError(w, http.StatusForbidden, "成员账号已被禁用")
			return
		}
		next(w, r, m)
	}
}

func (s *Server) requireAdmin(next authedHandler) http.HandlerFunc {
	return s.requireAuth(func(w http.ResponseWriter, r *http.Request, member *storage.Member) {
		if member.Role != "admin" {
			writeError(w, http.StatusForbidden, "仅管理员可执行此操作")
			return
		}
		next(w, r, member)
	})
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]any{
		"error": msg,
	})
}

func decodeJSON(r *http.Request, dst any) error {
	dec := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 4<<20))
	return dec.Decode(dst)
}

func clientIP(r *http.Request) string {
	if xff := strings.TrimSpace(r.Header.Get("X-Forwarded-For")); xff != "" {
		if idx := strings.IndexByte(xff, ','); idx > 0 {
			return strings.TrimSpace(xff[:idx])
		}
		return xff
	}
	if xri := strings.TrimSpace(r.Header.Get("X-Real-IP")); xri != "" {
		return xri
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// loginRateLimiter 基于 IP 滑动窗口的轻量防暴破限流器。
type loginRateLimiter struct {
	mu       sync.Mutex
	limit    int
	window   time.Duration
	failures map[string][]time.Time
}

func newLoginRateLimiter(limit int, window time.Duration) *loginRateLimiter {
	return &loginRateLimiter{
		limit:    limit,
		window:   window,
		failures: make(map[string][]time.Time),
	}
}

func (l *loginRateLimiter) Allow(ip string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	cutoff := now.Add(-l.window)
	ts := l.failures[ip]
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
	return len(kept) < l.limit
}

func (l *loginRateLimiter) RecordFailure(ip string, now time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.failures[ip] = append(l.failures[ip], now)
}

func (l *loginRateLimiter) Clear(ip string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.failures, ip)
}
