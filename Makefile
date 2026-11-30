# Common tasks. Run `make <target>`, e.g. `make test` or `make web-dev`.

# Settings you can override, e.g. `make kind-up CLUSTER=test`.
CLUSTER   ?= gpu-sched
IMG       ?= gpu-scheduler:dev
VERSION   ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS   := -s -w -X main.version=$(VERSION)
TRIALS    ?= 5

.PHONY: all build test vet fmt lint docker-build kind-up kind-down fake-gpus kind-load deploy undeploy demos validate gpus wasm web-deps web-dev web-build clean

# Everything CI checks: formatting and vet, tests, then build.
all: lint test build

# Build the binaries in cmd/ into bin/.
build:
	CGO_ENABLED=0 go build -ldflags "$(LDFLAGS)" -o bin/ ./cmd/...

# Run all Go tests with the race detector and coverage.
test:
	go test -race -cover ./...

# Catch common Go mistakes.
vet:
	go vet ./...

# Reformat all Go code.
fmt:
	gofmt -s -w .

# Fail if any Go file is not gofmt-formatted.
lint: vet
	@test -z "$$(gofmt -l .)" || (echo "gofmt needed:"; gofmt -l .; exit 1)

# Build the scheduler container image.
docker-build:
	docker build --build-arg VERSION=$(VERSION) -t $(IMG) .

# Create a local Kubernetes cluster (4 workers) with emulated GPUs and rack labels.
kind-up:
	CLUSTER=$(CLUSTER) ./hack/kind-up.sh

# Delete the local cluster.
kind-down:
	kind delete cluster --name $(CLUSTER)

# Re-apply the emulated GPUs and labels (needed again after a kubelet restart).
fake-gpus:
	CLUSTER=$(CLUSTER) ./hack/fake-gpus.sh

# Copy the scheduler image into the local cluster.
kind-load: docker-build
	kind load docker-image $(IMG) --name $(CLUSTER)

# Build the scheduler image, load it into the kind cluster and (re)deploy it there.
deploy: kind-load
	kubectl --context kind-$(CLUSTER) apply -f deploy/
	kubectl --context kind-$(CLUSTER) -n gpu-scheduler rollout restart deployment/gpu-scheduler
	kubectl --context kind-$(CLUSTER) -n gpu-scheduler rollout status deployment/gpu-scheduler --timeout=120s

# Run the four interview demos against the scheduler deployed in kind. Each narrates,
# checks the result (failing loudly if wrong) and cleans up after itself.
demos:
	CLUSTER=$(CLUSTER) ./hack/demo-gang.sh
	CLUSTER=$(CLUSTER) ./hack/demo-topology.sh
	CLUSTER=$(CLUSTER) ./hack/demo-binpack.sh
	CLUSTER=$(CLUSTER) ./hack/demo-reclaim.sh

# Run the simulator's failure stories through the real default scheduler in kind and
# compare with what the baseline model predicts. TRIALS sets the repeats.
validate:
	CLUSTER=$(CLUSTER) TRIALS=$(TRIALS) ./hack/validate-baseline.sh

# Remove the scheduler from the kind cluster.
undeploy:
	kubectl --context kind-$(CLUSTER) delete -f deploy/ --ignore-not-found

# Show each node with its GPU count, rack and GPU model.
gpus:
	@kubectl --context kind-$(CLUSTER) get nodes \
	  -o custom-columns='NODE:.metadata.name,GPUS:.status.allocatable.nvidia\.com/gpu,RACK:.metadata.labels.topology\.gpu-scheduler\.io/rack,MODEL:.metadata.labels.node\.gpu-scheduler\.io/gpu-model'

# Browser build: the simulator compiled to WebAssembly, served by the Vite dashboard.
wasm:
	GOOS=js GOARCH=wasm go build -ldflags "-s -w" -o web/public/gpusim.wasm ./cmd/wasm
	cp "$$(go env GOROOT)/lib/wasm/wasm_exec.js" web/public/

# Install the dashboard's JavaScript dependencies (once).
web-deps:
	cd web && npm ci

# Build the simulator and serve the dashboard locally with live reload.
web-dev: wasm
	cd web && npm run dev

# Build the dashboard for publishing (output in web/dist).
web-build: wasm
	cd web && npm run build

# Remove built binaries.
clean:
	rm -rf bin
