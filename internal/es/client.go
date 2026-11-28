// Package es is a tiny Elasticsearch HTTP client: it knows how to
// authenticate, fail over between the URLs of a cluster and report how long
// each call took. It deliberately does not model the ES API; callers pass
// paths and get raw JSON back.
package es

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"sync/atomic"
	"time"

	"esadmin/internal/config"
)

// Observer is called after every request; the metrics package uses it to
// record latency histograms. status is 0 when the request failed outright.
type Observer func(cluster, method, endpoint string, status int, d time.Duration)

type Client struct {
	cfg      *config.Cluster
	http     *http.Client
	next     atomic.Uint32
	observer Observer
}

// maxResponse caps how much of one Elasticsearch response is read.
const maxResponse = 64 << 20

// Response is a raw Elasticsearch response.
type Response struct {
	Status      int
	ContentType string
	Body        []byte
}

func New(cfg *config.Cluster, obs Observer) (*Client, error) {
	tlsCfg := &tls.Config{MinVersion: tls.VersionTLS12, InsecureSkipVerify: cfg.TLS.InsecureSkipVerify} //nolint:gosec // opt-in via config, warned about at startup
	if cfg.TLS.CAFile != "" {
		pem, err := os.ReadFile(cfg.TLS.CAFile)
		if err != nil {
			return nil, fmt.Errorf("cluster %s: read ca_file: %w", cfg.Name, err)
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pem) {
			return nil, fmt.Errorf("cluster %s: ca_file has no certificates", cfg.Name)
		}
		tlsCfg.RootCAs = pool
	}
	if cfg.TLS.CertFile != "" {
		cert, err := tls.LoadX509KeyPair(cfg.TLS.CertFile, cfg.TLS.KeyFile)
		if err != nil {
			return nil, fmt.Errorf("cluster %s: load client cert: %w", cfg.Name, err)
		}
		tlsCfg.Certificates = []tls.Certificate{cert}
	}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.TLSClientConfig = tlsCfg
	tr.MaxIdleConnsPerHost = 10
	if obs == nil {
		obs = func(string, string, string, int, time.Duration) {}
	}
	hc := &http.Client{
		Transport: tr,
		Timeout:   cfg.Timeout.Duration,
		// Never follow redirects: Elasticsearch does not send them, and
		// following one could carry the request somewhere unexpected.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	return &Client{cfg: cfg, http: hc, observer: obs}, nil
}

func (c *Client) Name() string            { return c.cfg.Name }
func (c *Client) Config() *config.Cluster { return c.cfg }

// Do sends a request. pathAndQuery is relative to the cluster root, e.g.
// "_cat/indices?format=json". URLs are tried round-robin; a connection error
// moves on to the next URL, an HTTP error status does not.
func (c *Client) Do(ctx context.Context, method, pathAndQuery string, body []byte) (*Response, error) {
	pathAndQuery = strings.TrimLeft(pathAndQuery, "/")
	endpoint := EndpointLabel(pathAndQuery)
	n := len(c.cfg.URLs)
	start := int(c.next.Add(1)) % n
	var lastErr error
	for i := 0; i < n; i++ {
		base := c.cfg.URLs[(start+i)%n]
		var rdr io.Reader
		if body != nil {
			rdr = bytes.NewReader(body)
		}
		req, err := http.NewRequestWithContext(ctx, method, base+"/"+pathAndQuery, rdr)
		if err != nil {
			return nil, err
		}
		if body != nil {
			ct := "application/json"
			if strings.Contains(pathAndQuery, "_bulk") || strings.Contains(pathAndQuery, "_msearch") {
				ct = "application/x-ndjson"
			}
			req.Header.Set("Content-Type", ct)
		}
		req.Header.Set("Accept", "application/json")
		switch {
		case c.cfg.APIKey != "":
			req.Header.Set("Authorization", "ApiKey "+c.cfg.APIKey)
		case c.cfg.Username != "":
			req.SetBasicAuth(c.cfg.Username, c.cfg.Password)
		}
		t0 := time.Now()
		resp, err := c.http.Do(req)
		if err != nil {
			c.observer(c.cfg.Name, method, endpoint, 0, time.Since(t0))
			lastErr = err
			if ctx.Err() != nil {
				break
			}
			continue
		}
		data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse+1))
		resp.Body.Close()
		c.observer(c.cfg.Name, method, endpoint, resp.StatusCode, time.Since(t0))
		if err != nil {
			return nil, err
		}
		if len(data) > maxResponse {
			return nil, fmt.Errorf("cluster %s: response larger than %d MB, narrow the request (size, filter_path...)", c.cfg.Name, maxResponse>>20)
		}
		return &Response{Status: resp.StatusCode, ContentType: resp.Header.Get("Content-Type"), Body: data}, nil
	}
	return nil, fmt.Errorf("cluster %s unreachable: %w", c.cfg.Name, lastErr)
}

// GetJSON performs a GET and decodes a 2xx JSON response into v.
func (c *Client) GetJSON(ctx context.Context, path string, v any) error {
	r, err := c.Do(ctx, http.MethodGet, path, nil)
	if err != nil {
		return err
	}
	if r.Status/100 != 2 {
		return &HTTPError{Status: r.Status, Body: string(truncate(r.Body, 512))}
	}
	return json.Unmarshal(r.Body, v)
}

type HTTPError struct {
	Status int
	Body   string
}

func (e *HTTPError) Error() string {
	return fmt.Sprintf("elasticsearch returned %d: %s", e.Status, e.Body)
}

func IsHTTPError(err error) (*HTTPError, bool) {
	var h *HTTPError
	ok := errors.As(err, &h)
	return h, ok
}

func truncate(b []byte, n int) []byte {
	if len(b) > n {
		return b[:n]
	}
	return b
}

// EndpointLabel turns a request path into a low-cardinality label for
// metrics: index names are replaced by "{index}" and IDs are dropped.
//
//	_cluster/health?x=1      -> _cluster/health
//	logs-2024/_search        -> {index}/_search
//	_tasks/node:12/_cancel   -> _tasks/{id}/_cancel
//	_snapshot/repo/snap      -> _snapshot
func EndpointLabel(pathAndQuery string) string {
	p := pathAndQuery
	if i := strings.IndexByte(p, '?'); i >= 0 {
		p = p[:i]
	}
	p = strings.Trim(p, "/")
	if p == "" {
		return "/"
	}
	parts := strings.Split(p, "/")
	out := make([]string, 0, 3)
	for i, s := range parts {
		switch {
		case strings.HasPrefix(s, "_"):
			out = append(out, s)
		case i == 0:
			out = append(out, "{index}")
		case parts[0] == "_tasks" && i == 1:
			out = append(out, "{id}")
		case parts[0] == "_cat" || parts[0] == "_cluster" || parts[0] == "_nodes":
			if i == 1 {
				out = append(out, s)
			}
		}
		if len(out) == 3 {
			break
		}
	}
	return strings.Join(out, "/")
}
