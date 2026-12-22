FROM golang:1.27-bookworm AS build

WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download

COPY cmd ./cmd
COPY internal ./internal
COPY web ./web
RUN CGO_ENABLED=1 go build -trimpath -ldflags="-s -w" -o /out/notifier ./cmd/notifier

FROM debian:bookworm-slim

RUN apt-get update \
    && apt-get install -y --no-install-recommends ca-certificates \
    && rm -rf /var/lib/apt/lists/* \
    && groupadd --gid 10001 notifier \
    && useradd --uid 10001 --gid 10001 --no-create-home --home-dir /data --shell /usr/sbin/nologin notifier \
    && install -d -o notifier -g notifier /data /data/scripts

COPY --from=build /out/notifier /usr/local/bin/notifier
COPY --chown=notifier:notifier scripts/ /data/scripts/

USER notifier
WORKDIR /data
VOLUME ["/data"]
EXPOSE 8080

ENTRYPOINT ["notifier"]
CMD ["-web", "0.0.0.0:8080"]
