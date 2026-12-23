FROM golang:1.27-bookworm AS build

WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download

COPY cmd ./cmd
COPY internal ./internal
COPY web ./web
RUN CGO_ENABLED=1 go build -trimpath -ldflags="-s -w" -o /out/notifier ./cmd/notifier

FROM debian:bookworm-slim

ARG APP_UID=10001
ARG APP_GID=10001

RUN apt-get update \
    && apt-get install -y --no-install-recommends ca-certificates \
    && rm -rf /var/lib/apt/lists/* \
    && groupadd --gid ${APP_GID} notifier \
    && useradd --uid ${APP_UID} --gid ${APP_GID} --no-create-home --home-dir /data --shell /usr/sbin/nologin notifier \
    && install -d -o notifier -g notifier /data

COPY --from=build /out/notifier /usr/local/bin/notifier

RUN printf '#!/bin/sh\nset -e\nchown -R %s:%s /data\nexec setpriv --reuid=%s --regid=%s --clear-groups /usr/local/bin/notifier "$@"\n' "${APP_UID}" "${APP_GID}" "${APP_UID}" "${APP_GID}" > /usr/local/bin/docker-entrypoint.sh \
    && chmod +x /usr/local/bin/docker-entrypoint.sh

WORKDIR /data
VOLUME ["/data"]
EXPOSE 8080

ENTRYPOINT ["/usr/local/bin/docker-entrypoint.sh"]
CMD ["-web", "0.0.0.0:8080"]
