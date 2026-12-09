package notify

import (
	"net/http"
	"testing"

	"driftguard/internal/sandbox/memhttp"
)

// memServer serves h in memory (no socket, no port) and points this package's
// HTTP client constructor at it for the duration of the test.
func memServer(t *testing.T, h http.Handler) *memhttp.Server {
	t.Helper()
	s := memhttp.New(h)
	prev := httpClient
	httpClient = s.Client
	t.Cleanup(func() { httpClient = prev })
	return s
}
