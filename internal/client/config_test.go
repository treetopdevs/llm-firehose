package client_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"agentfirehose/internal/client"
)

// Any local process can hold the port, so its answer must not be read without
// limit.
func TestConfigRefusesAnOversizeAnswer(t *testing.T) {
	size := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"privacy_mode":"` + strings.Repeat("x", size) + `"}`))
	}))
	defer server.Close()
	if _, err := client.New(server.URL).Config(context.Background()); err != nil {
		t.Fatalf("small answer: %v", err)
	}
	size = 2 << 20
	if _, err := client.New(server.URL).Config(context.Background()); err == nil {
		t.Fatal("a 2 MiB answer was accepted")
	}
}
