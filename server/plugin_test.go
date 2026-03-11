package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// ---------------------------------------------------------------------------
// GatewayClient tests
// ---------------------------------------------------------------------------

func TestSendMessage_Success(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Verify method and path.
		if r.Method != http.MethodPost {
			t.Errorf("expected POST, got %s", r.Method)
		}
		if r.URL.Path != "/chat" {
			t.Errorf("expected /chat, got %s", r.URL.Path)
		}

		// Verify Authorization header is present and non-empty.
		auth := r.Header.Get("Authorization")
		if auth != "Bearer test-key" {
			t.Errorf("unexpected Authorization header: %q", auth)
		}

		// Decode and validate request body.
		var req GatewayRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Fatalf("failed to decode request body: %v", err)
		}
		if req.Message == "" {
			t.Error("expected non-empty message in request body")
		}

		// Respond with a valid GatewayResponse.
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(GatewayResponse{
			Answer: "The payment API works by...",
			Source: "local_llm",
		})
	}))
	defer server.Close()

	cfg := &Configuration{
		GatewayURL:              server.URL,
		GatewayAPIKey:           "test-key",
		RequestTimeoutSeconds:   "10",
		MaxRetries:              "0",
	}

	client := newGatewayClient(cfg)
	resp, err := client.SendMessage(context.Background(), "testuser", "channel1", "explain the payment API")
	if err != nil {
		t.Fatalf("expected no error, got: %v", err)
	}
	if resp.Answer != "The payment API works by..." {
		t.Errorf("unexpected answer: %q", resp.Answer)
	}
	if resp.Source != "local_llm" {
		t.Errorf("unexpected source: %q", resp.Source)
	}
}

func TestSendMessage_ServerError_WithRetry(t *testing.T) {
	attempts := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts++
		if attempts < 3 {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(GatewayResponse{
			Answer: "Recovered",
			Source: "openai",
		})
	}))
	defer server.Close()

	cfg := &Configuration{
		GatewayURL:            server.URL,
		GatewayAPIKey:         "test-key",
		RequestTimeoutSeconds: "10",
		MaxRetries:            "3",
	}

	client := newGatewayClient(cfg)
	// Override back-off by using a very short context; the real back-off logic
	// is validated by the attempt counter.
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	resp, err := client.SendMessage(ctx, "u", "c", "hello")
	if err != nil {
		t.Fatalf("expected recovery after retries, got error: %v", err)
	}
	if resp.Answer != "Recovered" {
		t.Errorf("unexpected answer: %q", resp.Answer)
	}
	if attempts != 3 {
		t.Errorf("expected 3 attempts, got %d", attempts)
	}
}

func TestSendMessage_ClientError_NoRetry(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":"invalid api key"}`))
	}))
	defer server.Close()

	cfg := &Configuration{
		GatewayURL:            server.URL,
		GatewayAPIKey:         "bad-key",
		RequestTimeoutSeconds: "5",
		MaxRetries:            "2",
	}

	client := newGatewayClient(cfg)
	_, err := client.SendMessage(context.Background(), "u", "c", "hello")
	if err == nil {
		t.Fatal("expected error for 401, got nil")
	}
}

func TestSendMessage_EmptyAnswer(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(GatewayResponse{
			Answer: "",
			Source: "openai",
		})
	}))
	defer server.Close()

	cfg := &Configuration{
		GatewayURL:            server.URL,
		GatewayAPIKey:         "key",
		RequestTimeoutSeconds: "5",
		MaxRetries:            "0",
	}

	client := newGatewayClient(cfg)
	_, err := client.SendMessage(context.Background(), "u", "c", "hello")
	if err == nil {
		t.Fatal("expected error for empty answer, got nil")
	}
}

// ---------------------------------------------------------------------------
// Configuration tests
// ---------------------------------------------------------------------------

func TestConfiguration_IsValid_OK(t *testing.T) {
	cfg := &Configuration{
		GatewayURL:            "https://ai-gateway.example.com",
		GatewayAPIKey:         "secret",
		RequestTimeoutSeconds: "30",
		MaxMessageLength:      "2000",
		MaxRequestsPerMinute:  "5",
		MaxRetries:            "1",
	}
	if err := cfg.IsValid(); err != nil {
		t.Errorf("expected valid config, got error: %v", err)
	}
}

func TestConfiguration_IsValid_MissingURL(t *testing.T) {
	cfg := &Configuration{
		GatewayAPIKey: "secret",
	}
	if err := cfg.IsValid(); err == nil {
		t.Error("expected error for missing GatewayURL")
	}
}

func TestConfiguration_IsValid_MissingAPIKey(t *testing.T) {
	cfg := &Configuration{
		GatewayURL: "http://gateway",
	}
	if err := cfg.IsValid(); err == nil {
		t.Error("expected error for missing GatewayAPIKey")
	}
}

func TestConfiguration_Defaults(t *testing.T) {
	cfg := &Configuration{}
	if got := cfg.TimeoutSeconds(); got != 60 {
		t.Errorf("expected default timeout 60, got %d", got)
	}
	if got := cfg.MessageLimit(); got != 4000 {
		t.Errorf("expected default message limit 4000, got %d", got)
	}
	if got := cfg.RateLimit(); got != 10 {
		t.Errorf("expected default rate limit 10, got %d", got)
	}
	if got := cfg.Retries(); got != 2 {
		t.Errorf("expected default retries 2, got %d", got)
	}
}

func TestConfiguration_EffectiveGatewayURL_TrailingSlash(t *testing.T) {
	cfg := &Configuration{GatewayURL: "http://gateway/"}
	if got := cfg.EffectiveGatewayURL(); got != "http://gateway" {
		t.Errorf("expected trailing slash stripped, got %q", got)
	}
}

// ---------------------------------------------------------------------------
// formatReply tests
// ---------------------------------------------------------------------------

func TestFormatReply_WithSource(t *testing.T) {
	resp := &GatewayResponse{Answer: "Hello!", Source: "local_llm"}
	result := formatReply(resp)
	if result == "" {
		t.Error("expected non-empty reply")
	}
}

func TestFormatReply_EmptySource(t *testing.T) {
	resp := &GatewayResponse{Answer: "Hi", Source: ""}
	result := formatReply(resp)
	if result == "" {
		t.Error("expected non-empty reply even with empty source")
	}
}

// ---------------------------------------------------------------------------
// Rate limiter tests
// ---------------------------------------------------------------------------

func TestRateLimiter_AllowAndBlock(t *testing.T) {
	// 60 requests per minute = 1 per second; burst = 30
	rl := newRateLimiterRegistry(60)

	allowed := 0
	for i := 0; i < 100; i++ {
		if rl.allow("user1") {
			allowed++
		}
	}

	// Should allow up to burst, then block.
	if allowed > 35 {
		t.Errorf("rate limiter allowed too many requests: %d", allowed)
	}
	if allowed == 0 {
		t.Error("rate limiter blocked all requests immediately")
	}
}

func TestRateLimiter_Update(t *testing.T) {
	rl := newRateLimiterRegistry(1) // very tight limit
	rl.update(600)                  // very loose limit

	// After update with very high rate, should allow many requests.
	allowed := 0
	for i := 0; i < 50; i++ {
		if rl.allow("user2") {
			allowed++
		}
	}
	if allowed == 0 {
		t.Error("expected at least some requests allowed after rate limit update")
	}
}
