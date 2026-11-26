.PHONY: build test run version mock demo screenshots docker clean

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
	./bin/mockes -listen :9202 -name staging -nodes 3 -seed 7 & \
	./$(BIN) run -c config.demo.yaml

# Needs `make demo` running in another terminal and Playwright installed.
screenshots:
	node scripts/screenshots.js http://localhost:8080 docs/screenshots

docker:
	docker build --build-arg COMMIT=$(COMMIT)$(DIRTY) --build-arg BUILD_DATE=$(BUILD_DATE) \
		-t esadmin:$(VERSION) -t esadmin:latest .

clean:
	rm -rf bin
