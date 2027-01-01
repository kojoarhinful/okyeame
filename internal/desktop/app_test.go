package desktop

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestLocalAPIAccess(t *testing.T) {
	a := &app{key: "secret", saving: map[string]bool{}, tickets: map[string]bool{"once": true}}
	h := a.handler()
	do := func(method, host, path, key, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Host = host
		r.Header.Set("X-Okyeame-Key", key)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	for _, path := range []string{"/", "/app.js", "/style.css"} {
		if w := do("GET", addr, path, "", ""); w.Code != http.StatusOK || w.Body.Len() == 0 {
			t.Errorf("GET %s = %d", path, w.Code)
		}
	}
	if w := do("GET", addr, "/local/state", "wrong", ""); w.Code != http.StatusForbidden {
		t.Errorf("wrong key = %d", w.Code)
	}
	if w := do("GET", "evil.example", "/local/state", "secret", ""); w.Code != http.StatusForbidden {
		t.Errorf("wrong host = %d", w.Code)
	}
	if w := do("GET", addr, "/local/state", "secret", ""); w.Code != http.StatusOK {
		t.Errorf("right key = %d", w.Code)
	}
	if w := do("POST", addr, "/local/session", "", "once"); w.Code != http.StatusOK || w.Body.String() != "secret" {
		t.Errorf("first use of ticket = %d", w.Code)
	}
	if w := do("POST", addr, "/local/session", "", "once"); w.Code != http.StatusForbidden {
		t.Errorf("second use of ticket = %d", w.Code)
	}
}
