#!/usr/bin/env bash
# Publish site/ to GitHub Pages from start to finish. Run it with `make site-publish`.
#
#   1. checks the GitHub CLI (gh) is installed and logged in
#   2. turns GitHub Pages on for the repo, with "GitHub Actions" as the source
#      (does nothing if it is already set up that way)
#   3. starts the "Deploy site to Pages" workflow on origin/main
#   4. waits for it to finish and prints the site's URL
#
# It publishes what is on origin/main. It does not commit or push: it warns you
# when your local site changes aren't pushed yet.
set -euo pipefail

REPO="${REPO:-hartfordfive/esadmin}"
BRANCH="${BRANCH:-main}"
WORKFLOW="pages.yml"

say()  { printf '\033[1;36m==>\033[0m %s\n' "$*"; }
warn() { printf '\033[1;33mwarning:\033[0m %s\n' "$*" >&2; }
die()  { printf '\033[1;31merror:\033[0m %s\n' "$*" >&2; exit 1; }

# ---- 1. gh installed and logged in
command -v gh >/dev/null 2>&1 || die "the GitHub CLI (gh) is not installed.
  Install it:  brew install gh
  Then log in: gh auth login"
gh auth status --hostname github.com >/dev/null 2>&1 || die "gh is not logged in to github.com.
  Run: gh auth login   (pick GitHub.com, then HTTPS or SSH, and log in with a browser)"

# ---- the workflow must be on GitHub, and local changes won't be in the deploy
git fetch -q origin "$BRANCH" || die "could not fetch origin/$BRANCH"
git cat-file -e "origin/$BRANCH:.github/workflows/$WORKFLOW" 2>/dev/null || die ".github/workflows/$WORKFLOW is not on origin/$BRANCH yet.
  Commit and push it first: git add site .github Makefile .gitignore scripts && git commit -m 'Add product site' && git push"
git diff --quiet HEAD -- site docs/screenshots .github || warn "you have uncommitted changes in site/ or docs/screenshots/; they won't be published"
[ -z "$(git log --oneline "origin/$BRANCH..HEAD" -- site docs/screenshots .github)" ] || warn "you have local commits to the site that aren't pushed; they won't be published (git push first)"

# ---- 2. Pages on, source = GitHub Actions
say "Checking GitHub Pages on $REPO"
if build_type=$(gh api "repos/$REPO/pages" --jq .build_type 2>/dev/null); then
  if [ "$build_type" = "workflow" ]; then
    say "Pages is already on, with GitHub Actions as the source"
  else
    say "Pages is on but builds from a branch; switching the source to GitHub Actions"
    gh api -X PUT "repos/$REPO/pages" -f build_type=workflow >/dev/null \
      || die "could not switch Pages to GitHub Actions. Do it by hand: https://github.com/$REPO/settings/pages → Source: GitHub Actions"
  fi
else
  say "Turning Pages on, with GitHub Actions as the source"
  gh api -X POST "repos/$REPO/pages" -f build_type=workflow >/dev/null 2>&1 \
    || gh api -X PUT "repos/$REPO/pages" -f build_type=workflow >/dev/null 2>&1 \
    || die "could not turn Pages on. You need admin rights on $REPO, and a free plan needs the repo to be public.
  Or do it by hand: https://github.com/$REPO/settings/pages → Source: GitHub Actions"
fi

# ---- 3. start the deploy and find its run
before=$(gh run list -R "$REPO" --workflow "$WORKFLOW" --limit 1 --json databaseId --jq '.[0].databaseId // 0')
say "Starting the \"Deploy site to Pages\" workflow on $BRANCH"
gh workflow run "$WORKFLOW" -R "$REPO" --ref "$BRANCH"

run_id=""
for _ in $(seq 1 30); do
  run_id=$(gh run list -R "$REPO" --workflow "$WORKFLOW" --limit 1 --json databaseId --jq '.[0].databaseId // 0')
  [ "$run_id" != "$before" ] && [ "$run_id" != "0" ] && break
  run_id=""
  sleep 2
done
[ -n "$run_id" ] || die "the workflow was started but its run didn't show up within a minute. See https://github.com/$REPO/actions"

# ---- 4. wait for it, then print the URL
say "Waiting for run $run_id (usually under a minute): https://github.com/$REPO/actions/runs/$run_id"
gh run watch "$run_id" -R "$REPO" --exit-status --interval 5 \
  || die "the deploy failed. Logs: gh run view $run_id -R $REPO --log-failed"

url=$(gh api "repos/$REPO/pages" --jq .html_url 2>/dev/null || echo "https://${REPO%%/*}.github.io/${REPO#*/}/")
say "Published: $url"
echo "  (the CDN can take a minute or two to show the new version; hard-refresh with Cmd+Shift+R)"
