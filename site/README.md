# esadmin product site

The landing page for esadmin, published at https://hartfordfive.github.io/esadmin/.
Plain static files: no build step, no framework. Same layout and tooling as the clickview site,
with esadmin's teal instead of clickview's amber.

```bash
make site-preview    # http://localhost:8000
make site-publish    # deploy origin/main to GitHub Pages (pushing to main also deploys)
```

Sections, basics first and detail after: hero, the basics (what it is, who it's for, a simple
diagram and a short glossary), how it works (architecture diagram), features, product tour with
screenshots, a worked example (a reindex as a task tree, then the Cancel sequence), roles & safety
(the two gates), Prometheus metrics, install tabs and what v0.1.0 was tested against.
Light and dark themes follow the visitor's system setting, with a toggle in the nav.

Screenshots are not stored twice: `site/assets/screens/*.png` is git-ignored and copied from
`docs/screenshots/` by `make site` and by the Pages workflow.

See [DEPLOY.md](DEPLOY.md) for the one-time GitHub Pages setup and an optional custom domain.
