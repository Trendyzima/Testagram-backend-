FROM golang:1.26-alpine AS build
WORKDIR /src
COPY go.mod go.sum* ./
COPY internal/quota ./internal/quota
COPY cmd/d1-journal ./cmd/d1-journal
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/d1-journal ./cmd/d1-journal

FROM alpine:3.22
RUN adduser -D -H -u 10002 app && mkdir -p /var/lib/blueski-d1-journal && chown app:app /var/lib/blueski-d1-journal
USER app
ENV D1_JOURNAL_STATE_PATH=/var/lib/blueski-d1-journal/state.json
ENV D1_JOURNAL_HMAC_KEY_FILE=/run/secrets/d1_journal_hmac_key
ENV D1_QUOTA_STATE_PATH=/var/lib/blueski-d1-journal/quota-state.json
ENV D1_JOURNAL_LISTEN_ADDR=127.0.0.1:8791
VOLUME ["/var/lib/blueski-d1-journal"]
EXPOSE 8791
HEALTHCHECK --interval=15s --timeout=3s --retries=3 CMD wget -q -O /dev/null http://127.0.0.1:8791/readyz || exit 1
COPY --from=build /out/d1-journal /usr/local/bin/d1-journal
ENTRYPOINT ["/usr/local/bin/d1-journal"]
