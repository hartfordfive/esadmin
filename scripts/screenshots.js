// Captures a screenshot of every page of esadmin.
// Usage: node scripts/screenshots.js [baseURL] [outDir]
// Expects esadmin running against the mock clusters (see `make demo`).
const { chromium } = require("playwright");
const path = require("path");

const base = process.argv[2] || "http://localhost:8080";
const out = process.argv[3] || path.join(__dirname, "..", "docs", "screenshots");
const C = "prod-logs";

const shots = [
  { name: "01-overview", hash: `#/${C}/overview` },
  { name: "02-nodes", hash: `#/${C}/nodes` },
  { name: "03-indices", hash: `#/${C}/indices` },
  { name: "04-index-info", hash: `#/${C}/indices`, act: async (p) => { await p.click('a[data-info="orders"]'); await p.waitForSelector("#info-body pre"); }, viewportOnly: true },
  { name: "05-shards", hash: `#/${C}/shards` },
  { name: "06-tasks-tree", hash: `#/${C}/tasks` },
  { name: "07-tasks-flat", hash: `#/${C}/tasks`, act: async (p) => { await p.click('[data-mode="flat"]'); } },
  { name: "08-task-detail", hash: `#/${C}/tasks`, act: async (p) => { await p.click('[data-mode="tree"]'); await p.locator("tr.task-row", { hasText: "reindex" }).first().click(); } },
  { name: "09-task-cancel", hash: `#/${C}/tasks`, act: async (p) => { await p.locator("tr.task-row", { hasText: "reindex" }).first().click(); await p.locator("tr.task-row", { hasText: "reindex" }).first().locator("[data-cancel]").click(); await p.waitForSelector("#modal:not([hidden])"); }, viewportOnly: true },
  { name: "10-search", hash: `#/${C}/search?index=logs-app&q=level:error` },
  { name: "11-console", hash: `#/${C}/console`, act: async (p) => {
    // Four named tabs, ending on the allocation one.
    const tab = async (name, method, url, body) => {
      await p.selectOption("#c-method", method); await p.fill("#c-path", url); if (body) await p.fill("#c-body", body);
      await p.click("#c-send"); await p.waitForTimeout(300);
      await p.dblclick(".tab.active .tab-name"); await p.fill(".tab-rename", name); await p.press(".tab-rename", "Enter");
    };
    await tab("Health", "GET", "_cluster/health");
    await p.click("#c-add"); await tab("Biggest indices", "GET", "_cat/indices?v&s=store.size:desc");
    await p.click("#c-add"); await tab("Search orders", "POST", "_search", '{\n  "size": 5,\n  "query": { "match_all": {} }\n}');
    await p.click("#c-add"); await tab("Disk allocation", "GET", "_cat/allocation?v&format=json&bytes=b");
  } },
  { name: "12-snapshots", hash: `#/${C}/snapshots?repo=s3-backups` },
  { name: "13-readonly-cluster", hash: `#/staging/indices` },
  // /metrics is plain text; show the esadmin-specific series (histogram buckets left out).
  { name: "14-metrics", url: `${base}/metrics`, viewportOnly: true, act: async (p) => {
      const text = await p.evaluate(() => document.body.innerText);
      const keep = text.split("\n").filter((l) => /esadmin_(tasks|shards|shard_|node_shards|poll_up|task_cancellations)/.test(l) && !/^# HELP/.test(l));
      await p.setContent(`<pre style="font:13px ui-monospace,Menlo,monospace;margin:16px">$ curl -s localhost:8080/metrics | grep -E 'esadmin_(tasks|shards|...)'\n\n${keep.join("\n").replace(/</g, "&lt;")}</pre>`);
    } },
  { name: "15-mappings-index", hash: `#/${C}/mappings?index=orders` },
  { name: "16-mappings-pattern-conflicts", hash: `#/${C}/mappings?index=logs-app-*` },
  { name: "17-cluster-settings", hash: `#/${C}/settings` },
  { name: "18-tasks-type-filter", hash: `#/${C}/tasks`, act: async (p) => { await p.click('[data-mode="tree"]'); await p.selectOption("#t-type", "write"); } },
  // Click the user in the top-right corner: account, roles, mappings, privileges.
  { name: "19-whoami", hash: `#/${C}/overview`, viewportOnly: true, act: async (p) => {
      await p.click("#whoami"); await p.waitForSelector("#who-roles details"); await p.waitForSelector("#who-feat table");
    } },
];

(async () => {
  const browser = await chromium.launch();
  const ctx = await browser.newContext({ viewport: { width: 1440, height: 900 }, deviceScaleFactor: 2, colorScheme: "light" });
  const page = await ctx.newPage();
  const errors = [];
  page.on("pageerror", (e) => errors.push(e.message));
  // "Failed to load resource" is the browser noting a 4xx/5xx answer, which
  // some pages expect (e.g. _security/_authenticate on a cluster without security).
  page.on("console", (m) => m.type() === "error" && !m.text().startsWith("Failed to load resource") && errors.push(m.text()));
  // ONLY=11-console node scripts/screenshots.js  -> capture just the matching shots
  const only = process.env.ONLY;
  for (const s of shots) {
    if (only && !s.name.includes(only)) continue;
    await page.goto(s.url || `${base}/${s.hash}`);
    await page.waitForLoadState("networkidle");
    if (!s.url) await page.waitForFunction(() => !document.querySelector("#main .loading") || document.querySelector("#main table"));
    await page.waitForTimeout(500);
    if (s.act) await s.act(page);
    await page.waitForTimeout(300);
    const file = path.join(out, s.name + ".png");
    await page.screenshot({ path: file, fullPage: !s.viewportOnly });
    console.log("saved", file);
    // Close any modal before the next shot.
    await page.evaluate(() => { const m = document.querySelector("#modal"); if (m) m.hidden = true; });
  }
  await browser.close();
  if (errors.length) { console.error("browser errors:\n" + errors.join("\n")); process.exit(1); }
})();
