GO ?= go
VERSION ?= $(shell tr -d '[:space:]' < VERSION 2>/dev/null || echo 0.0.0-dev)
COMMIT ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo unknown)
BUILD_TIME ?= $(shell date -u +"%Y-%m-%dT%H:%M:%SZ")

VERSION_PKG = github.com/k7airos/jinx-agent/internal/version
UNAME_S := $(shell uname -s)
ifeq ($(UNAME_S),Darwin)
	GOFLAGS_OS = -ldflags=-linkmode=external
	LDFLAGS = -ldflags="-linkmode=external -X $(VERSION_PKG).Version=$(VERSION) -X $(VERSION_PKG).Commit=$(COMMIT) -X $(VERSION_PKG).BuildTime=$(BUILD_TIME)"
else
	GOFLAGS_OS =
	LDFLAGS = -ldflags="-X $(VERSION_PKG).Version=$(VERSION) -X $(VERSION_PKG).Commit=$(COMMIT) -X $(VERSION_PKG).BuildTime=$(BUILD_TIME)"
endif

.PHONY: test race vet build build-check check version

version:
	@echo "version=$(VERSION) commit=$(COMMIT) build_time=$(BUILD_TIME)"

test:
	$(GO) test $(GOFLAGS_OS) ./... -count=1 -timeout=120s

race:
	$(GO) test -race $(GOFLAGS_OS) ./... -count=1 -timeout=180s

vet:
	$(GO) vet ./...

build:
	$(GO) build $(LDFLAGS) -o bin/jinx-agent ./cmd/jinx-agent

build-check:
	$(GO) build $(LDFLAGS) -o /dev/null ./cmd/jinx-agent

check: test vet build-check
