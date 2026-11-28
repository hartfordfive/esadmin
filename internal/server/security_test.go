package server

import (
	"io/fs"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"

	"esadmin/internal/config"
	"esadmin/internal/es"
	"esadmin/internal/metrics"
)

func TestPermittedByRole(t *testing.T) {
	cases := []struct {
		role, m, p, q string
		body          int
		ro, want      bool
	}{
		{"viewer", "GET", "_cat/indices", "", 0, false, true},
		{"viewer", "POST", "logs/_search", "", 10, false, true},
		{"viewer", "POST", "_search/scroll", "", 10, false, true},
		{"viewer", "POST", "_query", "", 10, false, true},
		{"viewer", "DELETE", "logs", "", 0, false, false},
		{"viewer", "POST", "logs/_refresh", "", 0, false, false},
		{"viewer", "POST", "_snapshot/repo/_search", "", 0, false, true}, // last segment rule: ES rejects "_search" as a snapshot name
		{"viewer", "POST", "_search/../_cluster/settings", "", 0, false, false},
		{"operator", "POST", "logs/_refresh", "", 0, false, true},
		{"operator", "POST", "_cache/clear", "", 0, false, true},
		{"operator", "POST", "_cluster/reroute", "retry_failed=true", 0, false, true},
		{"operator", "POST", "_cluster/reroute", "retry_failed=true", 50, false, false}, // no manual moves
		{"operator", "POST", "_cluster/reroute", "", 0, false, false},
		{"operator", "PUT", "_cluster/settings", "", 10, false, false},
		{"operator", "DELETE", "logs", "", 0, false, false},
		{"admin", "DELETE", "logs", "", 0, false, true},
		{"admin", "DELETE", "logs", "", 0, true, false}, // read_only cluster wins
		{"admin", "POST", "logs/_close", "", 0, true, false},
		{"admin", "POST", "logs/_search", "", 0, true, true},
	}
	for _, c := range cases {
		if got := permitted(c.role, c.ro, c.m, c.p, c.q, c.body); got != c.want {
			t.Errorf("%s %s %s?%s ro=%v: got %v want %v", c.role, c.m, c.p, c.q, c.ro, got, c.want)
		}
	}
	if canCancelTasks("viewer", false) || !canCancelTasks("operator", false) || canCancelTasks("admin", true) {
		t.Error("canCancelTasks")
	}
}

// testServer builds a server whose single cluster points at a fake ES that
// records the calls it receives.
func testServer(t *testing.T, yaml string) (http.Handler, *[]string) {
	t.Helper()
	var calls []string
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.Method+" "+r.URL.Path)
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte(`{"ok":true}`))
	}))
	t.Cleanup(fake.Close)
	cfg, err := config.Parse([]byte(yaml + "clusters:\n  - name: c1\n    urls: [" + fake.URL + "]\n"))
	if err != nil {
		t.Fatal(err)
	}
	cl, err := es.New(&cfg.Clusters[0], nil)
	if err != nil {
		t.Fatal(err)
	}
	static := fstest.MapFS{"index.html": {Data: []byte("<html></html>")}}
	return New(cfg, map[string]*es.Client{"c1": cl}, metrics.NewPoller(nil, cfg.Metrics), fs.FS(static)).Handler(), &calls
}

func do(h http.Handler, method, target, user, pass string, hdr map[string]string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, target, strings.NewReader(""))
	r.Host = "localhost:8080"
	if user != "" {
		r.SetBasicAuth(user, pass)
	}
	for k, v := range hdr {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

var csrf = map[string]string{"X-Esadmin-Request": "1"}

func TestCSRFAndHost(t *testing.T) {
	h, calls := testServer(t, "")
	if w := do(h, "DELETE", "/api/clusters/c1/es/logs", "", "", nil); w.Code != 403 {
		t.Fatalf("write without CSRF header: got %d", w.Code)
	}
	if w := do(h, "DELETE", "/api/clusters/c1/es/logs", "", "", map[string]string{"X-Esadmin-Request": "1", "Sec-Fetch-Site": "cross-site"}); w.Code != 403 {
		t.Fatalf("cross-site write: got %d", w.Code)
	}
	if w := do(h, "DELETE", "/api/clusters/c1/es/logs", "", "", map[string]string{"X-Esadmin-Request": "1", "Origin": "https://evil.example"}); w.Code != 403 {
		t.Fatalf("cross-origin write: got %d", w.Code)
	}
	if len(*calls) != 0 {
		t.Fatalf("nothing should have reached ES, got %v", *calls)
	}
	if w := do(h, "DELETE", "/api/clusters/c1/es/logs", "", "", csrf); w.Code != 200 {
		t.Fatalf("same-origin write without auth (local admin): got %d %s", w.Code, w.Body)
	}
	// DNS rebinding: a strange Host on a loopback listener is refused.
	r := httptest.NewRequest("GET", "/api/config", nil)
	r.Host = "evil.example:8080"
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusMisdirectedRequest {
		t.Fatalf("rebinding Host: got %d", w.Code)
	}
}

func TestHeadersAndContentType(t *testing.T) {
	h, _ := testServer(t, "")
	w := do(h, "GET", "/api/clusters/c1/es/_cat/indices", "", "", nil)
	for _, k := range []string{"Content-Security-Policy", "X-Content-Type-Options", "X-Frame-Options", "Referrer-Policy"} {
		if w.Header().Get(k) == "" {
			t.Errorf("missing %s", k)
		}
	}
	if ct := w.Header().Get("Content-Type"); ct != "application/json" {
		t.Errorf("ES said text/html; proxy must not pass that on, got %q", ct)
	}
	if w.Header().Get("Cache-Control") != "no-store" {
		t.Error("API responses must not be cached")
	}
}

func TestPathTraversalAndMethods(t *testing.T) {
	h, calls := testServer(t, "")
	if w := do(h, "GET", "/api/clusters/c1/es/a/%2e%2e/b", "", "", nil); w.Code != 400 {
		t.Errorf("encoded .. : got %d", w.Code)
	}
	if w := do(h, "PATCH", "/api/clusters/c1/es/logs", "", "", csrf); w.Code != 405 {
		t.Errorf("PATCH: got %d", w.Code)
	}
	if len(*calls) != 0 {
		t.Errorf("nothing should have reached ES, got %v", *calls)
	}
}

func TestBodyLimit(t *testing.T) {
	h, calls := testServer(t, "server:\n  max_body_mb: 1\n")
	r := httptest.NewRequest("POST", "/api/clusters/c1/es/_bulk", strings.NewReader(strings.Repeat("x", 2<<20)))
	r.Host = "localhost"
	r.Header.Set("X-Esadmin-Request", "1")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusRequestEntityTooLarge || len(*calls) != 0 {
		t.Fatalf("oversized body: got %d, calls %v (a truncated body must never be forwarded)", w.Code, *calls)
	}
}

const usersYAML = `auth:
  users:
    - {username: boss, password: "boss-password-123", role: admin}
    - {username: help, password: "help-password-123", role: operator}
    - {username: look, password: "look-password-123", role: viewer}
`

func TestRolesEndToEnd(t *testing.T) {
	h, calls := testServer(t, usersYAML)
	if w := do(h, "GET", "/api/config", "", "", nil); w.Code != 401 {
		t.Fatalf("no login: got %d", w.Code)
	}
	if w := do(h, "GET", "/api/config", "look", "wrong-password!!", nil); w.Code != 401 {
		t.Fatalf("bad password: got %d", w.Code)
	}
	if w := do(h, "GET", "/api/config", "look", "look-password-123", nil); w.Code != 200 || !strings.Contains(w.Body.String(), `"role":"viewer"`) {
		t.Fatalf("viewer config: %d %s", w.Code, w.Body)
	}
	if w := do(h, "DELETE", "/api/clusters/c1/es/logs", "look", "look-password-123", csrf); w.Code != 403 {
		t.Errorf("viewer delete: got %d", w.Code)
	}
	if w := do(h, "POST", "/api/clusters/c1/tasks/n1:5/cancel", "look", "look-password-123", csrf); w.Code != 403 {
		t.Errorf("viewer cancel: got %d", w.Code)
	}
	if w := do(h, "POST", "/api/clusters/c1/tasks/n1:5/cancel", "help", "help-password-123", csrf); w.Code != 200 {
		t.Errorf("operator cancel: got %d %s", w.Code, w.Body)
	}
	if w := do(h, "DELETE", "/api/clusters/c1/es/logs", "help", "help-password-123", csrf); w.Code != 403 {
		t.Errorf("operator delete: got %d", w.Code)
	}
	if w := do(h, "DELETE", "/api/clusters/c1/es/logs", "boss", "boss-password-123", csrf); w.Code != 200 {
		t.Errorf("admin delete: got %d", w.Code)
	}
	want := []string{"POST /_tasks/n1:5/_cancel", "DELETE /logs"}
	if strings.Join(*calls, ",") != strings.Join(want, ",") {
		t.Errorf("ES saw %v, want %v", *calls, want)
	}
	if w := do(h, "GET", "/metrics", "", "", nil); w.Code != 200 {
		t.Errorf("/metrics should stay open by default: %d", w.Code)
	}
}

func TestLoginRateLimit(t *testing.T) {
	h, _ := testServer(t, usersYAML)
	for i := 0; i < maxFails; i++ {
		do(h, "GET", "/api/config", "look", "nope-nope-nope", nil)
	}
	if w := do(h, "GET", "/api/config", "look", "look-password-123", nil); w.Code != http.StatusTooManyRequests {
		t.Fatalf("after %d failures even the right password should wait: got %d", maxFails, w.Code)
	}
}

func TestProtectMetrics(t *testing.T) {
	h, _ := testServer(t, strings.Replace(usersYAML, "auth:\n", "auth:\n  protect_metrics: true\n", 1))
	if w := do(h, "GET", "/metrics", "", "", nil); w.Code != 401 {
		t.Errorf("protected /metrics without login: %d", w.Code)
	}
	if w := do(h, "GET", "/healthz", "", "", nil); w.Code != 200 {
		t.Errorf("/healthz must stay open: %d", w.Code)
	}
}
