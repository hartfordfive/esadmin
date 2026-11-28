// Command mockes is a fake Elasticsearch used for demos, screenshots and UI
// development. It answers the subset of the REST API that esadmin uses with
// realistic, slowly changing data: a few nodes, indices and shards, snapshots
// and a live set of tasks (reindex, searches, force merges...) that start,
// finish and can be cancelled.
//
//	go run ./cmd/mockes -listen :9201 -name prod-logs -nodes 5 -yellow
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"math/rand"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

type node struct {
	ID, Name, IP, Roles string
	Master              bool
	HeapMax, DiskTotal  int64
	heapPct, cpu        float64
	diskUsedPct         float64
	indexed, queries    int64
	started             time.Time
}

type index struct {
	Name, UUID, Status string
	Pri, Rep           int
	Docs, Deleted      int64
	SizePri            int64
	Created            time.Time
	unassignedReplica  bool
}

type task struct {
	Node        string
	ID          int64
	Type        string
	Action      string
	Description string
	Start       time.Time
	Cancellable bool
	Parent      string
	life        time.Duration // 0 = runs until cancelled
	status      map[string]any
}

func (t *task) key() string { return fmt.Sprintf("%s:%d", t.Node, t.ID) }

type mock struct {
	mu       sync.Mutex
	name     string
	uuid     string
	yellow   bool
	rnd      *rand.Rand
	nodes    []*node
	indices  map[string]*index
	aliases  [][3]string
	tasks    map[string]*task
	nextID   int64
	started  time.Time
	version  string
	security bool
}

func main() {
	listen := flag.String("listen", ":9200", "listen address")
	name := flag.String("name", "demo-cluster", "cluster name")
	nNodes := flag.Int("nodes", 5, "number of nodes")
	yellow := flag.Bool("yellow", false, "leave one replica unassigned (yellow health)")
	seed := flag.Int64("seed", 42, "random seed")
	version := flag.String("version", "8.15.3", "reported Elasticsearch version")
	security := flag.Bool("security", true, "answer the _security APIs as a cluster with security on (a support-team account from LDAP)")
	flag.Parse()

	m := newMock(*name, *nNodes, *yellow, *seed, *version)
	m.security = *security
	go m.churn()
	log.Printf("mock elasticsearch %q on %s", *name, *listen)
	log.Fatal(http.ListenAndServe(*listen, m))
}

func newMock(name string, n int, yellow bool, seed int64, version string) *mock {
	r := rand.New(rand.NewSource(seed))
	m := &mock{name: name, yellow: yellow, rnd: r, indices: map[string]*index{}, tasks: map[string]*task{},
		nextID: 1000 + r.Int63n(9000), started: time.Now(), uuid: randID(r, 22), version: version}
	for i := 0; i < n; i++ {
		roles, kind := "cdhilmrstw", "hot"
		if i >= 3 {
			roles, kind = "dilrw", "warm"
		}
		m.nodes = append(m.nodes, &node{
			ID: randID(r, 22), Name: fmt.Sprintf("es-%s-%d", kind, i+1), IP: fmt.Sprintf("10.0.%d.%d", 1+i/3, 11+i),
			Roles: roles, Master: i == 0, HeapMax: 16 << 30, DiskTotal: 1 << 40,
			heapPct: 35 + r.Float64()*40, cpu: 5 + r.Float64()*50, diskUsedPct: 40 + r.Float64()*35,
			indexed: r.Int63n(1e9), queries: r.Int63n(1e8), started: time.Now().Add(-time.Duration(3+r.Intn(40)) * 24 * time.Hour),
		})
	}
	now := time.Now()
	add := func(name string, pri, rep int, docs int64, avg int64, age time.Duration, status string) {
		m.indices[name] = &index{Name: name, UUID: randID(r, 22), Status: status, Pri: pri, Rep: rep,
			Docs: docs, Deleted: docs / int64(20+r.Intn(80)), SizePri: docs * avg, Created: now.Add(-age)}
	}
	for d := 0; d < 7; d++ {
		day := now.AddDate(0, 0, -d)
		add("logs-app-"+day.Format("2006.01.02"), 3, 1, int64(18e6+r.Intn(9e6)), 620, time.Duration(d)*24*time.Hour, "open")
	}
	add("logs-nginx-"+now.Format("2006.01"), 2, 1, 54e6, 410, 25*24*time.Hour, "open")
	add("metrics-node-"+now.Format("2006.01"), 2, 1, 120e6, 180, 25*24*time.Hour, "open")
	add("orders", 5, 1, 8_450_221, 2100, 400*24*time.Hour, "open")
	add("customers", 1, 2, 1_204_377, 3300, 400*24*time.Hour, "open")
	add("products-v3", 1, 1, 98_412, 5100, 60*24*time.Hour, "open")
	add("products-v2", 1, 1, 97_002, 5000, 200*24*time.Hour, "close")
	add(".kibana_8.15.3_001", 1, 1, 1_844, 4000, 90*24*time.Hour, "open")
	add(".tasks", 1, 1, 312, 2000, 300*24*time.Hour, "open")
	if yellow {
		m.indices["orders"].unassignedReplica = true
	}
	m.aliases = [][3]string{
		{"products", "products-v3", "true"},
		{"logs-app", "logs-app-" + now.Format("2006.01.02"), "true"},
		{".kibana", ".kibana_8.15.3_001", "-"},
	}
	m.seedTasks()
	return m
}

func randID(r *rand.Rand, n int) string {
	const a = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789_-"
	b := make([]byte, n)
	for i := range b {
		b[i] = a[r.Intn(len(a))]
	}
	return string(b)
}

// ---------- tasks ----------

func (m *mock) newTask(n *node, typ, action, desc string, cancellable bool, parent *task, age, life time.Duration) *task {
	m.nextID += 1 + m.rnd.Int63n(40)
	t := &task{Node: n.ID, ID: m.nextID, Type: typ, Action: action, Description: desc,
		Start: time.Now().Add(-age), Cancellable: cancellable, life: life}
	if parent != nil {
		t.Parent = parent.key()
	}
	m.tasks[t.key()] = t
	return t
}

func (m *mock) dataNodes() []*node { return m.nodes }

func (m *mock) seedTasks() {
	ns := m.nodes
	// A long reindex with bulk children fanning out to data nodes.
	re := m.newTask(ns[0], "transport", "indices:data/write/reindex",
		"reindex from [products-v2] to [products-v3]", true, nil, 47*time.Minute+12*time.Second, 0)
	re.status = map[string]any{"total": 9_700_000, "created": 6_120_455, "batches": 6121}
	m.reindexChildren(re)
	// update_by_query, long but cancellable.
	ubq := m.newTask(ns[1], "transport", "indices:data/write/update/byquery",
		"update-by-query [orders] updated with Script{type=inline, lang='painless', idOrCode='ctx._source.archived = true'}",
		true, nil, 12*time.Minute, 0)
	m.newTask(ns[1], "transport", "indices:data/read/scroll", "", true, ubq, 2*time.Second, 0)
	// Force merge on warm nodes.
	fm := m.newTask(ns[0], "transport", "indices:admin/forcemerge",
		"Force-merge indices [logs-app-"+time.Now().AddDate(0, 0, -6).Format("2006.01.02")+"], maxSegments[1]", false, nil, 8*time.Minute, 0)
	for _, n := range ns[min(3, len(ns)-1):] {
		m.newTask(n, "transport", "indices:admin/forcemerge[n]", "", false, fm, 8*time.Minute-time.Second, 0)
	}
	// A snapshot running on the master.
	m.newTask(ns[0], "transport", "cluster:admin/snapshot/create",
		"snapshot [s3-backups:nightly-"+time.Now().Format("2006.01.02")+"]", false, nil, 3*time.Minute, 0)
	// Persistent tasks / background noise.
	m.newTask(ns[0], "persistent", "geoip-downloader[c]", "id=geoip-downloader", true, nil, 30*24*time.Hour, 0)
	for i := 0; i < 4; i++ {
		m.spawnSearch()
	}
}

func (m *mock) reindexChildren(re *task) {
	ns := m.nodes
	bulk := m.newTask(ns[0], "transport", "indices:data/write/bulk", "requests[1000], indices[products-v3]", false, re, 600*time.Millisecond, 2*time.Second)
	for i, n := range ns[:min(3, len(ns))] {
		s := m.newTask(n, "transport", "indices:data/write/bulk[s]", fmt.Sprintf("requests[%d], index[products-v3][%d]", 320+i*17, i), false, bulk, 500*time.Millisecond, 2*time.Second)
		m.newTask(n, "transport", "indices:data/write/bulk[s][p]", fmt.Sprintf("requests[%d], index[products-v3][%d]", 320+i*17, i), false, s, 450*time.Millisecond, 2*time.Second)
	}
}

func (m *mock) spawnSearch() {
	r := m.rnd
	ns := m.nodes
	coord := ns[r.Intn(len(ns))]
	idx := []string{"logs-app-*", "orders", "customers", "metrics-node-*", "products"}[r.Intn(5)]
	queries := []string{
		`{"query":{"bool":{"filter":[{"range":{"@timestamp":{"gte":"now-24h"}}},{"term":{"level":"error"}}]}},"aggs":{"by_service":{"terms":{"field":"service.keyword","size":50}}}}`,
		`{"query":{"match":{"customer.name":"lefebvre"}},"size":20}`,
		`{"size":0,"aggs":{"p99":{"percentiles":{"field":"latency_ms","percents":[99]}}}}`,
		`{"query":{"wildcard":{"message":{"value":"*timeout*"}}}}`,
	}
	life := time.Duration(1+r.Intn(25)) * time.Second
	age := time.Duration(r.Intn(1500)) * time.Millisecond
	desc := fmt.Sprintf("indices[%s], search_type[QUERY_THEN_FETCH], source[%s]", idx, queries[r.Intn(len(queries))])
	if r.Intn(6) == 0 { // the occasional slow, expensive query
		life = 5 * time.Minute
		age = time.Duration(40+r.Intn(200)) * time.Second
	}
	s := m.newTask(coord, "transport", "indices:data/read/search", desc, true, nil, age, life)
	for _, n := range ns[:min(len(ns), 2+r.Intn(len(ns)))] {
		m.newTask(n, "transport", "indices:data/read/search[phase/query]",
			fmt.Sprintf("shardId[[%s][%d]]", concreteIndex(idx), r.Intn(3)), true, s, age-50*time.Millisecond, life)
	}
}

// churn makes the task list feel alive.
func (m *mock) churn() {
	for range time.Tick(time.Second) {
		m.mu.Lock()
		now := time.Now()
		for k, t := range m.tasks {
			if t.life > 0 && now.Sub(t.Start) > t.life {
				delete(m.tasks, k)
			}
		}
		// Re-parent orphans' cleanup: drop tasks whose parent vanished.
		for changed := true; changed; {
			changed = false
			for k, t := range m.tasks {
				if t.Parent != "" {
					if _, ok := m.tasks[t.Parent]; !ok {
						delete(m.tasks, k)
						changed = true
					}
				}
			}
		}
		searches := 0
		var reindex *task
		for _, t := range m.tasks {
			switch t.Action {
			case "indices:data/read/search":
				searches++
			case "indices:data/write/reindex":
				reindex = t
			}
		}
		for ; searches < 3+m.rnd.Intn(4); searches++ {
			m.spawnSearch()
		}
		if reindex != nil {
			hasChild := false
			for _, t := range m.tasks {
				if t.Parent == reindex.key() {
					hasChild = true
				}
			}
			if !hasChild {
				m.reindexChildren(reindex)
			}
			if c, ok := reindex.status["created"].(int); ok {
				reindex.status["created"] = c + 3000 + m.rnd.Intn(2000)
			}
		}
		for _, n := range m.nodes {
			n.cpu = clamp(n.cpu+m.rnd.Float64()*10-5, 2, 97)
			n.heapPct = clamp(n.heapPct+m.rnd.Float64()*6-3, 20, 90)
			n.indexed += int64(m.rnd.Intn(5000))
			n.queries += int64(m.rnd.Intn(800))
		}
		m.mu.Unlock()
	}
}

func clamp(v, lo, hi float64) float64 { return max(lo, min(hi, v)) }

// ---------- HTTP ----------

func (m *mock) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	defer m.mu.Unlock()
	time.Sleep(time.Duration(3+m.rnd.Intn(20)) * time.Millisecond)
	path := strings.Trim(r.URL.Path, "/")
	parts := strings.Split(path, "/")
	if path == "" {
		parts = nil
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Elastic-Product", "Elasticsearch")
	out, code := m.route(r, parts)
	w.WriteHeader(code)
	enc := json.NewEncoder(w)
	if r.URL.Query().Has("pretty") {
		enc.SetIndent("", "  ")
	}
	_ = enc.Encode(out)
}

type obj = map[string]any

func errResp(code int, typ, reason string) (any, int) {
	return obj{"error": obj{"root_cause": []obj{{"type": typ, "reason": reason}}, "type": typ, "reason": reason}, "status": code}, code
}

func (m *mock) route(r *http.Request, p []string) (any, int) {
	get := r.Method == http.MethodGet || r.Method == http.MethodHead
	switch {
	case len(p) == 0:
		return obj{"name": m.nodes[0].Name, "cluster_name": m.name, "cluster_uuid": m.uuid,
			"version": obj{"number": m.version, "build_flavor": "default", "build_type": "docker", "lucene_version": "9.11.1",
				"minimum_wire_compatibility_version": "7.17.0", "minimum_index_compatibility_version": "7.0.0"},
			"tagline": "You Know, for Search"}, 200
	case p[0] == "_cluster" && len(p) > 1 && p[1] == "health":
		return m.health(), 200
	case p[0] == "_cluster" && len(p) > 1 && p[1] == "stats":
		return m.clusterStats(), 200
	case p[0] == "_cluster" && len(p) > 1 && p[1] == "pending_tasks":
		return obj{"tasks": []obj{}}, 200
	case p[0] == "_cluster" && len(p) > 1 && p[1] == "settings":
		return m.clusterSettings(r), 200
	case p[0] == "_cat" && len(p) > 1:
		return m.cat(p[1:], r)
	case p[0] == "_nodes":
		if len(p) > 1 && (p[1] == "stats" || (len(p) > 2 && p[2] == "stats")) {
			return m.nodeStats(), 200
		}
		nodes := obj{}
		for _, n := range m.nodes {
			nodes[n.ID] = obj{"name": n.Name, "ip": n.IP, "version": m.version, "roles": rolesList(n.Roles)}
		}
		return obj{"cluster_name": m.name, "nodes": nodes}, 200
	case p[0] == "_tasks":
		return m.tasksAPI(r, p)
	case p[0] == "_security":
		return m.securityAPI(r, p)
	case p[0] == "_snapshot":
		return m.snapshotAPI(r, p)
	case p[0] == "_aliases" || p[0] == "_alias":
		return obj{"acknowledged": true}, 200
	case p[0] == "_search" || (len(p) > 1 && p[1] == "_search"):
		return m.search(p), 200
	case p[0] == "_count" || (len(p) > 1 && p[1] == "_count"):
		return obj{"count": 1234567, "_shards": obj{"total": 5, "successful": 5, "skipped": 0, "failed": 0}}, 200
	case strings.HasPrefix(p[0], "_"):
		return obj{"acknowledged": true}, 200
	}

	// Index-level APIs.
	name := p[0]
	idx, exists := m.indices[name]
	if len(p) == 1 {
		switch r.Method {
		case http.MethodPut:
			if exists {
				return errResp(400, "resource_already_exists_exception", "index ["+name+"] already exists")
			}
			m.indices[name] = &index{Name: name, UUID: randID(m.rnd, 22), Status: "open", Pri: 1, Rep: 1, Created: time.Now()}
			return obj{"acknowledged": true, "shards_acknowledged": true, "index": name}, 200
		case http.MethodDelete:
			if !exists {
				return errResp(404, "index_not_found_exception", "no such index ["+name+"]")
			}
			delete(m.indices, name)
			return obj{"acknowledged": true}, 200
		}
	}
	if len(p) > 1 && (p[1] == "_mapping" || p[1] == "_mappings") {
		names := m.resolve(name)
		if len(names) == 0 {
			return errResp(404, "index_not_found_exception", "no such index ["+name+"]")
		}
		out := obj{}
		for _, n := range names {
			out[n] = obj{"mappings": sampleMapping(n)}
		}
		return out, 200
	}
	if !exists && len(m.resolve(name)) > 0 {
		idx, exists = m.indices[m.resolve(name)[0]], true
	}
	if !exists && !strings.ContainsAny(name, "*,") {
		return errResp(404, "index_not_found_exception", "no such index ["+name+"]")
	}
	if len(p) > 1 {
		switch p[1] {
		case "_close":
			if idx != nil {
				idx.Status = "close"
			}
			return obj{"acknowledged": true, "shards_acknowledged": true}, 200
		case "_open":
			if idx != nil {
				idx.Status = "open"
			}
			return obj{"acknowledged": true, "shards_acknowledged": true}, 200
		case "_settings":
			if !get {
				return obj{"acknowledged": true}, 200
			}
			return m.settings(name), 200
		case "_mapping", "_mappings":
			return obj{name: obj{"mappings": sampleMapping(name)}}, 200
		case "_stats":
			return obj{"_all": obj{"primaries": obj{"docs": obj{"count": idx.Docs}}}}, 200
		case "_doc":
			return obj{"_index": name, "_id": strings.Join(p[2:], "/"), "result": "created", "_version": 1}, 201
		}
		return obj{"_shards": obj{"total": idx.Pri * (1 + idx.Rep), "successful": idx.Pri * (1 + idx.Rep), "failed": 0}, "acknowledged": true}, 200
	}
	return obj{name: obj{"aliases": obj{}, "mappings": sampleMapping(name), "settings": m.settings(name)[name].(obj)["settings"]}}, 200
}

func rolesList(s string) []string {
	names := map[rune]string{'c': "data_cold", 'd': "data", 'h': "data_hot", 'i': "ingest", 'l': "ml", 'm': "master", 'r': "remote_cluster_client", 's': "data_content", 't': "transform", 'w': "data_warm"}
	var out []string
	for _, c := range s {
		out = append(out, names[c])
	}
	return out
}

func (m *mock) health() obj {
	prim, active, unassigned := 0, 0, 0
	for _, i := range m.indices {
		if i.Status != "open" {
			continue
		}
		prim += i.Pri
		active += i.Pri * (1 + i.Rep)
		if i.unassignedReplica {
			active--
			unassigned++
		}
	}
	status := "green"
	if unassigned > 0 {
		status = "yellow"
	}
	return obj{"cluster_name": m.name, "status": status, "timed_out": false, "number_of_nodes": len(m.nodes),
		"number_of_data_nodes": len(m.nodes), "active_primary_shards": prim, "active_shards": active,
		"relocating_shards": 0, "initializing_shards": 0, "unassigned_shards": unassigned, "delayed_unassigned_shards": 0,
		"number_of_pending_tasks": 0, "number_of_in_flight_fetch": 0, "task_max_waiting_in_queue_millis": 0,
		"active_shards_percent_as_number": 100 * float64(active) / float64(active+unassigned)}
}

func (m *mock) totals() (docs, store int64, shards int) {
	for _, i := range m.indices {
		docs += i.Docs
		store += i.SizePri * int64(1+i.Rep)
		shards += i.Pri * (1 + i.Rep)
	}
	return
}

func (m *mock) clusterStats() obj {
	docs, store, shards := m.totals()
	var heapUsed, heapMax, fsTotal, fsAvail int64
	for _, n := range m.nodes {
		heapMax += n.HeapMax
		heapUsed += int64(float64(n.HeapMax) * n.heapPct / 100)
		fsTotal += n.DiskTotal
		fsAvail += int64(float64(n.DiskTotal) * (1 - n.diskUsedPct/100))
	}
	h := m.health()
	return obj{"cluster_name": m.name, "cluster_uuid": m.uuid, "status": h["status"],
		"indices": obj{"count": len(m.indices), "shards": obj{"total": shards, "primaries": h["active_primary_shards"]},
			"docs": obj{"count": docs}, "store": obj{"size_in_bytes": store}},
		"nodes": obj{"count": obj{"total": len(m.nodes), "master": 3, "data": len(m.nodes), "ingest": len(m.nodes)},
			"versions": []string{m.version},
			"os":       obj{"available_processors": 16 * len(m.nodes), "mem": obj{"total_in_bytes": int64(len(m.nodes)) * 64 << 30}},
			"jvm": obj{"max_uptime_in_millis": time.Since(m.nodes[0].started).Milliseconds(),
				"mem": obj{"heap_used_in_bytes": heapUsed, "heap_max_in_bytes": heapMax}},
			"fs": obj{"total_in_bytes": fsTotal, "available_in_bytes": fsAvail}}}
}

func (m *mock) nodeStats() obj {
	nodes := obj{}
	for _, n := range m.nodes {
		used := int64(float64(n.HeapMax) * n.heapPct / 100)
		avail := int64(float64(n.DiskTotal) * (1 - n.diskUsedPct/100))
		up := time.Since(n.started).Seconds()
		tp := obj{}
		for _, pool := range []string{"search", "write", "get", "management", "snapshot", "force_merge"} {
			q := 0
			if pool == "search" {
				q = m.rnd.Intn(12)
			}
			tp[pool] = obj{"threads": 13, "queue": q, "active": m.rnd.Intn(8), "rejected": int(up/3600) * map[string]int{"search": 3, "write": 1}[pool], "completed": int64(up) * 40}
		}
		nodes[n.ID] = obj{"name": n.Name, "host": n.IP, "ip": n.IP,
			"jvm": obj{"mem": obj{"heap_used_in_bytes": used, "heap_max_in_bytes": n.HeapMax, "heap_used_percent": int(n.heapPct)},
				"gc": obj{"collectors": obj{
					"young": obj{"collection_count": int64(up / 7), "collection_time_in_millis": int64(up * 2)},
					"old":   obj{"collection_count": int64(up / 86400), "collection_time_in_millis": int64(up / 300)}}}},
			"os": obj{"cpu": obj{"percent": int(n.cpu), "load_average": obj{"1m": n.cpu / 12, "5m": n.cpu / 13, "15m": n.cpu / 14}},
				"mem": obj{"used_percent": 92}},
			"fs":          obj{"total": obj{"total_in_bytes": n.DiskTotal, "free_in_bytes": avail, "available_in_bytes": avail}},
			"indices":     obj{"indexing": obj{"index_total": n.indexed, "index_time_in_millis": n.indexed / 9}, "search": obj{"query_total": n.queries, "query_time_in_millis": n.queries * 3}},
			"thread_pool": tp,
			"breakers": obj{"parent": obj{"tripped": 0}, "request": obj{"tripped": 0},
				"fielddata": obj{"tripped": map[bool]int{true: 2, false: 0}[n.Name == "es-hot-2"]}}}
	}
	return obj{"cluster_name": m.name, "nodes": nodes}
}

func (m *mock) settings(name string) obj {
	i := m.indices[name]
	pri, rep, uuid, created := 1, 1, "", time.Now()
	if i != nil {
		pri, rep, uuid, created = i.Pri, i.Rep, i.UUID, i.Created
	}
	return obj{name: obj{"settings": obj{"index": obj{
		"number_of_shards": strconv.Itoa(pri), "number_of_replicas": strconv.Itoa(rep), "uuid": uuid,
		"creation_date": strconv.FormatInt(created.UnixMilli(), 10), "provided_name": name,
		"refresh_interval": "5s", "routing": obj{"allocation": obj{"include": obj{"_tier_preference": "data_hot"}}},
		"version": obj{"created": "8512000"}}}}}
}

func sampleMapping(name string) obj {
	kw := func(extra obj) obj {
		o := obj{"type": "keyword"}
		for k, v := range extra {
			o[k] = v
		}
		return o
	}
	textKw := obj{"type": "text", "fields": obj{"keyword": kw(obj{"ignore_above": 256})}}
	if strings.HasPrefix(name, "logs") {
		latency := obj{"type": "long"}
		// Two older daily indices were created before the template fix, so
		// latency_ms is a float there: a mapping conflict across the pattern.
		if strings.HasSuffix(name, "11.20") || strings.HasSuffix(name, "11.21") {
			latency = obj{"type": "float"}
		}
		return obj{
			"dynamic": "strict",
			"_source": obj{"enabled": true},
			"runtime": obj{"day_of_week": obj{"type": "keyword", "script": obj{"source": "emit(doc['@timestamp'].value.dayOfWeekEnum.toString())"}}},
			"properties": obj{
				"@timestamp": obj{"type": "date", "format": "strict_date_optional_time||epoch_millis"},
				"level":      kw(nil),
				"service":    textKw,
				"message":    obj{"type": "text", "analyzer": "standard", "norms": false},
				"latency_ms": latency,
				"tags":       kw(nil),
				"host": obj{"properties": obj{
					"name": kw(nil), "ip": obj{"type": "ip"},
					"geo": obj{"properties": obj{"location": obj{"type": "geo_point"}, "country_iso_code": kw(nil)}}}},
				"http": obj{"properties": obj{
					"request":  obj{"properties": obj{"method": kw(nil), "bytes": obj{"type": "long"}, "path": obj{"type": "wildcard"}}},
					"response": obj{"properties": obj{"status_code": obj{"type": "short"}, "body": obj{"properties": obj{"bytes": obj{"type": "long"}}}}}}},
				"user":   obj{"properties": obj{"id": kw(nil), "name": textKw, "roles": kw(nil)}},
				"event":  obj{"properties": obj{"original": kw(obj{"index": false, "doc_values": false}), "duration": obj{"type": "long"}}},
				"labels": obj{"type": "flattened"},
			}}
	}
	return obj{"properties": obj{
		"id":         kw(nil),
		"status":     kw(nil),
		"created_at": obj{"type": "date", "format": "strict_date_optional_time||epoch_millis"},
		"total":      obj{"type": "scaled_float", "scaling_factor": 100},
		"currency":   kw(obj{"null_value": "EUR"}),
		"notes":      obj{"type": "text", "copy_to": []string{"all_text"}},
		"all_text":   obj{"type": "text", "store": true},
		"customer": obj{"properties": obj{
			"id": kw(nil), "name": obj{"type": "text", "copy_to": []string{"all_text"}, "fields": obj{"keyword": kw(obj{"ignore_above": 256}), "suggest": obj{"type": "search_as_you_type"}}},
			"email": kw(obj{"normalizer": "lowercase"}), "address": obj{"properties": obj{"city": kw(nil), "postal_code": kw(nil), "location": obj{"type": "geo_point"}}}}},
		"items": obj{"type": "nested", "properties": obj{
			"sku": kw(nil), "title": textKw, "qty": obj{"type": "integer"}, "price": obj{"type": "scaled_float", "scaling_factor": 100}}},
		"metadata": obj{"type": "object", "enabled": false},
	}}
}

// resolve expands an index expression (names, aliases, wildcards, commas).
func (m *mock) resolve(expr string) []string {
	seen := map[string]bool{}
	var out []string
	add := func(n string) {
		if !seen[n] {
			seen[n] = true
			out = append(out, n)
		}
	}
	for _, part := range strings.Split(expr, ",") {
		if part == "_all" || part == "*" {
			part = "*"
		}
		for _, a := range m.aliases {
			if a[0] == part {
				add(a[1])
			}
		}
		for _, i := range m.sortedIndices() {
			if i.Name == part || strings.HasSuffix(part, "*") && strings.HasPrefix(i.Name, strings.TrimSuffix(part, "*")) {
				if part != "*" || !strings.HasPrefix(i.Name, ".") {
					add(i.Name)
				}
			}
		}
	}
	return out
}

func (m *mock) search(p []string) obj {
	idx := "orders"
	if len(p) > 1 {
		idx = p[0]
	}
	var hits []obj
	levels := []string{"info", "warn", "error", "info", "info"}
	services := []string{"checkout", "payments", "search-api", "auth", "catalog"}
	for i := 0; i < 10; i++ {
		ts := time.Now().Add(-time.Duration(i*37) * time.Second).UTC().Format(time.RFC3339)
		var src obj
		if strings.HasPrefix(idx, "logs") {
			src = obj{"@timestamp": ts, "level": levels[i%5], "service": services[(i*3)%5],
				"message":    []string{"request completed", "upstream timeout after 3000ms", "cache miss for key product:8812", "user login ok", "slow query detected"}[i%5],
				"latency_ms": 12 + (i*137)%900, "host": obj{"name": m.nodes[i%len(m.nodes)].Name}}
		} else {
			src = obj{"id": fmt.Sprintf("ord-%06d", 482110+i), "customer": []string{"A. Martin", "J. Roy", "S. Gagnon", "M. Tremblay", "L. Côté"}[i%5],
				"status": []string{"paid", "shipped", "pending", "paid", "refunded"}[i%5], "total": float64(1999+i*1337) / 100, "created_at": ts}
		}
		hits = append(hits, obj{"_index": strings.ReplaceAll(idx, "*", time.Now().Format("2006.01.02")), "_id": randID(m.rnd, 20), "_score": 1.0, "_source": src})
	}
	return obj{"took": 4 + m.rnd.Intn(30), "timed_out": false, "_shards": obj{"total": 3, "successful": 3, "skipped": 0, "failed": 0},
		"hits": obj{"total": obj{"value": 10000, "relation": "gte"}, "max_score": 1.0, "hits": hits}}
}

// ---------- _cat ----------

func (m *mock) sortedIndices() []*index {
	var out []*index
	for _, i := range m.indices {
		out = append(out, i)
	}
	sort.Slice(out, func(a, b int) bool { return out[a].Name < out[b].Name })
	return out
}

func (m *mock) cat(p []string, r *http.Request) (any, int) {
	var rows []obj
	switch p[0] {
	case "nodes":
		for _, n := range m.nodes {
			used := int64(float64(n.DiskTotal) * n.diskUsedPct / 100)
			master := "-"
			if n.Master {
				master = "*"
			}
			rows = append(rows, obj{"id": n.ID[:4], "name": n.Name, "ip": n.IP, "node.role": n.Roles, "master": master,
				"heap.percent": itoa(int(n.heapPct)), "heap.max": strconv.FormatInt(n.HeapMax, 10), "ram.percent": "92", "cpu": itoa(int(n.cpu)),
				"load_1m": fmt.Sprintf("%.2f", n.cpu/12), "load_5m": fmt.Sprintf("%.2f", n.cpu/13), "load_15m": fmt.Sprintf("%.2f", n.cpu/14),
				"disk.used_percent": fmt.Sprintf("%.2f", n.diskUsedPct), "disk.total": strconv.FormatInt(n.DiskTotal, 10), "disk.used": strconv.FormatInt(used, 10),
				"version": m.version, "uptime": fmt.Sprintf("%dd", int(time.Since(n.started).Hours()/24)), "jdk": "22.0.1"})
		}
	case "indices":
		h := m.health()
		_ = h
		for _, i := range m.sortedIndices() {
			health := "green"
			if i.unassignedReplica {
				health = "yellow"
			}
			row := obj{"health": health, "status": i.Status, "index": i.Name, "uuid": i.UUID, "pri": itoa(i.Pri), "rep": itoa(i.Rep),
				"docs.count": i64(i.Docs), "docs.deleted": i64(i.Deleted), "store.size": i64(i.SizePri * int64(1+i.Rep)), "pri.store.size": i64(i.SizePri),
				"creation.date": i64(i.Created.UnixMilli()), "creation.date.string": i.Created.UTC().Format("2006-01-02T15:04:05.000Z")}
			if i.Status == "close" {
				row["health"], row["docs.count"], row["docs.deleted"], row["store.size"], row["pri.store.size"] = nil, nil, nil, nil, nil
			}
			rows = append(rows, row)
		}
	case "aliases":
		for _, a := range m.aliases {
			rows = append(rows, obj{"alias": a[0], "index": a[1], "filter": "-", "routing.index": "-", "routing.search": "-", "is_write_index": a[2]})
		}
	case "shards":
		for _, i := range m.sortedIndices() {
			if i.Status != "open" {
				continue
			}
			hot := strings.HasPrefix(i.Name, "logs-app") && time.Since(i.Created) < 72*time.Hour
			pool := m.nodes
			if !hot && len(m.nodes) > 3 && strings.HasPrefix(i.Name, "logs-app") {
				pool = m.nodes[3:]
			} else if len(m.nodes) > 3 {
				pool = m.nodes[:3]
			}
			k := len(i.Name)
			for s := 0; s < i.Pri; s++ {
				for c := 0; c <= i.Rep; c++ {
					n := pool[(k+s+c)%len(pool)]
					if c > 0 && len(pool) < 1+i.Rep {
						n = m.nodes[(k+s+c)%len(m.nodes)]
					}
					prirep := "p"
					if c > 0 {
						prirep = "r"
					}
					row := obj{"index": i.Name, "shard": itoa(s), "prirep": prirep, "state": "STARTED",
						"docs": i64(i.Docs / int64(i.Pri)), "store": i64(i.SizePri / int64(i.Pri)), "ip": n.IP, "node": n.Name, "unassigned.reason": nil}
					if i.unassignedReplica && s == i.Pri-1 && c == 1 {
						row = obj{"index": i.Name, "shard": itoa(s), "prirep": "r", "state": "UNASSIGNED", "docs": nil, "store": nil, "ip": nil, "node": nil, "unassigned.reason": "NODE_LEFT"}
					}
					rows = append(rows, row)
				}
			}
		}
	case "allocation":
		for _, n := range m.nodes {
			used := int64(float64(n.DiskTotal) * n.diskUsedPct / 100)
			rows = append(rows, obj{"shards": "18", "disk.indices": i64(used * 9 / 10), "disk.used": i64(used), "disk.avail": i64(n.DiskTotal - used),
				"disk.total": i64(n.DiskTotal), "disk.percent": itoa(int(n.diskUsedPct)), "host": n.IP, "ip": n.IP, "node": n.Name})
		}
	case "snapshots":
		repo := "s3-backups"
		if len(p) > 1 {
			repo = p[1]
		}
		for _, s := range m.snapshots(repo) {
			rows = append(rows, obj{"id": s["snapshot"], "repository": repo, "status": s["state"],
				"start_epoch": i64(s["start_time_in_millis"].(int64) / 1000), "end_epoch": i64(s["end_time_in_millis"].(int64) / 1000),
				"duration": fmt.Sprintf("%dm", s["duration_in_millis"].(int64)/60000), "indices": itoa(len(s["indices"].([]string))),
				"successful_shards": itoa(s["shards"].(obj)["successful"].(int)), "failed_shards": itoa(s["shards"].(obj)["failed"].(int)), "total_shards": itoa(s["shards"].(obj)["total"].(int))})
		}
	case "thread_pool":
		for _, n := range m.nodes {
			for _, pool := range []string{"search", "write", "get"} {
				rows = append(rows, obj{"node_name": n.Name, "name": pool, "active": itoa(m.rnd.Intn(6)), "queue": itoa(m.rnd.Intn(4)), "rejected": "0"})
			}
		}
	case "pending_tasks", "recovery", "templates", "plugins":
		rows = []obj{}
	default:
		return errResp(400, "illegal_argument_exception", "unknown _cat endpoint")
	}
	if rows == nil {
		rows = []obj{}
	}
	return rows, 200
}

func itoa(i int) string  { return strconv.Itoa(i) }
func i64(i int64) string { return strconv.FormatInt(i, 10) }

// ---------- snapshots ----------

func (m *mock) repos() obj {
	return obj{
		"s3-backups": obj{"type": "s3", "settings": obj{"bucket": "acme-es-snapshots", "base_path": m.name, "compress": "true"}},
		"local-fs":   obj{"type": "fs", "settings": obj{"location": "/mnt/es-backups"}},
	}
}

func (m *mock) snapshots(repo string) []obj {
	var out []obj
	days := 10
	if repo == "local-fs" {
		days = 3
	}
	midnight := time.Now().Truncate(24 * time.Hour)
	names := []string{}
	for _, i := range m.sortedIndices() {
		names = append(names, i.Name)
	}
	for d := days; d >= 1; d-- {
		start := midnight.AddDate(0, 0, -d).Add(2 * time.Hour)
		dur := time.Duration(18+d*3) * time.Minute
		state, failed := "SUCCESS", 0
		if repo == "s3-backups" && d == 4 {
			state, failed = "PARTIAL", 2
		}
		out = append(out, obj{"snapshot": "nightly-" + start.Format("2006.01.02"), "uuid": randID(rand.New(rand.NewSource(int64(d))), 22),
			"repository": repo, "version": m.version, "indices": names, "include_global_state": true, "state": state,
			"start_time": start.UTC().Format(time.RFC3339), "start_time_in_millis": start.UnixMilli(),
			"end_time": start.Add(dur).UTC().Format(time.RFC3339), "end_time_in_millis": start.Add(dur).UnixMilli(),
			"duration_in_millis": dur.Milliseconds(), "failures": []obj{},
			"shards": obj{"total": 44, "failed": failed, "successful": 44 - failed}})
	}
	return out
}

func (m *mock) snapshotAPI(r *http.Request, p []string) (any, int) {
	repos := m.repos()
	if len(p) == 1 {
		return repos, 200
	}
	repo := p[1]
	if _, ok := repos[repo]; !ok {
		return errResp(404, "repository_missing_exception", "["+repo+"] missing")
	}
	if len(p) == 2 {
		return obj{repo: repos[repo]}, 200
	}
	if r.Method == http.MethodGet {
		return obj{"snapshots": m.snapshots(repo), "total": len(m.snapshots(repo)), "remaining": 0}, 200
	}
	if len(p) > 3 && p[3] == "_restore" {
		return obj{"accepted": true}, 200
	}
	return obj{"accepted": true, "acknowledged": true}, 200
}

// ---------- _tasks ----------

func (m *mock) taskJSON(t *task, detailed bool) obj {
	o := obj{"node": t.Node, "id": t.ID, "type": t.Type, "action": t.Action,
		"start_time_in_millis": t.Start.UnixMilli(), "running_time_in_nanos": time.Since(t.Start).Nanoseconds(),
		"cancellable": t.Cancellable, "cancelled": false, "headers": obj{}}
	if t.Parent != "" {
		o["parent_task_id"] = t.Parent
	}
	if detailed && t.Description != "" {
		o["description"] = t.Description
	}
	if t.status != nil {
		o["status"] = t.status
	}
	if strings.HasPrefix(t.Action, "indices:data/read/search") && t.Parent == "" {
		o["headers"] = obj{"X-Opaque-Id": "kibana:dashboard:ops-overview"}
	}
	return o
}

func (m *mock) tasksAPI(r *http.Request, p []string) (any, int) {
	q := r.URL.Query()
	if len(p) >= 3 && p[2] == "_cancel" || len(p) == 2 && p[1] == "_cancel" {
		if len(p) < 3 {
			return obj{"nodes": obj{}}, 200
		}
		t, ok := m.tasks[p[1]]
		if !ok {
			return errResp(404, "resource_not_found_exception", "task ["+p[1]+"] is not found")
		}
		if !t.Cancellable {
			return obj{"node_failures": []obj{{"type": "failed_node_exception", "reason": "Failed node [" + t.Node + "]",
				"caused_by": obj{"type": "illegal_argument_exception", "reason": "task [" + p[1] + "] doesn't support cancellation"}}}, "nodes": obj{}}, 200
		}
		body := m.taskJSON(t, true)
		body["cancelled"] = true
		m.cancelTree(t.key())
		return obj{"nodes": obj{t.Node: obj{"name": m.nodeName(t.Node), "tasks": obj{t.key(): body}}}}, 200
	}
	if len(p) == 2 {
		t, ok := m.tasks[p[1]]
		if !ok {
			return errResp(404, "resource_not_found_exception", "task ["+p[1]+"] isn't running and hasn't stored its results")
		}
		return obj{"completed": false, "task": m.taskJSON(t, true)}, 200
	}
	detailed := q.Get("detailed") == "true" || q.Has("detailed") && q.Get("detailed") == ""
	var actions []string
	if a := q.Get("actions"); a != "" {
		actions = strings.Split(a, ",")
	}
	match := func(t *task) bool {
		if len(actions) == 0 {
			return true
		}
		for _, a := range actions {
			if a == t.Action || strings.HasSuffix(a, "*") && strings.HasPrefix(t.Action, strings.TrimSuffix(a, "*")) {
				return true
			}
		}
		return false
	}
	var list []obj
	keys := make([]string, 0, len(m.tasks))
	for k := range m.tasks {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if t := m.tasks[k]; match(t) {
			list = append(list, m.taskJSON(t, detailed))
		}
	}
	// The listing call itself is a task, as in real ES.
	self := obj{"node": m.nodes[0].ID, "id": m.nextID + 1, "type": "transport", "action": "cluster:monitor/tasks/lists",
		"start_time_in_millis": time.Now().UnixMilli(), "running_time_in_nanos": 180_000, "cancellable": false, "cancelled": false, "headers": obj{}}
	if match(&task{Action: "cluster:monitor/tasks/lists"}) {
		list = append(list, self)
		for _, n := range m.nodes {
			list = append(list, obj{"node": n.ID, "id": m.nextID + 2, "type": "direct", "action": "cluster:monitor/tasks/lists[n]",
				"start_time_in_millis": time.Now().UnixMilli(), "running_time_in_nanos": 90_000, "cancellable": false, "cancelled": false,
				"parent_task_id": fmt.Sprintf("%s:%d", m.nodes[0].ID, m.nextID+1), "headers": obj{}})
		}
	}
	if q.Get("group_by") == "none" {
		return obj{"tasks": list}, 200
	}
	nodes := obj{}
	for _, t := range list {
		nid := t["node"].(string)
		nn, ok := nodes[nid].(obj)
		if !ok {
			nn = obj{"name": m.nodeName(nid), "tasks": obj{}}
			nodes[nid] = nn
		}
		nn["tasks"].(obj)[fmt.Sprintf("%s:%v", nid, t["id"])] = t
	}
	return obj{"nodes": nodes}, 200
}

func (m *mock) cancelTree(key string) {
	delete(m.tasks, key)
	for k, t := range m.tasks {
		if t.Parent == key {
			m.cancelTree(k)
		}
	}
}

func (m *mock) nodeName(id string) string {
	for _, n := range m.nodes {
		if n.ID == id {
			return n.Name
		}
	}
	return id
}

func concreteIndex(pattern string) string {
	switch pattern {
	case "logs-app-*":
		return "logs-app-" + time.Now().Format("2006.01.02")
	case "metrics-node-*":
		return "metrics-node-" + time.Now().Format("2006.01")
	case "products":
		return "products-v3"
	}
	return pattern
}

// clusterSettings mimics GET _cluster/settings, with flat_settings and include_defaults.
func (m *mock) clusterSettings(r *http.Request) obj {
	persistent := obj{
		"action.auto_create_index":                              "false",
		"cluster.routing.allocation.disk.watermark.low":         "85%",
		"cluster.routing.allocation.disk.watermark.high":        "90%",
		"cluster.routing.allocation.disk.watermark.flood_stage": "95%",
		"cluster.routing.allocation.node_concurrent_recoveries": "4",
		"cluster.max_shards_per_node":                           "1500",
		"indices.recovery.max_bytes_per_sec":                    "200mb",
		"search.max_buckets":                                    "65536",
		"ingest.geoip.downloader.enabled":                       "false",
		"xpack.monitoring.collection.enabled":                   "true",
		"cluster.routing.allocation.awareness.attributes":       "zone",
	}
	transient := obj{
		"cluster.routing.allocation.enable":         "primaries",
		"indices.recovery.max_bytes_per_sec":        "500mb",
		"logger.org.elasticsearch.indices.recovery": "DEBUG",
	}
	if m.name != "prod-logs" {
		transient = obj{}
	}
	out := obj{"persistent": persistent, "transient": transient}
	if r.URL.Query().Get("include_defaults") == "true" {
		out["defaults"] = obj{
			"cluster.routing.allocation.disk.watermark.low":           "85%",
			"cluster.routing.allocation.disk.watermark.high":          "90%",
			"cluster.routing.allocation.disk.watermark.flood_stage":   "95%",
			"cluster.routing.allocation.enable":                       "all",
			"cluster.routing.allocation.node_concurrent_recoveries":   "2",
			"cluster.routing.allocation.cluster_concurrent_rebalance": "2",
			"cluster.routing.rebalance.enable":                        "all",
			"cluster.max_shards_per_node":                             "1000",
			"cluster.name":                                            m.name,
			"indices.recovery.max_bytes_per_sec":                      "40mb",
			"indices.breaker.total.limit":                             "95%",
			"indices.breaker.request.limit":                           "60%",
			"indices.breaker.fielddata.limit":                         "40%",
			"indices.memory.index_buffer_size":                        "10%",
			"indices.query.bool.max_clause_count":                     "4096",
			"search.max_buckets":                                      "65536",
			"search.default_search_timeout":                           "-1",
			"thread_pool.search.size":                                 "13",
			"thread_pool.write.size":                                  "8",
			"action.destructive_requires_name":                        "true",
			"discovery.seed_hosts":                                    []string{"es-master-1", "es-master-2", "es-master-3"},
			"network.host":                                            "_site_",
			"http.max_content_length":                                 "100mb",
			"xpack.security.enabled":                                  "true",
			"xpack.monitoring.collection.enabled":                     "false",
		}
	}
	if r.URL.Query().Get("flat_settings") != "true" {
		for k, v := range out {
			out[k] = nestSettings(v.(obj))
		}
	}
	return out
}

// nestSettings turns {"a.b.c": 1} into {"a": {"b": {"c": 1}}}.
func nestSettings(flat obj) obj {
	out := obj{}
	for k, v := range flat {
		cur := out
		parts := strings.Split(k, ".")
		for _, p := range parts[:len(parts)-1] {
			next, ok := cur[p].(obj)
			if !ok {
				next = obj{}
				cur[p] = next
			}
			cur = next
		}
		cur[parts[len(parts)-1]] = v
	}
	return out
}

// ---- security: the account esadmin logs in as ----

// The demo account is a support-team member who logs in through LDAP: the
// "support-team" role mapping gives it the esadmin_support role.
var mockRoles = obj{
	"esadmin_support": obj{
		"cluster":      []string{"monitor", "monitor_snapshot", "cancel_task"},
		"indices":      []obj{{"names": []string{"*"}, "privileges": []string{"monitor", "view_index_metadata", "read", "maintenance"}, "allow_restricted_indices": false}},
		"applications": []obj{}, "run_as": []string{}, "metadata": obj{"team": "support"}, "transient_metadata": obj{"enabled": true},
	},
	"viewer": obj{
		"cluster":      []string{"monitor"},
		"indices":      []obj{{"names": []string{"*"}, "privileges": []string{"monitor", "view_index_metadata", "read"}, "allow_restricted_indices": false}},
		"applications": []obj{}, "run_as": []string{}, "metadata": obj{"_reserved": true}, "transient_metadata": obj{"enabled": true},
	},
}

var mockMappings = obj{
	"support-team": obj{"enabled": true, "roles": []string{"esadmin_support"},
		"rules": obj{"all": []obj{{"field": obj{"realm.name": "corp-ldap"}}, {"field": obj{"groups": "cn=es-support,ou=groups,dc=example,dc=com"}}}}, "metadata": obj{}},
	"everyone-can-look": obj{"enabled": true, "roles": []string{"viewer"},
		"rules": obj{"field": obj{"realm.name": "corp-ldap"}}, "metadata": obj{}},
	"senior-admins": obj{"enabled": true, "roles": []string{"superuser"},
		"rules": obj{"field": obj{"groups": "cn=es-admins,ou=groups,dc=example,dc=com"}}, "metadata": obj{}},
}

func (m *mock) securityAPI(r *http.Request, p []string) (any, int) {
	if !m.security {
		return errResp(500, "security_exception", "Security must be explicitly enabled when using a [basic] license. Enable security by setting [xpack.security.enabled] to [true] in the elasticsearch.yml file and restart the node.")
	}
	rest := strings.Join(p[1:], "/")
	switch {
	case rest == "_authenticate":
		return obj{"username": "jdoe", "full_name": "Jane Doe", "email": "jdoe@example.com", "enabled": true,
			"roles": []string{"esadmin_support", "viewer"}, "metadata": obj{"ldap_dn": "uid=jdoe,ou=people,dc=example,dc=com", "ldap_groups": []string{"cn=es-support,ou=groups,dc=example,dc=com"}},
			"authentication_realm": obj{"name": "corp-ldap", "type": "ldap"}, "lookup_realm": obj{"name": "corp-ldap", "type": "ldap"},
			"authentication_type": "realm"}, 200
	case rest == "user/_privileges":
		return obj{"cluster": []string{"cancel_task", "monitor", "monitor_snapshot"}, "global": []obj{},
			"indices":      []obj{{"names": []string{"*"}, "privileges": []string{"maintenance", "monitor", "read", "view_index_metadata"}, "allow_restricted_indices": false}},
			"applications": []obj{}, "run_as": []string{}}, 200
	case rest == "user/_has_privileges":
		var req struct {
			Cluster []string `json:"cluster"`
			Index   []struct {
				Names      []string `json:"names"`
				Privileges []string `json:"privileges"`
			} `json:"index"`
		}
		json.NewDecoder(r.Body).Decode(&req)
		have := map[string]bool{"monitor": true, "monitor_snapshot": true, "cancel_task": true,
			"read": true, "view_index_metadata": true, "maintenance": true}
		cl := obj{}
		all := true
		for _, c := range req.Cluster {
			cl[c] = have[c]
			all = all && have[c]
		}
		ix := obj{}
		for _, i := range req.Index {
			for _, n := range i.Names {
				pr := obj{}
				for _, x := range i.Privileges {
					pr[x] = have[x]
					all = all && have[x]
				}
				ix[n] = pr
			}
		}
		return obj{"username": "jdoe", "has_all_requested": all, "cluster": cl, "index": ix, "application": obj{}}, 200
	case len(p) == 2 && p[1] == "role":
		return mockRoles, 200
	case len(p) == 3 && p[1] == "role":
		out := obj{}
		for _, n := range strings.Split(p[2], ",") {
			if v, ok := mockRoles[n]; ok {
				out[n] = v
			}
		}
		return out, 200
	case p[1] == "role_mapping":
		return mockMappings, 200
	}
	return errResp(400, "illegal_argument_exception", "mock does not implement _security/"+rest)
}
