# Build on GitHub-hosted runners or a developer machine; never compile on the free-tier VPS.
FROM golang:1.26-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
COPY cmd/video-feed-ingest ./cmd/video-feed-ingest
COPY internal/federationrelay ./internal/federationrelay
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/video-feed-ingest ./cmd/video-feed-ingest

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build --chown=10001:10001 /out/video-feed-ingest /video-feed-ingest
USER 10001:10001
ENV INGEST_LISTEN_ADDR=0.0.0.0:8788
ENTRYPOINT ["/video-feed-ingest"]
