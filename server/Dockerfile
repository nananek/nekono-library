# syntax=docker/dockerfile:1

FROM golang:1.26-bookworm AS build
ARG GOPROXY=https://proxy.golang.org,direct
ARG GOSUMDB=sum.golang.org
ENV GOPROXY=${GOPROXY} GOSUMDB=${GOSUMDB}
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=1 go build -trimpath -ldflags="-s -w" -o /out/library-server ./cmd/library-server \
 && mkdir -p /out/rootfs/run/library /out/rootfs/var/cache/library \
 && chown 10001:10001 /out/rootfs/run/library /out/rootfs/var/cache/library \
 && chmod 0775 /out/rootfs/run/library /out/rootfs/var/cache/library

FROM gcr.io/distroless/cc-debian12:latest
COPY --from=build --chown=10001:10001 /out/library-server /usr/local/bin/library-server
COPY --from=build --chown=10001:10001 /out/rootfs/run/ /run/
COPY --from=build --chown=10001:10001 /out/rootfs/var/ /var/
ENTRYPOINT ["/usr/local/bin/library-server", "drop-privs", "10001:10001", "--", "/usr/local/bin/library-server"]
