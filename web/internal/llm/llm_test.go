package llm

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

// The point of the OpenAI-compatible path is that z.ai, Groq, OpenRouter,
// DeepSeek, Together and local servers all work by changing only a base URL,
// a key and a model name. This proves the request shape they expect.
func TestOpenAICompatibleRequest(t *testing.T) {
	var gotPath, gotAuth string
	var gotBody map[string]any

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		raw, _ := io.ReadAll(r.Body)
		json.Unmarshal(raw, &gotBody)
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"choices":[{"message":{"content":"  chale dey here  "}}]}`))
	}))
	defer srv.Close()

	c := &Client{
		Provider: "openai", BaseURL: srv.URL, APIKey: "test-key",
		Model: "glm-4.6", MaxTokens: 700, HTTP: srv.Client(),
	}

	out, err := c.Chat(context.Background(), "be brief", []Turn{{Role: "user", Content: "how far?"}})
	if err != nil {
		t.Fatal(err)
	}
	if out != "chale dey here" {
		t.Errorf("reply not trimmed: %q", out)
	}
	if gotPath != "/chat/completions" {
		t.Errorf("path = %q, want /chat/completions", gotPath)
	}
	if gotAuth != "Bearer test-key" {
		t.Errorf("auth = %q, want bearer token", gotAuth)
	}
	if gotBody["model"] != "glm-4.6" {
		t.Errorf("model = %v, want glm-4.6 (the configured one, not a hardcoded default)", gotBody["model"])
	}
	msgs, _ := gotBody["messages"].([]any)
	if len(msgs) != 2 {
		t.Fatalf("expected system + user, got %d messages", len(msgs))
	}
	if first, _ := msgs[0].(map[string]any); first["role"] != "system" {
		t.Errorf("first message should be the system prompt, got %v", first["role"])
	}
}

func TestOpenAIErrorsAreReported(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		w.Write([]byte(`{"error":{"message":"Incorrect API key provided"}}`))
	}))
	defer srv.Close()

	c := &Client{Provider: "openai", BaseURL: srv.URL, APIKey: "bad",
		Model: "m", MaxTokens: 10, HTTP: srv.Client()}

	_, err := c.Chat(context.Background(), "", []Turn{{Role: "user", Content: "hi"}})
	if err == nil {
		t.Fatal("expected an error on 401")
	}
	// The user needs to see what the provider actually said.
	if got := err.Error(); got == "" || !contains(got, "Incorrect API key") {
		t.Errorf("error should surface the provider's message, got %q", got)
	}
}

func TestEmptyChoicesIsAnError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"choices":[]}`))
	}))
	defer srv.Close()

	c := &Client{Provider: "openai", BaseURL: srv.URL, APIKey: "k",
		Model: "m", MaxTokens: 10, HTTP: srv.Client()}

	if _, err := c.Chat(context.Background(), "", []Turn{{Role: "user", Content: "hi"}}); err == nil {
		t.Fatal("no choices should be an error, not an empty reply")
	}
}

// Configuration must be explicit: no silent vendor default, no silent model.
func TestFromEnv(t *testing.T) {
	t.Run("defaults to the openai-compatible shape", func(t *testing.T) {
		t.Setenv("LLM_PROVIDER", "")
		t.Setenv("LLM_API_KEY", "k")
		t.Setenv("LLM_MODEL", "gpt-4o-mini")
		t.Setenv("LLM_BASE_URL", "")
		c, err := FromEnv()
		if err != nil {
			t.Fatal(err)
		}
		if c.Provider != "openai" {
			t.Errorf("provider = %q", c.Provider)
		}
		if c.BaseURL != "https://api.openai.com/v1" {
			t.Errorf("base = %q", c.BaseURL)
		}
		if c.MaxTokens != 700 {
			t.Errorf("max tokens = %d, want 700", c.MaxTokens)
		}
	})

	t.Run("a custom base URL survives, trailing slash trimmed", func(t *testing.T) {
		t.Setenv("LLM_PROVIDER", "openai")
		t.Setenv("LLM_API_KEY", "k")
		t.Setenv("LLM_MODEL", "glm-4.6")
		t.Setenv("LLM_BASE_URL", "https://api.z.ai/api/paas/v4/")
		c, err := FromEnv()
		if err != nil {
			t.Fatal(err)
		}
		if c.BaseURL != "https://api.z.ai/api/paas/v4" {
			t.Errorf("base = %q, trailing slash should be trimmed", c.BaseURL)
		}
	})

	t.Run("anthropic gets its own default base", func(t *testing.T) {
		t.Setenv("LLM_PROVIDER", "anthropic")
		t.Setenv("LLM_API_KEY", "k")
		t.Setenv("LLM_MODEL", "claude-opus-5")
		t.Setenv("LLM_BASE_URL", "")
		c, err := FromEnv()
		if err != nil {
			t.Fatal(err)
		}
		if c.BaseURL != "https://api.anthropic.com" {
			t.Errorf("base = %q", c.BaseURL)
		}
	})

	t.Run("missing key and model are refused", func(t *testing.T) {
		t.Setenv("LLM_PROVIDER", "openai")
		t.Setenv("LLM_MODEL", "m")
		t.Setenv("LLM_API_KEY", "")
		if _, err := FromEnv(); err == nil {
			t.Error("a missing API key must be an error")
		}
		t.Setenv("LLM_API_KEY", "k")
		t.Setenv("LLM_MODEL", "")
		if _, err := FromEnv(); err == nil {
			t.Error("a missing model must be an error, not a guessed default")
		}
	})

	t.Run("unknown provider is refused", func(t *testing.T) {
		t.Setenv("LLM_PROVIDER", "cohere")
		t.Setenv("LLM_API_KEY", "k")
		t.Setenv("LLM_MODEL", "m")
		if _, err := FromEnv(); err == nil {
			t.Error("an unsupported provider must be rejected with a clear error")
		}
	})
}

func contains(haystack, needle string) bool {
	return len(haystack) >= len(needle) && (func() bool {
		for i := 0; i+len(needle) <= len(haystack); i++ {
			if haystack[i:i+len(needle)] == needle {
				return true
			}
		}
		return false
	})()
}
