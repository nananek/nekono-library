# syntax=docker/dockerfile:1

FROM golang:1.26-bookworm AS build
ARG APP_VERSION=dev
ARG GOPROXY=https://proxy.golang.org,direct
ARG GOSUMDB=sum.golang.org
ENV GOPROXY=${GOPROXY} GOSUMDB=${GOSUMDB}
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG GOOGLE_FONTS_COMMIT=d50d12f162efc7bde4ce60f64b03949c56c9f317
RUN set -eux; \
    if ! command -v curl >/dev/null 2>&1; then \
      apt-get update; \
      apt-get install -y --no-install-recommends curl ca-certificates; \
      rm -rf /var/lib/apt/lists/*; \
    fi; \
    mkdir -p internal/web/static/fonts; \
    base="https://raw.githubusercontent.com/google/fonts/${GOOGLE_FONTS_COMMIT}"; \
    curl -fsSL --retry 3 --retry-delay 2 "${base}/ofl/notosansjp/NotoSansJP%5Bwght%5D.ttf" -o internal/web/static/fonts/NotoSansJP.ttf; \
    curl -fsSL --retry 3 --retry-delay 2 "${base}/ofl/notoserifjp/NotoSerifJP%5Bwght%5D.ttf" -o internal/web/static/fonts/NotoSerifJP.ttf; \
    curl -fsSL --retry 3 --retry-delay 2 "${base}/ofl/notosansjp/OFL.txt" -o internal/web/static/fonts/OFL-NotoSansJP.txt; \
    curl -fsSL --retry 3 --retry-delay 2 "${base}/ofl/notoserifjp/OFL.txt" -o internal/web/static/fonts/OFL-NotoSerifJP.txt; \
    test -s internal/web/static/fonts/NotoSansJP.ttf; \
    test -s internal/web/static/fonts/NotoSerifJP.ttf; \
    test -s internal/web/static/fonts/OFL-NotoSansJP.txt; \
    test -s internal/web/static/fonts/OFL-NotoSerifJP.txt
RUN CGO_ENABLED=1 go build -trimpath -ldflags="-s -w" -o /out/library-server ./cmd/library-server \
 && mkdir -p /out/rootfs/run/library /out/rootfs/var/cache/library \
 && chown 10001:10001 /out/rootfs/run/library /out/rootfs/var/cache/library \
 && chmod 0775 /out/rootfs/run/library /out/rootfs/var/cache/library

FROM gcr.io/distroless/cc-debian12:latest
ARG APP_VERSION=dev
ENV APP_VERSION=${APP_VERSION}
COPY --from=build --chown=10001:10001 /out/library-server /usr/local/bin/library-server
COPY --from=build --chown=10001:10001 /out/rootfs/run/ /run/
COPY --from=build --chown=10001:10001 /out/rootfs/var/ /var/
ENTRYPOINT ["/usr/local/bin/library-server", "drop-privs", "10001:10001", "--", "/usr/local/bin/library-server"]
