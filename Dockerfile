FROM golang:1.27.4-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG TESTAGRAM_BUILD_REVISION=unknown
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w -X main.buildRevision=${TESTAGRAM_BUILD_REVISION}" -o /out/testagram-api ./cmd/api

FROM alpine:3.25
ARG TESTAGRAM_BUILD_REVISION=unknown
LABEL org.opencontainers.image.revision=$TESTAGRAM_BUILD_REVISION
RUN addgroup -S app && adduser -S -G app app && apk add --no-cache ca-certificates wget
WORKDIR /app
COPY --from=build /out/testagram-api /app/testagram-api
USER app
ENV LISTEN_ADDR=:8080
EXPOSE 8080 8082 2525
ENTRYPOINT ["/app/testagram-api"]
