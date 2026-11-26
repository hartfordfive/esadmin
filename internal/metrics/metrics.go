// Package metrics exposes Prometheus metrics about the Elasticsearch clusters
// in the config and about esadmin itself.
//
// Cluster metrics come from a background poller: every metrics.interval each
// cluster is queried once and the results are kept as a snapshot. A scrape of
// /metrics only reads snapshots, so Prometheus scrapes never fan out into
// Elasticsearch calls.
package metrics

import (
	"context"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"

	"esadmin/internal/config"
	"esadmin/internal/es"
	"esadmin/internal/tasks"
)

const ns = "esadmin"

// Self metrics, updated live.
var (
	ESRequestDuration = prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Namespace: ns, Name: "es_request_duration_seconds",
		Help:    "Latency of HTTP calls from esadmin to Elasticsearch (code=0 means connection error).",
		Buckets: []float64{.005, .01, .025, .05, .1, .25, .5, 1, 2.5, 5, 10, 30},
	}, []string{"cluster", "method", "endpoint", "code"})

	HTTPRequests = prometheus.NewCounterVec(prometheus.CounterOpts{
		Namespace: ns, Name: "http_requests_total",
		Help: "Requests served by the esadmin web server.",
	}, []string{"route", "code"})

	TaskCancels = prometheus.NewCounterVec(prometheus.CounterOpts{
		Namespace: ns, Name: "task_cancellations_total",
		Help: "Task cancel requests issued from the UI, by result.",
	}, []string{"cluster", "result"})

	pollDuration = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Namespace: ns, Name: "poll_duration_seconds",
		Help: "Duration of the last metrics poll of a cluster.",
	}, []string{"cluster"})

	pollErrors = prometheus.NewCounterVec(prometheus.CounterOpts{
		Namespace: ns, Name: "poll_errors_total",
		Help: "Errors while polling a cluster, by section (tasks, shards).",
	}, []string{"cluster", "section"})

	lastPoll = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Namespace: ns, Name: "poll_last_success_timestamp_seconds",
		Help: "Unix time of the last poll in which the cluster answered.",
	}, []string{"cluster"})
)

// Observe is an es.Observer feeding ESRequestDuration.
func Observe(cluster, method, endpoint string, status int, d time.Duration) {
	ESRequestDuration.WithLabelValues(cluster, method, endpoint, strconv.Itoa(status)).Observe(d.Seconds())
}

func d(name, help string, labels ...string) *prometheus.Desc {
	return prometheus.NewDesc(ns+"_"+name, help, append([]string{"cluster"}, labels...), nil)
}

// Snapshot metric descriptors. These are deliberately limited to things the
// prometheus-community elasticsearch_exporter does NOT expose (it already
// covers cluster health, node stats, index stats, snapshots, SLM/ILM and a
// per-action task count). See the README for the comparison.
var (
	descPollUp = d("poll_up", "1 if the cluster answered esadmin's last poll.")

	descTaskMaxAge      = d("tasks_max_running_seconds", "Running time of the longest task of each action family.", "action")
	descTaskLong        = d("tasks_long_running", "Tasks running longer than metrics.long_task_threshold, by action family.", "action")
	descTaskCancellable = d("tasks_cancellable", "Running tasks that can be cancelled.")
	descTaskCancelling  = d("tasks_cancelling", "Tasks already cancelled but still running (stuck cancellations).")
	descTaskByNode      = d("tasks_node_running", "Running tasks per node (all actions).", "node")
	descTaskFanout      = d("tasks_max_descendants", "Largest number of child/grandchild tasks under one root task, by root action family.", "action")

	descUnassigned = d("shards_unassigned_by_reason", "Unassigned shards by unassigned.reason and primary/replica.", "reason", "prirep")
	descNodeShards = d("node_shards", "Assigned shards per node (balance check).", "node")
	descShardMax   = d("shard_max_size_bytes", "Size of the largest shard in the cluster.")
	descOversized  = d("shards_oversized", "Shards larger than metrics.oversized_shard_gb.", "prirep")
)

type sample struct {
	desc   *prometheus.Desc
	vt     prometheus.ValueType
	v      float64
	labels []string
}

// Poller polls clusters and implements prometheus.Collector.
type Poller struct {
	clients       []*es.Client
	interval      time.Duration
	longTask      time.Duration
	oversizeBytes float64

	mu    sync.RWMutex
	snaps map[string][]sample
}

func NewPoller(clients []*es.Client, cfg config.MetricsConfig) *Poller {
	return &Poller{clients: clients, interval: cfg.Interval.Duration, longTask: cfg.LongTaskThreshold.Duration,
		oversizeBytes: cfg.OversizedShardGB * (1 << 30), snaps: map[string][]sample{}}
}

// Registry builds the registry served on /metrics.
func (p *Poller) Registry() *prometheus.Registry {
	r := prometheus.NewRegistry()
	r.MustRegister(collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}),
		ESRequestDuration, HTTPRequests, TaskCancels, pollDuration, pollErrors, lastPoll)
	if p != nil {
		r.MustRegister(p)
	}
	return r
}

func (p *Poller) Describe(chan<- *prometheus.Desc) {} // unchecked collector

func (p *Poller) Collect(ch chan<- prometheus.Metric) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	for cluster, ss := range p.snaps {
		for _, s := range ss {
			m, err := prometheus.NewConstMetric(s.desc, s.vt, s.v, append([]string{cluster}, s.labels...)...)
			if err == nil {
				ch <- m
			}
		}
	}
}

// Run polls until ctx is cancelled.
func (p *Poller) Run(ctx context.Context) {
	tick := time.NewTicker(p.interval)
	defer tick.Stop()
	for {
		var wg sync.WaitGroup
		for _, c := range p.clients {
			wg.Add(1)
			go func(c *es.Client) { defer wg.Done(); p.pollOne(ctx, c) }(c)
		}
		wg.Wait()
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// isSelf reports esadmin's own _tasks listing, which would otherwise show up
// in every poll.
func isSelf(action string) bool { return strings.HasPrefix(action, "cluster:monitor/tasks/lists") }

func (p *Poller) pollOne(ctx context.Context, c *es.Client) {
	ctx, cancel := context.WithTimeout(ctx, p.interval)
	defer cancel()
	t0 := time.Now()
	var out []sample
	gauge := func(desc *prometheus.Desc, v float64, labels ...string) {
		out = append(out, sample{desc, prometheus.GaugeValue, v, labels})
	}
	fail := func(section string, err error) {
		pollErrors.WithLabelValues(c.Name(), section).Inc()
		slog.Debug("poll failed", "cluster", c.Name(), "section", section, "err", err)
	}
	defer func() {
		p.store(c.Name(), out)
		pollDuration.WithLabelValues(c.Name()).Set(time.Since(t0).Seconds())
	}()

	// --- tasks (group_by=nodes gives us node names) ---
	r, err := c.Do(ctx, "GET", "_tasks", nil)
	if err != nil {
		fail("tasks", err)
		gauge(descPollUp, 0)
		return
	}
	gauge(descPollUp, 1)
	lastPoll.WithLabelValues(c.Name()).SetToCurrentTime()
	if r.Status != 200 {
		fail("tasks", fmt.Errorf("status %d", r.Status))
	} else if list, err := tasks.Parse(r.Body); err != nil {
		fail("tasks", err)
	} else {
		var own []*tasks.Task
		for _, t := range list {
			if !isSelf(t.Action) {
				own = append(own, t)
			}
		}
		roots := tasks.BuildTree(own)
		maxAge, long, fanout := map[string]float64{}, map[string]float64{}, map[string]float64{}
		byNode := map[string]float64{}
		var canc, cancelling float64
		for _, t := range own {
			f := tasks.ActionFamily(t.Action)
			age := float64(t.RunningNanos) / 1e9
			if age > maxAge[f] {
				maxAge[f] = age
			}
			if _, ok := long[f]; !ok {
				long[f] = 0
			}
			if time.Duration(t.RunningNanos) > p.longTask {
				long[f]++
			}
			if t.Cancellable {
				canc++
			}
			if t.Cancelled {
				cancelling++
			}
			n := t.NodeName
			if n == "" {
				n = t.Node
			}
			byNode[n]++
		}
		for _, rt := range roots {
			f := tasks.ActionFamily(rt.Action)
			fanout[f] = max(fanout[f], float64(rt.Descendants))
		}
		for f, v := range maxAge {
			gauge(descTaskMaxAge, v, f)
			gauge(descTaskLong, long[f], f)
		}
		for f, v := range fanout {
			gauge(descTaskFanout, v, f)
		}
		for n, v := range byNode {
			gauge(descTaskByNode, v, n)
		}
		gauge(descTaskCancellable, canc)
		gauge(descTaskCancelling, cancelling)
	}

	// --- shards ---
	var shards []struct {
		Prirep string `json:"prirep"`
		State  string `json:"state"`
		Store  string `json:"store"`
		Node   string `json:"node"`
		Reason string `json:"unassigned.reason"`
	}
	if err := c.GetJSON(ctx, "_cat/shards?format=json&bytes=b&h=prirep,state,store,node,unassigned.reason", &shards); err != nil {
		fail("shards", err)
		return
	}
	unassigned := map[[2]string]float64{}
	perNode := map[string]float64{}
	oversized := map[string]float64{"p": 0, "r": 0}
	var maxSize float64
	for _, s := range shards {
		if s.State == "UNASSIGNED" {
			reason := s.Reason
			if reason == "" {
				reason = "unknown"
			}
			unassigned[[2]string{reason, s.Prirep}]++
			continue
		}
		if s.Node != "" {
			// Relocating shards look like "nodeA -> 1.2.3.4 abc nodeB"; count the source.
			perNode[strings.Fields(s.Node)[0]]++
		}
		size := num(s.Store)
		if size > maxSize {
			maxSize = size
		}
		if size > p.oversizeBytes {
			oversized[s.Prirep]++
		}
	}
	for k, v := range unassigned {
		gauge(descUnassigned, v, k[0], k[1])
	}
	for n, v := range perNode {
		gauge(descNodeShards, v, n)
	}
	gauge(descShardMax, maxSize)
	for pr, v := range oversized {
		gauge(descOversized, v, pr)
	}
}

func (p *Poller) store(cluster string, s []sample) {
	p.mu.Lock()
	p.snaps[cluster] = s
	p.mu.Unlock()
}

func num(s string) float64 {
	f, _ := strconv.ParseFloat(s, 64)
	return f
}
