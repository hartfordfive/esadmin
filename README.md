# esadmin

**A small web tool for looking after Elasticsearch clusters.** It does what ElasticVue does (cluster overview, nodes, indices, shards, search, a REST console, snapshots), adds a **top-like Tasks view** with a parent → child tree and a Cancel button, and exposes **Prometheus metrics**.

It is one Go binary with the UI built in. You give it a YAML file listing your clusters, open `http://localhost:8080`, and pick a cluster from the dropdown.

![Tasks view](docs/screenshots/06-tasks-tree.png)

---

## In 30 seconds

```bash
# 1. Try it with no Elasticsearch at all: two fake clusters + esadmin
make demo                     # then open http://localhost:8080

# 2. Use it for real
cp config.example.yaml config.yaml   # edit: list your clusters
make build && ./bin/esadmin run -c config.yaml
```

The minimum config looks like this:

```yaml
clusters:
  - name: local
    urls: [http://localhost:9200]
```

---

## How it fits together

![Architecture](docs/architecture.png)

The browser never talks to Elasticsearch directly. Everything goes through esadmin, which:

1. **serves the UI** (`index.html`, `app.js`, `style.css`), embedded in the binary with `go:embed`. It is plain JavaScript with no framework and no build step.
2. **proxies ES calls** at `/api/clusters/{cluster}/es/<any ES path>`. The UI builds every page from ordinary ES APIs (`_cat/indices`, `_cluster/health`...). This is also what the REST console uses. Credentials stay on the server.
3. **builds the task tree** at `/api/clusters/{cluster}/tasks`. It calls `GET _tasks?detailed&group_by=none`, links each task to its `parent_task_id`, works out depth and descendant counts, and adds a summary.
4. **polls each cluster in the background** (`_tasks` and `_cat/shards`) for `/metrics`. Prometheus scrapes read a cached snapshot, so scraping never adds load on Elasticsearch. The metrics are designed to sit next to `elasticsearch_exporter` without repeating it.

### Example: what happens when you click Cancel on a task

```
Browser                         esadmin                              Elasticsearch
  │ POST /api/clusters/prod-logs/tasks/bQta…:5693/cancel
  │ ───────────────────────────▶ │ operator/admin and not read_only?  → 403 if not
  │                              │ POST _tasks/bQta…:5693/_cancel ───▶ │ cancels the task
  │                              │ esadmin_task_cancellations_total++  │ and its children
  │ ◀─────────────────────────── │ ◀────────────────────────────────── │
  │ toast "Cancelled …", tree reloads
```

---

## Pages

| URL (hash route) | What it does |
|---|---|
| `#/<cluster>/overview` | Health, nodes, indices, docs, store size, pending tasks, heap and disk bars, unassigned shards with an *Explain allocation* button |
| `#/<cluster>/nodes` | Every node with role letters, heap, RAM, CPU, load, disk (bars turn yellow and red at the 85% and 90% watermarks), version, uptime. Auto-refresh off, 5s, 10s, 30s, 60s or 5m (default from `refresh.nodes`, off unless set) |
| `#/<cluster>/indices` | Filter and sort, aliases shown as badges, settings/mappings/stats in a pop-up, create, delete (you type the name to confirm), open/close, refresh, flush, force merge, clear cache, set replicas |
| `#/<cluster>/mappings` | **Flattened mapping**: one row per field with its full dotted path (`http.request.method`), type, key properties (`index=false`, `ignore_above`, `copy_to`, `format`, analyzers...), multi-fields, runtime fields and "in nested" markers. Load an index, an alias or a pattern (`logs-app-*`) to compare indices: a field whose type differs between them is flagged as a **conflict**. Summary cards show field-limit usage. Filter by path or type, export to CSV, view the raw JSON |
| `#/<cluster>/shards` | Grid of indices × nodes. Filled = primary, outlined = replica, red = unassigned, yellow = initializing, blue = relocating. Can filter to problem indices only. Auto-refresh off, 5s, 10s, 30s, 60s or 5m (default from `refresh.shards`, off unless set) |
| `#/<cluster>/tasks` | **Top-like tasks view**, described below. Filter by **task type** (search, bulk & writes, reindex/by-query, snapshot, recovery, index admin, cluster admin, monitoring) and by exact action, both with live counts; a `*` in the text box matches actions as a glob (`*byquery*`). Filters stay set across refreshes |
| `#/<cluster>/search` | Pick an index or alias, write a Lucene query string, see `_source` as a table, click a row for the full JSON |
| `#/<cluster>/settings` | **Cluster settings**: every transient and persistent setting with its effective value and source (transient wins over persistent, overridden values shown underneath), optional defaults, filter by name/value or source, raw JSON. Read-only |
| `#/<cluster>/console` | **Tabs**: each one keeps its own method, path, JSON body and last response. Add with **+**, close with **×**, double-click to rename; tabs are saved in the browser. Highlighted response, status and timing, built-in examples, shared history. On page load only a GET/HEAD tab is re-sent, never a write |
| `#/<cluster>/snapshots` | Repositories, their snapshots (state, duration, failed shards), create, restore (with rename), delete |
| `/metrics` | Prometheus metrics |
| `/healthz` | Liveness probe |

### The Tasks view

- **Auto-refresh**: 10 s by default (`tasks.refresh_interval`), changeable in the UI (off, 2, 5, 10, 30, 60 s). There is a Pause button and a thin countdown bar.
- **Header**, like the top of `top`: running tasks, root tasks, cancellable, longest running, busiest node. A *By action* panel lists count and max running time per action. Click an action to filter on it.
- **Tree mode**: parent → child with expand/collapse. A badge shows direct children / all descendants. A task whose parent is not in the list is marked *orphan*.
- **Flat mode**: a sortable list (running time, action, node, start).
- **Filter** by action, description, node or task id. Monitoring tasks (`cluster:monitor/*`, including esadmin's own `_tasks` call) are hidden by default.
- **Click a row** to see the task id, parent, headers (such as `X-Opaque-Id`, which tells you which app sent it), the full description and the `status` JSON (for example reindex progress).
- **Cancel** shows on cancellable tasks. The confirm box says how many children are cancelled with it.
- Running time is yellow over 1 minute and red over 10 minutes.

---

## Configuration

See [`config.example.yaml`](config.example.yaml) for every option. The main ones:

```yaml
listen: "127.0.0.1:8080"   # default; any other address requires auth (see Security)
auth:                      # esadmin login: one entry per person, each with a role
  users:
    - { username: carol, password_file: /etc/esadmin/users/carol, role: admin }
    - { username: alice, password: ${ALICE_PASSWORD}, role: operator }
    - { username: dan,   password: ${DAN_PASSWORD},   role: viewer }
  # protect_metrics: true  # also ask for a login on /metrics (/healthz always stays open)
server:
  # tls_cert_file: /etc/esadmin/tls.crt   # serve HTTPS
  # tls_key_file:  /etc/esadmin/tls.key
  # allowed_hosts: [esadmin.example.com]  # Host names browsers use (blocks DNS rebinding)
  max_body_mb: 10          # biggest request body the console may send
tasks:
  refresh_interval: 10s
refresh:                   # Nodes/Shards auto-refresh: off, 5s, 10s, 30s, 60s or 5m (default off)
  nodes: off
  shards: 30s
metrics:
  interval: 30s            # how often clusters are polled for /metrics
  long_task_threshold: 5m  # tasks longer than this count as long running
  oversized_shard_gb: 50   # shards bigger than this count as oversized
clusters:
  - name: prod-logs        # used in URLs and metric labels
    description: Production logging
    urls: [https://es1:9200, https://es2:9200]   # round-robin, fails over on connection errors
    username: esadmin
    password: ${ES_PROD_PASSWORD}                 # ${VAR} is read from the environment
    # password_file: /etc/esadmin/prod.password   # or read it from a file
    # api_key: ${ES_API_KEY}                      # alternative to username/password
    read_only: false       # true blocks every write from the UI
    timeout: 30s
    tls:
      ca_file: /etc/esadmin/ca.pem
      # cert_file / key_file for mutual TLS, insecure_skip_verify for labs
```

**`read_only: true`** lets through only GET/HEAD and POSTs to read endpoints (`_search`, `_count`, `_msearch`, `_sql`, `_esql`, `_field_caps`...). Deletes, closes, settings changes and task cancels get a 403. The UI shows a *read-only* badge and disables the write buttons.

### Elasticsearch account and privileges

**[SETUP.md](SETUP.md)** explains which kind of ES account to give esadmin and which privileges, with ready-to-paste roles for three kinds of users: read-only, a support team, and senior admins. In short, the smallest useful role is cluster `monitor` + `monitor_snapshot`, and index `monitor`, `view_index_metadata` and `read` on `*`. More privileges let esadmin do more, and carry more risk.

Click your name in the top-right corner to see who esadmin is logged in as on the current cluster, with its roles, role mappings and privileges.

---

## Prometheus metrics

**Short version:** esadmin only exports metrics that the standard [prometheus-community `elasticsearch_exporter`](https://github.com/prometheus-community/elasticsearch_exporter) does not already have. Run the two side by side: the exporter covers the "how big and how healthy" numbers, and esadmin adds the troubleshooting signals behind them.

### What is left to elasticsearch_exporter

I checked against elasticsearch_exporter **v1.11.0** (its `metrics.md` and collector source). It already exports the following, so esadmin does **not**:

| Area | elasticsearch_exporter metric(s) | Exporter flag |
|---|---|---|
| Cluster health: status, node counts, shard counts by state, pending tasks, max wait | `elasticsearch_cluster_health_*` | on by default |
| JVM heap and GC, CPU, load, disk, indexing and search counters | `elasticsearch_jvm_*`, `elasticsearch_os_*`, `elasticsearch_filesystem_*`, `elasticsearch_indices_*` | on by default (`--es.all` for every node) |
| Thread pool queue, active, **rejected** | `elasticsearch_thread_pool_*_count` | on by default |
| Circuit breaker trips | `elasticsearch_breakers_tripped` | on by default |
| Per-index docs and store size | `elasticsearch_indices_docs_primary`, `elasticsearch_indices_store_size_bytes_*` | `--es.indices` |
| Snapshot count, latest snapshot time, failed shards | `elasticsearch_snapshot_stats_*` | `--collector.snapshots` |
| Number of tasks per action | `elasticsearch_task_stats_action{action}` | `--collector.tasks` (filters on `indices:*` by default) |
| Mapped field count, disk watermarks, SLM, ILM, data streams, health report | `elasticsearch_indices_mappings_stats_fields`, `elasticsearch_clustersettings_*`, `elasticsearch_slm_*`, `elasticsearch_ilm_*`... | various opt-in flags |

An earlier draft of esadmin exported its own versions of the health, node, index and snapshot metrics. Those have been removed.

### What esadmin adds

Every metric starts with `esadmin_` and carries a `cluster` label (the name from `config.yaml`). The poller makes two calls per cluster every `metrics.interval`: `GET _tasks` and `GET _cat/shards`. A scrape only reads the cached result.

**Tasks.** The exporter only counts tasks. These show how long they run, how far they fan out, and whether cancels are working:

| Metric | Why it is useful |
|---|---|
| `tasks_max_running_seconds{action}` | Longest-running task of each action family. Catches a stuck reindex or a runaway search |
| `tasks_long_running{action}` | Tasks running longer than `metrics.long_task_threshold` (default 5m) |
| `tasks_max_descendants{action}` | Biggest fan-out under one root task, e.g. a search hitting 900 shards |
| `tasks_node_running{node}` | Running tasks per node. Shows a hot node |
| `tasks_cancellable` | How many running tasks could be cancelled |
| `tasks_cancelling` | Tasks already cancelled but still running, i.e. stuck cancellations |

esadmin's own `_tasks` listing is left out of these counts. Action families group sub-actions together, so `indices:data/read/search[phase/query]` counts as `indices:data/read/search`.

**Shards.** Health only tells you *how many* shards are unassigned. These tell you *why*, and whether shards are balanced and sized well:

| Metric | Why it is useful |
|---|---|
| `shards_unassigned_by_reason{reason,prirep}` | NODE_LEFT vs ALLOCATION_FAILED vs INDEX_CREATED... |
| `node_shards{node}` | Assigned shards per node, a balance check |
| `shard_max_size_bytes` | Largest shard in the cluster |
| `shards_oversized{prirep}` | Shards above `metrics.oversized_shard_gb` (default 50) |

**esadmin itself.**

| Metric | Why it is useful |
|---|---|
| `es_request_duration_seconds{cluster,method,endpoint,code}` | Latency histogram of every call esadmin makes, which is roughly what users of the UI feel. Endpoints are normalised (`{index}/_search`, `_tasks/{id}/_cancel`) |
| `poll_up`, `poll_duration_seconds`, `poll_errors_total{section}`, `poll_last_success_timestamp_seconds` | Whether esadmin can reach each cluster |
| `task_cancellations_total{result}` | Audit count of cancels made from the UI (ok, error, forbidden) |
| `http_requests_total{route,code}` | Traffic on the esadmin UI and API |

Example alerts, mixing both sources:

```yaml
# from elasticsearch_exporter
- alert: ElasticsearchRed
  expr: elasticsearch_cluster_health_status{color="red"} == 1
  for: 1m
# from esadmin
- alert: ElasticsearchShardsUnassignedAllocationFailed
  expr: esadmin_shards_unassigned_by_reason{reason="ALLOCATION_FAILED"} > 0
  for: 5m
- alert: ElasticsearchLongRunningTask
  expr: esadmin_tasks_max_running_seconds{action=~"indices:.*"} > 3600
- alert: ElasticsearchStuckTaskCancellation
  expr: esadmin_tasks_cancelling > 0
  for: 10m
- alert: ElasticsearchOversizedShards
  expr: esadmin_shards_oversized > 0
- alert: EsadminCannotReachCluster
  expr: esadmin_poll_up == 0
  for: 2m
```

---

## Screenshots

These were taken with headless Chromium against the bundled mock cluster (`cmd/mockes`), so the data is made up but realistic. To take them again: run `make demo`, then `make screenshots`. To retake only some, filter by name: `ONLY=11-console make screenshots`.

| | |
|---|---|
| **Overview**<br>![](docs/screenshots/01-overview.png) | **Nodes**<br>![](docs/screenshots/02-nodes.png) |
| **Indices**<br>![](docs/screenshots/03-indices.png) | **Index details (settings / mappings / stats)**<br>![](docs/screenshots/04-index-info.png) |
| **Shards grid**<br>![](docs/screenshots/05-shards.png) | **Tasks: tree**<br>![](docs/screenshots/06-tasks-tree.png) |
| **Tasks: flat, sorted by running time**<br>![](docs/screenshots/07-tasks-flat.png) | **Tasks: row detail (reindex progress)**<br>![](docs/screenshots/08-task-detail.png) |
| **Tasks: cancel confirmation**<br>![](docs/screenshots/09-task-cancel.png) | **Search**<br>![](docs/screenshots/10-search.png) |
| **REST console**<br>![](docs/screenshots/11-console.png) | **Snapshots**<br>![](docs/screenshots/12-snapshots.png) |
| **Read-only cluster (write buttons disabled)**<br>![](docs/screenshots/13-readonly-cluster.png) | **/metrics**<br>![](docs/screenshots/14-metrics.png) |
| **Mappings: one index, flattened**<br>![](docs/screenshots/15-mappings-index.png) | **Mappings: pattern with a type conflict**<br>![](docs/screenshots/16-mappings-pattern-conflicts.png) |
| **Cluster settings (transient, persistent, defaults)**<br>![](docs/screenshots/17-cluster-settings.png) | **Tasks filtered by type (Bulk & writes)**<br>![](docs/screenshots/18-tasks-type-filter.png) |
| **Who am I: roles, role mappings, privileges**<br>![](docs/screenshots/19-whoami.png) | |

---

## Project layout

```
main.go                     run/version subcommands, wiring, graceful shutdown
version.go                  embeds VERSION.txt (the single source of the version)
internal/config             YAML loading, ${ENV} expansion, validation
internal/es                 tiny ES HTTP client (auth, TLS, failover, timing)
internal/tasks              _tasks parsing, parent→child tree, summary (+ tests)
internal/metrics            background poller + Prometheus collector
internal/server             routes: UI, proxy, tasks API; security.go: login, roles, CSRF, headers
web/static                  index.html, app.js, style.css (embedded)
cmd/mockes                  fake Elasticsearch for demos/screenshots/UI work
scripts/screenshots.js      Playwright script that captures every page
```

## Test data

[`scripts/populate.sh`](scripts/populate.sh) fills a dummy index on a real cluster so the Indices, Mappings, Search and Shards pages have something to show. It needs only bash and curl (the stock macOS bash works).

```bash
make populate                                              # 1000 orders into esadmin-test on http://localhost:9200
make populate ES_URL=https://es1:9200 ARGS="-n 50000 -a elastic:changeme -k"
scripts/populate.sh -i orders-demo -n 20000 -s 1 -r 0      # pick index, count, shards, replicas
ES_API_KEY=... scripts/populate.sh -u https://es1:9200     # API key instead of user:password
scripts/populate.sh --recreate                             # delete the index first, then load
```

Each document is an "order": timestamp over the last 30 days, status, channel, payment method, totals, client IP, tags, a `customer` object with a `geo_point`, and a `nested` list of `items`. The index is created with an explicit mapping, so field types are exact. Running it again adds more documents with new order ids, unless you pass `--recreate`. Run `scripts/populate.sh -h` for every option.

## Command line

```bash
esadmin run -c /path/to/config.yml   # start the web UI (--c, -config and --config also work)
esadmin run -c config.yml -listen :9090 -debug
esadmin version                      # prints the contents of VERSION.txt, e.g. 0.1.0
esadmin help
```

| `run` flag | Default | What it does |
|---|---|---|
| `-c`, `-config` | `config.yaml` | Path to the YAML config |
| `-listen` | from config | Override the listen address |
| `-debug` | off | Verbose logging |

## Versioning

Two things identify a build, and `esadmin version` prints both:

```
$ esadmin version
esadmin 0.1.0
  commit:  3f9c2a1
  built:   2026-11-26T02:10:00Z
  go:      go1.24.7
```

- **Version** lives in one place: [`VERSION.txt`](VERSION.txt) at the repo root. `version.go` embeds it with `//go:embed`, so it is baked into the binary and needs no file next to it. To release, edit `VERSION.txt` and rebuild.
- **Git commit** is stamped in at build time. `make build` runs `git rev-parse --short HEAD` and passes it with `-ldflags "-X main.commit=..."` (plus the build time), adding `-dirty` when there are uncommitted changes. A plain `go build` inside a git checkout still gets the hash, because Go records it automatically and esadmin reads it with `runtime/debug.ReadBuildInfo`. Outside a git checkout it shows `unknown`.
- **Docker** has no `.git` in the build, so `make docker` passes the hash as `--build-arg COMMIT=...` and tags the image `esadmin:<version>` and `esadmin:latest`.

`make version` prints the version and commit without building. The startup log line also includes both.

## Building

```bash
make test      # go vet + unit tests
make build     # bin/esadmin and bin/mockes
make release   # .tgz per OS/arch (Linux, macOS, Windows; amd64 + arm64) in dist/
make docker    # distroless image; mount your config at /etc/esadmin/config.yaml
```

`make release` cross-compiles a static binary (`CGO_ENABLED=0`) for `linux`, `darwin` (macOS) and `windows`, each on `amd64` and `arm64`. Every binary is stamped with the version and git commit, like `make build`. Each one is packaged with the example config:

```
dist/
├── esadmin-0.1.0-linux-amd64.tgz
│   └── esadmin-0.1.0-linux-amd64/
│       ├── esadmin              (esadmin.exe on Windows)
│       ├── config.example.yaml
│       ├── README.md
│       ├── VERSION.txt
│       └── LICENSE
├── esadmin-0.1.0-linux-arm64.tgz
├── esadmin-0.1.0-darwin-amd64.tgz   esadmin-0.1.0-darwin-arm64.tgz
├── esadmin-0.1.0-windows-amd64.tgz  esadmin-0.1.0-windows-arm64.tgz
└── SHA256SUMS
```

To build only some platforms: `make release PLATFORMS="linux/amd64 darwin/arm64"`. To ship a different example config, change `RELEASE_FILES` in the Makefile.

Needs Go 1.22 or later (it uses the method and wildcard patterns of `net/http.ServeMux`). It was written against the Elasticsearch 8.x REST API and, so far, tested only against the bundled mock (`cmd/mockes`). The APIs it uses also exist in 7.x, but that has not been tried.

## Security

esadmin holds the Elasticsearch credentials, so anyone who can use esadmin can use them. It protects them like this:

| Threat | What esadmin does |
|---|---|
| Someone else on the network opens esadmin | Listens on `127.0.0.1` by default. Refuses to start on any other address without `auth:` (override: `insecure_allow_no_auth: true`, only behind an authenticating proxy). |
| Password guessing | 10 failed logins from one IP in 5 minutes → that IP gets `429` for 5 minutes. Passwords must be 12+ characters. |
| A support person deletes an index | Per-person roles: `viewer`, `operator`, `admin` (see [SETUP.md](SETUP.md)). `read_only: true` per cluster. |
| A malicious web page makes your browser call esadmin (CSRF) | Every change needs an `X-Esadmin-Request` header, which other sites cannot send. `Origin` and `Sec-Fetch-Site` are checked too. |
| DNS rebinding | Only answers to expected `Host` names (`localhost` by default, `server.allowed_hosts` otherwise). |
| Script injection / clickjacking | Strict Content-Security-Policy, `X-Frame-Options: DENY`, `nosniff`, no caching of API answers. ES answers are always sent as JSON or text, never HTML. |
| Path tricks in the console (`../`) | Rejected with 400. Unknown HTTP methods get 405. Request bodies are capped (`server.max_body_mb`). |
| Snooping | HTTPS with `server.tls_cert_file`, TLS 1.2+ to and from Elasticsearch, no redirects followed, credentials refused inside cluster URLs. |
| Secrets in the YAML | `password_file` / `api_key_file`, or `${VAR}` from the environment. Unknown YAML keys are errors, so a typo cannot silently turn a protection off. |
| "Who did that?" | Every write, refusal and task cancel is logged with the user, role, cluster, path and IP (`audit: write`, `audit: refused`, `audit: task cancel`). |

**Breaking changes in this version:** the default `listen` is now `127.0.0.1:8080` (was `:8080`); a non-loopback `listen` without `auth:` refuses to start; unknown keys in the YAML are errors; esadmin passwords need 12+ characters. The old single `auth.username`/`password` still works and becomes an `admin` user.

## License

Copyright 2026 Alain Lefebvre

Licensed under the [Apache License, Version 2.0](LICENSE). You may use, modify and redistribute it, including commercially, as long as you keep the license and copyright notice. It comes with no warranty.
