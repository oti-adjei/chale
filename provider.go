package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"
)

// A known provider, so picking one fills in the base URL instead of making
// anyone look it up. All but Anthropic speak the OpenAI /chat/completions
// shape, which is why one entry covers so much of the market.
type providerChoice struct {
	Label    string
	Provider string // openai | anthropic
	BaseURL  string
	Hint     string
}

var providerChoices = []providerChoice{
	{"OpenAI", "openai", "https://api.openai.com/v1", "platform.openai.com — note a ChatGPT subscription is NOT API access"},
	{"z.ai", "openai", "https://api.z.ai/api/paas/v4", "GLM models"},
	{"Groq", "openai", "https://api.groq.com/openai/v1", "fast, open-weight models"},
	{"OpenRouter", "openai", "https://openrouter.ai/api/v1", "one key, many vendors"},
	{"DeepSeek", "openai", "https://api.deepseek.com", ""},
	{"Anthropic", "anthropic", "https://api.anthropic.com", "Claude — note a Claude Pro subscription is NOT API access"},
	{"Ollama (local)", "openai", "http://localhost:11434/v1", "no key needed; runs on your machine"},
	{"Something else", "openai", "", "any OpenAI-compatible endpoint"},
}

// chooseProvider walks the provider menu and returns provider, base URL.
func chooseProvider(in *bufio.Reader) (string, string) {
	fmt.Println("  Which model provider?")
	for i, p := range providerChoices {
		hint := ""
		if p.Hint != "" {
			hint = "  — " + p.Hint
		}
		fmt.Printf("    %d) %s%s\n", i+1, p.Label, hint)
	}
	fmt.Print("  Pick one [1]: ")
	line, _ := in.ReadString('\n')

	choice := 1
	if n, err := strconv.Atoi(strings.TrimSpace(line)); err == nil && n >= 1 && n <= len(providerChoices) {
		choice = n
	}
	picked := providerChoices[choice-1]

	base := picked.BaseURL
	if base == "" {
		fmt.Print("  API base URL (e.g. https://host/v1): ")
		l, _ := in.ReadString('\n')
		base = strings.TrimRight(strings.TrimSpace(l), "/")

		fmt.Print("  Does it use the Anthropic message format rather than OpenAI's? [y/N] ")
		l, _ = in.ReadString('\n')
		if strings.HasPrefix(strings.ToLower(strings.TrimSpace(l)), "y") {
			return "anthropic", base
		}
		return "openai", base
	}
	return picked.Provider, base
}

// listModels asks the provider what models the key can reach. This doubles as
// key validation: a wrong key fails here, at setup, instead of the first time
// you message chale in Discord.
func listModels(provider, baseURL, key string) ([]string, error) {
	var url string
	req := func() (*http.Request, error) {
		r, err := http.NewRequest(http.MethodGet, url, nil)
		if err != nil {
			return nil, err
		}
		if provider == "anthropic" {
			r.Header.Set("x-api-key", key)
			r.Header.Set("anthropic-version", "2023-06-01")
		} else {
			r.Header.Set("Authorization", "Bearer "+key)
		}
		return r, nil
	}
	if provider == "anthropic" {
		url = baseURL + "/v1/models"
	} else {
		url = baseURL + "/models"
	}

	r, err := req()
	if err != nil {
		return nil, err
	}
	resp, err := (&http.Client{Timeout: 20 * time.Second}).Do(r)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return nil, fmt.Errorf("the provider rejected that key (%d)", resp.StatusCode)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return nil, fmt.Errorf("provider returned %d: %s", resp.StatusCode, clipText(raw, 160))
	}

	// Both shapes put the list under "data" with an "id" per entry.
	var out struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(out.Data))
	for _, m := range out.Data {
		ids = append(ids, m.ID)
	}
	sort.Strings(ids)
	return ids, nil
}

// testCompletion sends the smallest possible real request.
//
// Listing models is NOT proof the key works: a provider will happily enumerate
// its catalogue for an account with a zero balance, then refuse every
// completion. Only an actual call proves chale can get a reply, so setup makes
// one rather than reporting a key as good and leaving the failure for the first
// Discord message.
func testCompletion(provider, baseURL, key, model string) error {
	var url string
	var body map[string]any
	headers := map[string]string{"Content-Type": "application/json"}

	if provider == "anthropic" {
		url = baseURL + "/v1/messages"
		headers["x-api-key"] = key
		headers["anthropic-version"] = "2023-06-01"
		body = map[string]any{
			"model": model, "max_tokens": 1,
			"messages": []map[string]string{{"role": "user", "content": "hi"}},
		}
	} else {
		url = baseURL + "/chat/completions"
		headers["Authorization"] = "Bearer " + key
		body = map[string]any{
			"model": model, "max_tokens": 1,
			"messages": []map[string]string{{"role": "user", "content": "hi"}},
		}
	}

	payload, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequest(http.MethodPost, url, bytes.NewReader(payload))
	if err != nil {
		return err
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}

	resp, err := (&http.Client{Timeout: 30 * time.Second}).Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)

	if resp.StatusCode >= 200 && resp.StatusCode <= 299 {
		return nil
	}

	// Surface the provider's own wording — "insufficient balance" is far more
	// useful than "HTTP 400".
	var e struct {
		Error struct {
			Message string `json:"message"`
			Code    any    `json:"code"`
		} `json:"error"`
		Message string `json:"message"`
	}
	msg := clipText(raw, 200)
	if json.Unmarshal(raw, &e) == nil {
		if e.Error.Message != "" {
			msg = e.Error.Message
		} else if e.Message != "" {
			msg = e.Message
		}
	}
	return fmt.Errorf("%s", msg)
}

func clipText(b []byte, n int) string {
	s := strings.TrimSpace(string(b))
	if len(s) > n {
		return s[:n] + "…"
	}
	return s
}

// configureProvider prompts for provider, key and model, validating as it goes.
// Returns false if the user chose to skip.
func configureProvider(in *bufio.Reader, env map[string]string) bool {
	provider, base := chooseProvider(in)
	fmt.Println()

	key, err := promptSecret("  API key (Enter to skip): ")
	if err != nil || key == "" {
		fmt.Println("  Skipped — add LLM_API_KEY and LLM_MODEL to .env when you have them.")
		return false
	}

	// Validate immediately, and use the list to help pick a model.
	fmt.Print("  Checking the key… ")
	models, err := listModels(provider, base, key)
	if err != nil {
		fmt.Println("✗")
		fmt.Printf("    %v\n", err)
		fmt.Print("  Save it anyway? [y/N] ")
		l, _ := in.ReadString('\n')
		if !strings.HasPrefix(strings.ToLower(strings.TrimSpace(l)), "y") {
			fmt.Println("  Skipped.")
			return false
		}
	} else {
		fmt.Printf("✓ %d models available\n", len(models))
		if len(models) > 0 {
			fmt.Println()
			shown := models
			if len(shown) > 12 {
				shown = shown[:12]
			}
			for _, m := range shown {
				fmt.Printf("    %s\n", m)
			}
			if len(models) > len(shown) {
				fmt.Printf("    … and %d more\n", len(models)-len(shown))
			}
			fmt.Println()
		}
	}

	fmt.Print("  Model: ")
	l, _ := in.ReadString('\n')
	model := strings.TrimSpace(l)
	if model == "" {
		fmt.Println("  No model given — skipping provider config.")
		return false
	}
	if len(models) > 0 {
		known := false
		for _, m := range models {
			if m == model {
				known = true
				break
			}
		}
		if !known {
			fmt.Printf("  Note: %q was not in the provider's list. Saving it anyway —\n", model)
			fmt.Println("        some providers do not list every model they serve.")
		}
	}

	// A model list proves nothing about whether a completion will be served.
	fmt.Print("  Sending a test message… ")
	if err := testCompletion(provider, base, key, model); err != nil {
		fmt.Println("✗")
		fmt.Printf("    %v\n", err)
		fmt.Println("    chale will not be able to reply in Discord until this is resolved.")
		fmt.Print("  Save the settings anyway? [y/N] ")
		l, _ := in.ReadString('\n')
		if !strings.HasPrefix(strings.ToLower(strings.TrimSpace(l)), "y") {
			fmt.Println("  Skipped.")
			return false
		}
	} else {
		fmt.Println("✓ the model replied")
	}

	env["LLM_PROVIDER"] = provider
	env["LLM_BASE_URL"] = base
	env["LLM_API_KEY"] = key
	env["LLM_MODEL"] = model
	fmt.Println("  ✓ provider configured")
	return true
}
