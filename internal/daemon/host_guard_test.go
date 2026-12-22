package daemon

import (
	"bufio"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// A page that rebinds its own hostname to 127.0.0.1 is same-origin with the
// daemon, so its GETs carry no Origin header. Only the Host header gives it away.
func TestLocalAPIRejectsForeignHosts(t *testing.T) {
	handler := testServer(t, testConfig(t)).Config.Handler
	for _, tc := range []struct {
		host string
		want int
	}{
		{"127.0.0.1:4517", http.StatusOK},
		{"127.0.0.1", http.StatusOK},
		{"localhost:4517", http.StatusOK},
		{"LOCALHOST", http.StatusOK},
		{"localhost.:4517", http.StatusOK},
		{"[::1]:4517", http.StatusOK},
		{"[::1]", http.StatusOK},
		{"evil.example:4517", http.StatusForbidden},
		{"evil.example", http.StatusForbidden},
		{"localhost.evil.example:4517", http.StatusForbidden},
		{"127.0.0.1.evil.example:4517", http.StatusForbidden},
		{"192.168.1.10:4517", http.StatusForbidden},
		{"0.0.0.0:4517", http.StatusForbidden},
		{"", http.StatusForbidden},
	} {
		for _, path := range []string{"/health", "/events", "/sessions", "/config"} {
			req := httptest.NewRequest(http.MethodGet, path, nil)
			req.Host = tc.host
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, req)
			if w.Code != tc.want {
				t.Errorf("GET %s with Host %q = %d, want %d", path, tc.host, w.Code, tc.want)
			}
		}
	}
}

// An allowlisted Origin must not excuse a foreign Host, on any method.
func TestLocalAPIForeignHostWinsOverAllowedOrigin(t *testing.T) {
	handler := testServer(t, testConfig(t)).Config.Handler
	for _, method := range []string{http.MethodOptions, http.MethodPost} {
		req := httptest.NewRequest(method, "/config", strings.NewReader("{}"))
		req.Host = "evil.example:4517"
		req.Header.Set("Origin", "tauri://localhost")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		if w.Code != http.StatusForbidden || w.Header().Get("Access-Control-Allow-Origin") != "" {
			t.Errorf("%s = %d, allow-origin %q; want 403 and none", method, w.Code, w.Header().Get("Access-Control-Allow-Origin"))
		}
	}
}

// The check must hold on the wire, for the live stream too.
func TestServedStreamRejectsForeignHost(t *testing.T) {
	addr := testServer(t, testConfig(t)).Listener.Addr().String()
	conn, err := net.DialTimeout("tcp", addr, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(10 * time.Second))
	fmt.Fprint(conn, "GET /events/stream HTTP/1.1\r\nHost: evil.example\r\n\r\n")
	line, err := bufio.NewReader(conn).ReadString('\n')
	if err != nil || !strings.Contains(line, "403") {
		t.Fatalf("status line = %q, err = %v; want 403", line, err)
	}
}
