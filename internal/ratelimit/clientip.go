package ratelimit

import (
	"net"
	"net/http"
	"net/netip"
	"strings"
)

// ClientIP returns the client address of the request: the peer address, or the address from
// X-Forwarded-For / X-Real-IP when the peer belongs to the trusted proxies
func ClientIP(r *http.Request, trusted []netip.Prefix) string {
	peer := remoteIP(r.RemoteAddr)

	if len(trusted) == 0 || !trustedContains(trusted, peer) {
		return peer
	}

	if forwarded := r.Header.Get("X-Forwarded-For"); forwarded != "" {
		if ip := forwardedIP(forwarded, trusted); ip != "" {
			return ip
		}
	}

	if ip := parseIP(r.Header.Get("X-Real-IP")); ip != "" {
		return ip
	}

	return peer
}

// remoteIP returns the address of the peer without the port
func remoteIP(remoteAddr string) string {
	host, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		return remoteAddr
	}

	return host
}

// trustedContains reports whether the address belongs to the trusted networks
func trustedContains(trusted []netip.Prefix, ip string) bool {
	addr, err := netip.ParseAddr(ip)
	if err != nil {
		return false
	}

	for _, prefix := range trusted {
		if prefix.Contains(addr) {
			return true
		}
	}

	return false
}

// forwardedIP picks the client address from X-Forwarded-For
func forwardedIP(forwarded string, trusted []netip.Prefix) string {
	parts := strings.Split(forwarded, ",")

	for i := len(parts) - 1; i >= 0; i-- {
		ip := parseIP(parts[i])
		if ip == "" || trustedContains(trusted, ip) {
			continue
		}

		return ip
	}

	return ""
}

// parseIP returns the canonical IP from a header value
func parseIP(value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return ""
	}

	if host, _, err := net.SplitHostPort(value); err == nil {
		value = host
	}

	value = strings.Trim(value, "[]")

	parsed := net.ParseIP(value)
	if parsed == nil {
		return ""
	}

	return parsed.String()
}
