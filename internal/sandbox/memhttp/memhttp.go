// Package memhttp is an in-memory replacement for httptest.NewServer.
//
// Requests are dispatched straight to an http.Handler through a custom
// RoundTripper: no socket is opened and no port is bound, so HTTP-based tests
// work inside the strictest sandbox (no local binding, no network). Only the
// fake host BaseURL is served; a request to any other host fails, so a test
// can never fall through to a real endpoint.
//
// It is imported only by _test.go files.
package memhttp

import (
	"fmt"
	"net/http"
	"net/http/httptest"
)

// Host is the reserved fake host every in-memory server answers on.
const Host = "driftguard.test"

// BaseURL is the URL to hand to code under test in place of a real endpoint.
const BaseURL = "https://" + Host

// Server is an in-memory HTTP endpoint.
type Server struct {
	URL     string
	handler http.Handler
}

// New returns an in-memory server for h.
func New(h http.Handler) *Server { return &Server{URL: BaseURL, handler: h} }

// Client returns an *http.Client whose transport serves requests from the
// handler in memory.
func (s *Server) Client() *http.Client { return &http.Client{Transport: s} }

// RoundTrip implements http.RoundTripper.
func (s *Server) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.Host != Host {
		return nil, fmt.Errorf("memhttp: refusing request to %q (only %s is served in tests)", req.URL.Host, Host)
	}
	if err := req.Context().Err(); err != nil {
		return nil, err
	}
	rec := httptest.NewRecorder()
	in := req.Clone(req.Context())
	in.RequestURI = req.URL.RequestURI()
	in.RemoteAddr = "192.0.2.1:1234"
	if in.Body == nil {
		in.Body = http.NoBody
	}
	s.handler.ServeHTTP(rec, in)
	resp := rec.Result()
	resp.Request = req
	return resp, nil
}

// Close is a no-op, kept so call sites read like httptest.
func (s *Server) Close() {}
