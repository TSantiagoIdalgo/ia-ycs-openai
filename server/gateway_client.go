package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/pkg/errors"
)

// ---------------------------------------------------------------------------
// Request / Response types
// ---------------------------------------------------------------------------

// GatewayRequest is the JSON body sent to POST /chat on the AI Gateway.
// Schema must match ChatRequest in app/api/routes/chat.py.
type GatewayRequest struct {
	User    string                 `json:"user"`
	Message string                 `json:"message"`
	// Context carries optional per-request metadata consumed by the gateway orchestrator.
	// Keys used: "channel", "provider", "openai_api_key", "anthropic_api_key".
	Context map[string]interface{} `json:"context,omitempty"`
}

// GatewayResponse is the JSON body returned by the AI Gateway.
type GatewayResponse struct {
	Answer string `json:"answer"`
	Source string `json:"source"` // e.g. "local_llm", "openai", "anthropic"
}

// ---------------------------------------------------------------------------
// GatewayClient
// ---------------------------------------------------------------------------

// GatewayClient is a reusable, thread-safe HTTP client for the AI Gateway.
type GatewayClient struct {
	httpClient   *http.Client
	baseURL      string
	apiKey       string
	openAIKey    string // forwarded in request context for per-request key override

	// Jira credentials forwarded per-request so the gateway can call Jira on behalf of the plugin.
	jiraBaseURL   string
	jiraEmail     string
	jiraAPIToken  string
	jiraProjects  []string // empty = all projects

	// swaggerSources are the indexed Swagger spec URLs, forwarded to allow
	// the gateway to filter RAG results by project.
	swaggerSources []SwaggerSource

	// Bitbucket credentials forwarded per-request so the gateway can call Bitbucket
	// on behalf of the plugin instance.
	bitbucketWorkspace string
	// Auth reuses jiraEmail + jiraAPIToken (same Atlassian credentials).

	maxRetries int
	userAgent  string
}

// newGatewayClient constructs a GatewayClient from the current plugin configuration.
func newGatewayClient(cfg *Configuration) *GatewayClient {
	return &GatewayClient{
		httpClient: &http.Client{
			// No Timeout here: the context passed to SendMessage controls the deadline.
			// Setting both http.Client.Timeout AND context.WithTimeout causes the
			// request to be cancelled at whichever fires first (double-timeout bug).
			// Disable following redirects to prevent SSRF via redirect chains.
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		baseURL:              cfg.EffectiveGatewayURL(),
		apiKey:               cfg.GatewayAPIKey,
		openAIKey:            cfg.OpenAIKey,
		jiraBaseURL:          cfg.JiraBaseURL,
		jiraEmail:            cfg.JiraUserEmail,
		jiraAPIToken:         cfg.JiraAPIToken,
		jiraProjects:         cfg.JiraProjectList(),
		swaggerSources:       cfg.SwaggerSourceList(),
		bitbucketWorkspace:   cfg.BitbucketWorkspace,
		maxRetries:           cfg.Retries(),
		userAgent:            "mattermost-ia-plugin/1.0",
	}
}

// SendMessage sends a chat message to the AI Gateway and returns the parsed response.
// It performs up to maxRetries retries on transient (5xx) errors with exponential back-off.
//
// Parameters:
//   - ctx: context for cancellation / deadline propagation
//   - user: Mattermost username of the requester (informational, not used for authz)
//   - channelID: Mattermost channel ID where the message was posted
//   - message: the user's question / prompt (already sanitised by the caller)
func (g *GatewayClient) SendMessage(ctx context.Context, user, channelID, message string) (*GatewayResponse, error) {
	// Build the per-request context dict that the gateway orchestrator reads.
	// Sensitive keys are transmitted only server-to-server over this authenticated connection.
	reqContext := map[string]interface{}{
		"channel": channelID,
	}
	// Forward OpenAI API key so the gateway can override its env-var default per-request.
	// The gateway strips this field before serialising context into the system prompt.
	if g.openAIKey != "" {
		reqContext["openai_api_key"] = g.openAIKey
	}
	// Forward Jira credentials so the gateway can call Jira on behalf of this plugin instance.
	if g.jiraBaseURL != "" {
		reqContext["jira_base_url"] = g.jiraBaseURL
	}
	if g.jiraEmail != "" {
		reqContext["jira_user_email"] = g.jiraEmail
	}
	if g.jiraAPIToken != "" {
		reqContext["jira_api_token"] = g.jiraAPIToken
	}
	if len(g.jiraProjects) > 0 {
		reqContext["jira_projects"] = g.jiraProjects
	}
	// Forward list of swagger service names so the gateway can filter RAG by project.
	if len(g.swaggerSources) > 0 {
		names := make([]string, len(g.swaggerSources))
		for i, s := range g.swaggerSources {
			names[i] = s.Name
		}
		reqContext["swagger_services"] = names
	}
	// Forward Bitbucket workspace so the gateway knows which workspace to query.
	// Auth is handled by the already-forwarded Jira credentials (same Atlassian account).
	if g.bitbucketWorkspace != "" {
		reqContext["bitbucket_workspace"] = g.bitbucketWorkspace
	}

	reqBody := GatewayRequest{
		User:    user,
		Message: message,
		Context: reqContext,
	}

	payload, err := json.Marshal(reqBody)
	if err != nil {
		return nil, errors.Wrap(err, "gateway_client: failed to marshal request body")
	}

	var lastErr error
	for attempt := 0; attempt <= g.maxRetries; attempt++ {
		if attempt > 0 {
			// Exponential back-off: 1s, 2s, 4s …
			backoff := time.Duration(1<<uint(attempt-1)) * time.Second
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(backoff):
			}
		}

		resp, err := g.doRequest(ctx, payload)
		if err != nil {
			lastErr = err
			// Only retry on network-level errors, not on application errors.
			continue
		}

		// Retry on 5xx transient server errors.
		if resp.StatusCode >= 500 {
			lastErr = fmt.Errorf("gateway_client: server error %d on attempt %d", resp.StatusCode, attempt+1)
			_ = drainAndClose(resp.Body)
			continue
		}

		// Non-retryable client errors (4xx).
		if resp.StatusCode >= 400 {
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
			_ = resp.Body.Close()
			return nil, fmt.Errorf("gateway_client: request failed with status %d: %s", resp.StatusCode, string(body))
		}

		// Success path: parse and return the response.
		defer resp.Body.Close() //nolint:errcheck
		var gatewayResp GatewayResponse
		if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&gatewayResp); err != nil {
			return nil, errors.Wrap(err, "gateway_client: failed to decode response")
		}
		if gatewayResp.Answer == "" {
			return nil, errors.New("gateway_client: empty answer received from AI Gateway")
		}
		return &gatewayResp, nil
	}

	return nil, fmt.Errorf("gateway_client: all %d attempts failed, last error: %w", g.maxRetries+1, lastErr)
}

// doRequest builds and executes a single HTTP POST /chat request.
func (g *GatewayClient) doRequest(ctx context.Context, payload []byte) (*http.Response, error) {
	url := g.baseURL + "/chat"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(payload))
	if err != nil {
		return nil, errors.Wrap(err, "gateway_client: failed to build HTTP request")
	}

	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", g.userAgent)
	// Authorization — API key is never logged or returned to the client.
	req.Header.Set("Authorization", "Bearer "+g.apiKey)

	return g.httpClient.Do(req)
}

// drainAndClose reads and discards the response body so the underlying TCP
// connection can be reused, then closes it.
func drainAndClose(body io.ReadCloser) error {
	_, _ = io.Copy(io.Discard, io.LimitReader(body, 4096))
	return body.Close()
}
