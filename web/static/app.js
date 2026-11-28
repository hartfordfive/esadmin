// esadmin UI: plain JavaScript, no build step, no framework.
// Routing is hash based: #/<cluster>/<page>[?query]
"use strict";

const state = {
  config: null,
  cluster: null,
  page: "overview",
  timers: [],          // cleared on every page change
};

// ---------------------------------------------------------------- helpers

const $ = (sel, root = document) => root.querySelector(sel);
const $$ = (sel, root = document) => [...root.querySelectorAll(sel)];
const esc = (v) => String(v ?? "").replace(/[&<>"']/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" }[c]));
const main = () => $("#main");
// What the signed-in user may do here. The server enforces the same rules;
// the UI only greys out buttons that would be refused.
const role = () => state.config?.role || "viewer";
const readOnly = () => !!state.cluster?.read_only || role() !== "admin";
const canCancel = () => !state.cluster?.read_only && (role() === "admin" || role() === "operator");

function fmtNum(n) {
  if (n === null || n === undefined || n === "") return "–";
  return Number(n).toLocaleString("en-US");
}
function fmtBytes(b) {
  if (b === null || b === undefined || b === "") return "–";
  b = Number(b);
  const u = ["B", "KB", "MB", "GB", "TB", "PB"];
  let i = 0;
  while (b >= 1024 && i < u.length - 1) { b /= 1024; i++; }
  return (i === 0 ? b : b.toFixed(b < 10 ? 2 : 1)) + " " + u[i];
}
function fmtDurMs(ms) {
  if (ms < 1) return (ms * 1000).toFixed(0) + "µs";
  if (ms < 1000) return ms.toFixed(0) + "ms";
  const s = ms / 1000;
  if (s < 60) return s.toFixed(1) + "s";
  const m = Math.floor(s / 60), rs = Math.floor(s % 60);
  if (m < 60) return `${m}m ${String(rs).padStart(2, "0")}s`;
  const h = Math.floor(m / 60), rm = m % 60;
  if (h < 48) return `${h}h ${String(rm).padStart(2, "0")}m`;
  return `${Math.floor(h / 24)}d ${h % 24}h`;
}
const fmtNanos = (n) => fmtDurMs(n / 1e6);
const fmtTime = (ms) => new Date(Number(ms)).toLocaleString();
const fmtClock = (ms) => new Date(Number(ms)).toLocaleTimeString();
const healthClass = (h) => (["green", "yellow", "red"].includes(h) ? h : "");

function bar(pct, warn = 75, crit = 90, extra = "") {
  const p = Math.max(0, Math.min(100, Number(pct) || 0));
  const cls = p >= crit ? "crit" : p >= warn ? "warn" : "";
  return `<div class="barcell"><div class="bar ${cls} ${extra}"><i style="width:${p}%"></i></div><span>${p.toFixed(0)}%</span></div>`;
}

function toast(msg, isErr = false) {
  const t = document.createElement("div");
  t.className = "toast" + (isErr ? " err" : "");
  t.textContent = msg;
  $("#toasts").appendChild(t);
  setTimeout(() => t.remove(), isErr ? 7000 : 3500);
}

function every(ms, fn) {
  const id = setInterval(fn, ms);
  state.timers.push(id);
  return id;
}

// JSON with syntax highlighting.
function jsonHTML(v) {
  const s = typeof v === "string" ? v : JSON.stringify(v, null, 2);
  return esc(s).replace(/(&quot;(?:\\.|[^&]|&(?!quot;))*?&quot;)(\s*:)?|\b(true|false)\b|\bnull\b|-?\d+(?:\.\d+)?(?:[eE][+-]?\d+)?/g,
    (m, str, colon, bool) => {
      if (str) return colon ? `<span class="k">${str}</span>${colon}` : `<span class="s">${str}</span>`;
      if (bool) return `<span class="b">${m}</span>`;
      if (m === "null") return `<span class="z">null</span>`;
      return `<span class="n">${m}</span>`;
    });
}

// ---------------------------------------------------------------- API

class ApiError extends Error {
  constructor(status, body) {
    const reason = body?.error?.reason || body?.error?.root_cause?.[0]?.reason || (typeof body?.error === "string" ? body.error : null);
    super(reason ? `${status}: ${reason}` : `HTTP ${status}`);
    this.status = status; this.body = body;
  }
}

async function raw(method, url, body) {
  // The custom header proves the request comes from this page: the server
  // refuses changes without it, which blocks cross-site request forgery.
  const opts = { method, headers: { "X-Esadmin-Request": "1" }, credentials: "same-origin" };
  if (body !== undefined && body !== null && body !== "") {
    opts.body = typeof body === "string" ? body : JSON.stringify(body);
    opts.headers["Content-Type"] = "application/json";
  }
  const t0 = performance.now();
  const r = await fetch(url, opts);
  const text = await r.text();
  let data = text;
  try { data = text ? JSON.parse(text) : null; } catch (_) { /* keep text */ }
  return { status: r.status, ok: r.ok, data, ms: performance.now() - t0 };
}

// es() calls Elasticsearch through the esadmin proxy for the current cluster.
async function es(method, path, body) {
  const r = await raw(method, `/api/clusters/${encodeURIComponent(state.cluster.name)}/es/${path.replace(/^\//, "")}`, body);
  if (!r.ok) throw new ApiError(r.status, r.data);
  return r.data;
}
const get = (p) => es("GET", p);

// ---------------------------------------------------------------- modal

function modal({ title, body, buttons = [] }) {
  const m = $("#modal");
  $("#modal-title").textContent = title;
  $("#modal-body").innerHTML = body;
  const foot = $("#modal-foot");
  foot.innerHTML = "";
  return new Promise((resolve) => {
    const close = (v) => { m.hidden = true; resolve(v); };
    for (const b of buttons) {
      const el = document.createElement("button");
      el.textContent = b.label;
      el.className = b.cls || "";
      el.onclick = async () => {
        if (b.onClick) { const keep = await b.onClick(el); if (keep === false) return; }
        close(b.value);
      };
      foot.appendChild(el);
    }
    $$("[data-close]", m).forEach((x) => (x.onclick = () => close(undefined)));
    m.onclick = (e) => { if (e.target === m) close(undefined); };
    m.hidden = false;
    const first = $("input,textarea", m);
    if (first) first.focus();
  });
}

function confirmDialog(title, html, label = "Confirm", danger = true) {
  return modal({ title, body: html, buttons: [{ label: "Cancel", value: false }, { label, value: true, cls: danger ? "danger solid" : "primary" }] });
}

function showJSON(title, v) {
  return modal({ title, body: `<pre class="json">${jsonHTML(v)}</pre>`, buttons: [{ label: "Close" }] });
}

// ---------------------------------------------------------------- sortable tables

// renderTable builds a sortable table. cols: [{key, label, num, sort:(row)=>value, html:(row)=>string}]
function renderTable(container, cols, rows, opts = {}) {
  const st = container._sort || (container._sort = { key: opts.sortKey || cols[0].key, dir: opts.sortDir || 1 });
  const col = cols.find((c) => c.key === st.key) || cols[0];
  const val = col.sort || ((r) => r[col.key]);
  const sorted = [...rows].sort((a, b) => {
    let x = val(a), y = val(b);
    if (x === y) return 0;
    if (x === null || x === undefined || x === "") return 1;
    if (y === null || y === undefined || y === "") return -1;
    if (typeof x === "number" && typeof y === "number") return (x - y) * st.dir;
    return String(x).localeCompare(String(y), undefined, { numeric: true }) * st.dir;
  });
  const head = cols.map((c) => {
    const arrow = c.key === st.key ? `<span class="arrow">${st.dir > 0 ? "▲" : "▼"}</span>` : "";
    return `<th class="${c.num ? "num " : ""}${c.nosort ? "" : "sortable"}" data-key="${c.key}">${c.label}${arrow}</th>`;
  }).join("");
  const body = sorted.length
    ? sorted.map((r) => `<tr>${cols.map((c) => `<td class="${c.num ? "num" : ""} ${c.cls || ""}">${c.html ? c.html(r) : esc(r[c.key])}</td>`).join("")}</tr>`).join("")
    : `<tr><td colspan="${cols.length}" class="empty">${opts.empty || "Nothing to show"}</td></tr>`;
  container.innerHTML = `<div class="table-wrap"><table><thead><tr>${head}</tr></thead><tbody>${body}</tbody></table></div>`;
  $$("th.sortable", container).forEach((th) => (th.onclick = () => {
    const k = th.dataset.key;
    st.dir = st.key === k ? -st.dir : (cols.find((c) => c.key === k).num ? -1 : 1);
    st.key = k;
    renderTable(container, cols, rows, opts);
    opts.onRender?.();
  }));
  opts.onRender?.();
}

// ---------------------------------------------------------------- router

function parseHash() {
  const h = location.hash.replace(/^#\/?/, "");
  const [path, q] = h.split("?");
  const [cluster, page] = path.split("/");
  return { cluster: decodeURIComponent(cluster || ""), page: page || "overview", query: new URLSearchParams(q || "") };
}

function go(page, query) {
  location.hash = `#/${encodeURIComponent(state.cluster.name)}/${page}${query ? "?" + query : ""}`;
}

async function route() {
  const { cluster, page, query } = parseHash();
  const c = state.config.clusters.find((x) => x.name === cluster) || state.config.clusters[0];
  if (!PAGES[page] || c.name !== cluster) { state.cluster = c; return go(PAGES[page] ? page : "overview"); }
  state.timers.forEach(clearInterval);
  state.timers = [];
  const changedCluster = state.cluster?.name !== c.name;
  state.cluster = c;
  state.page = page;
  $("#cluster").value = c.name;
  $("#cluster-ro").hidden = !c.read_only;
  $$("#nav a[data-page]").forEach((a) => {
    a.href = `#/${encodeURIComponent(c.name)}/${a.dataset.page}`;
    a.classList.toggle("active", a.dataset.page === page);
  });
  document.title = `${PAGES[page].title} · ${c.name} · esadmin`;
  if (changedCluster) { refreshHealthPill(); refreshWhoami(); }
  main().innerHTML = `<div class="loading">Loading…</div>`;
  try {
    await PAGES[page].render(main(), query);
  } catch (e) {
    main().innerHTML = `<div class="page-head"><h1>${esc(PAGES[page].title)}</h1></div><div class="err-box">${esc(e.message)}</div>`;
  }
}

// ---------------------------------------------------------------- who am I

const ROLE_HELP = {
  admin: "everything the Elasticsearch account allows",
  operator: "read everything, cancel tasks, refresh / flush / clear cache, retry failed shards",
  viewer: "read only: look and search, change nothing",
};

// esAccount asks Elasticsearch who esadmin is logged in as on this cluster.
// security: "on", "off" (security disabled) or "error" (anything else).
async function esAccount(cluster) {
  const r = await raw("GET", `/api/clusters/${encodeURIComponent(cluster)}/es/_security/_authenticate`);
  if (r.ok) return { security: "on", me: r.data };
  const why = new ApiError(r.status, r.data).message;
  return { security: /security.*(must be|is not) .*enabled|security is disabled|xpack\.security\.enabled/i.test(why) ? "off" : "error", why };
}

async function refreshWhoami() {
  const name = state.cluster.name;
  const ui = state.config.user;
  $("#whoami-name").textContent = ui || "…";
  $("#whoami-sub").textContent = ui ? `· ${role()}` : "";
  const a = await esAccount(name).catch((e) => ({ security: "error", why: e.message }));
  if (state.cluster.name !== name) return; // user switched cluster meanwhile
  state.esAccount = a;
  const es = a.security === "on" ? a.me.username : a.security === "off" ? "no ES security" : "ES user unknown";
  if (ui) {
    $("#whoami-sub").textContent = `· ${role()} · ES: ${es}`;
  } else {
    $("#whoami-name").textContent = es;
    $("#whoami-sub").textContent = "";
  }
  $("#whoami").title = "Click to see roles, role mappings and privileges";
}

// What each esadmin feature needs from Elasticsearch, checked with
// _has_privileges against all indices ("*").
const FEATURE_CHECKS = [
  { what: "Overview, nodes, shards, tasks, cluster settings (view)", cluster: ["monitor"] },
  { what: "Index list, sizes and stats", index: ["monitor"] },
  { what: "Mappings and index settings", index: ["view_index_metadata"] },
  { what: "Search page and read requests in the console", index: ["read"] },
  { what: "List snapshots and repositories", cluster: ["monitor_snapshot"] },
  { what: "Cancel tasks", cluster: ["cancel_task"] },
  { what: "Refresh and flush indices", index: ["maintenance"] },
  { what: "Create, close, open indices, clear caches, change index settings", index: ["manage"] },
  { what: "Delete indices", index: ["delete_index"] },
  { what: "Write documents (console, bulk)", index: ["write"] },
  { what: "Take snapshots", cluster: ["create_snapshot"] },
  { what: "Change cluster settings, reroute shards", cluster: ["manage"] },
  { what: "Everything, including users and roles", cluster: ["all"] },
];

async function featureCheck() {
  const cluster = [...new Set(FEATURE_CHECKS.flatMap((f) => f.cluster || []))];
  const index = [...new Set(FEATURE_CHECKS.flatMap((f) => f.index || []))];
  const ask = (cl) => es("POST", "_security/user/_has_privileges", { cluster: cl, index: [{ names: ["*"], privileges: index }] });
  let r;
  try { r = await ask(cluster); } catch (e) {
    // Older versions do not know every privilege name: retry with the
    // ones that have existed for a long time.
    r = await ask(cluster.filter((c) => ["monitor", "manage", "create_snapshot", "all"].includes(c)));
  }
  const has = (f) => {
    const vals = [...(f.cluster || []).map((c) => r.cluster?.[c]), ...(f.index || []).map((i) => r.index?.["*"]?.[i])];
    return vals.some((v) => v === undefined) ? null : vals.every(Boolean);
  };
  return FEATURE_CHECKS.map((f) => ({ ...f, ok: has(f) }));
}

const chips = (xs) => (xs?.length ? xs.map((x) => `<span class="chip">${esc(x)}</span>`).join(" ") : `<span class="muted">none</span>`);
const deny = (e) => `<p class="muted small">Not shown: ${esc(e.message)}. Reading this needs the <code>read_security</code> cluster privilege (or <code>manage_security</code>).</p>`;

// A role mapping applies to us when it grants one of our roles. ES does not
// say which mapping matched, so this is "mappings that grant your roles".
function mappingsFor(all, myRoles) {
  return Object.entries(all || {}).filter(([, m]) => (m.roles || []).some((x) => myRoles.includes(x)) || (m.role_templates || []).length);
}

async function showWhoami() {
  const c = state.cluster;
  const ui = state.config.user;
  let body = `<h4>esadmin</h4><dl class="kv">`;
  body += ui
    ? `<dt>Signed in as</dt><dd><b>${esc(ui)}</b></dd><dt>esadmin role</dt><dd><span class="chip">${esc(role())}</span> ${esc(ROLE_HELP[role()] || "")}</dd>`
    : `<dt>Signed in as</dt><dd>nobody (no esadmin login configured; local use only)</dd><dt>esadmin role</dt><dd><span class="chip">admin</span> ${esc(ROLE_HELP.admin)}</dd>`;
  if (c.read_only) body += `<dt>This cluster</dt><dd><span class="pill pill-ro">read-only</span> changes are refused whatever the role</dd>`;
  body += `</dl><p class="muted small">esadmin can never do more than the Elasticsearch account below allows. Its own role only narrows that down.</p>`;
  body += `<h4>Elasticsearch account on ${esc(c.name)}</h4><div id="who-es"><div class="loading">Loading…</div></div>`;
  modal({ title: "Who am I", body, buttons: [{ label: "Close" }] });

  const box = $("#who-es");
  const a = await esAccount(c.name).catch((e) => ({ security: "error", why: e.message }));
  if (a.security === "off") {
    box.innerHTML = `<p>Security is <b>disabled</b> on this cluster, so there are no users or roles: anyone who reaches it can do anything. Protect it with <code>xpack.security.enabled: true</code>.</p>`;
    return;
  }
  if (a.security === "error") { box.innerHTML = `<p class="err-box">Could not ask Elasticsearch who we are: ${esc(a.why)}</p>`; return; }
  const me = a.me;
  const realm = me.authentication_realm || {};
  const myRoles = me.roles || [];
  let h = `<dl class="kv">
    <dt>User</dt><dd><b>${esc(me.username)}</b>${me.full_name ? " · " + esc(me.full_name) : ""}</dd>
    <dt>Logged in via</dt><dd>${me.api_key ? `API key <b>${esc(me.api_key.name || me.api_key.id)}</b> · ` : me.authentication_type && me.authentication_type !== "realm" ? esc(me.authentication_type) + " · " : ""}realm <code>${esc(realm.name)}</code> (${esc(realm.type)})</dd>
    <dt>Roles</dt><dd>${chips(myRoles)}</dd>
  </dl>`;
  h += `<h4>What this Elasticsearch account allows in esadmin</h4><div id="who-feat"><div class="loading">Checking…</div></div>`;
  h += `<h4>Effective privileges</h4><div id="who-priv"><div class="loading">Loading…</div></div>`;
  h += `<h4>Role mappings that grant these roles</h4><div id="who-map"><div class="loading">Loading…</div></div>`;
  h += `<h4>Role definitions</h4><div id="who-roles"><div class="loading">Loading…</div></div>`;
  box.innerHTML = h;

  featureCheck().then((rows) => {
    $("#who-feat").innerHTML = `<table class="feat"><tbody>${rows.map((r) => `<tr>
      <td class="${r.ok === true ? "yes" : r.ok === false ? "no" : "muted"}">${r.ok === true ? "✓" : r.ok === false ? "✗" : "?"}</td>
      <td>${esc(r.what)}</td>
      <td class="muted small">${[...(r.cluster || []).map((x) => "cluster: " + x), ...(r.index || []).map((x) => "index *: " + x)].map(esc).join(", ")}</td></tr>`).join("")}</tbody></table>
      <p class="muted small">✓ allowed on all indices · ✗ not allowed (it may still be allowed on some indices, see below) · ? this Elasticsearch version does not know the privilege.</p>`;
  }).catch((e) => { $("#who-feat").innerHTML = `<p class="muted small">Could not check: ${esc(e.message)}</p>`; });

  get("_security/user/_privileges").then((p) => {
    const idx = (p.indices || []).map((i) => `<tr><td>${chips(i.names)}</td><td>${chips(i.privileges)}</td><td class="small muted">${i.field_security || i.query ? "field / document level security" : ""}</td></tr>`).join("");
    $("#who-priv").innerHTML = `<dl class="kv"><dt>Cluster</dt><dd>${chips(p.cluster)}</dd>${p.run_as?.length ? `<dt>Run as</dt><dd>${chips(p.run_as)}</dd>` : ""}</dl>
      <table class="feat"><thead><tr><th>Indices</th><th>Privileges</th><th></th></tr></thead><tbody>${idx || `<tr><td colspan="3" class="muted">no index privileges</td></tr>`}</tbody></table>`;
  }).catch((e) => { $("#who-priv").innerHTML = `<p class="muted small">Could not read: ${esc(e.message)}</p>`; });

  get("_security/role_mapping").then((all) => {
    const ms = mappingsFor(all, myRoles);
    $("#who-map").innerHTML = ms.length
      ? ms.map(([n, m]) => `<details><summary><b>${esc(n)}</b> → ${chips(m.roles || ["(role templates)"])}${m.enabled === false ? ' <span class="muted">(disabled)</span>' : ""}</summary><pre class="json">${jsonHTML(m.rules)}</pre></details>`).join("")
      : `<p class="muted small">None. ${realm.type === "native" || realm.type === "file" || me.api_key ? "This account's roles are assigned directly (native/file user or API key), not through mappings." : "No role mapping grants these roles."}</p>`;
  }).catch((e) => { $("#who-map").innerHTML = deny(e); });

  (myRoles.length ? get(`_security/role/${myRoles.map(encodeURIComponent).join(",")}`) : Promise.resolve({})).then((roles) => {
    const names = Object.keys(roles);
    const missing = myRoles.filter((r) => !names.includes(r));
    $("#who-roles").innerHTML = names.map((n) => `<details><summary><b>${esc(n)}</b> · cluster ${chips(roles[n].cluster)}</summary><pre class="json">${jsonHTML(roles[n])}</pre></details>`).join("")
      + (missing.length ? `<p class="muted small">Not returned: ${missing.map(esc).join(", ")} (built-in roles such as <code>superuser</code> are only listed by recent versions).</p>` : "")
      || `<p class="muted small">No roles.</p>`;
  }).catch((e) => { $("#who-roles").innerHTML = deny(e); });
}

async function refreshHealthPill() {
  const pill = $("#cluster-health");
  try {
    const h = await get("_cluster/health");
    pill.className = "pill " + healthClass(h.status);
    pill.innerHTML = `<span class="dot ${healthClass(h.status)}"></span>${esc(h.status)}`;
  } catch (e) {
    pill.className = "pill red";
    pill.textContent = "unreachable";
  }
}

function pageHead(title, extra = "") {
  return `<div class="page-head"><h1>${esc(title)}</h1><span class="spacer"></span>${extra}</div>`;
}

// ---------------------------------------------------------------- overview

async function renderOverview(el) {
  const [root, health, stats, shards] = await Promise.all([
    get(""), get("_cluster/health"), get("_cluster/stats"),
    get("_cat/shards?format=json&h=index,shard,prirep,state,unassigned.reason,node"),
  ]);
  const heapPct = (100 * stats.nodes.jvm.mem.heap_used_in_bytes) / stats.nodes.jvm.mem.heap_max_in_bytes;
  const fs = stats.nodes.fs;
  const diskPct = fs.total_in_bytes ? 100 * (1 - fs.available_in_bytes / fs.total_in_bytes) : 0;
  const problems = shards.filter((s) => s.state !== "STARTED");
  const hc = healthClass(health.status);
  el.innerHTML = pageHead("Overview", `<button id="ov-refresh">↻ Refresh</button>`) + `
    <div class="grid">
      <div class="card ${hc}"><div class="label">Health</div><div class="value"><span class="dot ${hc}"></span> ${esc(health.status)}</div>
        <div class="sub">${health.active_shards_percent_as_number.toFixed(1)}% shards active</div></div>
      <div class="card"><div class="label">Nodes</div><div class="value">${fmtNum(health.number_of_nodes)}</div>
        <div class="sub">${fmtNum(health.number_of_data_nodes)} data · ${fmtNum(stats.nodes.count.master)} master-eligible</div></div>
      <div class="card"><div class="label">Indices</div><div class="value">${fmtNum(stats.indices.count)}</div>
        <div class="sub">${fmtNum(stats.indices.shards.total)} shards · ${fmtNum(health.active_primary_shards)} primaries</div></div>
      <div class="card"><div class="label">Documents</div><div class="value">${fmtNum(stats.indices.docs.count)}</div>
        <div class="sub">${fmtBytes(stats.indices.store.size_in_bytes)} on disk</div></div>
      <div class="card"><div class="label">Pending tasks</div><div class="value">${fmtNum(health.number_of_pending_tasks)}</div>
        <div class="sub">oldest waiting ${fmtDurMs(health.task_max_waiting_in_queue_millis)}</div></div>
    </div>
    <div class="two-col">
      <div class="panel"><h2>Shards</h2>
        <dl class="kv">
          <dt>Active</dt><dd>${fmtNum(health.active_shards)}</dd>
          <dt>Relocating</dt><dd>${fmtNum(health.relocating_shards)}</dd>
          <dt>Initializing</dt><dd>${fmtNum(health.initializing_shards)}</dd>
          <dt>Unassigned</dt><dd>${health.unassigned_shards ? `<b style="color:var(--red)">${fmtNum(health.unassigned_shards)}</b>` : "0"}</dd>
          <dt>Delayed unassigned</dt><dd>${fmtNum(health.delayed_unassigned_shards)}</dd>
        </dl>
      </div>
      <div class="panel"><h2>Resources</h2>
        <div class="muted small">JVM heap · ${fmtBytes(stats.nodes.jvm.mem.heap_used_in_bytes)} of ${fmtBytes(stats.nodes.jvm.mem.heap_max_in_bytes)}</div>
        ${bar(heapPct, 75, 85, "bigbar")}
        <div class="muted small" style="margin-top:10px">Disk · ${fmtBytes(fs.total_in_bytes - fs.available_in_bytes)} of ${fmtBytes(fs.total_in_bytes)}</div>
        ${bar(diskPct, 85, 90, "bigbar")}
      </div>
    </div>
    <div class="two-col">
      <div class="panel"><h2>Cluster</h2>
        <dl class="kv">
          <dt>Name</dt><dd>${esc(root.cluster_name)}</dd>
          <dt>UUID</dt><dd class="mono">${esc(root.cluster_uuid)}</dd>
          <dt>Version</dt><dd>${esc(root.version.number)} <span class="muted">(Lucene ${esc(root.version.lucene_version)})</span></dd>
          <dt>Node versions</dt><dd>${esc(stats.nodes.versions.join(", "))}</dd>
          <dt>Answered by</dt><dd>${esc(root.name)}</dd>
          <dt>Hosts</dt><dd class="mono">${state.cluster.hosts.map(esc).join("<br>")}</dd>
        </dl>
      </div>
      <div class="panel"><h2>Shards needing attention</h2>
        ${problems.length ? `<table><thead><tr><th>Index</th><th>Shard</th><th>State</th><th>Reason</th></tr></thead><tbody>${problems.slice(0, 20).map((s) => `
          <tr><td>${esc(s.index)}</td><td>${esc(s.shard)} ${s.prirep === "p" ? "primary" : "replica"}</td>
          <td><span class="pill ${s.state === "UNASSIGNED" ? "red" : "yellow"}">${esc(s.state)}</span></td><td class="mono">${esc(s["unassigned.reason"] || "")}</td></tr>`).join("")}</tbody></table>
          <div style="margin-top:10px"><button id="ov-explain">Explain allocation…</button></div>`
          : `<div class="muted">All shards are started. 👍</div>`}
      </div>
    </div>`;
  $("#ov-refresh").onclick = () => { refreshHealthPill(); route(); };
  const ex = $("#ov-explain");
  if (ex) ex.onclick = async () => {
    try { showJSON("Allocation explain", await es("GET", "_cluster/allocation/explain")); } catch (e) { toast(e.message, true); }
  };
}

// Auto-refresh picker for the Nodes and Shards pages: off, 5s, 10s, 30s, 60s, 5m.
// The default comes from the YAML config (refresh.nodes / refresh.shards);
// a choice made in the UI is kept until the page is reloaded.
const REFRESH_CHOICES = [0, 5, 10, 30, 60, 300];
const pageRefresh = {};
function refreshControl(page) {
  if (!(page in pageRefresh)) {
    const def = Number(state.config[`${page}_refresh_seconds`]) || 0;
    pageRefresh[page] = REFRESH_CHOICES.includes(def) ? def : 0;
  }
  const v = pageRefresh[page];
  return `<label class="check">auto-refresh <select id="${page}-every">${REFRESH_CHOICES.map((s) =>
    `<option value="${s}" ${s === v ? "selected" : ""}>${s === 0 ? "off" : s < 60 ? s + "s" : s === 60 ? "60s" : s / 60 + "m"}</option>`).join("")}</select></label>`;
}
// Call after the page HTML is in place. reload() is awaited; ticks never overlap.
function startAutoRefresh(page, reload) {
  let last = Date.now(), busy = false;
  $(`#${page}-every`).onchange = (e) => { pageRefresh[page] = Number(e.target.value); last = Date.now(); };
  every(1000, async () => {
    const secs = pageRefresh[page];
    if (!secs || busy || Date.now() - last < secs * 1000) return;
    busy = true;
    try { await reload(); } catch (_) { /* the next tick tries again */ }
    finally { busy = false; last = Date.now(); }
  });
}

// ---------------------------------------------------------------- nodes

async function renderNodes(el) {
  const draw = async () => {
    const rows = await get("_cat/nodes?format=json&bytes=b&full_id=false&h=id,name,ip,node.role,master,heap.percent,heap.max,ram.percent,cpu,load_1m,load_5m,load_15m,disk.used_percent,disk.used,disk.total,version,uptime,jdk");
    rows.forEach((r) => { for (const k of ["heap.percent", "ram.percent", "cpu", "load_1m", "disk.used_percent", "disk.total", "heap.max"]) r[k] = Number(r[k]); });
    renderTable($("#nodes-table"), [
      { key: "name", label: "Name", html: (r) => `${r.master === "*" ? `<span title="elected master">★</span> ` : ""}<b>${esc(r.name)}</b>` },
      { key: "node.role", label: "Roles", html: (r) => `<span class="mono" title="${esc(roleNames(r["node.role"]))}">${esc(r["node.role"])}</span>` },
      { key: "ip", label: "IP", html: (r) => `<span class="mono">${esc(r.ip)}</span>` },
      { key: "heap.percent", label: "Heap", num: true, html: (r) => bar(r["heap.percent"], 75, 85) + `<div class="muted small">of ${fmtBytes(r["heap.max"])}</div>` },
      { key: "ram.percent", label: "RAM", num: true, html: (r) => bar(r["ram.percent"], 101, 101) },
      { key: "cpu", label: "CPU", num: true, html: (r) => bar(r.cpu, 70, 90) },
      { key: "load_1m", label: "Load 1/5/15", num: true, html: (r) => `<span class="nowrap">${esc(r.load_1m)} / ${esc(r.load_5m)} / ${esc(r.load_15m)}</span>` },
      { key: "disk.used_percent", label: "Disk", num: true, html: (r) => bar(r["disk.used_percent"], 85, 90) + `<div class="muted small">of ${fmtBytes(r["disk.total"])}</div>` },
      { key: "version", label: "Version" },
      { key: "uptime", label: "Uptime" },
    ], rows, { sortKey: "name" });
    $("#nodes-updated").textContent = "updated " + new Date().toLocaleTimeString();
  };
  el.innerHTML = pageHead("Nodes", `<span class="muted small" id="nodes-updated"></span>${refreshControl("nodes")}<button id="nodes-refresh">↻ Refresh</button>`) +
    `<div id="nodes-table"></div><p class="muted small">Roles: c cold · d data · h hot · i ingest · l ml · m master · r remote client · s content · t transform · w warm. Disk bars turn yellow at 85% and red at 90% (default low/high watermarks).</p>`;
  $("#nodes-refresh").onclick = draw;
  await draw();
  startAutoRefresh("nodes", draw);
}

function roleNames(r) {
  const m = { c: "data_cold", d: "data", f: "data_frozen", h: "data_hot", i: "ingest", l: "ml", m: "master", r: "remote_cluster_client", s: "data_content", t: "transform", v: "voting_only", w: "data_warm" };
  return [...(r || "")].map((c) => m[c] || c).join(", ");
}

// ---------------------------------------------------------------- indices

async function renderIndices(el, query) {
  el.innerHTML = pageHead("Indices", `<button id="idx-refresh">↻ Refresh</button><button class="primary" id="idx-create" ${readOnly() ? "disabled" : ""}>+ Create index</button>`) + `
    <div class="toolbar">
      <input type="search" id="idx-filter" placeholder="Filter by name or alias…" value="${esc(query.get("q") || "")}">
      <label class="check"><input type="checkbox" id="idx-hidden"> show hidden (.system) indices</label>
      <span class="spacer"></span><span class="muted small" id="idx-count"></span>
    </div><div id="idx-table"></div>`;
  let rows = [];
  const draw = () => {
    const f = $("#idx-filter").value.trim().toLowerCase();
    const hidden = $("#idx-hidden").checked;
    const vis = rows.filter((r) => (hidden || !r.index.startsWith(".")) && (!f || r.index.toLowerCase().includes(f) || r.aliases.some((a) => a.includes(f))));
    $("#idx-count").textContent = `${vis.length} of ${rows.length} indices`;
    const ro = readOnly() ? "disabled" : "";
    renderTable($("#idx-table"), [
      { key: "health", label: "", html: (r) => `<span class="dot ${healthClass(r.health)}" title="${esc(r.health || "closed")}"></span>` },
      { key: "index", label: "Index", html: (r) => `<a href="#" data-info="${esc(r.index)}"><b>${esc(r.index)}</b></a>${r.aliases.map((a) => `<span class="badge">${esc(a)}</span>`).join("")}` },
      { key: "status", label: "Status", html: (r) => (r.status === "open" ? "open" : `<span class="pill yellow">${esc(r.status)}</span>`) },
      { key: "pri", label: "Pri", num: true, sort: (r) => +r.pri },
      { key: "rep", label: "Rep", num: true, sort: (r) => +r.rep },
      { key: "docs.count", label: "Docs", num: true, sort: (r) => +r["docs.count"] || 0, html: (r) => fmtNum(r["docs.count"]) },
      { key: "docs.deleted", label: "Deleted", num: true, sort: (r) => +r["docs.deleted"] || 0, html: (r) => fmtNum(r["docs.deleted"]) },
      { key: "store.size", label: "Size", num: true, sort: (r) => +r["store.size"] || 0, html: (r) => fmtBytes(r["store.size"]) },
      { key: "pri.store.size", label: "Pri size", num: true, sort: (r) => +r["pri.store.size"] || 0, html: (r) => fmtBytes(r["pri.store.size"]) },
      { key: "creation.date", label: "Created", sort: (r) => +r["creation.date"], html: (r) => `<span class="nowrap small">${esc((r["creation.date.string"] || "").slice(0, 10))}</span>` },
      { key: "_a", label: "", nosort: true, cls: "actions", html: (r) => `
          <select data-op="${esc(r.index)}" ${ro} title="Index operations">
            <option value="">Actions…</option>
            ${r.status === "open" ? `<option value="refresh">Refresh</option><option value="flush">Flush</option><option value="forcemerge">Force merge</option><option value="cache">Clear cache</option><option value="replicas">Set replicas…</option><option value="close">Close</option>` : `<option value="open">Open</option>`}
          </select>
          <button class="danger sm" data-del="${esc(r.index)}" ${ro}>Delete</button>` },
    ], vis, { sortKey: "index", empty: "No indices match", onRender: bind });
  };
  const bind = () => {
    $$("[data-info]").forEach((a) => (a.onclick = (e) => { e.preventDefault(); indexInfo(a.dataset.info); }));
    $$("[data-del]").forEach((b) => (b.onclick = () => deleteIndex(b.dataset.del, load)));
    $$("[data-op]").forEach((s) => (s.onchange = () => { const op = s.value; s.value = ""; indexOp(s.dataset.op, op, load); }));
  };
  const load = async () => {
    const [idx, aliases] = await Promise.all([
      get("_cat/indices?format=json&bytes=b&expand_wildcards=all&h=health,status,index,uuid,pri,rep,docs.count,docs.deleted,store.size,pri.store.size,creation.date,creation.date.string"),
      get("_cat/aliases?format=json&h=alias,index,is_write_index").catch(() => []),
    ]);
    const byIdx = {};
    aliases.forEach((a) => (byIdx[a.index] = byIdx[a.index] || []).push(a.alias));
    idx.forEach((r) => (r.aliases = byIdx[r.index] || []));
    rows = idx;
    draw();
  };
  $("#idx-filter").oninput = draw;
  $("#idx-hidden").onchange = draw;
  $("#idx-refresh").onclick = load;
  $("#idx-create").onclick = () => createIndex(load);
  await load();
}

async function indexInfo(name) {
  const tabs = { Settings: `${name}/_settings`, Mappings: `${name}/_mapping`, Stats: `${name}/_stats`, Aliases: `${name}/_alias` };
  const body = `<div class="tabs">${Object.keys(tabs).map((t, i) => `<button data-tab="${t}" class="${i ? "" : "on"}">${t}</button>`).join("")}</div><div id="info-body" class="loading">Loading…</div>`;
  const p = modal({ title: name, body, buttons: [{ label: "Flattened mapping", onClick: () => { go("mappings", "index=" + encodeURIComponent(name)); } }, { label: "Search this index", cls: "", onClick: () => { go("search", "index=" + encodeURIComponent(name)); } }, { label: "Close" }] });
  const show = async (t) => {
    $$("[data-tab]").forEach((b) => b.classList.toggle("on", b.dataset.tab === t));
    const box = $("#info-body");
    box.className = "loading"; box.textContent = "Loading…";
    try { const v = await get(tabs[t]); box.className = ""; box.innerHTML = `<pre class="json">${jsonHTML(v)}</pre>`; }
    catch (e) { box.className = "err-box"; box.textContent = e.message; }
  };
  $$("[data-tab]").forEach((b) => (b.onclick = () => show(b.dataset.tab)));
  show("Settings");
  return p;
}

async function createIndex(reload) {
  let created = false;
  await modal({
    title: "Create index",
    body: `<div class="form-row"><label>Name</label><input type="text" id="ci-name" placeholder="my-index"></div>
      <div style="display:flex;gap:12px"><div class="form-row"><label>Primary shards</label><input type="number" id="ci-shards" value="1" min="1"></div>
      <div class="form-row"><label>Replicas</label><input type="number" id="ci-reps" value="1" min="0"></div></div>
      <div class="form-row"><label>Mappings (optional JSON)</label><textarea id="ci-map" rows="6" placeholder='{"properties": {"title": {"type": "text"}}}'></textarea></div>`,
    buttons: [{ label: "Cancel" }, { label: "Create", cls: "primary", onClick: async () => {
      const name = $("#ci-name").value.trim();
      if (!name) { toast("Name is required", true); return false; }
      const body = { settings: { number_of_shards: +$("#ci-shards").value, number_of_replicas: +$("#ci-reps").value } };
      const mp = $("#ci-map").value.trim();
      if (mp) { try { body.mappings = JSON.parse(mp); } catch (e) { toast("Mappings: " + e.message, true); return false; } }
      try { await es("PUT", encodeURIComponent(name), body); created = true; toast(`Index ${name} created`); }
      catch (e) { toast(e.message, true); return false; }
    } }],
  });
  if (created) reload();
}

async function deleteIndex(name, reload) {
  const ok = await modal({
    title: "Delete index",
    body: `<p>This permanently deletes <b>${esc(name)}</b> and all of its documents.</p>
      <div class="form-row"><label>Type the index name to confirm</label><input type="text" id="del-confirm" autocomplete="off"></div>`,
    buttons: [{ label: "Cancel", value: false }, { label: "Delete", value: true, cls: "danger solid", onClick: () => {
      if ($("#del-confirm").value !== name) { toast("Name does not match", true); return false; }
    } }],
  });
  if (!ok) return;
  try { await es("DELETE", encodeURIComponent(name)); toast(`Deleted ${name}`); reload(); } catch (e) { toast(e.message, true); }
}

async function indexOp(name, op, reload) {
  const n = encodeURIComponent(name);
  const ops = {
    refresh: ["POST", `${n}/_refresh`], flush: ["POST", `${n}/_flush`], cache: ["POST", `${n}/_cache/clear`],
    forcemerge: ["POST", `${n}/_forcemerge?max_num_segments=1&wait_for_completion=false`],
    close: ["POST", `${n}/_close`], open: ["POST", `${n}/_open`],
  };
  if (!op) return;
  if (op === "replicas") {
    const v = prompt(`Number of replicas for ${name}:`, "1");
    if (v === null) return;
    try { await es("PUT", `${n}/_settings`, { index: { number_of_replicas: Number(v) } }); toast(`${name}: replicas set to ${v}`); reload(); } catch (e) { toast(e.message, true); }
    return;
  }
  if (op === "close" || op === "forcemerge") {
    const msg = op === "close" ? `Close <b>${esc(name)}</b>? It will stop accepting reads and writes.` : `Force merge <b>${esc(name)}</b> down to 1 segment? This is I/O heavy; it runs as a background task you can watch on the Tasks page.`;
    if (!(await confirmDialog(op === "close" ? "Close index" : "Force merge", `<p>${msg}</p>`, op === "close" ? "Close" : "Force merge", op === "close"))) return;
  }
  try {
    const r = await es(...ops[op]);
    toast(`${name}: ${op} ${r?.task ? "started as task " + r.task : "done"}`);
    if (op === "close" || op === "open") reload();
  } catch (e) { toast(e.message, true); }
}

// ---------------------------------------------------------------- mappings (flattened)

// flattenMapping turns one index's "mappings" object into rows with dotted
// paths. Object and nested containers get their own row, multi-fields
// (fields: {...}) become path.sub rows, runtime fields are included.
function flattenMapping(mappings) {
  const rows = [];
  const props = (def) => {
    const out = {};
    for (const [k, v] of Object.entries(def)) if (!["type", "properties", "fields"].includes(k)) out[k] = v;
    return out;
  };
  const walk = (properties, prefix, depth, inNested) => {
    for (const [name, def] of Object.entries(properties || {})) {
      const path = prefix ? `${prefix}.${name}` : name;
      const type = def.type || "object";
      const kind = type === "nested" ? "nested" : type === "object" ? "object" : "field";
      rows.push({ path, name, type, kind, depth, inNested, props: props(def) });
      if (def.properties) walk(def.properties, path, depth + 1, inNested || type === "nested");
      for (const [sub, sdef] of Object.entries(def.fields || {})) {
        rows.push({ path: `${path}.${sub}`, name: sub, type: sdef.type || "object", kind: "multi", multiOf: path, depth: depth + 1, inNested, props: props(sdef) });
      }
    }
  };
  walk(mappings?.properties, "", 0, false);
  for (const [name, def] of Object.entries(mappings?.runtime || {})) {
    const p = props(def);
    if (p.script && typeof p.script === "object") p.script = p.script.source;
    rows.push({ path: name, name, type: def.type, kind: "runtime", depth: 0, props: p });
  }
  return rows;
}

const TYPE_CLASS = {
  text: "t-text", match_only_text: "t-text", search_as_you_type: "t-text", completion: "t-text",
  keyword: "t-kw", constant_keyword: "t-kw", wildcard: "t-kw", flattened: "t-kw",
  long: "t-num", integer: "t-num", short: "t-num", byte: "t-num", double: "t-num", float: "t-num", half_float: "t-num", scaled_float: "t-num", unsigned_long: "t-num",
  date: "t-date", date_nanos: "t-date", boolean: "t-bool", ip: "t-geo", geo_point: "t-geo", geo_shape: "t-geo", shape: "t-geo",
  object: "t-obj", nested: "t-obj", dense_vector: "t-vec", sparse_vector: "t-vec",
};

async function renderMappings(el, query) {
  const [idx, aliases] = await Promise.all([get("_cat/indices?format=json&h=index,status"), get("_cat/aliases?format=json&h=alias").catch(() => [])]);
  const names = idx.map((i) => i.index).sort();
  // Suggest the obvious patterns (logs-app-2026.11.20 -> logs-app-*).
  const patterns = [...new Set(names.map((n) => n.replace(/[-_.]?\d{4}([.\-]\d{2}){0,2}$/, "")).filter((b, i, a) => b && names.filter((n) => n.startsWith(b)).length > 1).map((b) => b + "-*"))];
  const options = [...new Set([...aliases.map((a) => a.alias), ...patterns, ...names])];
  const initial = query.get("index") || names.find((n) => !n.startsWith(".")) || names[0] || "";
  el.innerHTML = pageHead("Mappings", `<button id="m-csv">⤓ CSV</button><button id="m-raw">{ } Raw JSON</button>`) + `
    <div class="toolbar">
      <input type="text" id="m-index" list="m-list" value="${esc(initial)}" placeholder="index, alias or pattern (logs-*)" style="min-width:280px">
      <datalist id="m-list">${options.map((o) => `<option value="${esc(o)}">`).join("")}</datalist>
      <button class="primary" id="m-load">Load</button>
      <input type="search" id="m-filter" placeholder="Filter field path…">
      <select id="m-type"><option value="">All types</option></select>
      <label class="check"><input type="checkbox" id="m-objects" checked> objects</label>
      <label class="check"><input type="checkbox" id="m-multi" checked> multi-fields</label>
      <label class="check"><input type="checkbox" id="m-conflicts"> only conflicts</label>
    </div>
    <div class="top-head" id="m-summary"></div>
    <div id="m-table"></div>
    <p class="muted small">One row per field, with its full dotted path. Object and nested rows are containers. A multi-field (for example <code>service.keyword</code>) is indexed from its parent's value. When you load a pattern or alias, a field whose type differs between indices is flagged as a <b>conflict</b>: queries and aggregations on it can fail or behave differently per index.</p>`;

  let raw = {}, merged = [], current = initial;

  const load = async () => {
    current = $("#m-index").value.trim();
    if (!current) return;
    history.replaceState(null, "", `#/${encodeURIComponent(state.cluster.name)}/mappings?index=${encodeURIComponent(current)}`);
    $("#m-table").innerHTML = `<div class="loading">Loading…</div>`;
    try {
      raw = await get(`${encodeURIComponent(current)}/_mapping`);
    } catch (e) {
      $("#m-summary").innerHTML = "";
      $("#m-table").innerHTML = `<div class="err-box">${esc(e.message)}</div>`;
      return;
    }
    let limits = {};
    try {
      const st = await get(`${encodeURIComponent(current)}/_settings?include_defaults=true&filter_path=*.settings.index.mapping.total_fields.limit,*.defaults.index.mapping.total_fields.limit`);
      for (const [i, v] of Object.entries(st || {})) limits[i] = Number(v?.settings?.index?.mapping?.total_fields?.limit ?? v?.defaults?.index?.mapping?.total_fields?.limit) || 1000;
    } catch (_) { /* default below */ }

    // Merge every index's flattened rows by path.
    const indices = Object.keys(raw).sort();
    const byPath = new Map();
    const perIndexCount = {};
    for (const i of indices) {
      const rows = flattenMapping(raw[i].mappings);
      perIndexCount[i] = rows.length;
      for (const r of rows) {
        let m = byPath.get(r.path);
        if (!m) { m = { ...r, types: {}, indices: [] }; byPath.set(r.path, m); }
        (m.types[r.type] = m.types[r.type] || []).push(i);
        m.indices.push(i);
      }
    }
    merged = [...byPath.values()].sort((a, b) => a.path.localeCompare(b.path));
    merged.forEach((m) => (m.conflict = Object.keys(m.types).length > 1));

    const types = [...new Set(merged.flatMap((m) => Object.keys(m.types)))].sort();
    $("#m-type").innerHTML = `<option value="">All types</option>` + types.map((t) => `<option>${esc(t)}</option>`).join("");

    const count = (k) => merged.filter((m) => m.kind === k).length;
    const conflicts = merged.filter((m) => m.conflict).length;
    const biggest = indices.reduce((a, b) => (perIndexCount[b] > (perIndexCount[a] ?? -1) ? b : a), indices[0]);
    const limit = limits[biggest] || 1000;
    const pct = (100 * (perIndexCount[biggest] || 0)) / limit;
    $("#m-summary").innerHTML = `
      <div class="card"><div class="label">Indices</div><div class="value">${indices.length}</div><div class="sub trunc" title="${esc(indices.join(", "))}">${esc(indices.slice(0, 3).join(", "))}${indices.length > 3 ? "…" : ""}</div></div>
      <div class="card"><div class="label">Leaf fields</div><div class="value">${count("field")}</div><div class="sub">${count("multi")} multi-fields · ${count("runtime")} runtime</div></div>
      <div class="card"><div class="label">Objects / nested</div><div class="value">${count("object")} / ${count("nested")}</div><div class="sub">containers</div></div>
      <div class="card ${conflicts ? "red" : ""}"><div class="label">Type conflicts</div><div class="value" ${conflicts ? 'style="color:var(--red)"' : ""}>${conflicts}</div><div class="sub">across matched indices</div></div>
      <div class="card"><div class="label">Field limit</div><div class="value">${perIndexCount[biggest] || 0} <span class="muted" style="font-size:14px">/ ${limit}</span></div>
        ${bar(pct, 70, 90)}<div class="sub">total_fields.limit${indices.length > 1 ? " · largest index: " + esc(biggest) : ""}</div></div>`;
    draw();
  };

  const draw = () => {
    const f = $("#m-filter").value.trim().toLowerCase();
    const t = $("#m-type").value;
    const showObj = $("#m-objects").checked, showMulti = $("#m-multi").checked, onlyConf = $("#m-conflicts").checked;
    const total = Object.keys(raw).length;
    const rows = merged.filter((m) => (!f || m.path.toLowerCase().includes(f)) && (!t || m.types[t]) &&
      (showObj || (m.kind !== "object" && m.kind !== "nested")) && (showMulti || m.kind !== "multi") && (!onlyConf || m.conflict));
    const cols = [
      { key: "path", label: "Field path", html: (m) => {
        const pre = m.path.slice(0, m.path.length - m.name.length);
        return `<span class="mono nowrap"><span class="muted">${esc(pre)}</span><b>${esc(m.name)}</b></span>` +
          (m.kind === "multi" ? `<span class="badge" title="multi-field of ${esc(m.multiOf)}">multi-field</span>` : "") +
          (m.kind === "runtime" ? `<span class="badge">runtime</span>` : "") +
          (m.inNested ? `<span class="badge" title="inside a nested object: query with a nested query">in nested</span>` : "");
      } },
      { key: "type", label: "Type", sort: (m) => Object.keys(m.types).join(","), html: (m) => Object.keys(m.types).map((ty) =>
          `<span class="tpill ${TYPE_CLASS[ty] || ""}" ${m.conflict ? `title="${esc(m.types[ty].join(", "))}"` : ""}>${esc(ty)}${m.conflict ? ` <span class="small">×${m.types[ty].length}</span>` : ""}</span>`).join(" ") +
          (m.conflict ? `<span class="badge warn" style="background:var(--red-soft);color:var(--red)">conflict</span>` : "") },
      { key: "props", label: "Properties", nosort: true, html: (m) => Object.entries(m.props).map(([k, v]) =>
          `<span class="chip"><span class="muted">${esc(k)}</span>=${esc(typeof v === "object" ? JSON.stringify(v) : v)}</span>`).join("") },
    ];
    if (total > 1) cols.push({ key: "indices", label: "In indices", num: true, sort: (m) => m.indices.length,
      html: (m) => `<span title="${esc(m.indices.join(", "))}" ${m.indices.length < total ? 'style="color:var(--yellow);font-weight:600"' : ""}>${m.indices.length}/${total}</span>` });
    renderTable($("#m-table"), cols, rows, { sortKey: "path", empty: "No fields match" });
  };

  $("#m-load").onclick = load;
  $("#m-index").onkeydown = (e) => { if (e.key === "Enter") load(); };
  $("#m-index").onchange = load;
  ["#m-filter"].forEach((s) => ($(s).oninput = draw));
  ["#m-type", "#m-objects", "#m-multi", "#m-conflicts"].forEach((s) => ($(s).onchange = draw));
  $("#m-raw").onclick = () => showJSON(`${current} mapping`, raw);
  $("#m-csv").onclick = () => {
    const q = (v) => `"${String(v).replace(/"/g, '""')}"`;
    const lines = [["path", "type", "kind", "conflict", "indices", "properties"].join(",")].concat(merged.map((m) =>
      [m.path, Object.keys(m.types).join("|"), m.kind, m.conflict, m.indices.length, JSON.stringify(m.props)].map(q).join(",")));
    const a = document.createElement("a");
    a.href = URL.createObjectURL(new Blob([lines.join("\n")], { type: "text/csv" }));
    a.download = `${current.replace(/[^\w.-]+/g, "_")}-fields.csv`;
    a.click();
    setTimeout(() => URL.revokeObjectURL(a.href), 1000);
  };
  await load();
}

// ---------------------------------------------------------------- shards

async function renderShards(el) {
  el.innerHTML = pageHead("Shards", `<span class="muted small" id="sh-updated"></span>${refreshControl("shards")}<button id="sh-refresh">↻ Refresh</button>`) + `
    <div class="toolbar">
      <input type="search" id="sh-filter" placeholder="Filter indices…">
      <label class="check"><input type="checkbox" id="sh-hidden"> show hidden indices</label>
      <label class="check"><input type="checkbox" id="sh-problems"> only indices with unassigned / moving shards</label>
      <span class="spacer"></span>
      <span class="legend"><span><span class="shard p">0</span> primary</span><span><span class="shard">0</span> replica</span>
        <span><span class="shard UNASSIGNED">0</span> unassigned</span><span><span class="shard INITIALIZING">0</span> initializing</span><span><span class="shard RELOCATING">0</span> relocating</span></span>
    </div><div id="sh-grid"></div>`;
  let shards = [], nodes = [];
  const draw = () => {
    const f = $("#sh-filter").value.trim().toLowerCase();
    const hidden = $("#sh-hidden").checked, problems = $("#sh-problems").checked;
    const byIndex = {};
    for (const s of shards) (byIndex[s.index] = byIndex[s.index] || []).push(s);
    let names = Object.keys(byIndex).sort();
    names = names.filter((n) => (hidden || !n.startsWith(".")) && (!f || n.toLowerCase().includes(f)) && (!problems || byIndex[n].some((s) => s.state !== "STARTED")));
    const hasUnassigned = shards.some((s) => !s.node);
    const cols = [...nodes.map((n) => n.name), ...(hasUnassigned ? [null] : [])];
    const head = `<th>Index</th>${cols.map((c) => {
      if (c === null) return `<th class="node-col" style="color:var(--red)">Unassigned</th>`;
      const n = nodes.find((x) => x.name === c);
      return `<th class="node-col">${esc(c)}<span class="nodesub">${esc(n.ip)} · ${esc(n["node.role"])}</span></th>`;
    }).join("")}`;
    const rows = names.map((name) => {
      const list = byIndex[name];
      const cells = cols.map((c) => {
        const here = list.filter((s) => (s.node || null) === c || (c && s.node && s.node.startsWith(c + " ")))
          .sort((a, b) => a.shard - b.shard || (a.prirep === "p" ? -1 : 1));
        return `<td class="shards-cell" style="text-align:center">${here.map((s) =>
          `<span class="shard ${s.prirep === "p" ? "p" : ""} ${esc(s.state)}" title="${esc(`${name} shard ${s.shard} ${s.prirep === "p" ? "primary" : "replica"} · ${s.state}${s.docs ? " · " + fmtNum(s.docs) + " docs · " + fmtBytes(s.store) : ""}${s["unassigned.reason"] ? " · " + s["unassigned.reason"] : ""}`)}">${esc(s.shard)}</span>`).join("")}</td>`;
      }).join("");
      return `<tr><td class="nowrap"><b>${esc(name)}</b></td>${cells}</tr>`;
    }).join("");
    $("#sh-grid").innerHTML = `<div class="table-wrap"><table><thead><tr>${head}</tr></thead><tbody>${rows || `<tr><td class="empty" colspan="${cols.length + 1}">No indices match</td></tr>`}</tbody></table></div>
      <p class="muted small">${fmtNum(shards.length)} shards on ${nodes.length} nodes. Hover a shard for docs, size and unassigned reason.</p>`;
  };
  const load = async () => {
    [shards, nodes] = await Promise.all([
      get("_cat/shards?format=json&bytes=b&h=index,shard,prirep,state,docs,store,node,unassigned.reason"),
      get("_cat/nodes?format=json&h=name,ip,node.role"),
    ]);
    nodes.sort((a, b) => a.name.localeCompare(b.name, undefined, { numeric: true }));
    shards.forEach((s) => (s.shard = Number(s.shard)));
    draw();
    $("#sh-updated").textContent = "updated " + new Date().toLocaleTimeString();
  };
  $("#sh-filter").oninput = draw;
  $("#sh-hidden").onchange = draw;
  $("#sh-problems").onchange = draw;
  $("#sh-refresh").onclick = load;
  await load();
  startAutoRefresh("shards", load);
}

// ---------------------------------------------------------------- tasks (top-like)

// Task types, by Elasticsearch action name. The first matching rule wins.
const TASK_TYPES = [
  ["reindex", "Reindex / by-query", /reindex|byquery/],
  ["search", "Search & reads", /^indices:data\/read\//],
  ["write", "Bulk & writes", /^indices:data\/write\//],
  ["snapshot", "Snapshot / restore", /^cluster:admin\/(snapshot|restore)|^internal:cluster\/snapshot/],
  ["recovery", "Recovery & replication", /recovery|^internal:index\/shard|^indices:admin\/seq_no|ccr/],
  ["indexadmin", "Index admin (merge, refresh, flush…)", /^indices:admin\//],
  ["clusteradmin", "Cluster admin", /^cluster:admin\/|^internal:cluster\//],
  ["monitor", "Monitoring", /^(cluster|indices):monitor\//],
];
const taskType = (action) => (TASK_TYPES.find(([, , re]) => re.test(action)) || ["other"])[0];
const taskTypeLabel = (k) => (TASK_TYPES.find(([id]) => id === k) || [k, "Other"])[1];
// "indices:data/write/bulk[s][p]" -> "indices:data/write/bulk", so one choice covers the shard-level children.
const baseAction = (a) => a.replace(/\[.*$/, "");
const globRe = (g) => new RegExp("^" + g.split("*").map((x) => x.replace(/[.+?^${}()|[\]\\]/g, "\\$&")).join(".*") + "$", "i");

const tasksUI = {
  collapsed: new Set(),   // task ids the user collapsed
  open: new Set(),        // task ids whose detail row is open
  mode: "tree",
  interval: null,
  paused: false,
  hideMonitor: true,
  filter: "",
  type: "",               // a TASK_TYPES id, "other" or "" for all
  action: "",             // a base action name or "" for all
  sort: { key: "running", dir: -1 },
};

async function renderTasks(el) {
  const ui = tasksUI;
  if (ui.interval === null) ui.interval = state.config.tasks_refresh_seconds || 10;
  const intervals = [0, 2, 5, 10, 30, 60];
  if (!intervals.includes(ui.interval)) intervals.push(ui.interval), intervals.sort((a, b) => a - b);
  el.innerHTML = pageHead("Tasks", `
      <span class="muted small" id="t-updated"></span>
      <label class="check">every <select id="t-interval">${intervals.map((s) => `<option value="${s}" ${s === ui.interval ? "selected" : ""}>${s ? s + "s" : "off"}</option>`).join("")}</select></label>
      <button id="t-pause">${ui.paused ? "▶ Resume" : "❚❚ Pause"}</button>
      <button id="t-refresh">↻ Now</button>`) + `
    <div class="top-head" id="t-summary"></div>
    <div class="refresh-bar"><i id="t-progress"></i></div>
    <div class="tasks-layout">
      <div>
        <div class="toolbar">
          <div class="seg"><button data-mode="tree">Tree</button><button data-mode="flat">Flat</button></div>
          <select id="t-type" title="Task type" style="max-width:230px"></select>
          <select id="t-action" title="Action" style="max-width:240px"></select>
          <input type="search" id="t-filter" placeholder="Text, or a glob like *byquery*" value="${esc(ui.filter)}">
          <label class="check"><input type="checkbox" id="t-hidemon" ${ui.hideMonitor ? "checked" : ""}> hide monitoring tasks</label>
          <button class="sm" id="t-clear" title="Clear all filters">Clear</button>
          <span class="spacer"></span>
          <button class="sm" id="t-expand">Expand all</button><button class="sm" id="t-collapse">Collapse all</button>
        </div>
        <div id="t-table"></div>
      </div>
      <div class="panel" style="padding:12px"><h2>By action</h2><div id="t-actions"></div></div>
    </div>`;

  let data = null, nextAt = 0, inflight = false;
  const allTasks = () => { const out = []; const walk = (ts) => ts.forEach((t) => { out.push(t); walk(t.children || []); }); walk(data?.roots || []); return out; };

  const matches = (t) => {
    const type = taskType(t.action);
    // Choosing the Monitoring type overrides "hide monitoring tasks".
    if (ui.hideMonitor && type === "monitor" && ui.type !== "monitor") return false;
    if (ui.type && type !== ui.type) return false;
    if (ui.action && baseAction(t.action) !== ui.action) return false;
    if (!ui.filter) return true;
    if (ui.filter.includes("*")) return globRe(ui.filter).test(t.action);
    const f = ui.filter.toLowerCase();
    return [t.action, t.description, t.node_name, t.node, t.id].some((v) => (v || "").toLowerCase().includes(f));
  };

  // Fill the Type and Action dropdowns from the tasks in the latest refresh, with counts.
  // A selected type or action that has no tasks right now stays listed (with 0) so the filter survives refreshes.
  const drawFilters = () => {
    const all = allTasks();
    const typeCount = {}, actCount = {};
    all.forEach((t) => {
      const ty = taskType(t.action), ba = baseAction(t.action);
      typeCount[ty] = (typeCount[ty] || 0) + 1;
      if (!ui.type || ui.type === ty) actCount[ba] = (actCount[ba] || 0) + 1;
    });
    const types = [...TASK_TYPES.map(([id]) => id), "other"].filter((k) => typeCount[k] || k === ui.type);
    $("#t-type").innerHTML = `<option value="">All types (${all.length})</option>` +
      types.map((k) => `<option value="${k}" ${k === ui.type ? "selected" : ""}>${esc(taskTypeLabel(k))} (${typeCount[k] || 0})</option>`).join("");
    if (ui.action && !(ui.action in actCount)) actCount[ui.action] = 0;
    const acts = Object.keys(actCount).sort();
    $("#t-action").innerHTML = `<option value="">All actions${ui.type ? " of this type" : ""}</option>` +
      acts.map((a) => `<option value="${esc(a)}" ${a === ui.action ? "selected" : ""}>${esc(a)} (${actCount[a]})</option>`).join("");
    $("#t-hidemon").disabled = ui.type === "monitor";
    $("#t-clear").disabled = !ui.type && !ui.action && !ui.filter;
  };

  // In tree mode keep a task if it or any descendant matches.
  const prune = (ts) => ts.map((t) => {
    const kids = prune(t.children || []);
    if (matches(t) || kids.length) return { ...t, children: kids, _match: matches(t) };
    return null;
  }).filter(Boolean);

  const ageCls = (n) => (n > 600e9 ? "age-crit" : n > 60e9 ? "age-warn" : "");

  const row = (t, depth, guides) => {
    const kids = t.children || [];
    const hasKids = kids.length > 0;
    const isCollapsed = ui.collapsed.has(t.id);
    const indent = ui.mode === "tree" ? `<span class="indent" style="width:${depth * 18}px"></span>` : "";
    const toggle = ui.mode === "tree" ? `<span class="toggle" data-toggle="${esc(t.id)}">${hasKids ? (isCollapsed ? "▸" : "▾") : "·"}</span>` : "";
    const ro = canCancel() ? "" : "disabled";
    let html = `<tr class="task-row ${t.cancelled ? "cancelled" : ""}" data-row="${esc(t.id)}" style="${ui.mode === "tree" && t._match === false ? "opacity:.55" : ""}">
      <td class="tree-cell">${indent}${toggle}<span class="task-action">${esc(t.action)}</span>
        ${hasKids ? `<span class="badge" title="direct children / all descendants">${kids.length}${t.descendants > kids.length ? "/" + t.descendants : ""}</span>` : ""}
        ${t.parent_missing ? `<span class="badge warn" title="parent ${esc(t.parent_task_id)} not in this list">orphan</span>` : ""}
        ${t.cancelled ? `<span class="badge warn">cancelling</span>` : ""}</td>
      <td class="nowrap">${esc(t.node_name || t.node)}</td>
      <td class="num nowrap ${ageCls(t.running_time_in_nanos)}">${fmtNanos(t.running_time_in_nanos)}</td>
      <td class="nowrap small muted">${fmtClock(t.start_time_in_millis)}</td>
      <td class="trunc small" title="${esc(t.description)}">${esc(t.description || "")}</td>
      <td class="mono small nowrap muted">${esc(t.id.split(":").pop())}</td>
      <td class="actions">${t.cancellable && !t.cancelled ? `<button class="danger sm" data-cancel="${esc(t.id)}" ${ro}>Cancel</button>` : ""}</td>
    </tr>`;
    if (ui.open.has(t.id)) {
      html += `<tr class="detail"><td colspan="7"><dl class="kv small">
        <dt>Task id</dt><dd class="mono">${esc(t.id)}</dd>
        <dt>Parent</dt><dd class="mono">${esc(t.parent_task_id || "—")}</dd>
        <dt>Type</dt><dd>${esc(t.type)}</dd><dt>Started</dt><dd>${fmtTime(t.start_time_in_millis)}</dd>
        <dt>Cancellable</dt><dd>${t.cancellable ? "yes" : "no"}</dd>
        ${t.headers && Object.keys(t.headers).length ? `<dt>Headers</dt><dd class="mono">${esc(JSON.stringify(t.headers))}</dd>` : ""}
        ${t.description ? `<dt>Description</dt><dd><pre>${esc(t.description)}</pre></dd>` : ""}
        ${t.status ? `<dt>Status</dt><dd><pre class="json" style="max-height:220px">${jsonHTML(t.status)}</pre></dd>` : ""}
      </dl></td></tr>`;
    }
    if (ui.mode === "tree" && hasKids && !isCollapsed) kids.forEach((k) => (html += row(k, depth + 1)));
    return html;
  };

  const drawTable = () => {
    if (!data) return;
    let list;
    if (ui.mode === "tree") list = prune(data.roots);
    else {
      list = allTasks().filter(matches).map((t) => ({ ...t, children: [] }));
      const k = ui.sort.key, d = ui.sort.dir;
      const v = { running: (t) => t.running_time_in_nanos, action: (t) => t.action, node: (t) => t.node_name || t.node, start: (t) => t.start_time_in_millis }[k];
      list.sort((a, b) => (v(a) > v(b) ? d : v(a) < v(b) ? -d : 0));
    }
    const sortTh = (key, label, cls = "") => {
      if (ui.mode !== "flat") return `<th class="${cls}">${label}</th>`;
      const arrow = ui.sort.key === key ? `<span class="arrow">${ui.sort.dir > 0 ? "▲" : "▼"}</span>` : "";
      return `<th class="sortable ${cls}" data-tsort="${key}">${label}${arrow}</th>`;
    };
    $("#t-table").innerHTML = `<div class="table-wrap"><table><thead><tr>
        ${sortTh("action", ui.mode === "tree" ? "Task tree (parent → child)" : "Action")}${sortTh("node", "Node")}${sortTh("running", "Running", "num")}${sortTh("start", "Started")}
        <th>Description</th><th>#</th><th></th></tr></thead>
      <tbody>${list.length ? list.map((t) => row(t, 0)).join("") : `<tr><td colspan="7" class="empty">No tasks match${ui.type || ui.action || ui.filter ? " the current filters" : ""}</td></tr>`}</tbody></table></div>`;
    $$("[data-tsort]").forEach((th) => (th.onclick = () => {
      const k = th.dataset.tsort;
      ui.sort = { key: k, dir: ui.sort.key === k ? -ui.sort.dir : k === "running" ? -1 : 1 };
      drawTable();
    }));
    $$("[data-toggle]").forEach((s) => (s.onclick = (e) => {
      e.stopPropagation();
      const id = s.dataset.toggle;
      ui.collapsed.has(id) ? ui.collapsed.delete(id) : ui.collapsed.add(id);
      drawTable();
    }));
    $$("[data-row]").forEach((tr) => (tr.onclick = (e) => {
      if (e.target.closest("button")) return;
      const id = tr.dataset.row;
      ui.open.has(id) ? ui.open.delete(id) : ui.open.add(id);
      drawTable();
    }));
    $$("[data-cancel]").forEach((b) => (b.onclick = (e) => { e.stopPropagation(); cancelTask(allTasks().find((t) => t.id === b.dataset.cancel)); }));
    $$("[data-mode]").forEach((b) => b.classList.toggle("on", b.dataset.mode === ui.mode));
  };

  const drawSummary = () => {
    const s = data.summary;
    const longest = allTasks().find((t) => t.id === s.longest_id);
    const nodes = Object.entries(s.by_node).sort((a, b) => b[1] - a[1]);
    $("#t-summary").innerHTML = `
      <div class="card"><div class="label">Running tasks</div><div class="value">${fmtNum(s.total)}</div><div class="sub">${fmtNum(s.roots)} root tasks</div></div>
      <div class="card"><div class="label">Cancellable</div><div class="value">${fmtNum(s.cancellable)}</div><div class="sub">${fmtNum(s.cancelled)} being cancelled</div></div>
      <div class="card"><div class="label">Longest running</div><div class="value ${ageCls(s.longest_nanos)}">${fmtNanos(s.longest_nanos)}</div>
        <div class="sub mono trunc" title="${esc(longest?.action)}">${esc(longest?.action || "–")}</div></div>
      <div class="card"><div class="label">Busiest node</div><div class="value" style="font-size:16px;margin-top:8px">${esc(nodes[0]?.[0] || "–")}</div>
        <div class="sub">${nodes.map(([n, c]) => `${esc(n)}: ${c}`).slice(0, 4).join(" · ")}</div></div>`;
    $("#t-actions").innerHTML = `<table class="actions-table"><thead><tr><th>Action</th><th class="num">#</th><th class="num">Max</th></tr></thead><tbody>
      ${s.by_action.slice(0, 18).map((a) => `<tr style="cursor:pointer" data-af="${esc(a.action)}"><td class="mono small trunc" style="max-width:230px" title="${esc(a.action)}">${esc(a.action)}</td>
        <td class="num">${a.count}</td><td class="num small ${ageCls(a.max_nanos)}">${fmtNanos(a.max_nanos)}</td></tr>`).join("")}
      </tbody></table><p class="muted small">Click an action to filter by it.</p>`;
    $$("[data-af]").forEach((tr) => (tr.onclick = () => { ui.type = taskType(tr.dataset.af); ui.action = baseAction(tr.dataset.af); drawFilters(); drawTable(); }));
    $("#t-updated").textContent = `updated ${fmtClock(data.fetched_at)} (${data.took_ms} ms)`;
  };

  const load = async () => {
    if (inflight) return;
    inflight = true;
    try {
      const r = await raw("GET", `/api/clusters/${encodeURIComponent(state.cluster.name)}/tasks`);
      if (!r.ok) throw new ApiError(r.status, r.data);
      data = r.data;
      drawSummary();
      drawFilters();
      drawTable();
    } catch (e) {
      toast("Tasks: " + e.message, true);
    } finally {
      inflight = false;
      nextAt = Date.now() + ui.interval * 1000;
    }
  };

  async function cancelTask(t) {
    if (!t) return;
    const desc = t.descendants ? `<p>It has <b>${t.descendants}</b> child task(s); Elasticsearch cancels them together with the parent.</p>` : "";
    const ok = await confirmDialog("Cancel task", `<p>Cancel <code>${esc(t.action)}</code> on <b>${esc(t.node_name || t.node)}</b>, running for ${fmtNanos(t.running_time_in_nanos)}?</p>
      ${desc}<pre class="json" style="white-space:pre-wrap">${esc(t.description || t.id)}</pre>`, "Cancel task");
    if (!ok) return;
    const r = await raw("POST", `/api/clusters/${encodeURIComponent(state.cluster.name)}/tasks/${encodeURIComponent(t.id)}/cancel`);
    const nf = r.data?.node_failures?.[0]?.caused_by?.reason || r.data?.task_failures?.[0]?.reason?.reason;
    if (!r.ok || nf) toast("Cancel failed: " + (nf || new ApiError(r.status, r.data).message), true);
    else toast(`Cancelled ${t.id}`);
    load();
  }

  // Controls
  $("#t-interval").onchange = (e) => { ui.interval = Number(e.target.value); nextAt = Date.now() + ui.interval * 1000; };
  $("#t-pause").onclick = (e) => { ui.paused = !ui.paused; e.target.textContent = ui.paused ? "▶ Resume" : "❚❚ Pause"; nextAt = Date.now() + ui.interval * 1000; };
  $("#t-refresh").onclick = load;
  $("#t-filter").oninput = (e) => { ui.filter = e.target.value.trim(); drawTable(); };
  $("#t-hidemon").onchange = (e) => { ui.hideMonitor = e.target.checked; drawTable(); };
  $("#t-type").onchange = (e) => { ui.type = e.target.value; ui.action = ""; drawFilters(); drawTable(); };
  $("#t-action").onchange = (e) => { ui.action = e.target.value; drawFilters(); drawTable(); };
  $("#t-filter").addEventListener("input", () => { $("#t-clear").disabled = !ui.type && !ui.action && !ui.filter; });
  $("#t-clear").onclick = () => { ui.type = ""; ui.action = ""; ui.filter = ""; $("#t-filter").value = ""; drawFilters(); drawTable(); };
  $$("[data-mode]").forEach((b) => (b.onclick = () => { ui.mode = b.dataset.mode; drawTable(); }));
  $("#t-expand").onclick = () => { ui.collapsed.clear(); drawTable(); };
  $("#t-collapse").onclick = () => { allTasks().forEach((t) => t.children?.length && ui.collapsed.add(t.id)); drawTable(); };

  await load();
  // One ticker drives both the countdown bar and the refresh.
  every(200, () => {
    const bar = $("#t-progress");
    if (!bar) return;
    if (!ui.interval || ui.paused) { bar.style.width = "0"; return; }
    const left = Math.max(0, nextAt - Date.now());
    bar.style.width = `${100 - (100 * left) / (ui.interval * 1000)}%`;
    if (left === 0) load();
  });
}

// ---------------------------------------------------------------- search

async function renderSearch(el, query) {
  const [idx, aliases] = await Promise.all([get("_cat/indices?format=json&h=index,status"), get("_cat/aliases?format=json&h=alias").catch(() => [])]);
  const names = [...new Set([...aliases.map((a) => a.alias), ...idx.filter((i) => i.status === "open").map((i) => i.index)])].sort();
  const sel = query.get("index") || "";
  el.innerHTML = pageHead("Search") + `
    <div class="toolbar">
      <select id="s-index"><option value="_all">All indices</option>${names.map((n) => `<option ${n === sel ? "selected" : ""}>${esc(n)}</option>`).join("")}</select>
      <input type="search" id="s-q" style="flex:1" placeholder='Lucene query string, e.g. level:error AND service:checkout' value="${esc(query.get("q") || "")}">
      <label class="check">size <input type="number" id="s-size" value="20" min="1" max="500" style="width:70px"></label>
      <button class="primary" id="s-go">Search</button>
    </div>
    <div id="s-meta" class="muted small" style="margin-bottom:8px"></div>
    <div id="s-results"></div>`;
  const run = async () => {
    const q = $("#s-q").value.trim();
    const body = { size: Number($("#s-size").value) || 20, track_total_hits: true, query: q ? { query_string: { query: q } } : { match_all: {} } };
    $("#s-results").innerHTML = `<div class="loading">Searching…</div>`;
    try {
      const r = await es("POST", `${encodeURIComponent($("#s-index").value)}/_search`, body);
      const hits = r.hits.hits;
      const total = typeof r.hits.total === "object" ? `${r.hits.total.relation === "gte" ? "≥ " : ""}${fmtNum(r.hits.total.value)}` : fmtNum(r.hits.total);
      $("#s-meta").textContent = `${total} hits · took ${r.took} ms · ${r._shards.successful}/${r._shards.total} shards`;
      const flat = hits.map((h) => flatten(h._source || {}));
      const cols = [...new Set(flat.flatMap((f) => Object.keys(f)))].slice(0, 12);
      renderTable($("#s-results"), [
        { key: "_index", label: "_index", html: (r) => `<span class="small">${esc(r._index)}</span>` },
        { key: "_id", label: "_id", html: (r) => `<a href="#" class="mono small" data-doc="${r._n}">${esc(r._id)}</a>` },
        ...cols.map((c) => ({ key: c, label: esc(c), html: (r) => `<span class="trunc" style="display:inline-block;max-width:260px">${esc(fmtCell(r[c]))}</span>` })),
      ], hits.map((h, n) => ({ ...flat[n], _index: h._index, _id: h._id, _n: n })), {
        sortKey: "_index", empty: "No documents", onRender: () => $$("[data-doc]").forEach((a) => (a.onclick = (e) => { e.preventDefault(); showJSON(hits[a.dataset.doc]._id, hits[a.dataset.doc]); })),
      });
    } catch (e) { $("#s-results").innerHTML = `<div class="err-box">${esc(e.message)}</div>`; }
  };
  $("#s-go").onclick = run;
  $("#s-q").onkeydown = (e) => { if (e.key === "Enter") run(); };
  await run();
}

function flatten(o, prefix = "", out = {}) {
  for (const [k, v] of Object.entries(o)) {
    const key = prefix ? `${prefix}.${k}` : k;
    if (v && typeof v === "object" && !Array.isArray(v)) flatten(v, key, out);
    else out[key] = v;
  }
  return out;
}
const fmtCell = (v) => (Array.isArray(v) ? JSON.stringify(v) : v);

// ---------------------------------------------------------------- console

const EXAMPLES = [
  ["GET", "_cluster/health?pretty"],
  ["GET", "_cat/indices?v&s=store.size:desc"],
  ["GET", "_cat/nodes?v&h=name,heap.percent,cpu,load_1m,disk.used_percent"],
  ["GET", "_cluster/allocation/explain"],
  ["GET", "_nodes/hot_threads"],
  ["GET", "_tasks?actions=*search*&detailed"],
  ["POST", "_search", '{\n  "size": 5,\n  "query": { "match_all": {} }\n}'],
  ["PUT", "_cluster/settings", '{\n  "persistent": {\n    "cluster.routing.allocation.enable": "all"\n  }\n}'],
];

function loadHistory() { try { return JSON.parse(localStorage.getItem("esadmin.history") || "[]"); } catch (_) { return []; } }
function saveHistory(h) { try { localStorage.setItem("esadmin.history", JSON.stringify(h.slice(0, 30))); } catch (_) { /* ignore */ } }

// Console tabs: each tab keeps its own method, path and body (saved in
// localStorage) and its last response (kept in memory for this page load).
const TABS_KEY = "esadmin.consoleTabs";
const MAX_TABS = 20;
const tabResponses = new Map(); // tab id -> { status, ms, data }
let tabSeq = 0;

function newTab(n, m = "GET", p = "_cluster/health", b = "") {
  return { id: `t${Date.now().toString(36)}${(tabSeq++).toString(36)}`, name: `Tab ${n}`, m, p, b };
}
function loadTabs() {
  try {
    const t = JSON.parse(localStorage.getItem(TABS_KEY) || "null");
    if (t && Array.isArray(t.tabs) && t.tabs.length) {
      if (!t.tabs.some((x) => x.id === t.active)) t.active = t.tabs[0].id;
      return t;
    }
  } catch (_) { /* fall through */ }
  const first = newTab(1);
  return { active: first.id, next: 2, tabs: [first] };
}
function saveTabs(t) { try { localStorage.setItem(TABS_KEY, JSON.stringify(t)); } catch (_) { /* ignore */ } }

async function renderConsole(el) {
  el.innerHTML = pageHead("REST console", `<select id="c-ex" style="max-width:280px"><option value="">Examples…</option>${EXAMPLES.map((e, i) => `<option value="${i}">${e[0]} ${esc(e[1])}</option>`).join("")}</select>`) + `
    <div class="tabs" id="c-tabs" role="tablist"></div>
    <div class="console-row">
      <select id="c-method">${["GET", "POST", "PUT", "DELETE", "HEAD"].map((m) => `<option>${m}</option>`).join("")}</select>
      <input type="text" id="c-path" spellcheck="false">
      <button class="primary" id="c-send">Send ⌘↵</button>
    </div>
    <div class="split">
      <div>
        <div class="status-line muted">Request body</div>
        <textarea id="c-body" rows="18" spellcheck="false" placeholder="{ }"></textarea>
        <div class="history"><div class="muted small" style="cursor:default">History (click to load into this tab)</div><div id="c-hist"></div></div>
      </div>
      <div><div class="status-line" id="c-status"><span class="muted">Response</span></div><pre class="json" id="c-out"></pre></div>
    </div>
    <p class="muted small">Double-click a tab to rename it. Tabs are saved in this browser.</p>
    ${state.cluster?.read_only ? `<p class="muted small">This cluster is read-only: only GET/HEAD and search-type POSTs are allowed.</p>`
      : role() !== "admin" ? `<p class="muted small">Your role (${esc(role())}) allows only GET/HEAD and search-type POSTs${role() === "operator" ? ", plus _refresh, _flush, _cache/clear and _cluster/reroute?retry_failed=true" : ""}.</p>` : ""}`;

  const T = loadTabs();
  T.next = T.next || T.tabs.length + 1;
  const cur = () => T.tabs.find((x) => x.id === T.active);

  const drawResponse = () => {
    const r = tabResponses.get(T.active);
    if (!r) { $("#c-status").innerHTML = `<span class="muted">Response</span>`; $("#c-out").innerHTML = ""; return; }
    const cls = r.status < 300 ? "green" : r.status < 500 ? "yellow" : "red";
    $("#c-status").innerHTML = `<span class="pill ${cls}">${r.status}</span><span class="muted">${r.ms.toFixed(0)} ms</span>`;
    $("#c-out").innerHTML = r.data === null ? "" : jsonHTML(r.data);
  };
  const drawEditor = () => { const t = cur(); $("#c-method").value = t.m; $("#c-path").value = t.p; $("#c-body").value = t.b; };
  const drawTabs = () => {
    $("#c-tabs").innerHTML = T.tabs.map((t) => `
      <div class="tab ${t.id === T.active ? "active" : ""}" data-tab="${t.id}" role="tab" aria-selected="${t.id === T.active}" title="${esc(t.m + " " + t.p)}">
        <span class="method ${t.m}">${t.m}</span><span class="tab-name">${esc(t.name)}</span>
        <button class="tab-close" data-close="${t.id}" title="Close tab" aria-label="Close ${esc(t.name)}">×</button>
      </div>`).join("") +
      `<button class="tab-add" id="c-add" title="New tab" ${T.tabs.length >= MAX_TABS ? "disabled" : ""}>+</button>`;
    $$("[data-tab]").forEach((d) => {
      // Clicking the active tab does nothing, so a double-click can rename it.
      d.onclick = (e) => { if (d.dataset.tab !== T.active && !e.target.closest("[data-close]")) select(d.dataset.tab); };
      d.ondblclick = () => rename(d);
    });
    $$("[data-close]").forEach((b) => (b.onclick = (e) => { e.stopPropagation(); closeTab(b.dataset.close); }));
    $("#c-add").onclick = () => add();
  };
  const select = (id) => { T.active = id; saveTabs(T); drawTabs(); drawEditor(); drawResponse(); };
  const add = () => {
    if (T.tabs.length >= MAX_TABS) return;
    const t = newTab(T.next++);
    T.tabs.push(t);
    select(t.id);
    $("#c-path").focus();
  };
  const closeTab = (id) => {
    const i = T.tabs.findIndex((x) => x.id === id);
    if (i < 0) return;
    tabResponses.set(id, undefined);
    T.tabs.splice(i, 1);
    if (!T.tabs.length) { T.tabs.push(newTab(1)); T.next = 2; }
    if (T.active === id || !cur()) T.active = T.tabs[Math.min(i, T.tabs.length - 1)].id;
    select(T.active);
  };
  const rename = (d) => {
    const t = T.tabs.find((x) => x.id === d.dataset.tab);
    const span = $(".tab-name", d);
    if (!t || !span) return;
    const inp = document.createElement("input");
    inp.className = "tab-rename"; inp.value = t.name; inp.maxLength = 40;
    span.replaceWith(inp); inp.focus(); inp.select();
    let done = false;
    const finish = (keep) => { if (done) return; done = true; if (keep && inp.value.trim()) t.name = inp.value.trim(); saveTabs(T); drawTabs(); };
    inp.onkeydown = (e) => { if (e.key === "Enter") finish(true); if (e.key === "Escape") finish(false); e.stopPropagation(); };
    inp.onblur = () => finish(true);
  };
  // Keep the active tab in sync with what is typed.
  const sync = () => {
    const t = cur();
    t.m = $("#c-method").value; t.p = $("#c-path").value; t.b = $("#c-body").value;
    saveTabs(T);
    const m = $(`[data-tab="${t.id}"] .method`);
    if (m) { m.className = `method ${t.m}`; m.textContent = t.m; }
  };
  ["#c-path", "#c-body"].forEach((s) => $(s).addEventListener("input", sync));
  $("#c-method").addEventListener("change", sync);

  const drawHist = () => {
    $("#c-hist").innerHTML = loadHistory().map((h, i) => `<div data-h="${i}"><span class="method ${h.m}">${h.m}</span>${esc(h.p)}</div>`).join("") || `<div class="muted small">empty</div>`;
    $$("[data-h]").forEach((d) => (d.onclick = () => { const h = loadHistory()[d.dataset.h]; set(h.m, h.p, h.b); }));
  };
  const set = (m, p, b = "") => { $("#c-method").value = m; $("#c-path").value = p; $("#c-body").value = b; sync(); };
  const send = async () => {
    const id = T.active;
    const m = $("#c-method").value, p = $("#c-path").value.trim().replace(/^\//, ""), b = $("#c-body").value.trim();
    if (b && m !== "GET") { try { JSON.parse(b); } catch (e) { if (!/_bulk|_msearch/.test(p)) { toast("Body is not valid JSON: " + e.message, true); return; } } }
    $("#c-status").innerHTML = `<span class="muted">Sending…</span>`;
    const r = await raw(m, `/api/clusters/${encodeURIComponent(state.cluster.name)}/es/${p}`, b || undefined);
    if (!T.tabs.some((x) => x.id === id)) return; // tab was closed while waiting
    tabResponses.set(id, { status: r.status, ms: r.ms, data: r.data });
    if (T.active === id) drawResponse();
    const h = loadHistory().filter((x) => !(x.m === m && x.p === p && x.b === b));
    h.unshift({ m, p, b });
    saveHistory(h);
    drawHist();
  };
  $("#c-send").onclick = send;
  $("#c-ex").onchange = (e) => { const x = EXAMPLES[e.target.value]; if (x) set(...x); e.target.value = ""; };
  $("#c-path").onkeydown = (e) => { if (e.key === "Enter") send(); };
  $("#c-body").onkeydown = (e) => { if (e.key === "Enter" && (e.metaKey || e.ctrlKey)) send(); };

  saveTabs(T);
  drawTabs(); drawEditor(); drawHist(); drawResponse();
  // Run a read-only request on first view so the tab isn't empty; never replay writes.
  const t = cur();
  if (!tabResponses.get(t.id) && (t.m === "GET" || t.m === "HEAD")) await send();
}

// ---------------------------------------------------------------- snapshots

async function renderSnapshots(el, query) {
  const repos = await get("_snapshot");
  const names = Object.keys(repos).sort();
  const repo = query.get("repo") || names[0];
  const ro = readOnly() ? "disabled" : "";
  el.innerHTML = pageHead("Snapshots", `<button class="primary" id="sn-create" ${ro || (!repo ? "disabled" : "")}>+ Create snapshot</button>`) + `
    <div class="grid" id="sn-repos">${names.map((n) => `
      <a class="card ${n === repo ? "green" : ""}" href="#/${encodeURIComponent(state.cluster.name)}/snapshots?repo=${encodeURIComponent(n)}" style="color:inherit">
        <div class="label">${esc(repos[n].type)} repository</div><div class="value" style="font-size:17px">${esc(n)}</div>
        <div class="sub mono">${esc(Object.entries(repos[n].settings || {}).map(([k, v]) => `${k}=${v}`).join(" "))}</div></a>`).join("") || `<div class="muted">No snapshot repositories registered.</div>`}
    </div><div id="sn-table"></div>`;
  if (!repo) return;
  const load = async () => {
    const r = await get(`_snapshot/${encodeURIComponent(repo)}/_all`);
    const snaps = r.snapshots || [];
    const stCls = { SUCCESS: "green", PARTIAL: "yellow", IN_PROGRESS: "", FAILED: "red", INCOMPATIBLE: "red" };
    renderTable($("#sn-table"), [
      { key: "snapshot", label: "Snapshot", html: (s) => `<a href="#" data-snap="${esc(s.snapshot)}"><b>${esc(s.snapshot)}</b></a>` },
      { key: "state", label: "State", html: (s) => `<span class="pill ${stCls[s.state] ?? ""}">${esc(s.state)}</span>` },
      { key: "start_time_in_millis", label: "Started", html: (s) => `<span class="nowrap">${fmtTime(s.start_time_in_millis)}</span>` },
      { key: "duration_in_millis", label: "Duration", num: true, html: (s) => fmtDurMs(s.duration_in_millis) },
      { key: "indices", label: "Indices", num: true, sort: (s) => s.indices.length, html: (s) => s.indices.length },
      { key: "shards", label: "Shards ok / failed", num: true, sort: (s) => s.shards?.failed, html: (s) => `${s.shards?.successful ?? "–"} / ${s.shards?.failed ? `<b style="color:var(--red)">${s.shards.failed}</b>` : 0}` },
      { key: "_a", label: "", nosort: true, cls: "actions", html: (s) => `<button class="sm" data-restore="${esc(s.snapshot)}" ${ro}>Restore…</button><button class="danger sm" data-sdel="${esc(s.snapshot)}" ${ro}>Delete</button>` },
    ], snaps, {
      sortKey: "start_time_in_millis", sortDir: -1, empty: "No snapshots in this repository",
      onRender: () => {
        $$("[data-snap]").forEach((a) => (a.onclick = (e) => { e.preventDefault(); showJSON(a.dataset.snap, snaps.find((s) => s.snapshot === a.dataset.snap)); }));
        $$("[data-sdel]").forEach((b) => (b.onclick = async () => {
          if (!(await confirmDialog("Delete snapshot", `<p>Delete snapshot <b>${esc(b.dataset.sdel)}</b> from <b>${esc(repo)}</b>?</p>`, "Delete"))) return;
          try { await es("DELETE", `_snapshot/${encodeURIComponent(repo)}/${encodeURIComponent(b.dataset.sdel)}`); toast("Snapshot deleted"); load(); } catch (e) { toast(e.message, true); }
        }));
        $$("[data-restore]").forEach((b) => (b.onclick = () => restoreSnapshot(repo, snaps.find((s) => s.snapshot === b.dataset.restore))));
      },
    });
  };
  $("#sn-create").onclick = async () => {
    const def = "manual-" + new Date().toISOString().slice(0, 19).replace(/[:T]/g, "-");
    await modal({
      title: `Create snapshot in ${repo}`,
      body: `<div class="form-row"><label>Snapshot name</label><input type="text" id="sn-name" value="${def}"></div>
        <div class="form-row"><label>Indices (comma separated, empty = all)</label><input type="text" id="sn-idx" placeholder="logs-*,orders"></div>
        <label class="check"><input type="checkbox" id="sn-global" checked> include global state</label>`,
      buttons: [{ label: "Cancel" }, { label: "Create", cls: "primary", onClick: async () => {
        const body = { include_global_state: $("#sn-global").checked };
        if ($("#sn-idx").value.trim()) body.indices = $("#sn-idx").value.trim();
        try { await es("PUT", `_snapshot/${encodeURIComponent(repo)}/${encodeURIComponent($("#sn-name").value.trim())}`, body); toast("Snapshot started"); load(); }
        catch (e) { toast(e.message, true); return false; }
      } }],
    });
  };
  await load();
}

async function restoreSnapshot(repo, s) {
  await modal({
    title: `Restore ${s.snapshot}`,
    body: `<p class="muted">Restoring over an existing open index fails; close or delete it first, or rename on restore.</p>
      <div class="form-row"><label>Indices</label><input type="text" id="rs-idx" value="${esc(s.indices.filter((i) => !i.startsWith(".")).join(","))}"></div>
      <div style="display:flex;gap:12px"><div class="form-row" style="flex:1"><label>Rename pattern (optional)</label><input type="text" id="rs-pat" placeholder="(.+)"></div>
      <div class="form-row" style="flex:1"><label>Rename replacement</label><input type="text" id="rs-rep" placeholder="restored-$1"></div></div>`,
    buttons: [{ label: "Cancel" }, { label: "Restore", cls: "danger solid", onClick: async () => {
      const body = { indices: $("#rs-idx").value.trim(), include_global_state: false };
      if ($("#rs-pat").value) { body.rename_pattern = $("#rs-pat").value; body.rename_replacement = $("#rs-rep").value; }
      try { await es("POST", `_snapshot/${encodeURIComponent(repo)}/${encodeURIComponent(s.snapshot)}/_restore`, body); toast("Restore started"); }
      catch (e) { toast(e.message, true); return false; }
    } }],
  });
}

// ---------------------------------------------------------------- cluster settings

const settingsUI = { filter: "", defaults: false, source: "" };

async function renderSettings(el) {
  const ui = settingsUI;
  el.innerHTML = pageHead("Cluster settings", `<button id="cs-raw">Raw JSON</button><button id="cs-reload">↻ Reload</button>`) + `
    <div class="grid" id="cs-cards"></div>
    <div class="toolbar">
      <input type="search" id="cs-filter" style="flex:1" placeholder="Filter settings by name or value, e.g. watermark or allocation" value="${esc(ui.filter)}">
      <select id="cs-source">
        <option value="">All sources</option>
        <option value="transient" ${ui.source === "transient" ? "selected" : ""}>Transient only</option>
        <option value="persistent" ${ui.source === "persistent" ? "selected" : ""}>Persistent only</option>
        <option value="default" ${ui.source === "default" ? "selected" : ""}>Defaults only</option>
      </select>
      <label class="check"><input type="checkbox" id="cs-defaults" ${ui.defaults ? "checked" : ""}> include defaults</label>
    </div>
    <div id="cs-table"></div>
    <p class="muted small">Effective value wins in this order: transient, then persistent, then the default. Transient settings are lost on a full cluster restart.
      Settings from <code>elasticsearch.yml</code> on each node are not part of this API; see the Nodes page for per-node details.</p>`;

  let raw0 = null, rows = [];
  const load = async () => {
    $("#cs-table").innerHTML = `<div class="loading">Loading…</div>`;
    raw0 = await get(`_cluster/settings?flat_settings=true${ui.defaults ? "&include_defaults=true" : ""}`);
    const p = raw0.persistent || {}, t = raw0.transient || {}, d = raw0.defaults || {};
    const keys = [...new Set([...Object.keys(t), ...Object.keys(p), ...Object.keys(d)])];
    const show = (v) => (typeof v === "string" ? v : JSON.stringify(v));
    rows = keys.map((k) => {
      const source = k in t ? "transient" : k in p ? "persistent" : "default";
      const value = k in t ? t[k] : k in p ? p[k] : d[k];
      // What the winning value hides, e.g. a transient that overrides a persistent value.
      const hidden = [];
      if (source === "transient" && k in p) hidden.push(["persistent", p[k]]);
      if (source !== "default" && k in d) hidden.push(["default", d[k]]);
      return { key: k, value: show(value), source, hidden: hidden.map(([s, v]) => [s, show(v)]) };
    });
    $("#cs-cards").innerHTML = `
      <div class="card"><div class="label">Transient</div><div class="value">${fmtNum(Object.keys(t).length)}</div><div class="sub">lost on full restart</div></div>
      <div class="card"><div class="label">Persistent</div><div class="value">${fmtNum(Object.keys(p).length)}</div><div class="sub">survive restarts</div></div>
      <div class="card"><div class="label">Overridden</div><div class="value">${fmtNum(rows.filter((r) => r.source === "transient" && r.hidden.some(([s]) => s === "persistent")).length)}</div><div class="sub">transient hiding a persistent value</div></div>
      <div class="card"><div class="label">Defaults</div><div class="value">${ui.defaults ? fmtNum(Object.keys(d).length) : "–"}</div><div class="sub">${ui.defaults ? "shown" : "tick “include defaults”"}</div></div>`;
    draw();
  };
  const pill = { transient: "yellow", persistent: "green", default: "" };
  const draw = () => {
    const f = ui.filter.toLowerCase();
    const list = rows.filter((r) => (!ui.source || r.source === ui.source) && (!f || r.key.toLowerCase().includes(f) || r.value.toLowerCase().includes(f)));
    renderTable($("#cs-table"), [
      { key: "key", label: "Setting", html: (r) => `<span class="mono small">${esc(r.key)}</span>` },
      { key: "value", label: "Value", html: (r) => `<span class="mono small"><b>${esc(r.value)}</b></span>${r.hidden.map(([s, v]) => `<div class="muted small">${s}: <span class="mono">${esc(v)}</span></div>`).join("")}` },
      { key: "source", label: "Source", html: (r) => `<span class="pill ${pill[r.source]}">${r.source}</span>` },
    ], list, { sortKey: "key", empty: rows.length ? "No settings match the filter" : "No settings have been set on this cluster" });
  };

  $("#cs-filter").oninput = (e) => { ui.filter = e.target.value.trim(); draw(); };
  $("#cs-source").onchange = (e) => {
    ui.source = e.target.value;
    if (ui.source === "default" && !ui.defaults) { ui.defaults = true; $("#cs-defaults").checked = true; load(); } else draw();
  };
  $("#cs-defaults").onchange = (e) => { ui.defaults = e.target.checked; if (!ui.defaults && ui.source === "default") { ui.source = ""; $("#cs-source").value = ""; } load(); };
  $("#cs-reload").onclick = load;
  $("#cs-raw").onclick = () => showJSON("_cluster/settings", raw0);
  await load();
}

// ---------------------------------------------------------------- boot

const PAGES = {
  overview: { title: "Overview", render: renderOverview },
  nodes: { title: "Nodes", render: renderNodes },
  indices: { title: "Indices", render: renderIndices },
  shards: { title: "Shards", render: renderShards },
  tasks: { title: "Tasks", render: renderTasks },
  search: { title: "Search", render: renderSearch },
  console: { title: "REST console", render: renderConsole },
  snapshots: { title: "Snapshots", render: renderSnapshots },
  mappings: { title: "Mappings", render: renderMappings },
  settings: { title: "Cluster settings", render: renderSettings },
};

async function boot() {
  const r = await raw("GET", "/api/config");
  state.config = r.data;
  $("#whoami").onclick = showWhoami;
  if ($("#app-version")) $("#app-version").textContent = state.config.version ? "v" + state.config.version : "";
  const sel = $("#cluster");
  sel.innerHTML = state.config.clusters.map((c) => `<option value="${esc(c.name)}">${esc(c.name)}${c.description ? " — " + esc(c.description) : ""}</option>`).join("");
  sel.onchange = () => { state.cluster = state.config.clusters.find((c) => c.name === sel.value); go(state.page); };
  window.addEventListener("hashchange", route);
  document.addEventListener("keydown", (e) => { if (e.key === "Escape" && !$("#modal").hidden) $("#modal [data-close]").click(); });
  await route();
  setInterval(refreshHealthPill, 30000);
}

boot();
