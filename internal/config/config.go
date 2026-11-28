// Package config loads the YAML configuration that lists the Elasticsearch
// clusters esadmin is allowed to talk to.
package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/url"
	"os"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// DefaultListen keeps esadmin on the local machine unless the config says otherwise.
const DefaultListen = "127.0.0.1:8080"

// Config is the top-level YAML document.
type Config struct {
	// Listen is the address the web server binds to. Default 127.0.0.1:8080
	// (this machine only). Listening on other interfaces requires auth.
	Listen string `yaml:"listen"`
	// Auth protects the UI and API with HTTP basic auth and per-user roles.
	Auth *BasicAuth `yaml:"auth,omitempty"`
	// Server holds HTTP hardening options (TLS, allowed host names, limits).
	Server ServerConfig `yaml:"server"`
	// InsecureAllowNoAuth lets esadmin listen beyond localhost without auth,
	// e.g. behind an SSO proxy that already authenticates users.
	InsecureAllowNoAuth bool `yaml:"insecure_allow_no_auth,omitempty"`
	// Tasks holds defaults for the top-like tasks view.
	Tasks TasksConfig `yaml:"tasks"`
	// Refresh holds the default auto-refresh of the Nodes and Shards pages.
	Refresh PagesRefresh `yaml:"refresh"`
	// Metrics controls the background poller behind /metrics.
	Metrics MetricsConfig `yaml:"metrics"`
	// Clusters is the list of Elasticsearch clusters the tool can reach.
	Clusters []Cluster `yaml:"clusters"`
}

// Roles a UI user can have. Each one includes everything the one before allows.
const (
	// RoleViewer can look at everything but change nothing: GET/HEAD and
	// read-only POSTs such as _search.
	RoleViewer = "viewer"
	// RoleOperator is a viewer who can also cancel tasks and run a few safe
	// maintenance calls (refresh, flush, clear cache, retry failed shards).
	RoleOperator = "operator"
	// RoleAdmin can do anything the Elasticsearch account allows.
	RoleAdmin = "admin"
)

// BasicAuth is the auth: block. Either list users, or (older form) set one
// username/password, which is treated as an admin.
type BasicAuth struct {
	Username     string `yaml:"username,omitempty"`
	Password     string `yaml:"password,omitempty"`
	PasswordFile string `yaml:"password_file,omitempty"`
	Users        []User `yaml:"users,omitempty"`
	// ProtectMetrics also requires a login for /metrics (Prometheus then
	// needs basic_auth in its scrape config). /healthz always stays open.
	ProtectMetrics bool `yaml:"protect_metrics,omitempty"`
}

// User is one UI login.
type User struct {
	Username     string `yaml:"username"`
	Password     string `yaml:"password,omitempty"`
	PasswordFile string `yaml:"password_file,omitempty"`
	Role         string `yaml:"role"`
}

// ServerConfig hardens the HTTP server.
type ServerConfig struct {
	// TLSCertFile/TLSKeyFile serve the UI over HTTPS.
	TLSCertFile string `yaml:"tls_cert_file,omitempty"`
	TLSKeyFile  string `yaml:"tls_key_file,omitempty"`
	// AllowedHosts are the host names the UI may be reached by (Host header),
	// which blocks DNS-rebinding attacks. Empty: localhost names when
	// listening on loopback, any host otherwise.
	AllowedHosts []string `yaml:"allowed_hosts,omitempty"`
	// MaxBodyMB caps request bodies sent through the console/proxy. Default 10.
	MaxBodyMB int `yaml:"max_body_mb,omitempty"`
}

type TasksConfig struct {
	// RefreshInterval is the default auto-refresh interval of the tasks view.
	RefreshInterval Duration `yaml:"refresh_interval"`
}

// PagesRefresh sets the default auto-refresh of the Nodes and Shards pages.
// Each can be changed in the UI; these are only the starting values.
type PagesRefresh struct {
	Nodes  RefreshInterval `yaml:"nodes"`
	Shards RefreshInterval `yaml:"shards"`
}

// RefreshIntervals are the only values the Nodes/Shards refresh accepts
// (0 means off). The UI offers the same list.
var RefreshIntervals = []time.Duration{0, 5 * time.Second, 10 * time.Second, 30 * time.Second, 60 * time.Second, 5 * time.Minute}

// RefreshInterval is "off" or one of RefreshIntervals, e.g. "30s" or "5m".
type RefreshInterval struct{ time.Duration }

func (r *RefreshInterval) UnmarshalYAML(n *yaml.Node) error {
	switch strings.ToLower(strings.TrimSpace(n.Value)) {
	case "", "off", "false", "0", "none", "disabled":
		r.Duration = 0
		return nil
	}
	v, err := time.ParseDuration(n.Value)
	if err != nil {
		return fmt.Errorf("invalid refresh interval %q: use off, 5s, 10s, 30s, 60s or 5m", n.Value)
	}
	for _, ok := range RefreshIntervals {
		if v == ok {
			r.Duration = v
			return nil
		}
	}
	return fmt.Errorf("refresh interval %q is not allowed: use off, 5s, 10s, 30s, 60s or 5m", n.Value)
}

func (r RefreshInterval) MarshalYAML() (any, error) {
	if r.Duration == 0 {
		return "off", nil
	}
	return r.String(), nil
}

type MetricsConfig struct {
	Enabled *bool `yaml:"enabled,omitempty"`
	// Interval between background polls of every cluster.
	Interval Duration `yaml:"interval"`
	// LongTaskThreshold: tasks running longer than this are counted in
	// esadmin_tasks_long_running.
	LongTaskThreshold Duration `yaml:"long_task_threshold"`
	// OversizedShardGB: shards bigger than this are counted in
	// esadmin_shards_oversized (Elastic's guidance is 10-50 GB per shard).
	OversizedShardGB float64 `yaml:"oversized_shard_gb"`
}

func (m MetricsConfig) IsEnabled() bool { return m.Enabled == nil || *m.Enabled }

// Cluster describes one Elasticsearch cluster.
type Cluster struct {
	// Name is the short, URL-safe identifier shown in the UI.
	Name        string   `yaml:"name"`
	Description string   `yaml:"description,omitempty"`
	URLs        []string `yaml:"urls"`
	Username    string   `yaml:"username,omitempty"`
	Password    string   `yaml:"password,omitempty"`
	APIKey      string   `yaml:"api_key,omitempty"`
	// PasswordFile / APIKeyFile read the secret from a file (e.g. a
	// Kubernetes or Docker secret) instead of the config.
	PasswordFile string `yaml:"password_file,omitempty"`
	APIKeyFile   string `yaml:"api_key_file,omitempty"`
	// ReadOnly blocks every write call (index deletes, task cancel, console
	// PUT/DELETE...) coming from the UI for this cluster.
	ReadOnly bool     `yaml:"read_only,omitempty"`
	TLS      TLS      `yaml:"tls,omitempty"`
	Timeout  Duration `yaml:"timeout,omitempty"`
}

type TLS struct {
	CAFile             string `yaml:"ca_file,omitempty"`
	CertFile           string `yaml:"cert_file,omitempty"`
	KeyFile            string `yaml:"key_file,omitempty"`
	InsecureSkipVerify bool   `yaml:"insecure_skip_verify,omitempty"`
}

// Duration lets YAML use "10s", "1m" etc.
type Duration struct{ time.Duration }

func (d *Duration) UnmarshalYAML(n *yaml.Node) error {
	v, err := time.ParseDuration(n.Value)
	if err != nil {
		return fmt.Errorf("invalid duration %q: %w", n.Value, err)
	}
	d.Duration = v
	return nil
}

func (d Duration) MarshalYAML() (any, error) { return d.String(), nil }

// Load reads and validates a config file. Values of the form ${VAR} are
// expanded from the environment so secrets can stay out of the file.
func Load(path string) (*Config, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return Parse([]byte(os.ExpandEnv(string(raw))))
}

func Parse(raw []byte) (*Config, error) {
	var c Config
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	// Unknown keys are errors: a typo such as "auht:" must not silently
	// leave the UI unprotected.
	dec.KnownFields(true)
	if err := dec.Decode(&c); err != nil && !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("parse config: %w", err)
	}
	if c.Listen == "" {
		c.Listen = DefaultListen
	}
	if c.Server.MaxBodyMB <= 0 {
		c.Server.MaxBodyMB = 10
	}
	if (c.Server.TLSCertFile == "") != (c.Server.TLSKeyFile == "") {
		return nil, fmt.Errorf("config: server.tls_cert_file and server.tls_key_file must be set together")
	}
	if err := c.loadAuth(); err != nil {
		return nil, err
	}
	if c.Tasks.RefreshInterval.Duration == 0 {
		c.Tasks.RefreshInterval.Duration = 10 * time.Second
	}
	if c.Metrics.Interval.Duration == 0 {
		c.Metrics.Interval.Duration = 30 * time.Second
	}
	if c.Metrics.LongTaskThreshold.Duration == 0 {
		c.Metrics.LongTaskThreshold.Duration = 5 * time.Minute
	}
	if c.Metrics.OversizedShardGB == 0 {
		c.Metrics.OversizedShardGB = 50
	}
	if len(c.Clusters) == 0 {
		return nil, fmt.Errorf("config: at least one cluster is required")
	}
	seen := map[string]bool{}
	for i := range c.Clusters {
		cl := &c.Clusters[i]
		if cl.Name == "" {
			return nil, fmt.Errorf("config: cluster #%d has no name", i+1)
		}
		if strings.ContainsAny(cl.Name, "/ ?#") {
			return nil, fmt.Errorf("config: cluster name %q must not contain spaces or / ? #", cl.Name)
		}
		if seen[cl.Name] {
			return nil, fmt.Errorf("config: duplicate cluster name %q", cl.Name)
		}
		seen[cl.Name] = true
		if len(cl.URLs) == 0 {
			return nil, fmt.Errorf("config: cluster %q has no urls", cl.Name)
		}
		for j, u := range cl.URLs {
			cl.URLs[j] = strings.TrimRight(u, "/")
			pu, err := url.Parse(cl.URLs[j])
			if err != nil || (pu.Scheme != "http" && pu.Scheme != "https") || pu.Host == "" {
				return nil, fmt.Errorf("config: cluster %q: url %q must look like https://host:9200", cl.Name, u)
			}
			if pu.User != nil {
				return nil, fmt.Errorf("config: cluster %q: put credentials in username/password or api_key, not in the url", cl.Name)
			}
		}
		if err := readSecret(&cl.Password, cl.PasswordFile, "cluster "+cl.Name+" password_file"); err != nil {
			return nil, err
		}
		if err := readSecret(&cl.APIKey, cl.APIKeyFile, "cluster "+cl.Name+" api_key_file"); err != nil {
			return nil, err
		}
		if cl.TLS.InsecureSkipVerify {
			slog.Warn("TLS certificate checks are OFF for this cluster (tls.insecure_skip_verify): anyone on the network path can read its traffic and credentials", "cluster", cl.Name)
		}
		if cl.Timeout.Duration == 0 {
			cl.Timeout.Duration = 30 * time.Second
		}
	}
	return &c, nil
}

// loadAuth reads password files, turns the single-user form into an admin
// user and validates roles.
func (c *Config) loadAuth() error {
	a := c.Auth
	if a == nil {
		return nil
	}
	if a.Username != "" {
		if len(a.Users) > 0 {
			return fmt.Errorf("config: auth: use either username/password or users:, not both")
		}
		a.Users = []User{{Username: a.Username, Password: a.Password, PasswordFile: a.PasswordFile, Role: RoleAdmin}}
		a.Username, a.Password, a.PasswordFile = "", "", ""
	}
	seen := map[string]bool{}
	for i := range a.Users {
		u := &a.Users[i]
		if u.Username == "" {
			return fmt.Errorf("config: auth user #%d has no username", i+1)
		}
		if seen[u.Username] {
			return fmt.Errorf("config: auth: duplicate user %q", u.Username)
		}
		seen[u.Username] = true
		if err := readSecret(&u.Password, u.PasswordFile, "auth user "+u.Username+" password_file"); err != nil {
			return err
		}
		if len(u.Password) < 12 {
			return fmt.Errorf("config: auth user %q: password must be at least 12 characters", u.Username)
		}
		switch u.Role {
		case "":
			u.Role = RoleViewer // least privilege when the role is forgotten
		case RoleViewer, RoleOperator, RoleAdmin:
		default:
			return fmt.Errorf("config: auth user %q: role must be viewer, operator or admin, not %q", u.Username, u.Role)
		}
	}
	return nil
}

// AuthEnabled reports whether at least one UI user is configured.
func (c *Config) AuthEnabled() bool { return c.Auth != nil && len(c.Auth.Users) > 0 }

// CheckExposure refuses to serve the UI beyond this machine without a login.
// Call it after any command-line override of Listen.
func (c *Config) CheckExposure() error {
	if c.AuthEnabled() || c.InsecureAllowNoAuth || IsLoopback(c.Listen) {
		return nil
	}
	return fmt.Errorf("refusing to listen on %q without a login: anyone who can reach that address could change your clusters. "+
		"Either listen on 127.0.0.1 (e.g. listen: \"127.0.0.1:8080\"), add an auth: block, "+
		"or, only if a proxy in front already authenticates users, set insecure_allow_no_auth: true", c.Listen)
}

// IsLoopback reports whether a listen address only accepts local connections.
func IsLoopback(listen string) bool {
	host, _, err := net.SplitHostPort(listen)
	if err != nil {
		return false
	}
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func readSecret(dst *string, file, what string) error {
	if file == "" {
		return nil
	}
	if *dst != "" {
		return fmt.Errorf("config: %s: set the secret or the file, not both", what)
	}
	b, err := os.ReadFile(file)
	if err != nil {
		return fmt.Errorf("config: %s: %w", what, err)
	}
	*dst = strings.TrimSpace(string(b))
	if *dst == "" {
		return fmt.Errorf("config: %s: file %s is empty", what, file)
	}
	return nil
}

// Cluster returns the cluster with the given name.
func (c *Config) Cluster(name string) (*Cluster, bool) {
	for i := range c.Clusters {
		if c.Clusters[i].Name == name {
			return &c.Clusters[i], true
		}
	}
	return nil, false
}
