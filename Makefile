.PHONY: build test run version mock demo screenshots docker clean release populate site site-preview site-publish

BIN := bin/esadmin

VERSION    := $(shell cat VERSION.txt)
COMMIT     := $(shell git rev-parse --short HEAD 2>/dev/null || echo unknown)
DIRTY      := $(shell git rev-parse --git-dir >/dev/null 2>&1 && { git diff --quiet HEAD || echo -dirty; })
BUILD_DATE := $(shell date -u +%Y-%m-%dT%H:%M:%SZ)
LDFLAGS    := -s -w -X main.commit=$(COMMIT)$(DIRTY) -X main.buildDate=$(BUILD_DATE)

build:
	go build -ldflags "$(LDFLAGS)" -o $(BIN) .
	go build -o bin/mockes ./cmd/mockes

test:
	go vet ./...
	go test ./...

version:
	@echo $(VERSION) $(COMMIT)$(DIRTY)

run: build
	./$(BIN) run -c config.yaml

# Two fake clusters + esadmin on :8080, no Elasticsearch needed.
demo: build
	./bin/mockes -listen :9201 -name prod-logs -yellow & \
	./bin/mockes -listen :9202 -name staging -nodes 3 -seed 7 -security=false & \
	./$(BIN) run -c config.demo.yaml

# Needs `make demo` running in another terminal and Playwright installed.
screenshots:
	node scripts/screenshots.js http://localhost:8080 docs/screenshots

# ---- Product site (site/), deployed to GitHub Pages by .github/workflows/pages.yml
SITE_PORT ?= 8000

# Copy the current UI screenshots into the site (the Pages workflow does the same).
site:
	@cp docs/screenshots/*.png site/assets/screens/
	@echo "site/ ready ($$(ls site/assets/screens/*.png | wc -l | tr -d ' ') screenshots)"

# Preview the site on http://localhost:8000 (SITE_PORT=9000 to change).
site-preview: site
	@echo "site on http://localhost:$(SITE_PORT)  (Ctrl+C to stop)"
	python3 -m http.server $(SITE_PORT) --bind 127.0.0.1 --directory site

# Publish what is on origin/main, start to finish: checks gh is installed and
# logged in, turns GitHub Pages on (source: GitHub Actions) if needed, runs the
# deploy workflow, waits for it and prints the URL. It does not push for you.
# Pushing changes under site/ or docs/screenshots/ to main also deploys on its own.
site-publish:
	@bash scripts/site-publish.sh

docker:
	docker build --build-arg COMMIT=$(COMMIT)$(DIRTY) --build-arg BUILD_DATE=$(BUILD_DATE) \
		-t esadmin:$(VERSION) -t esadmin:latest .

# Cross-compile for the popular OS/CPU combos and package each one as
#   dist/esadmin-<version>-<os>-<arch>.tgz
# holding esadmin (esadmin.exe on Windows), config.example.yaml, README.md,
# VERSION.txt and LICENSE in a folder of the same name, plus dist/SHA256SUMS.
# Build only some: make release PLATFORMS="linux/amd64 darwin/arm64"
PLATFORMS ?= linux/amd64 linux/arm64 darwin/amd64 darwin/arm64 windows/amd64 windows/arm64
RELEASE_FILES := config.example.yaml README.md VERSION.txt LICENSE

release:
	@rm -rf dist && mkdir -p dist
	@for p in $(PLATFORMS); do \
		os=$${p%/*}; arch=$${p#*/}; ext=; \
		[ "$$os" = windows ] && ext=.exe; \
		name=esadmin-$(VERSION)-$$os-$$arch; \
		echo "building $$name.tgz"; \
		mkdir -p dist/$$name || exit 1; \
		CGO_ENABLED=0 GOOS=$$os GOARCH=$$arch go build -trimpath -ldflags "$(LDFLAGS)" \
			-o dist/$$name/esadmin$$ext . || exit 1; \
		cp $(RELEASE_FILES) dist/$$name/ || exit 1; \
		COPYFILE_DISABLE=1 tar -C dist -czf dist/$$name.tgz $$name || exit 1; \
		rm -r dist/$$name; \
	done
	@cd dist && { command -v sha256sum >/dev/null && sha256sum *.tgz || shasum -a 256 *.tgz; } > SHA256SUMS
	@ls -lh dist

# Fill a dummy index with test data on a real cluster (bash + curl only).
#   make populate                                   # 1000 docs into esadmin-test on localhost:9200
#   make populate ES_URL=https://es1:9200 ARGS="-n 50000 -a elastic:changeme -k"
ES_URL ?= http://localhost:9200
populate:
	ES_URL=$(ES_URL) bash scripts/populate.sh $(ARGS)

clean:
	rm -rf bin dist
