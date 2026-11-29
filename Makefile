CLUSTER   ?= gpu-sched
IMG       ?= gpu-scheduler:dev
VERSION   ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS   := -s -w -X main.version=$(VERSION)

.PHONY: all build test vet fmt lint docker-build kind-up kind-down fake-gpus kind-load gpus wasm web-deps web-dev web-build clean

all: lint test build

build:
	CGO_ENABLED=0 go build -ldflags "$(LDFLAGS)" -o bin/ ./cmd/...

test:
	go test -race -cover ./...

vet:
	go vet ./...

fmt:
	gofmt -s -w .

lint: vet
	@test -z "$$(gofmt -l .)" || (echo "gofmt needed:"; gofmt -l .; exit 1)

docker-build:
	docker build --build-arg VERSION=$(VERSION) -t $(IMG) .

kind-up:
	CLUSTER=$(CLUSTER) ./hack/kind-up.sh

kind-down:
	kind delete cluster --name $(CLUSTER)

fake-gpus:
	CLUSTER=$(CLUSTER) ./hack/fake-gpus.sh

kind-load: docker-build
	kind load docker-image $(IMG) --name $(CLUSTER)

gpus:
	@kubectl --context kind-$(CLUSTER) get nodes \
	  -o custom-columns='NODE:.metadata.name,GPUS:.status.allocatable.nvidia\.com/gpu,RACK:.metadata.labels.topology\.gpu-scheduler\.io/rack,MODEL:.metadata.labels.node\.gpu-scheduler\.io/gpu-model'

# Browser build: the simulator compiled to WebAssembly, served by the Vite dashboard.
wasm:
	GOOS=js GOARCH=wasm go build -ldflags "-s -w" -o web/public/gpusim.wasm ./cmd/wasm
	cp "$$(go env GOROOT)/lib/wasm/wasm_exec.js" web/public/

web-deps:
	cd web && npm ci

web-dev: wasm
	cd web && npm run dev

web-build: wasm
	cd web && npm run build

clean:
	rm -rf bin
