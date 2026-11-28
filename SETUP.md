# Setting up esadmin safely

**In one sentence:** give esadmin its own Elasticsearch account, with a role that holds only the privileges your team needs, and turn on esadmin's own login so each person gets an esadmin role (viewer, operator or admin) on top of that.

> **More privileges let people do more from esadmin, and they also carry more risk.** esadmin passes on whatever the Elasticsearch account is allowed to do. With a superuser account, anyone who can open esadmin can delete every index, change any cluster setting or wipe the snapshots, by mistake or on purpose. Start small and add privileges only when someone needs them.

---

## 1. The two gates

Every request from the browser passes two checks. The first one is esadmin's, the second one is Elasticsearch's. A request must pass **both**.

```mermaid
flowchart LR
    U["Person in the browser<br/>(alice)"] -->|"esadmin login"| G1
    subgraph esadmin
      G1{"esadmin role<br/>viewer / operator / admin<br/>+ cluster read_only flag"}
    end
    G1 -->|"allowed"| G2
    G1 -.->|"refused: 403"| X1["stopped in esadmin"]
    subgraph Elasticsearch
      G2{"ES account's roles<br/>(esadmin_support, ...)"}
    end
    G2 -->|"allowed"| C[("cluster")]
    G2 -.->|"refused: 403 security_exception"| X2["stopped in Elasticsearch"]
```

| Gate | Who sets it | What it is |
|---|---|---|
| **esadmin role** | `auth.users` in esadmin's YAML | One per person. `viewer`, `operator` or `admin`. Only ever *narrows* what the ES account allows. |
| **`read_only: true`** on a cluster | `clusters[]` in esadmin's YAML | Everyone is a viewer on that cluster, whatever their role. |
| **Elasticsearch account** | Elasticsearch (native user, API key, LDAP...) | One per cluster entry in the YAML, shared by everyone who uses that esadmin. **This is the real limit**: esadmin can never do more. |

**Example.** Alice is an esadmin `operator`. The ES account on `prod-logs` has the `esadmin_support` role shown below.

* Alice clicks **Refresh** on an index. esadmin allows it for operators, and the ES role has `maintenance`. ✅ The index is refreshed.
* Alice clicks **Delete** on an index. esadmin refuses it, because operators cannot delete. ❌ Nothing reaches Elasticsearch.
* Bob, an esadmin `admin`, clicks **Delete** using the same ES account. esadmin allows it, but the ES role has no `delete_index`. ❌ Elasticsearch refuses it.

Click your name in the top-right corner of esadmin to see both gates for the current cluster. The panel shows your esadmin role, the ES account and its roles, the role mappings that grant those roles, the effective privileges, and a ✓/✗ list of what esadmin can do with them.

![Who am I panel](docs/screenshots/19-whoami.png)

---

## 2. Which kind of Elasticsearch account to use

Use **a dedicated account just for esadmin**, never a person's own account and never the built-in `elastic` superuser.

| Option | Good for | Notes |
|---|---|---|
| **Native user** (`POST _security/user/esadmin_support`) | Most setups | Simple. Rotate the password like any service password. Put it in a file and point `password_file:` at it. |
| **API key** (`POST _security/api_key`) | Recommended where you can | Can carry its own role, can expire, and can be revoked on its own without touching any user. Use `api_key_file:`. |
| A person's LDAP / SAML account | Avoid | Breaks when the person leaves, and every esadmin user would act as that person. |
| `elastic` or any `superuser` account | Labs only | Can do anything, including reading and changing security and system indices. |
| Service accounts (`elastic/kibana`, `elastic/fleet-server`) | Never | Reserved for Elastic's own products. |

---

## 3. Three ready-made combinations

These match a common split: a **read-only** audience (developers, on-call, managers), a **support team** that handles routine issues and escalates the hard ones, and **senior admins** who need everything.

| | Read-only | Support team | Senior admins |
|---|---|---|---|
| ES role | `esadmin_readonly` | `esadmin_support` | `esadmin_admin` |
| esadmin role for its people | `viewer` | `operator` | `admin` |
| Look at health, nodes, indices, shards, tasks, settings | ✅ | ✅ | ✅ |
| See mappings, search documents | ✅ | ✅ | ✅ |
| List snapshots | ✅ | ✅ | ✅ |
| Cancel runaway tasks | ❌ | ✅ | ✅ |
| Refresh / flush indices | ❌ | ✅ | ✅ |
| Create, close, open, delete indices, change replicas | ❌ | ❌ | ✅ |
| Take, delete, restore snapshots | ❌ | ❌ | ✅ |
| Change cluster settings, reroute shards | ❌ | ❌ | ✅ |
| Anything in the REST console | reads only | reads + the above | everything |
| Risk if misused | Can read all data | Can slow the cluster down (cancel, flush) | **Can destroy the cluster** |

The roles below grant privileges on `*`. `*` does not match restricted system indices (`.security`, ...) unless you add `"allow_restricted_indices": true`, which you should not do. To hide sensitive data, replace `"*"` with the index patterns people actually need, for example `["logs-*", "metrics-*"]`.

### Read-only: `esadmin_readonly`

For people who only look. Drop `"read"` if they should see index *metadata* but not the documents themselves (the Search page will then return 403).

```json
POST _security/role/esadmin_readonly
{
  "cluster": ["monitor", "monitor_snapshot"],
  "indices": [
    { "names": ["*"], "privileges": ["monitor", "view_index_metadata", "read"] }
  ]
}
```

### Support team: `esadmin_support`

Everything above, plus the safe "first aid" actions. Anything that can lose data or change how the cluster behaves is left to the senior admins.

```json
POST _security/role/esadmin_support
{
  "cluster": ["monitor", "monitor_snapshot", "cancel_task"],
  "indices": [
    { "names": ["*"], "privileges": ["monitor", "view_index_metadata", "read", "maintenance"] }
  ]
}
```

* `cancel_task` lets them stop a runaway query or reindex. On old versions that do not know `cancel_task`, the only alternative is cluster `manage`, which also allows settings changes and reroutes.
* `maintenance` covers refresh, flush and force merge. It does **not** cover *Clear cache*, which needs index `manage`.
* esadmin's `operator` role also allows *retry failed shards* (`_cluster/reroute?retry_failed=true`). That needs cluster `manage` in Elasticsearch. If you grant `manage` to this account for that reason, esadmin's operator role still blocks every other reroute and every settings change, but someone with the password could use it directly against Elasticsearch.

### Senior admins: `esadmin_admin`

Full control of the cluster and of every normal index, but not of security (users, roles, API keys) and not of system indices. Use the built-in `superuser` role only if they really need those too.

```json
POST _security/role/esadmin_admin
{
  "cluster": ["all"],
  "indices": [
    { "names": ["*"], "privileges": ["all"] }
  ]
}
```

Optional: add `"read_security"` to any of the three `cluster` lists so the *Who am I* panel can show role definitions and role mappings. It lets the account read (not change) users, roles and role mappings.

---

## 4. Creating the account

### Native user

```json
POST _security/user/esadmin_support
{
  "password": "a-long-random-password",
  "roles": ["esadmin_support"],
  "full_name": "esadmin (support team)"
}
```

```yaml
clusters:
  - name: prod-logs
    urls: [https://es1:9200]
    username: esadmin_support
    password_file: /etc/esadmin/prod-logs.password   # one line, mode 0600
```

### API key (with an expiry)

```json
POST _security/api_key
{
  "name": "esadmin-support",
  "expiration": "180d",
  "role_descriptors": {
    "esadmin_support": {
      "cluster": ["monitor", "monitor_snapshot", "cancel_task"],
      "indices": [{ "names": ["*"], "privileges": ["monitor", "view_index_metadata", "read", "maintenance"] }]
    }
  }
}
```

Elasticsearch answers with an `encoded` value. Put it in a file and use `api_key_file: /etc/esadmin/prod-logs.apikey`. An API key can never have more privileges than the user who created it.

### Role mappings (LDAP, SAML, PKI...)

If esadmin logs in with an account from an external realm, a **role mapping** turns that account's groups into ES roles. The *Who am I* panel lists the mappings that grant the account's roles.

```json
PUT _security/role_mapping/esadmin-support
{
  "enabled": true,
  "roles": ["esadmin_support"],
  "rules": { "all": [
    { "field": { "realm.name": "corp-ldap" } },
    { "field": { "username": "svc-esadmin-support" } }
  ] }
}
```

---

## 5. Putting the combinations together

Each cluster entry in esadmin's YAML uses **one** ES account, and that account is shared by everyone who logs in to that esadmin. There are two ways to give different teams different powers.

### A. One esadmin per team (strongest)

Run two esadmin instances (or two processes on different ports), each with its own YAML and its own ES account.

```
support team ──▶ esadmin :8080  ── esadmin_support account ──▶ prod-logs
senior admins ─▶ esadmin :8081  ── esadmin_admin account ────▶ prod-logs
```

Even a bug in esadmin, or a support person reusing the password elsewhere, cannot do more than `esadmin_support` allows: Elasticsearch enforces it.

### B. One esadmin, esadmin roles do the narrowing (simplest)

One instance, one powerful ES account per cluster, and a role per person:

```yaml
auth:
  users:
    - { username: carol, password_file: /etc/esadmin/users/carol, role: admin }     # senior admin
    - { username: alice, password_file: /etc/esadmin/users/alice, role: operator }  # support
    - { username: dan,   password_file: /etc/esadmin/users/dan,   role: viewer }    # developer
clusters:
  - name: prod-logs
    urls: [https://es1:9200]
    username: esadmin_admin
    password_file: /etc/esadmin/prod-logs.password
```

Here only esadmin stands between Alice and the full `esadmin_admin` power. That is fine for a small, trusted team, but option A is safer for production.

### What esadmin's roles allow

| esadmin role | Allowed through esadmin |
|---|---|
| `viewer` | GET and HEAD, and POSTs that only read: `_search`, `_count`, `_msearch`, `_mget`, `_sql`, `_esql`/`_query`, `_eql`, `_field_caps`, `_validate`, `_explain`, `_analyze`, `_has_privileges`, scroll... |
| `operator` | viewer, plus cancel tasks, `_refresh`, `_flush`, `_cache/clear`, and `_cluster/reroute?retry_failed=true` with no body |
| `admin` | everything the ES account allows |

With no `auth:` section, esadmin treats everyone as `admin`, so it refuses to start on anything but a loopback address (`127.0.0.1`). The one exception is `insecure_allow_no_auth: true`, meant for when a proxy in front of esadmin already logs people in.

---

## 6. Which privilege each page needs

| Page / action | Elasticsearch privilege |
|---|---|
| Overview, Nodes, Tasks (list), Cluster settings (view) | cluster `monitor` |
| Indices, Shards, metrics poller | cluster `monitor` + index `monitor` |
| Mappings, index settings | index `view_index_metadata` |
| Search, read requests in the console | index `read` |
| Snapshots (list) | cluster `monitor_snapshot` (or `create_snapshot`) |
| Cancel a task | cluster `cancel_task` (or `manage`) |
| Refresh, flush, force merge | index `maintenance` (or `manage`) |
| Clear cache, close, open, change replicas | index `manage` |
| Create an index | index `create_index` (or `manage`) |
| Delete an index | index `delete_index` |
| Take a snapshot | cluster `create_snapshot` |
| Delete or restore a snapshot, change cluster settings, reroute | cluster `manage` (restore also needs index privileges on what it restores) |
| *Who am I* panel: account, privileges, ✓/✗ list | none (every account may ask about itself) |
| *Who am I* panel: role definitions and role mappings | cluster `read_security` |

---

## 7. Checklist

- [ ] A dedicated ES account (native user or API key), not `elastic`.
- [ ] Its role holds only what the people using this esadmin need (section 3).
- [ ] Secrets in files (`password_file`, `api_key_file`) or environment variables, not in the YAML.
- [ ] TLS to Elasticsearch, with `tls.ca_file` instead of `insecure_skip_verify`.
- [ ] esadmin login turned on (`auth.users`) with a role per person, passwords of 12+ characters.
- [ ] If esadmin is reachable from other machines: HTTPS (`server.tls_cert_file` / `tls_key_file`, or a reverse proxy) and `server.allowed_hosts` set to the names people use.
- [ ] `read_only: true` on clusters where nobody should change anything.
- [ ] esadmin's logs collected: every write is logged as `audit: write`, every refusal as `audit: refused`, every cancel as `audit: task cancel`, each with the user and IP.
