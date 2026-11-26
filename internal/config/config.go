// Package config loads the YAML configuration that lists the Elasticsearch
// clusters esadmin is allowed to talk to.
package config

import (
	"fmt"
	"os"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// Config is the top-level YAML document.
type Config struct {
	// Listen is the address the web server binds to, e.g. ":8080".
	Listen string `yaml:"listen"`
	// Auth optionally protects the UI and API with HTTP basic auth.
	Auth *BasicAuth `yaml:"auth,omitempty"`
	// Tasks holds defaults for the top-like tasks view.
	Tasks TasksConfig `yaml:"tasks"`
	// Metrics controls the background poller behind /metrics.
	Metrics MetricsConfig `yaml:"metrics"`
	// Clusters is the list of Elasticsearch clusters the tool can reach.
	Clusters []Cluster `yaml:"clusters"`
}

type BasicAuth struct {
	Username string `yaml:"username"`
	Password string `yaml:"password"`
}

type TasksConfig struct {
	// RefreshInterval is the default auto-refresh interval of the tasks view.
	RefreshInterval Duration `yaml:"refresh_interval"`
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
	if err := yaml.Unmarshal(raw, &c); err != nil {
		return nil, fmt.Errorf("parse config: %w", err)
	}
	if c.Listen == "" {
		c.Listen = ":8080"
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
		}
		if cl.Timeout.Duration == 0 {
			cl.Timeout.Duration = 30 * time.Second
		}
	}
	return &c, nil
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
