FROM golang:1.23-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/minigo ./cmd/server

FROM alpine:3.21
RUN apk add --no-cache ca-certificates tzdata && \
    addgroup -S app && adduser -S -G app app && \
    mkdir -p /app /data/uploads && chown -R app:app /app /data/uploads
WORKDIR /app
COPY --from=build /out/minigo /app/minigo
USER app
EXPOSE 8808
HEALTHCHECK --interval=10s --timeout=3s --start-period=10s --retries=3 \
    CMD wget -q -O /dev/null http://127.0.0.1:8808/api/ready || exit 1
ENTRYPOINT ["/app/minigo"]
