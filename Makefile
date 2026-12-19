.PHONY: build check fmt

build:
	go build -o harness ./cmd/harness

fmt:
	gofumpt -w .

check:
	@test -z "$$(gofumpt -l .)" || { gofumpt -l .; echo "FAIL gofumpt"; exit 1; }
	go vet ./...
	go test -race -count=1 ./...
	@echo OK
