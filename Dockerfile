# Tendis Operator 镜像（多阶段构建）

FROM golang:1.24 AS builder
WORKDIR /workspace
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build -o manager ./cmd/manager

FROM debian:bookworm-slim
WORKDIR /
COPY --from=builder /workspace/manager /manager
USER 65534:65534
ENTRYPOINT ["/manager"]
