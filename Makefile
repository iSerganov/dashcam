GO            ?= go
GOLANGCI_LINT ?= golangci-lint

# The version to build in. Leave it empty in a git checkout: go then reads it from git.
VERSION ?=
LDFLAGS  = $(if $(VERSION),-ldflags "-X github.com/iSerganov/dashcam/internal/version.set=$(VERSION)")
# The version as Apple's tools and file names have it: without the v.
NUMBER   = $(or $(VERSION:v%=%),0.0.0)

.PHONY: build bin test lint bench tidy build.arch

build:
	$(GO) build ./...

bin:
	$(GO) build -trimpath $(LDFLAGS) -o bin/ ./cmd/...

# The Mac architectures to build the app for. One can be built with the Command Line Tools alone;
# both need Xcode.
ARCHS       ?= arm64 x86_64
SWIFT_FLAGS ?=
GOARCHS      = $(ARCHS:x86_64=amd64)

APP       := bin/Dashcam.app
APP_BUILD  = swift build --package-path app --scratch-path bin/app-build -c release $(SWIFT_FLAGS) $(addprefix --arch ,$(ARCHS))

# Builds ./cmd/$(1) for ARCHS into the file $(2), with CGO_ENABLED=$(3), and signs it ad hoc.
define go_program
	for arch in $(GOARCHS); do \
		GOOS=darwin GOARCH=$$arch CGO_ENABLED=$(3) $(GO) build -trimpath $(LDFLAGS) -o bin/app-build/$(1)-$$arch ./cmd/$(1) || exit 1; \
	done
	lipo -create -output $(2) $(GOARCHS:%=bin/app-build/$(1)-%)
	codesign --force --sign - $(2)
endef

# Builds the menu bar app, with the dashcam it runs in Terminal inside, and signs it ad hoc.
.PHONY: app
app:
	$(APP_BUILD)
	rm -rf $(APP)
	mkdir -p $(APP)/Contents/MacOS $(APP)/Contents/Helpers
	cp app/Info.plist $(APP)/Contents/
	plutil -replace CFBundleShortVersionString -string $(NUMBER) $(APP)/Contents/Info.plist
	cp "$$($(APP_BUILD) --show-bin-path)/Dashcam" $(APP)/Contents/MacOS/
	$(call go_program,dashcam,$(APP)/Contents/Helpers/dashcam,0)
	codesign --force --sign - $(APP)
	codesign --verify --strict $(APP)

# Builds the installer package: dashcam, dashcamd and the app for both architectures. The package
# only carries them, and its postinstall runs dashcam install, which copies them into place.
.PHONY: pkg
pkg: app
	rm -rf bin/pkg
	mkdir -p bin/pkg/scripts
	cp packaging/postinstall bin/pkg/scripts/
	cp -R $(APP) bin/pkg/scripts/
	$(call go_program,dashcam,bin/pkg/scripts/dashcam,1)
	$(call go_program,dashcamd,bin/pkg/scripts/dashcamd,1)
	pkgbuild --nopayload --scripts bin/pkg/scripts --identifier com.github.iserganov.dashcam.pkg --version $(NUMBER) bin/pkg/dashcam.pkg
	productbuild --synthesize --product packaging/requirements.plist --package bin/pkg/dashcam.pkg bin/pkg/distribution.xml
	productbuild --distribution bin/pkg/distribution.xml --package-path bin/pkg bin/dashcam-$(NUMBER).pkg

# Checks the release settings.
.PHONY: release.check
release.check:
	goreleaser check

# Builds what a release holds, into bin/ and dist/, without signing or publishing it.
.PHONY: release.dry
release.dry:
	goreleaser release --snapshot --clean --skip=sign

# Prints the Homebrew formula that builds the source archive at URL, whose SHA-256 is SHA256.
.PHONY: formula
formula:
	@sed -e 's|@URL@|$(URL)|' -e 's|@SHA256@|$(SHA256)|' packaging/dashcam.rb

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

# Runs five incident replays under a real, temporary dashcamd (gate1/README.md). It asks for sudo.
.PHONY: gate1
gate1: bin
	./gate1/replays.sh

DURATION ?= 600

# Measures the installed recorder's CPU use for DURATION seconds, while an agent works.
.PHONY: gate1.cpu
gate1.cpu: bin
	./gate1/cpu.sh $(DURATION)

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

# Where clang and llvm-strip are, with a slash at the end. Apple's clang cannot compile for BPF, so
# a Mac uses Homebrew's. Empty means the PATH.
LLVM_BIN ?= $(addsuffix /bin/,$(shell brew --prefix llvm 2>/dev/null))

# Compiles the eBPF spike's probes and writes the Go code that embeds them. Neither is in git.
.PHONY: generate.ebpf
generate.ebpf:
	$(GO) tool bpf2go -go-package main -tags linux,ebpf -target bpfel -output-dir spikes/ebpf \
		-cc $(LLVM_BIN)clang -strip $(LLVM_BIN)llvm-strip probes spikes/ebpf/probes.c -- -O2 -Wall -Werror

# The eBPF spike runs in a container, on the kernel that Docker has: this machine's own on Linux, and
# the one of Docker's virtual machine on a Mac.
EBPF_ENV = GOOS=linux CGO_ENABLED=0
EBPF_RUN = docker run --rm --privileged --pid=host -v "$(CURDIR)/bin:/spike:ro" -v "$(CURDIR)/spikes/ebpf/load.sh:/load.sh:ro" golang:1.27

.PHONY: build.ebpf
build.ebpf: generate.ebpf
	$(EBPF_ENV) $(GO) build -trimpath -tags ebpf -o bin/spike-ebpf ./spikes/ebpf

.PHONY: test.ebpf
test.ebpf: generate.ebpf
	$(EBPF_ENV) $(GO) test -c -trimpath -tags ebpf -o bin/spike-ebpf.test ./spikes/ebpf
	$(EBPF_RUN) /spike/spike-ebpf.test

.PHONY: lint.ebpf
lint.ebpf: generate.ebpf
	$(EBPF_ENV) $(GOLANGCI_LINT) run --build-tags ebpf ./spikes/ebpf/

.PHONY: spike.ebpf spike.ebpf.hooks spike.ebpf.check
spike.ebpf: spike.ebpf.hooks spike.ebpf.check

spike.ebpf.hooks: build.ebpf
	$(EBPF_RUN) /spike/spike-ebpf hooks

spike.ebpf.check: build.ebpf
	$(EBPF_RUN) /spike/spike-ebpf check

.PHONY: spike.ebpf.load
spike.ebpf.load: build.ebpf
	$(EBPF_RUN) /spike/spike-ebpf measure -- /load.sh
	$(EBPF_RUN) /spike/spike-ebpf overhead -- /load.sh

# Measures an agent that works in the container CONTAINER, for DURATION seconds.
.PHONY: spike.ebpf.agent
spike.ebpf.agent: build.ebpf
	@test -n "$(CONTAINER)" || { echo "name the agent's container: make $@ CONTAINER=dashcam-agent" >&2; exit 1; }
	pid=$$(docker inspect --format '{{.State.Pid}}' "$(CONTAINER)") && \
		$(EBPF_RUN) /spike/spike-ebpf measure -duration $(DURATION)s -pid $$pid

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
