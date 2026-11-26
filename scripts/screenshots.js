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
  { name: "11-console", hash: `#/${C}/console`, act: async (p) => { await p.selectOption("#c-method", "GET"); await p.fill("#c-path", "_cat/allocation?v&format=json&bytes=b"); await p.click("#c-send"); await p.waitForTimeout(400); } },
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
];

(async () => {
  const browser = await chromium.launch();
  const ctx = await browser.newContext({ viewport: { width: 1440, height: 900 }, deviceScaleFactor: 2, colorScheme: "light" });
  const page = await ctx.newPage();
  const errors = [];
  page.on("pageerror", (e) => errors.push(e.message));
  page.on("console", (m) => m.type() === "error" && errors.push(m.text()));
  for (const s of shots) {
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
