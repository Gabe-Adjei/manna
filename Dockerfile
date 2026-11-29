FROM golang:1.27 AS build
WORKDIR /src
COPY go.mod ./
RUN go mod download
COPY . .
ARG VERSION=dev
RUN CGO_ENABLED=0 go build -ldflags "-s -w -X main.version=${VERSION}" -o /out/gpu-scheduler ./cmd/gpu-scheduler

FROM gcr.io/distroless/static:nonroot
COPY --from=build /out/gpu-scheduler /gpu-scheduler
USER nonroot:nonroot
ENTRYPOINT ["/gpu-scheduler"]
