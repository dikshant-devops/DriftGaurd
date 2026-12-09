package llm

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestOllamaSuggest(t *testing.T) {
	var gotPath string
	var gotBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &gotBody)
		// Ollama-shaped response with a JSON string in message.content.
		io.WriteString(w, `{"message":{"role":"assistant","content":"{\"diagnosis\":\"var-driven\",\"suggested_patch\":\"set var.size\",\"confidence\":0.8,\"needs_human\":false}"}}`)
	}))
	defer srv.Close()

	o := newOllama("llama3.1", srv.URL)
	s, err := o.Suggest(context.Background(), Request{System: "sys", Prompt: "p"})
	if err != nil {
		t.Fatal(err)
	}
	if gotPath != "/api/chat" {
		t.Errorf("path = %q, want /api/chat", gotPath)
	}
	if gotBody["model"] != "llama3.1" {
		t.Errorf("model = %v", gotBody["model"])
	}
	if s.Diagnosis != "var-driven" || s.Confidence != 0.8 {
		t.Errorf("parsed suggestion = %+v", s)
	}
}

func TestParseSuggestionFences(t *testing.T) {
	in := "```json\n{\"diagnosis\":\"x\",\"suggested_patch\":\"y\",\"confidence\":0.5,\"needs_human\":true}\n```"
	s := parseSuggestion(in)
	if s.Diagnosis != "x" || !s.NeedsHuman {
		t.Errorf("parse = %+v", s)
	}
}

func TestParseSuggestionRawFallback(t *testing.T) {
	s := parseSuggestion("I cannot produce JSON but here is advice")
	if !s.NeedsHuman || !strings.Contains(s.Diagnosis, "advice") {
		t.Errorf("fallback = %+v", s)
	}
}
