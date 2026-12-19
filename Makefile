.PHONY: build check fmt install

VERSION := $(shell git describe --tags --always --dirty 2>/dev/null || echo unknown)
COMMIT  := $(shell git rev-parse --short HEAD 2>/dev/null || echo unknown)
LDFLAGS := -X main.version=$(VERSION) -X main.commit=$(COMMIT) -X main.binName=harness -X main.builtBy=make -X main.date=$(shell date -u +%Y-%m-%dT%H:%M:%SZ)

build:
	go build -ldflags '$(LDFLAGS)' -o harness ./cmd/harness

# install: copy the binary to ~/bin, where other sessions (DK2) pick it up.
install: build
	mkdir -p $(HOME)/bin
	install -m 0755 harness $(HOME)/bin/harness

# Tracked and new, not ignored .go files: agent worktrees under .claude/worktrees/ are ignored.
GOFILES = $(shell git ls-files -co --exclude-standard '*.go')

fmt:
	$(if $(GOFILES),gofumpt -w $(GOFILES))

# check: gofumpt, go vet and race tests. Ends with a bare OK on success.
check:
	$(if $(GOFILES),@test -z "$$(gofumpt -l $(GOFILES))" || { gofumpt -l $(GOFILES); echo "FAIL gofumpt"; exit 1; })
	go vet ./...
	go test -race -count=1 ./...
	@echo OK
