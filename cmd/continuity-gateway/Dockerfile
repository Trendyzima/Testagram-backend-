FROM golang:1.26-alpine AS build
WORKDIR /src
COPY go.mod go.sum* ./
COPY cmd/continuity-gateway ./cmd/continuity-gateway
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/continuity-gateway ./cmd/continuity-gateway

FROM alpine:3.22
RUN adduser -D -H -u 10003 app
USER app
ENV CONTINUITY_GATEWAY_ADDR=0.0.0.0:8788
EXPOSE 8788
HEALTHCHECK --interval=15s --timeout=3s --retries=3 CMD wget -q -O /dev/null http://127.0.0.1:8788/_gateway/healthz || exit 1
COPY --from=build /out/continuity-gateway /usr/local/bin/continuity-gateway
ENTRYPOINT ["/usr/local/bin/continuity-gateway"]
