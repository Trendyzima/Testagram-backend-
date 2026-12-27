FROM golang:1.26-alpine AS build
WORKDIR /src
COPY go.mod go.sum* ./
RUN go mod download
COPY internal/quota ./internal/quota
COPY cmd/quota-observer ./cmd/quota-observer
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/quota-observer ./cmd/quota-observer

FROM alpine:3.22
RUN adduser -D -H -u 10001 app && mkdir -p /var/lib/blueski-quota && chown app:app /var/lib/blueski-quota
USER app
ENV BLUESKI_QUOTA_STATE_PATH=/var/lib/blueski-quota/state.json
ENV BLUESKI_QUOTA_OBSERVER_ADDR=127.0.0.1:8790
VOLUME ["/var/lib/blueski-quota"]
EXPOSE 8790
COPY --from=build /out/quota-observer /usr/local/bin/quota-observer
ENTRYPOINT ["/usr/local/bin/quota-observer"]
