# Deploying the esadmin site to GitHub Pages

**Short version:** the site lives in `site/` in this repo. A GitHub Actions workflow
publishes it to **https://hartfordfive.github.io/esadmin/** every time you push a change
under `site/` or `docs/screenshots/` to `main`. `make site-publish` runs it on demand.

```
 your Mac                         GitHub (hartfordfive/esadmin)                       visitors
┌──────────────────────┐  push  ┌──────────────────────────────────────────┐  HTTPS  ┌─────────┐
│ esadmin/             │ ─────▶ │ main                                     │ ──────▶ │ browser │
│ ├─ site/  ◀── page   │        │  └─ .github/workflows/pages.yml          │         └─────────┘
│ ├─ docs/screenshots/ │        │      1. copy site/ (minus *.md) → _site/ │
│ └─ Makefile          │        │      2. add docs/screenshots/*.png        │
│     make site-preview│        │      3. upload + deploy to Pages          │
│     make site-publish│ ─gh──▶ │  (also: Actions tab → Run workflow)      │
└──────────────────────┘        └──────────────────────────────────────────┘
```

All links in the page are relative (`assets/style.css`, `assets/screens/…`), so the
same files work at `localhost:8000/`, at `/esadmin/` and on a custom domain.

---

## Make targets

| Command | What it does |
|---|---|
| `make site` | Copies `docs/screenshots/*.png` into `site/assets/screens/` |
| `make site-preview` | `make site`, then serves `site/` on http://localhost:8000 (`SITE_PORT=9000` to change) |
| `make site-publish` | Publishes `origin/main` from start to finish with `scripts/site-publish.sh`: checks `gh` is installed and logged in, turns Pages on with **GitHub Actions** as the source if it isn't already, runs the deploy workflow, waits for it and prints the URL. Warns if you have uncommitted or unpushed site changes, since those won't be in it. It never pushes for you |

`make site-publish` needs the GitHub CLI once: `brew install gh && gh auth login`.
Turning Pages on needs admin rights on the repo (and a public repo on a free plan).

---

## 1. First publish (2 minutes)

1. Push `site/`, `.github/workflows/pages.yml`, `scripts/site-publish.sh` and the `Makefile` to `main`.
2. Run:

   ```bash
   make site-publish
   ```

   The first time, it turns on **Settings → Pages → Source: GitHub Actions** for you, then deploys.
   You can also do that setting by hand, or run the workflow from the Actions tab.

3. Open https://hartfordfive.github.io/esadmin/

The first run creates a `github-pages` environment in the repo. That's expected.
`REPO=owner/name make site-publish` publishes a fork instead.

## 2. Day to day

```bash
make site-preview                     # edit site/index.html, check it locally
git add site && git commit -m "site: …"
git push                              # deploys on its own
```

New UI screenshots deploy the same way: `make demo`, then `make screenshots` in another
terminal, commit `docs/screenshots/` and push. The workflow always uses the latest
`docs/screenshots/*.png`, so the site never shows older shots than the README.

The PNGs in `site/assets/screens/` are git-ignored: they are copies of `docs/screenshots/`,
made by `make site` locally and by the workflow on GitHub, so the 13 MB of screenshots live in
the repo only once. If you add a screenshot to the page, add it to `docs/screenshots/`.

`assets/og-image.png` (the link-preview card) is a 1200×630 crop of the top of
`06-tasks-tree.png`. Remake it after a UI change with:

```bash
magick docs/screenshots/06-tasks-tree.png -crop 2880x1512+0+0 +repage -resize 1200x630 -strip site/assets/og-image.png
```

---

## Optional: a custom domain

Example: you want `esadmin.example.com` instead of `hartfordfive.github.io/esadmin/`.

```
 visitor ──DNS──▶ esadmin.example.com  CNAME ─▶ hartfordfive.github.io ──▶ GitHub Pages ──▶ this repo's site
                  (set at your registrar)                                    (Settings → Pages → Custom domain)
```

### 1. DNS records at your registrar

**Subdomain** (recommended), one record:

| Type | Name | Value |
|---|---|---|
| CNAME | `esadmin` | `hartfordfive.github.io.` |

**Apex domain** (e.g. `esadmin.dev`):

| Type | Name | Value |
|---|---|---|
| A | `@` | `185.199.108.153` |
| A | `@` | `185.199.109.153` |
| A | `@` | `185.199.110.153` |
| A | `@` | `185.199.111.153` |
| AAAA | `@` | `2606:50c0:8000::153` |
| AAAA | `@` | `2606:50c0:8001::153` |
| AAAA | `@` | `2606:50c0:8002::153` |
| AAAA | `@` | `2606:50c0:8003::153` |
| CNAME | `www` | `hartfordfive.github.io.` |

Check it (minutes to a few hours):

```bash
dig +short esadmin.example.com      # → hartfordfive.github.io. and 185.199.x.153
```

### 2. Tell GitHub

**Settings → Pages → Custom domain** → `esadmin.example.com` → **Save**. With the Actions
source this setting is all you need; no `CNAME` file in `site/`.

### 3. HTTPS

When the DNS check passes, tick **Enforce HTTPS**. The certificate takes 15–60 minutes.

### 4. Verify the domain (prevents takeover)

Your profile → **Settings → Pages → Add a domain** → add the TXT record it shows.
A verified domain can't be claimed by another GitHub account if the site is ever removed.

---

## SEO: getting the site found

What the page already does:

| In the page | Why it helps |
|---|---|
| `<title>` and meta description with "Elasticsearch monitoring", "management UI", "open-source" | What Google shows as the result's headline and snippet |
| `<link rel="canonical" href="https://hartfordfive.github.io/esadmin/">` | One official URL, so `/esadmin/index.html` and `/esadmin/?x` don't compete |
| Open Graph + Twitter tags, `assets/og-image.png` (1200×630) | A proper preview card when the link is shared in Slack, LinkedIn, X, Discord |
| JSON-LD `SoftwareApplication` (free, Apache 2.0, Linux/macOS/Windows) | Lets search engines understand it's a software product |
| `sitemap.xml` with the page and key screenshots | Tells crawlers what to index, including images |
| One `<h1>`, ordered `<h2>`/`<h3>`, alt text and sizes on every image | Readable structure, image search, no layout shift (Core Web Vitals) |
| Content visible without JavaScript | The scroll animation only hides sections when JS is running |

**Change the canonical, `og:url`, `og:image` and sitemap URLs** if you move to a custom domain:
they are absolute on purpose.

### After the first deploy (10 minutes, once)

1. **Google Search Console** → https://search.google.com/search-console → *Add property* →
   **URL prefix** `https://hartfordfive.github.io/esadmin/` → verify with the
   **HTML tag** method: paste the `<meta name="google-site-verification" …>` line it gives you
   into the `<head>` of `site/index.html`, push, then click *Verify*.
2. In Search Console → **Sitemaps** → submit `https://hartfordfive.github.io/esadmin/sitemap.xml`.
3. Optional: the same in **Bing Webmaster Tools** (it can import from Search Console in one click).
4. Check the preview card: paste the URL in https://www.opengraph.xyz or post it in a Slack DM to yourself.

### Why there's no robots.txt

Crawlers only read `robots.txt` at the root of a host (`hartfordfive.github.io/robots.txt`),
which belongs to a `hartfordfive.github.io` repo, not to this project. Without one, everything
is allowed, which is what we want. Submitting the sitemap in Search Console replaces the
`Sitemap:` line a robots.txt would have. With a custom domain, you can add `site/robots.txt`:

```
User-agent: *
Allow: /
Sitemap: https://esadmin.example.com/sitemap.xml
```

### What helps most from here

- **Links to the page.** Put the URL in the GitHub repo's *About → Website* field and at the top of
  the README; mention it in the Elasticsearch community (Slack, GitHub discussions, awesome-elasticsearch lists).
- **GitHub repo topics**: `elasticsearch`, `elasticsearch-gui`, `elasticsearch-monitoring`, `observability`, `golang`.
- **A custom domain** (e.g. `esadmin.dev`) ranks and reads better than a `github.io` path over time.

---

## Troubleshooting

| Symptom | Fix |
|---|---|
| Workflow fails at "deploy" with *Get Pages site failed* or 404 | Pages isn't enabled yet: Settings → Pages → Source: **GitHub Actions**. |
| `make site-publish`: *could not find any workflows named pages.yml* | The workflow isn't on `origin/main` yet: commit and `git push` first. |
| Push to main didn't deploy | Only changes under `site/`, `docs/screenshots/` or the workflow trigger it. Use `make site-publish`. |
| Page loads without styling | A 404 on `assets/style.css` in the browser console: check `site/assets/` was committed. |
| "Domain does not resolve to the GitHub Pages server" | DNS not propagated yet, or the CNAME has a path in it (it must be just `hartfordfive.github.io`). |
| Old content after a deploy | Hard-refresh (Cmd+Shift+R); the CDN caches up to 10 minutes. |

---

## What's in `site/`

```
site/
├─ index.html            the page (all sections)
├─ assets/
│  ├─ style.css          design tokens, light + dark themes, responsive layout
│  ├─ site.js            tabs, product tour, lightbox, copy buttons (no dependencies)
│  ├─ logo.svg           favicon
│  ├─ apple-touch-icon.png  home-screen icon (180×180)
│  ├─ og-image.png       social preview card (1200×630)
│  └─ screens/           git-ignored copies of docs/screenshots/*.png (make site / the workflow)
├─ sitemap.xml           for Search Console
├─ README.md             (not published)
└─ DEPLOY.md             this guide (not published)
```
