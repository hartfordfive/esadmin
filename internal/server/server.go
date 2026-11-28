// Package server wires the HTTP routes: the embedded UI, a JSON API used by
// the UI, a pass-through proxy to Elasticsearch and /metrics.
package server

import (
	"context"
	"encoding/json"
	"fmt"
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

// Version is shown in the UI next to the GitHub link. main sets it at startup.
var Version = "dev"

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

	return s.instrument(s.guard(s.auth(mux)))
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

func (s *Server) handleConfig(w http.ResponseWriter, r *http.Request) {
	type cl struct {
		Name        string   `json:"name"`
		Description string   `json:"description,omitempty"`
		ReadOnly    bool     `json:"read_only"`
		Hosts       []string `json:"hosts"`
	}
	u := userFrom(r)
	out := struct {
		User                 string  `json:"user,omitempty"`
		Role                 string  `json:"role"`
		Version              string  `json:"version"`
		Clusters             []cl    `json:"clusters"`
		TasksRefreshSeconds  float64 `json:"tasks_refresh_seconds"`
		NodesRefreshSeconds  float64 `json:"nodes_refresh_seconds"`
		ShardsRefreshSeconds float64 `json:"shards_refresh_seconds"`
	}{
		User:                 u.Name,
		Role:                 u.Role,
		Version:              Version,
		TasksRefreshSeconds:  s.cfg.Tasks.RefreshInterval.Seconds(),
		NodesRefreshSeconds:  s.cfg.Refresh.Nodes.Seconds(),
		ShardsRefreshSeconds: s.cfg.Refresh.Shards.Seconds(),
	}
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

// handleProxy forwards /api/clusters/{c}/es/<path>?<query> to Elasticsearch.
func (s *Server) handleProxy(w http.ResponseWriter, r *http.Request) {
	c, ok := s.client(w, r)
	if !ok {
		return
	}
	switch r.Method {
	case http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodDelete:
	default:
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	path := r.PathValue("path")
	for _, seg := range strings.Split(path, "/") {
		// No climbing out of a base path such as https://gw/es/ with "..".
		if seg == "." || seg == ".." || strings.ContainsAny(seg, "\\\x00") {
			writeErr(w, http.StatusBadRequest, "invalid path")
			return
		}
	}
	var body []byte
	if r.Body != nil {
		var err error
		body, err = io.ReadAll(http.MaxBytesReader(w, r.Body, int64(s.cfg.Server.MaxBodyMB)<<20))
		if err != nil {
			writeErr(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("request body is larger than server.max_body_mb (%d MB)", s.cfg.Server.MaxBodyMB))
			return
		}
		if len(body) == 0 {
			body = nil
		}
	}
	u := userFrom(r)
	if !permitted(u.Role, c.Config().ReadOnly, r.Method, path, r.URL.RawQuery, len(body)) {
		why := "your role (" + u.Role + ") does not allow this call"
		if c.Config().ReadOnly {
			why = "cluster " + c.Name() + " is configured read_only"
		}
		slog.Warn("audit: refused", "user", u.Name, "role", u.Role, "cluster", c.Name(), "method", r.Method, "path", path, "remote", clientIP(r))
		writeErr(w, http.StatusForbidden, why)
		return
	}
	if !isSafeMethod(r.Method) && !allowedReadOnly(r.Method, path) {
		// Audit trail of every change (never the body, it may hold data or secrets).
		slog.Info("audit: write", "user", u.Name, "role", u.Role, "cluster", c.Name(), "method", r.Method, "path", path, "query", r.URL.RawQuery, "remote", clientIP(r))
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
	// Only ever hand JSON or plain text to the browser, never HTML.
	ct := "application/json"
	if strings.HasPrefix(resp.ContentType, "text/plain") {
		ct = "text/plain; charset=utf-8"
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
	u := userFrom(r)
	if !canCancelTasks(u.Role, c.Config().ReadOnly) {
		metrics.TaskCancels.WithLabelValues(c.Name(), "forbidden").Inc()
		why := "your role (" + u.Role + ") cannot cancel tasks"
		if c.Config().ReadOnly {
			why = "cluster " + c.Name() + " is configured read_only"
		}
		writeErr(w, http.StatusForbidden, why)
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
	slog.Info("audit: task cancel", "user", u.Name, "role", u.Role, "cluster", c.Name(), "task", id, "status", resp.Status, "remote", clientIP(r))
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
