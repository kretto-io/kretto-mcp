package ratelimit

import (
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"
)

// TestClientIP checks the client address resolution behind a trusted proxy: the forwarded headers
// are honoured only when the peer belongs to the trusted networks, the rightmost forwarded address
// outside them wins, and without trusted proxies the headers are ignored so a caller cannot choose
// its own address.
func TestClientIP(t *testing.T) {
	trusted := []netip.Prefix{
		netip.MustParsePrefix("10.0.0.0/8"),
		netip.MustParsePrefix("192.168.1.0/24"),
	}

	cases := []struct {
		name    string
		trusted []netip.Prefix
		remote  string
		xff     string
		realIP  string
		want    string
	}{
		{
			name:   "peer without headers",
			remote: "203.0.113.5:34567",
			want:   "203.0.113.5",
		},
		{
			name:    "untrusted peer cannot choose its address",
			trusted: trusted,
			remote:  "203.0.113.5:34567",
			xff:     "198.51.100.7",
			want:    "203.0.113.5",
		},
		{
			name:    "trusted proxy forwards the client address",
			trusted: trusted,
			remote:  "10.1.2.3:54321",
			xff:     "198.51.100.7",
			want:    "198.51.100.7",
		},
		{
			name:    "rightmost address outside the trusted networks wins",
			trusted: trusted,
			remote:  "10.1.2.3:54321",
			xff:     "198.51.100.7, 10.9.9.9, 192.168.1.20",
			want:    "198.51.100.7",
		},
		{
			name:    "all forwarded addresses are trusted",
			trusted: trusted,
			remote:  "10.1.2.3:54321",
			xff:     "10.9.9.9, 192.168.1.20",
			want:    "10.1.2.3",
		},
		{
			name:    "X-Real-IP is used when X-Forwarded-For is absent",
			trusted: trusted,
			remote:  "10.1.2.3:54321",
			realIP:  "198.51.100.9",
			want:    "198.51.100.9",
		},
		{
			name:    "garbage headers fall back to the peer",
			trusted: trusted,
			remote:  "10.1.2.3:54321",
			xff:     "not-an-ip",
			realIP:  "also-bad",
			want:    "10.1.2.3",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/mcp", nil)
			req.RemoteAddr = tc.remote

			if tc.xff != "" {
				req.Header.Set("X-Forwarded-For", tc.xff)
			}
			if tc.realIP != "" {
				req.Header.Set("X-Real-IP", tc.realIP)
			}

			if got := ClientIP(req, tc.trusted); got != tc.want {
				t.Errorf("ClientIP() = %q, want %q", got, tc.want)
			}
		})
	}
}
