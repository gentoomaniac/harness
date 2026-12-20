.PHONY: build check fmt install smoke

VERSION := $(shell git describe --tags --always --dirty 2>/dev/null || echo unknown)
COMMIT  := $(shell git rev-parse --short HEAD 2>/dev/null || echo unknown)
LDFLAGS := -X main.version=$(VERSION) -X main.commit=$(COMMIT) -X main.binName=harness -X main.builtBy=make -X main.date=$(shell date -u +%Y-%m-%dT%H:%M:%SZ)

build:
	go build -ldflags '$(LDFLAGS)' -o harness ./cmd/harness

# install: copy the binary to ~/bin, where projects that use it pick it up.
install: build
	mkdir -p $(HOME)/bin
	install -m 0755 harness $(HOME)/bin/harness

# Tracked and new, not ignored .go files: agent worktrees under .claude/worktrees/ are ignored.
GOFILES = $(shell git ls-files -co --exclude-standard '*.go')

fmt:
	$(if $(GOFILES),gofumpt -w $(GOFILES))

# check: gofumpt, go vet and race tests, with HARNESS_OFFLINE=1 (no test may call a real model). Ends with a bare OK on success.
check: export HARNESS_OFFLINE = 1
check:
	$(if $(GOFILES),@test -z "$$(gofumpt -l $(GOFILES))" || { gofumpt -l $(GOFILES); echo "FAIL gofumpt"; exit 1; })
	go vet ./...
	go test -race -count=1 ./...
	@echo OK

# smoke: the live smoke test against the real Ollama (127.0.0.1:11434, model gpt-oss:20b): the
# hello example, then one triage call of the flaky-project example, then its report. Not part of
# check; it needs the model server and takes a minute. Scratch: ~/.cache/local-harness-work/smoke.XXXXXX.
smoke: build
	scripts/smoke.sh ./harness
