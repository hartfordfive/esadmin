package metrics

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"

	"esadmin/internal/config"
	"esadmin/internal/es"
)

func TestPollerExportsOnlyEsadminMetrics(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/_tasks":
			w.Write([]byte(`{"nodes":{"n1":{"name":"es-1","tasks":{
			  "n1:1":{"node":"n1","id":1,"action":"indices:data/write/reindex","running_time_in_nanos":900000000000,"cancellable":true},
			  "n1:2":{"node":"n1","id":2,"action":"indices:data/write/bulk","running_time_in_nanos":1000,"parent_task_id":"n1:1"},
			  "n1:3":{"node":"n1","id":3,"action":"indices:data/read/search","running_time_in_nanos":1000,"cancellable":true,"cancelled":true},
			  "n1:4":{"node":"n1","id":4,"action":"cluster:monitor/tasks/lists","running_time_in_nanos":1000}}}}}`))
		case "/_cat/shards":
			w.Write([]byte(`[{"prirep":"p","state":"STARTED","store":"60000000000","node":"es-1"},
			  {"prirep":"r","state":"UNASSIGNED","store":null,"node":null,"unassigned.reason":"NODE_LEFT"}]`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	cl := &config.Cluster{Name: "c1", URLs: []string{srv.URL}, Timeout: config.Duration{Duration: time.Second}}
	c, err := es.New(cl, nil)
	if err != nil {
		t.Fatal(err)
	}
	p := NewPoller([]*es.Client{c}, config.MetricsConfig{
		Interval: config.Duration{Duration: time.Second}, LongTaskThreshold: config.Duration{Duration: time.Minute}, OversizedShardGB: 50,
	})
	p.pollOne(context.Background(), c)

	want := `
# HELP esadmin_tasks_long_running Tasks running longer than metrics.long_task_threshold, by action family.
# TYPE esadmin_tasks_long_running gauge
esadmin_tasks_long_running{action="indices:data/read/search",cluster="c1"} 0
esadmin_tasks_long_running{action="indices:data/write/bulk",cluster="c1"} 0
esadmin_tasks_long_running{action="indices:data/write/reindex",cluster="c1"} 1
# HELP esadmin_tasks_cancelling Tasks already cancelled but still running (stuck cancellations).
# TYPE esadmin_tasks_cancelling gauge
esadmin_tasks_cancelling{cluster="c1"} 1
# HELP esadmin_tasks_max_descendants Largest number of child/grandchild tasks under one root task, by root action family.
# TYPE esadmin_tasks_max_descendants gauge
esadmin_tasks_max_descendants{action="indices:data/read/search",cluster="c1"} 0
esadmin_tasks_max_descendants{action="indices:data/write/reindex",cluster="c1"} 1
# HELP esadmin_shards_unassigned_by_reason Unassigned shards by unassigned.reason and primary/replica.
# TYPE esadmin_shards_unassigned_by_reason gauge
esadmin_shards_unassigned_by_reason{cluster="c1",prirep="r",reason="NODE_LEFT"} 1
# HELP esadmin_shards_oversized Shards larger than metrics.oversized_shard_gb.
# TYPE esadmin_shards_oversized gauge
esadmin_shards_oversized{cluster="c1",prirep="p"} 1
esadmin_shards_oversized{cluster="c1",prirep="r"} 0
`
	names := []string{"esadmin_tasks_long_running", "esadmin_tasks_cancelling", "esadmin_tasks_max_descendants",
		"esadmin_shards_unassigned_by_reason", "esadmin_shards_oversized"}
	if err := testutil.CollectAndCompare(p, strings.NewReader(want), names...); err != nil {
		t.Fatal(err)
	}
	// esadmin's own _tasks call must not be counted.
	if n := testutil.CollectAndCount(p, "esadmin_tasks_max_running_seconds"); n != 3 {
		t.Fatalf("want 3 action families, got %d", n)
	}
}
