GO            ?= go
GOLANGCI_LINT ?= golangci-lint

# The version to build in. Leave it empty in a git checkout: go then reads it from git.
VERSION ?=
LDFLAGS  = $(if $(VERSION),-ldflags "-X github.com/iSerganov/dashcam/internal/version.set=$(VERSION)")

.PHONY: build bin test lint bench tidy build.arch

build:
	$(GO) build ./...

bin:
	$(GO) build $(LDFLAGS) -o bin/ ./cmd/...

APP       := bin/Dashcam.app
APP_BUILD := swift build --package-path app --scratch-path bin/app-build -c release --arch arm64 --arch x86_64

# Builds the menu bar app for both Mac architectures, with the dashcam it runs in Terminal inside,
# and signs it ad hoc. Needs Xcode.
.PHONY: app
app:
	$(APP_BUILD)
	GOOS=darwin GOARCH=arm64 CGO_ENABLED=0 $(GO) build $(LDFLAGS) -o bin/app-build/dashcam-arm64 ./cmd/dashcam
	GOOS=darwin GOARCH=amd64 CGO_ENABLED=0 $(GO) build $(LDFLAGS) -o bin/app-build/dashcam-amd64 ./cmd/dashcam
	rm -rf $(APP)
	mkdir -p $(APP)/Contents/MacOS $(APP)/Contents/Helpers
	cp app/Info.plist $(APP)/Contents/
	cp "$$($(APP_BUILD) --show-bin-path)/Dashcam" $(APP)/Contents/MacOS/
	lipo -create -output $(APP)/Contents/Helpers/dashcam bin/app-build/dashcam-arm64 bin/app-build/dashcam-amd64
	codesign --force --sign - $(APP)/Contents/Helpers/dashcam
	codesign --force --sign - $(APP)
	codesign --verify --strict $(APP)

# Builds the product for every target it must work on: both Mac architectures with cgo, a Mac
# build and a Linux build without it, and the tests of the sockets and control packages without
# cgo. Run it on a Mac. The spikes are left out of the cgo-less build, since the sockets spike
# needs cgo. The Linux build compiles the rest of the module: the sockets package is darwin only.
build.arch:
	GOARCH=arm64 CGO_ENABLED=1 $(GO) build ./...
	GOARCH=amd64 CGO_ENABLED=1 $(GO) build ./...
	CGO_ENABLED=0 $(GO) build ./cmd/... ./internal/...
	CGO_ENABLED=0 $(GO) test -count=1 ./internal/collect/darwin/sockets/ ./internal/control/
	GOOS=linux GOARCH=amd64 $(GO) build ./...

test:
	$(GO) test -race -count=1 ./...

.PHONY: test.integration
test.integration:
	$(GO) test -race -count=1 -tags integration ./itest/

lint:
	$(GOLANGCI_LINT) run ./...

bench:
	$(GO) test -run '^$$' -bench . -benchmem ./...

tidy:
	$(GO) mod tidy

.PHONY: bench.store
bench.store:
	$(GO) test -run '^$$' -bench . -benchtime 20x -timeout 30m ./internal/store/index/

.PHONY: bench.query
bench.query:
	$(GO) test -run '^$$' -bench BenchmarkQueryFullRecords -benchtime 20x -timeout 30m ./internal/store/

.PHONY: bench.append
bench.append:
	$(GO) test -run '^$$' -bench BenchmarkAppend -benchtime 2000x ./internal/store/

.PHONY: bench.size
bench.size:
	$(GO) test -run '^$$' -bench BenchmarkSize -benchtime 1x -timeout 30m ./internal/store/

.PHONY: bench.score
bench.score:
	$(GO) test -run '^$$' -bench BenchmarkScore -benchmem ./internal/score/

.PHONY: bench.rebuild
bench.rebuild:
	$(GO) test -run '^$$' -bench BenchmarkRebuild -benchtime 3x -timeout 30m ./internal/store/

.PHONY: bench.verify
bench.verify:
	$(GO) test -run '^$$' -bench BenchmarkVerifyMillionEvents -benchtime 3x -timeout 30m ./cmd/dashcam/

.PHONY: spike.eslogger
spike.eslogger:
	$(GO) build -o bin/spike-eslogger ./spikes/eslogger
	sudo ./bin/spike-eslogger $(SPIKE_ARGS)

.PHONY: spike.sockets
spike.sockets:
	$(GO) build -o bin/spike-sockets ./spikes/sockets
	./bin/spike-sockets $(SPIKE_ARGS)

.PHONY: spike.nettop
spike.nettop:
	$(GO) build -o bin/spike-nettop ./spikes/nettop
	./bin/spike-nettop $(SPIKE_ARGS)

MACOS_VERSION =$(shell sw_vers -productVersion | cut -d. -f1-2)

.PHONY: fixtures.eslogger
fixtures.eslogger:
	$(GO) build -o bin/spike-eslogger ./spikes/eslogger
	sudo ./bin/spike-eslogger -fixtures testdata/eslogger/$(MACOS_VERSION)

VM_DURATION ?= 15m

# Run only inside a throwaway macOS VM: it records the 9 events no trigger causes, from every
# process (spikes/eslogger/README.md, "Fixtures from a VM").
.PHONY: fixtures.eslogger.vm
fixtures.eslogger.vm:
	$(GO) build -o bin/spike-eslogger ./spikes/eslogger
	sudo ./bin/spike-eslogger -fixtures testdata/eslogger/$(MACOS_VERSION) -vm -duration $(VM_DURATION)
