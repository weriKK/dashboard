# Pinned to the multi-arch manifest-list digest of golang:1.27-alpine.
# Bump deliberately (e.g. `docker buildx imagetools create -t golang:1.27-alpine golang:1.27-alpine@<new-digest>` or Renovate).
FROM golang:1.27-alpine@sha256:cf2fc05a29c7c40e7e14c6528ed5ca016d2b82daa1104c8004d9679589c7ed4d AS builder

WORKDIR /build
# Dependency manifests first so the download layer is cached across code changes.
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build -o /build/out/dashboard-backend .



FROM alpine:3.21

RUN apk --no-cache add ca-certificates

WORKDIR /home
COPY --from=builder /build/out/dashboard-backend .
COPY --from=builder /build/frontend ./frontend

CMD ["./dashboard-backend"]
