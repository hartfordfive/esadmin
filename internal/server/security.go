package server

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"esadmin/internal/config"
)

// ---- users and roles ----

type ctxKey int

const userKey ctxKey = 0

// sessionUser is who made the request. With no auth configured every
// request is an anonymous admin (only reachable from this machine, see
// config.CheckExposure).
type sessionUser struct {
	Name string
	Role string
}

func userFrom(r *http.Request) sessionUser {
	if u, ok := r.Context().Value(userKey).(sessionUser); ok {
		return u
	}
	return sessionUser{Name: "", Role: config.RoleAdmin}
}

type credential struct {
	user     string
	role     string
	passHash [32]byte
}

// failLimiter slows down password guessing: after maxFails failed logins
// from one IP within the window, that IP gets 429 until the window ends.
type failLimiter struct {
	mu    sync.Mutex
	fails map[string][]time.Time
}

const (
	maxFails   = 10
	failWindow = 5 * time.Minute
)

func (l *failLimiter) blocked(ip string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.recent(ip)) >= maxFails
}

func (l *failLimiter) fail(ip string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.fails[ip] = append(l.recent(ip), time.Now())
	if len(l.fails) > 10000 { // keep memory bounded under a spray attack
		for k := range l.fails {
			if len(l.recent(k)) == 0 {
				delete(l.fails, k)
			}
		}
	}
}

func (l *failLimiter) recent(ip string) []time.Time {
	cut := time.Now().Add(-failWindow)
	kept := l.fails[ip][:0]
	for _, t := range l.fails[ip] {
		if t.After(cut) {
			kept = append(kept, t)
		}
	}
	l.fails[ip] = kept
	return kept
}

func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

func (s *Server) auth(next http.Handler) http.Handler {
	if !s.cfg.AuthEnabled() {
		return next
	}
	creds := make([]credential, 0, len(s.cfg.Auth.Users))
	for _, u := range s.cfg.Auth.Users {
		creds = append(creds, credential{user: u.Username, role: u.Role, passHash: sha256.Sum256([]byte(u.Password))})
	}
	protectMetrics := s.cfg.Auth.ProtectMetrics
	lim := &failLimiter{fails: map[string][]time.Time{}}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Liveness probes stay open; Prometheus too unless protect_metrics is set.
		if r.URL.Path == "/healthz" || (r.URL.Path == "/metrics" && !protectMetrics) {
			next.ServeHTTP(w, r)
			return
		}
		ip := clientIP(r)
		if lim.blocked(ip) {
			w.Header().Set("Retry-After", "300")
			http.Error(w, "too many failed logins, try again later", http.StatusTooManyRequests)
			return
		}
		name, pass, ok := r.BasicAuth()
		var match *credential
		if ok {
			// Compare fixed-size hashes in constant time, and check every
			// user so timing does not reveal which usernames exist.
			ph := sha256.Sum256([]byte(pass))
			uh := sha256.Sum256([]byte(name))
			for i := range creds {
				cu := sha256.Sum256([]byte(creds[i].user))
				if subtle.ConstantTimeCompare(uh[:], cu[:])&subtle.ConstantTimeCompare(ph[:], creds[i].passHash[:]) == 1 {
					match = &creds[i]
				}
			}
		}
		if match == nil {
			if ok {
				lim.fail(ip)
				slog.Warn("login failed", "user", name, "remote", ip)
			}
			w.Header().Set("WWW-Authenticate", `Basic realm="esadmin", charset="UTF-8"`)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		ctx := context.WithValue(r.Context(), userKey, sessionUser{Name: match.user, Role: match.role})
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// ---- what each role may do ----

// readOnlySafePOST lists endpoints that use POST but do not change anything.
// They must be the last path segment (e.g. "logs/_search"), so a name such
// as "_snapshot/repo/_search" cannot sneak a write through.
var readOnlySafePOST = map[string]bool{
	"_search": true, "_count": true, "_msearch": true, "_mget": true, "_validate": true,
	"_explain": true, "_field_caps": true, "_analyze": true, "_sql": true, "_eql": true,
	"_termvectors": true, "_mtermvectors": true, "_rank_eval": true, "_esql": true, "_async_search": true, "_has_privileges": true,
}

// readOnlySafePOSTPairs are two-segment read endpoints ("_search/scroll").
var readOnlySafePOSTPairs = map[string]bool{
	"_search/scroll": true, "_search/template": true, "_msearch/template": true, "_render/template": true,
	"_sql/translate": true, "_eql/search": true, "_query/async": true, "_validate/query": true,
}

func lastSegments(path string) (last, lastTwo string) {
	parts := strings.Split(strings.Trim(path, "/"), "/")
	last = parts[len(parts)-1]
	if len(parts) >= 2 {
		lastTwo = parts[len(parts)-2] + "/" + last
	}
	return
}

// allowedReadOnly reports whether a call only reads data. It is what a
// viewer, and anyone on a read_only cluster, may send.
func allowedReadOnly(method, path string) bool {
	if method == http.MethodGet || method == http.MethodHead {
		return true
	}
	if method != http.MethodPost {
		return false
	}
	last, lastTwo := lastSegments(path)
	if last == "_query" { // ES|QL: POST /_query
		return true
	}
	if readOnlySafePOSTPairs[lastTwo] {
		return true
	}
	// _search/scroll etc. are covered above; "_explain/<id>" ends with an id.
	parts := strings.Split(strings.Trim(path, "/"), "/")
	if len(parts) >= 2 && parts[len(parts)-2] == "_explain" {
		return true
	}
	return readOnlySafePOST[last]
}

// allowedOperator adds the safe maintenance calls a support team needs.
func allowedOperator(method, path, rawQuery string, bodyLen int) bool {
	if allowedReadOnly(method, path) {
		return true
	}
	if method != http.MethodPost {
		return false
	}
	last, lastTwo := lastSegments(path)
	switch {
	case last == "_refresh", last == "_flush", lastTwo == "_cache/clear":
		return true
	case strings.Trim(path, "/") == "_cluster/reroute":
		// Only "retry shards that failed to allocate", with no manual moves.
		q, _ := url.ParseQuery(rawQuery)
		return q.Get("retry_failed") == "true" && bodyLen == 0
	}
	return false
}

// permitted applies the user's role and the cluster's read_only flag.
func permitted(role string, clusterReadOnly bool, method, path, rawQuery string, bodyLen int) bool {
	if clusterReadOnly {
		return allowedReadOnly(method, path)
	}
	switch role {
	case config.RoleAdmin:
		return true
	case config.RoleOperator:
		return allowedOperator(method, path, rawQuery, bodyLen)
	default:
		return allowedReadOnly(method, path)
	}
}

// canCancelTasks: operators and admins, on clusters that are not read_only.
func canCancelTasks(role string, clusterReadOnly bool) bool {
	return !clusterReadOnly && (role == config.RoleAdmin || role == config.RoleOperator)
}

// ---- browser protections ----

// csrfHeader must be on every request that changes something. Browsers
// cannot add a custom header to a cross-site request without a CORS
// preflight, which esadmin never approves, so a malicious page cannot make
// a logged-in browser cancel tasks or delete indices.
const csrfHeader = "X-Esadmin-Request"

func isSafeMethod(m string) bool {
	return m == http.MethodGet || m == http.MethodHead || m == http.MethodOptions
}

func (s *Server) guard(next http.Handler) http.Handler {
	allowed := s.allowedHosts()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Cross-Origin-Opener-Policy", "same-origin")
		h.Set("Cross-Origin-Resource-Policy", "same-origin")
		h.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=(), payment=()")
		h.Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; "+
			"img-src 'self' data:; connect-src 'self'; object-src 'none'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'")
		if r.TLS != nil {
			h.Set("Strict-Transport-Security", "max-age=31536000")
		}
		if strings.HasPrefix(r.URL.Path, "/api/") {
			h.Set("Cache-Control", "no-store")
		}

		// DNS rebinding: only answer to host names we expect.
		if allowed != nil {
			host := r.Host
			if hh, _, err := net.SplitHostPort(host); err == nil {
				host = hh
			}
			if !allowed[strings.ToLower(strings.Trim(host, "[]"))] {
				http.Error(w, "unexpected Host header; add it to server.allowed_hosts", http.StatusMisdirectedRequest)
				return
			}
		}

		if !isSafeMethod(r.Method) && r.URL.Path != "/healthz" {
			if r.Header.Get(csrfHeader) != "1" {
				http.Error(w, "missing "+csrfHeader+" header (cross-site requests are refused)", http.StatusForbidden)
				return
			}
			// Belt and braces: modern browsers say where a request came from.
			if site := r.Header.Get("Sec-Fetch-Site"); site != "" && site != "same-origin" && site != "none" {
				http.Error(w, "cross-site request refused", http.StatusForbidden)
				return
			}
			if o := r.Header.Get("Origin"); o != "" {
				if ou, err := url.Parse(o); err != nil || !strings.EqualFold(ou.Host, r.Host) {
					http.Error(w, "cross-origin request refused", http.StatusForbidden)
					return
				}
			}
		}
		next.ServeHTTP(w, r)
	})
}

// allowedHosts returns nil when any Host is fine.
func (s *Server) allowedHosts() map[string]bool {
	list := s.cfg.Server.AllowedHosts
	if len(list) == 0 {
		if !config.IsLoopback(s.cfg.Listen) {
			return nil
		}
		list = []string{"localhost", "127.0.0.1", "::1"}
	}
	m := map[string]bool{}
	for _, h := range list {
		m[strings.ToLower(strings.Trim(h, "[]"))] = true
	}
	return m
}
