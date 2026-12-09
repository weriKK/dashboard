FROM golang:1.27-alpine AS builder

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
