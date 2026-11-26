// Package server wires the HTTP routes: the embedded UI, a JSON API used by
// the UI, a pass-through proxy to Elasticsearch and /metrics.
package server

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus/promhttp"

	"esadmin/internal/config"
	"esadmin/internal/es"
	"esadmin/internal/metrics"
	"esadmin/internal/tasks"
)

type Server struct {
	cfg     *config.Config
	clients map[string]*es.Client
	poller  *metrics.Poller
	static  fs.FS

	namesMu sync.Mutex
	names   map[string]nodeNames
}

type nodeNames struct {
	at    time.Time
	names map[string]string
}

func New(cfg *config.Config, clients map[string]*es.Client, poller *metrics.Poller, static fs.FS) *Server {
	return &Server{cfg: cfg, clients: clients, poller: poller, static: static, names: map[string]nodeNames{}}
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.Handle("GET /metrics", promhttp.HandlerFor(s.poller.Registry(), promhttp.HandlerOpts{}))
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, "ok\n") })

	mux.HandleFunc("GET /api/config", s.handleConfig)
	mux.HandleFunc("GET /api/clusters/{cluster}/tasks", s.handleTasks)
	mux.HandleFunc("POST /api/clusters/{cluster}/tasks/{id}/cancel", s.handleCancel)
	mux.HandleFunc("/api/clusters/{cluster}/es/{path...}", s.handleProxy)

	fileServer := http.FileServerFS(s.static)
	mux.Handle("GET /static/", http.StripPrefix("/static/", fileServer))
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		http.ServeFileFS(w, r, s.static, "index.html")
	})

	return s.instrument(s.auth(mux))
}

// ---- middleware ----

type statusWriter struct {
	http.ResponseWriter
	code int
}

func (w *statusWriter) WriteHeader(c int) { w.code = c; w.ResponseWriter.WriteHeader(c) }

func (s *Server) instrument(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sw := &statusWriter{ResponseWriter: w, code: 200}
		t0 := time.Now()
		next.ServeHTTP(sw, r)
		route := r.Pattern
		if route == "" {
			route = "unmatched"
		}
		metrics.HTTPRequests.WithLabelValues(route, strconv.Itoa(sw.code)).Inc()
		if !strings.HasPrefix(r.URL.Path, "/static/") && r.URL.Path != "/metrics" {
			slog.Debug("http", "method", r.Method, "path", r.URL.Path, "code", sw.code, "dur", time.Since(t0))
		}
	})
}

func (s *Server) auth(next http.Handler) http.Handler {
	a := s.cfg.Auth
	if a == nil || a.Username == "" {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Prometheus and liveness probes stay unauthenticated.
		if r.URL.Path == "/metrics" || r.URL.Path == "/healthz" {
			next.ServeHTTP(w, r)
			return
		}
		u, p, ok := r.BasicAuth()
		if !ok || subtle.ConstantTimeCompare([]byte(u), []byte(a.Username)) != 1 ||
			subtle.ConstantTimeCompare([]byte(p), []byte(a.Password)) != 1 {
			w.Header().Set("WWW-Authenticate", `Basic realm="esadmin"`)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// ---- helpers ----

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]string{"error": msg})
}

func (s *Server) client(w http.ResponseWriter, r *http.Request) (*es.Client, bool) {
	c, ok := s.clients[r.PathValue("cluster")]
	if !ok {
		writeErr(w, http.StatusNotFound, "unknown cluster "+r.PathValue("cluster"))
	}
	return c, ok
}

// ---- handlers ----

func (s *Server) handleConfig(w http.ResponseWriter, _ *http.Request) {
	type cl struct {
		Name        string   `json:"name"`
		Description string   `json:"description,omitempty"`
		ReadOnly    bool     `json:"read_only"`
		Hosts       []string `json:"hosts"`
	}
	out := struct {
		Clusters            []cl    `json:"clusters"`
		TasksRefreshSeconds float64 `json:"tasks_refresh_seconds"`
	}{TasksRefreshSeconds: s.cfg.Tasks.RefreshInterval.Seconds()}
	for _, c := range s.cfg.Clusters {
		hosts := make([]string, 0, len(c.URLs))
		for _, u := range c.URLs {
			if pu, err := url.Parse(u); err == nil {
				pu.User = nil // never leak credentials embedded in URLs
				hosts = append(hosts, pu.String())
			}
		}
		out.Clusters = append(out.Clusters, cl{c.Name, c.Description, c.ReadOnly, hosts})
	}
	writeJSON(w, 200, out)
}

// readOnlySafePOST lists endpoints that use POST but do not change anything.
var readOnlySafePOST = map[string]bool{
	"_search": true, "_count": true, "_msearch": true, "_mget": true, "_validate": true,
	"_explain": true, "_field_caps": true, "_analyze": true, "_sql": true, "_eql": true,
	"_query": true, "_termvectors": true, "_mtermvectors": true, "_rank_eval": true, "_esql": true,
}

func allowedReadOnly(method, path string) bool {
	if method == http.MethodGet || method == http.MethodHead {
		return true
	}
	if method != http.MethodPost {
		return false
	}
	for _, seg := range strings.Split(strings.Trim(path, "/"), "/") {
		if readOnlySafePOST[seg] {
			return true
		}
	}
	return false
}

// handleProxy forwards /api/clusters/{c}/es/<path>?<query> to Elasticsearch.
func (s *Server) handleProxy(w http.ResponseWriter, r *http.Request) {
	c, ok := s.client(w, r)
	if !ok {
		return
	}
	path := r.PathValue("path")
	if c.Config().ReadOnly && !allowedReadOnly(r.Method, path) {
		writeErr(w, http.StatusForbidden, "cluster "+c.Name()+" is configured read_only")
		return
	}
	var body []byte
	if r.Body != nil {
		var err error
		body, err = io.ReadAll(io.LimitReader(r.Body, 32<<20))
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		if len(body) == 0 {
			body = nil
		}
	}
	pq := (&url.URL{Path: path}).EscapedPath()
	if r.URL.RawQuery != "" {
		pq += "?" + r.URL.RawQuery
	}
	resp, err := c.Do(r.Context(), r.Method, pq, body)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err.Error())
		return
	}
	ct := resp.ContentType
	if ct == "" {
		ct = "application/json"
	}
	w.Header().Set("Content-Type", ct)
	w.WriteHeader(resp.Status)
	w.Write(resp.Body)
}

// tasksResponse is what the tasks view renders.
type tasksResponse struct {
	FetchedAt int64         `json:"fetched_at"`
	TookMs    int64         `json:"took_ms"`
	Summary   tasks.Summary `json:"summary"`
	Roots     []*tasks.Task `json:"roots"`
}

func (s *Server) handleTasks(w http.ResponseWriter, r *http.Request) {
	c, ok := s.client(w, r)
	if !ok {
		return
	}
	q := url.Values{"detailed": {"true"}, "group_by": {"none"}}
	if a := r.URL.Query().Get("actions"); a != "" {
		q.Set("actions", a)
	}
	if n := r.URL.Query().Get("nodes"); n != "" {
		q.Set("nodes", n)
	}
	t0 := time.Now()
	resp, err := c.Do(r.Context(), http.MethodGet, "_tasks?"+q.Encode(), nil)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err.Error())
		return
	}
	if resp.Status != 200 {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(resp.Status)
		w.Write(resp.Body)
		return
	}
	list, err := tasks.Parse(resp.Body)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err.Error())
		return
	}
	names := s.nodeNames(r.Context(), c)
	for _, t := range list {
		if t.NodeName == "" {
			t.NodeName = names[t.Node]
		}
	}
	roots := tasks.BuildTree(list)
	writeJSON(w, 200, tasksResponse{
		FetchedAt: time.Now().UnixMilli(), TookMs: time.Since(t0).Milliseconds(),
		Summary: tasks.Summarize(list, roots), Roots: roots,
	})
}

func (s *Server) handleCancel(w http.ResponseWriter, r *http.Request) {
	c, ok := s.client(w, r)
	if !ok {
		return
	}
	if c.Config().ReadOnly {
		metrics.TaskCancels.WithLabelValues(c.Name(), "forbidden").Inc()
		writeErr(w, http.StatusForbidden, "cluster "+c.Name()+" is configured read_only")
		return
	}
	id := r.PathValue("id")
	if strings.ContainsAny(id, "/?#") || !strings.Contains(id, ":") {
		writeErr(w, http.StatusBadRequest, "task id must look like nodeId:number")
		return
	}
	resp, err := c.Do(r.Context(), http.MethodPost, "_tasks/"+url.PathEscape(id)+"/_cancel", nil)
	if err != nil {
		metrics.TaskCancels.WithLabelValues(c.Name(), "error").Inc()
		writeErr(w, http.StatusBadGateway, err.Error())
		return
	}
	res := "ok"
	if resp.Status/100 != 2 {
		res = "error"
	}
	metrics.TaskCancels.WithLabelValues(c.Name(), res).Inc()
	slog.Info("task cancel", "cluster", c.Name(), "task", id, "status", resp.Status, "remote", r.RemoteAddr)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(resp.Status)
	w.Write(resp.Body)
}

// nodeNames maps node IDs to names, cached for a minute.
func (s *Server) nodeNames(ctx context.Context, c *es.Client) map[string]string {
	s.namesMu.Lock()
	cached, ok := s.names[c.Name()]
	s.namesMu.Unlock()
	if ok && time.Since(cached.at) < time.Minute {
		return cached.names
	}
	var out struct {
		Nodes map[string]struct {
			Name string `json:"name"`
		} `json:"nodes"`
	}
	m := map[string]string{}
	if err := c.GetJSON(ctx, "_nodes?filter_path=nodes.*.name", &out); err == nil {
		for id, n := range out.Nodes {
			m[id] = n.Name
		}
		s.namesMu.Lock()
		s.names[c.Name()] = nodeNames{time.Now(), m}
		s.namesMu.Unlock()
	}
	return m
}
