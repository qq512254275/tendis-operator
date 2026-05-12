# Dockerfile for running E2E tests inside a Kubernetes cluster.
# The test binary runs as a Job so it shares the pod network
# and can reach Tendis pods by their ClusterIP/PodIP directly.
FROM golang:1.24 AS builder

WORKDIR /workspace
COPY go.mod go.sum ./
RUN go mod download

COPY . .
RUN CGO_ENABLED=0 GOOS=linux go test -c -o /e2e-test ./test/e2e/...

FROM debian:bookworm-slim
RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates && rm -rf /var/lib/apt/lists/*
COPY --from=builder /e2e-test /e2e-test
ENTRYPOINT ["/e2e-test"]
