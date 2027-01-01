package api

import (
	"net"
	"net/http"
	"strings"
)

// clientSourceIP returns the client address used as a rate-limit key.
// Forwarding headers are trusted only on local Unix-socket connections from the
// tailscale serve sidecar; direct TCP connections use their own host only.
func clientSourceIP(r *http.Request) string {
	if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		if ip := net.ParseIP(host); ip != nil {
			return ip.String()
		}
		return host
	}
	if ip := net.ParseIP(strings.Trim(r.RemoteAddr, "[]")); ip != nil {
		return ip.String()
	}
	if isUnixProxyRemote(r.RemoteAddr) {
		if ip := forwardedClientIP(r.Header); ip != "" {
			return ip
		}
		return "unix"
	}
	return r.RemoteAddr
}

func isUnixProxyRemote(addr string) bool {
	return addr == "" || addr == "@" || strings.HasPrefix(addr, "@") || strings.HasPrefix(addr, "/")
}

func forwardedClientIP(h http.Header) string {
	if values := h.Values("X-Forwarded-For"); len(values) > 0 {
		last := ""
		for _, value := range values {
			for _, part := range strings.Split(value, ",") {
				if ip := net.ParseIP(strings.TrimSpace(part)); ip != nil {
					last = ip.String()
				}
			}
		}
		if last != "" {
			return last
		}
	}
	if value := strings.TrimSpace(h.Get("X-Real-IP")); value != "" {
		if ip := net.ParseIP(value); ip != nil {
			return ip.String()
		}
	}
	return ""
}
