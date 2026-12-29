#!/usr/bin/env python3
"""Minimal TCP-to-Unix-domain-socket proxy for serving the app on localhost in E2E tests.

The production server listens on a Unix socket; Playwright needs an HTTP origin.
This proxy forwards raw TCP bytes bidirectionally to the app UDS.
"""
import socket
import sys
import threading


def relay(src: socket.socket, dst: socket.socket) -> None:
    try:
        while True:
            data = src.recv(65536)
            if not data:
                break
            dst.sendall(data)
    except OSError:
        pass
    finally:
        try:
            dst.shutdown(socket.SHUT_WR)
        except OSError:
            pass


def handle(conn: socket.socket, uds_path: str) -> None:
    upstream = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
    try:
        upstream.connect(uds_path)
    except OSError:
        conn.close()
        return
    t = threading.Thread(target=relay, args=(conn, upstream), daemon=True)
    t.start()
    relay(upstream, conn)
    t.join(timeout=1)
    conn.close()
    upstream.close()


def main() -> None:
    if len(sys.argv) != 3:
        sys.exit("usage: uds_proxy.py <uds-path> <port>")
    uds_path = sys.argv[1]
    port = int(sys.argv[2])

    server = None
    try:
        server = socket.socket(socket.AF_INET6, socket.SOCK_STREAM)
        server.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
        server.setsockopt(socket.IPPROTO_IPV6, socket.IPV6_V6ONLY, 0)
        server.bind(("::", port))
    except OSError:
        if server is not None:
            server.close()
        server = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
        server.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
        server.bind(("127.0.0.1", port))
    server.listen(128)
    while True:
        conn, _ = server.accept()
        threading.Thread(target=handle, args=(conn, uds_path), daemon=True).start()


if __name__ == "__main__":
    main()
