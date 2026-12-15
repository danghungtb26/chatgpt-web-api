# syntax=docker/dockerfile:1

FROM golang:1.24-alpine AS build
WORKDIR /src
COPY go.mod ./
COPY cmd ./cmd
COPY internal ./internal
RUN CGO_ENABLED=0 go build -trimpath -ldflags='-s -w' -o /out/gptweb2api ./cmd/gptweb2api

FROM alpine:3.22 AS certificates
RUN apk add --no-cache ca-certificates \
	&& mkdir -p /data \
	&& chown 65532:65532 /data

FROM scratch
COPY --from=certificates /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=certificates --chown=65532:65532 /data /data
COPY --from=build /out/gptweb2api /gptweb2api
WORKDIR /data
VOLUME ["/data"]
USER 65532:65532
EXPOSE 8787
ENTRYPOINT ["/gptweb2api"]
