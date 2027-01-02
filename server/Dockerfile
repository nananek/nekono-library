# syntax=docker/dockerfile:1

FROM golang:1.26-bookworm@sha256:d82c8c8dab5c865232fec0667bc1d1e7796800739ec1cac0c9ba88dd744adeb0 AS build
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
    printf '%s  %s\n' \
      'c2f3b4d463500a2ddcd3849cded1fceeb9fd6d1c32e6cbecd568453ba50fc68f' /out/fonts/NotoSansJP.ttf \
      '2fd527ba12b6a44ec30d796d633360da0aeba6c5d4af1304ce12bb4dc15a7dfc' /out/fonts/NotoSerifJP.ttf \
      '1c05c68c34f9708415aada51f17e1b0092d2cea709bf4a94cd38114f9e73d7d9' /out/fonts/OFL-NotoSansJP.txt \
      '5e0da210fb04058a8c0087985d2d456b931c2579811a49655721d3cf0c36b6d6' /out/fonts/OFL-NotoSerifJP.txt \
      'fd003ca21668b7f1ab5665accd1a785587b75e18b8edff65c663fa6facefd882' /out/fonts/MPLUSRounded1c-Regular.ttf \
      'c698330e24aadd0da80cab1f321eee9c052d41b66ef84e7e5379e81fb084a890' /out/fonts/MPLUSRounded1c-Bold.ttf \
      '04971e3fcee60b247395150d93b3616f6a0b092572332c96187b472976553abc' /out/fonts/OFL-MPLUSRounded1c.txt \
      | sha256sum -c -; \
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

FROM gcr.io/distroless/cc-debian12:latest@sha256:e5d81ddde149641e2a9ba55be4545bc125c67de07508b03ba4c22e6eb0ded5aa
ARG APP_VERSION=dev
ENV APP_VERSION=${APP_VERSION}
COPY --from=build --chown=10001:10001 /out/library-server /usr/local/bin/library-server
COPY --from=build --chown=10001:10001 /out/rootfs/run/ /run/
COPY --from=build --chown=10001:10001 /out/rootfs/var/ /var/
ENTRYPOINT ["/usr/local/bin/library-server", "drop-privs", "10001:10001", "--", "/usr/local/bin/library-server"]
