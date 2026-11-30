# Stage 1: compile the scheduler as a static binary.
FROM golang:1.27 AS build
WORKDIR /src
# Dependencies first, so they are cached when only the code changes. go.sum pins
# their checksums.
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG VERSION=dev
RUN CGO_ENABLED=0 go build -ldflags "-s -w -X main.version=${VERSION}" -o /out/gpu-scheduler ./cmd/gpu-scheduler

# Stage 2: copy only the binary into a minimal image with no shell, running as a
# non-root user, to keep the attack surface small.
FROM gcr.io/distroless/static:nonroot
COPY --from=build /out/gpu-scheduler /gpu-scheduler
# 65532 is distroless' "nonroot" user; numeric so Kubernetes can verify runAsNonRoot.
USER 65532:65532
ENTRYPOINT ["/gpu-scheduler"]
