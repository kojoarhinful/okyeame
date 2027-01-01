package server

import (
	"net/http/httptest"
	"testing"
)

func TestLocalRequest(t *testing.T) {
	for _, c := range []struct {
		host, origin string
		want         bool
	}{
		{"127.0.0.1:8080", "", true},
		{"localhost:8080", "http://localhost:8080", true},
		{"[::1]:8080", "", true},
		{"evil.example", "", false},
		{"127.0.0.1:8080", "https://evil.example", false},
	} {
		r := httptest.NewRequest("POST", "/api/meetings", nil)
		r.Host = c.host
		if c.origin != "" {
			r.Header.Set("Origin", c.origin)
		}
		if got := localRequest(r); got != c.want {
			t.Errorf("host %q origin %q = %v, want %v", c.host, c.origin, got, c.want)
		}
	}
}
