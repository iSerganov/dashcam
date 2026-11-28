GO            ?= go
GOLANGCI_LINT ?= golangci-lint

.PHONY: build test lint bench tidy

build:
	$(GO) build ./...

test:
	$(GO) test -race -count=1 ./...

lint:
	$(GOLANGCI_LINT) run ./...

bench:
	$(GO) test -run '^$$' -bench . -benchmem ./...

tidy:
	$(GO) mod tidy
