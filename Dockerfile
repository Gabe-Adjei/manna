# Stage 1: compile the scheduler as a static binary.
FROM golang:1.27 AS build
WORKDIR /src
COPY go.mod ./
RUN go mod download
COPY . .
ARG VERSION=dev
RUN CGO_ENABLED=0 go build -ldflags "-s -w -X main.version=${VERSION}" -o /out/gpu-scheduler ./cmd/gpu-scheduler

# Stage 2: copy only the binary into a minimal image with no shell, running as a
# non-root user, to keep the attack surface small.
FROM gcr.io/distroless/static:nonroot
COPY --from=build /out/gpu-scheduler /gpu-scheduler
USER nonroot:nonroot
ENTRYPOINT ["/gpu-scheduler"]
