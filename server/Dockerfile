# syntax=docker/dockerfile:1

FROM golang:1.26-bookworm AS build
ARG APP_VERSION=dev
ARG GOPROXY=https://proxy.golang.org,direct
ARG GOSUMDB=sum.golang.org
ENV GOPROXY=${GOPROXY} GOSUMDB=${GOSUMDB}
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
ARG GOOGLE_FONTS_COMMIT=d50d12f162efc7bde4ce60f64b03949c56c9f317
ARG MPLUS_FONTS_COMMIT=eb604901d6f04b6f7f2a84b0378c58df84a9dba6
RUN set -eux; \
    if ! command -v curl >/dev/null 2>&1; then \
      apt-get update; \
      apt-get install -y --no-install-recommends curl ca-certificates; \
      rm -rf /var/lib/apt/lists/*; \
    fi; \
    mkdir -p /out/fonts; \
    base="https://raw.githubusercontent.com/google/fonts/${GOOGLE_FONTS_COMMIT}"; \
    mplus_base="https://raw.githubusercontent.com/coz-m/MPLUS_FONTS/${MPLUS_FONTS_COMMIT}"; \
    curl -fsSL --retry 3 --retry-delay 2 "${base}/ofl/notosansjp/NotoSansJP%5Bwght%5D.ttf" -o /out/fonts/NotoSansJP.ttf; \
    curl -fsSL --retry 3 --retry-delay 2 "${base}/ofl/notoserifjp/NotoSerifJP%5Bwght%5D.ttf" -o /out/fonts/NotoSerifJP.ttf; \
    curl -fsSL --retry 3 --retry-delay 2 "${base}/ofl/notosansjp/OFL.txt" -o /out/fonts/OFL-NotoSansJP.txt; \
    curl -fsSL --retry 3 --retry-delay 2 "${base}/ofl/notoserifjp/OFL.txt" -o /out/fonts/OFL-NotoSerifJP.txt; \
    curl -fsSL --retry 3 --retry-delay 2 "${base}/ofl/mplusrounded1c/MPLUSRounded1c-Regular.ttf" -o /out/fonts/MPLUSRounded1c-Regular.ttf; \
    curl -fsSL --retry 3 --retry-delay 2 "${base}/ofl/mplusrounded1c/MPLUSRounded1c-Bold.ttf" -o /out/fonts/MPLUSRounded1c-Bold.ttf; \
    curl -fsSL --retry 3 --retry-delay 2 "${mplus_base}/OFL.txt" -o /out/fonts/OFL-MPLUSRounded1c.txt; \
    test -s /out/fonts/NotoSansJP.ttf; \
    test -s /out/fonts/NotoSerifJP.ttf; \
    test -s /out/fonts/OFL-NotoSansJP.txt; \
    test -s /out/fonts/OFL-NotoSerifJP.txt; \
    test -s /out/fonts/MPLUSRounded1c-Regular.ttf; \
    test -s /out/fonts/MPLUSRounded1c-Bold.ttf; \
    test -s /out/fonts/OFL-MPLUSRounded1c.txt
COPY . .
RUN mkdir -p internal/web/static/fonts \
 && cp /out/fonts/* internal/web/static/fonts/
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
