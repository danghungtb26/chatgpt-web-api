FROM golang:1.24-alpine AS build
WORKDIR /src
COPY go.mod ./
COPY *.go ./
RUN go mod tidy && go test ./... && CGO_ENABLED=0 go build -trimpath -o /out/chathub .

FROM alpine:3.22
RUN apk add --no-cache ca-certificates tini && adduser -D -H -u 10001 hub && mkdir /data && chown hub:hub /data
COPY --from=build /out/chathub /usr/local/bin/chathub
USER hub
WORKDIR /data
ENV CHATHUB_LISTEN=0.0.0.0:8080 CHATHUB_DB_PATH=/data/chathub.db
EXPOSE 8080
ENTRYPOINT ["/sbin/tini","--","/usr/local/bin/chathub"]
