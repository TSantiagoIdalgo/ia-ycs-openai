package main

import (
	"fmt"
	"strconv"
	"strings"
	"sync"

	"github.com/pkg/errors"
)

// Configuration holds all plugin settings loaded from the Mattermost System Console.
// Fields must match the "key" values defined in plugin.json's settings_schema.
type Configuration struct {
	// GatewayURL is the base URL for the AI Gateway service (e.g. "http://ai-gateway:8000").
	GatewayURL string `json:"GatewayURL"`

	// GatewayAPIKey is the bearer token used to authenticate against the AI Gateway.
	// It is stored as an encrypted "generated" field in plugin.json and never exposed to clients.
	GatewayAPIKey string `json:"GatewayAPIKey"`

	// OpenAIKey is the OpenAI API key forwarded to the AI Gateway.
	OpenAIKey string `json:"OpenAIKey"`

	// RequestTimeoutSeconds is the HTTP timeout for gateway requests.
	RequestTimeoutSeconds string `json:"RequestTimeoutSeconds"`

	// MaxMessageLength is the maximum number of characters allowed in a user message.
	// 0 means unlimited.
	MaxMessageLength string `json:"MaxMessageLength"`

	// MaxRequestsPerMinute is the per-user rate limit. 0 disables rate limiting.
	MaxRequestsPerMinute string `json:"MaxRequestsPerMinute"`

	// MaxRetries is the number of retry attempts on transient gateway errors.
	MaxRetries string `json:"MaxRetries"`

	// JiraBaseURL is the base URL of the Jira instance (e.g. https://company.atlassian.net).
	JiraBaseURL string `json:"JiraBaseURL"`

	// JiraUserEmail is the email used for Jira Basic Auth.
	JiraUserEmail string `json:"JiraUserEmail"`

	// JiraAPIToken is the Jira API token for authentication.
	JiraAPIToken string `json:"JiraAPIToken"`

	// JiraProjects is a comma-separated list of Jira project keys (e.g. "YIB,BACKEND").
	// Empty means all accessible projects.
	JiraProjects string `json:"JiraProjects"`

	// SwaggerURLs is a comma-separated list of Swagger/OpenAPI spec URLs to index.
	// Format: "service-name|https://url" or just "https://url".
	SwaggerURLs string `json:"SwaggerURLs"`

	// BitbucketWorkspace is the Bitbucket workspace slug (e.g. "mycompany").
	// Authentication reuses JiraUserEmail + JiraAPIToken (same Atlassian credentials).
	BitbucketWorkspace string `json:"BitbucketWorkspace"`
}

// clone returns a deep copy of the configuration so callers can read it safely
// without holding the plugin-level mutex.
func (c *Configuration) clone() *Configuration {
	copy := *c
	return &copy
}

// IsValid validates that required fields are present and values are sensible.
func (c *Configuration) IsValid() error {
	if strings.TrimSpace(c.GatewayURL) == "" {
		return errors.New("AI Gateway URL must not be empty")
	}
	if !strings.HasPrefix(c.GatewayURL, "http://") && !strings.HasPrefix(c.GatewayURL, "https://") {
		return fmt.Errorf("AI Gateway URL must start with http:// or https://, got: %q", c.GatewayURL)
	}
	if strings.TrimSpace(c.GatewayAPIKey) == "" {
		return errors.New("AI Gateway API Key must not be empty")
	}

	if err := validatePositiveInt(c.RequestTimeoutSeconds, "RequestTimeoutSeconds"); err != nil {
		return err
	}
	if err := validateNonNegativeInt(c.MaxMessageLength, "MaxMessageLength"); err != nil {
		return err
	}
	if err := validateNonNegativeInt(c.MaxRequestsPerMinute, "MaxRequestsPerMinute"); err != nil {
		return err
	}
	if err := validateNonNegativeInt(c.MaxRetries, "MaxRetries"); err != nil {
		return err
	}

	return nil
}

// TimeoutSeconds returns the request timeout as an int, with a fallback default of 600.
func (c *Configuration) TimeoutSeconds() int {
	return parseIntWithDefault(c.RequestTimeoutSeconds, 600)
}

// MessageLimit returns the max message length as an int, with a fallback of 4000.
func (c *Configuration) MessageLimit() int {
	return parseIntWithDefault(c.MaxMessageLength, 4000)
}

// RateLimit returns the max requests-per-minute as an int, with a fallback of 10.
func (c *Configuration) RateLimit() int {
	return parseIntWithDefault(c.MaxRequestsPerMinute, 10)
}

// Retries returns the max retries as an int, with a fallback of 2.
func (c *Configuration) Retries() int {
	return parseIntWithDefault(c.MaxRetries, 2)
}

// EffectiveGatewayURL returns the URL with any trailing slash stripped.
func (c *Configuration) EffectiveGatewayURL() string {
	return strings.TrimRight(c.GatewayURL, "/")
}

// JiraProjectList returns the parsed list of Jira project keys.
// Returns nil if none are configured (meaning "all projects").
func (c *Configuration) JiraProjectList() []string {
	return splitTrimmed(c.JiraProjects)
}

// HasJiraConfig returns true if the minimum Jira fields are set.
func (c *Configuration) HasJiraConfig() bool {
	return strings.TrimSpace(c.JiraBaseURL) != "" &&
		strings.TrimSpace(c.JiraUserEmail) != "" &&
		strings.TrimSpace(c.JiraAPIToken) != ""
}

// SwaggerSourceList parses SwaggerURLs into a slice of {Name, URL} pairs.
// Each entry is either "name|url" or just "url" (name defaults to URL host).
func (c *Configuration) SwaggerSourceList() []SwaggerSource {
	parts := splitTrimmed(c.SwaggerURLs)
	var sources []SwaggerSource
	for _, part := range parts {
		if idx := strings.Index(part, "|"); idx > 0 {
			sources = append(sources, SwaggerSource{
				Name: strings.TrimSpace(part[:idx]),
				URL:  strings.TrimSpace(part[idx+1:]),
			})
		} else {
			sources = append(sources, SwaggerSource{Name: part, URL: part})
		}
	}
	return sources
}

// SwaggerSource holds a service name and its OpenAPI spec URL.
type SwaggerSource struct {
	Name string
	URL  string
}

// splitTrimmed splits s by comma, trims spaces and returns non-empty strings.
func splitTrimmed(s string) []string {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	var out []string
	for _, part := range strings.Split(s, ",") {
		if p := strings.TrimSpace(part); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// ---------------------------------------------------------------------------
// Thread-safe configuration accessor
// ---------------------------------------------------------------------------

// configurationManager holds the active configuration behind a mutex so it
// can be read from multiple goroutines safely.
type configurationManager struct {
	mu     sync.RWMutex
	active *Configuration
}

func newConfigurationManager() *configurationManager {
	return &configurationManager{
		active: &Configuration{
			RequestTimeoutSeconds:   "600",
			MaxMessageLength:        "4000",
			MaxRequestsPerMinute:    "10",
			MaxRetries:              "2",
		},
	}
}

// getConfiguration returns a thread-safe copy of the active configuration.
func (m *configurationManager) getConfiguration() *Configuration {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.active.clone()
}

// setConfiguration replaces the active configuration.
func (m *configurationManager) setConfiguration(cfg *Configuration) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.active = cfg
}

// ---------------------------------------------------------------------------
// Helpers
// ---------------------------------------------------------------------------

func parseIntWithDefault(s string, defaultVal int) int {
	if s == "" {
		return defaultVal
	}
	v, err := strconv.Atoi(strings.TrimSpace(s))
	if err != nil || v < 0 {
		return defaultVal
	}
	return v
}

func validatePositiveInt(s, field string) error {
	if s == "" {
		return nil // use default
	}
	v, err := strconv.Atoi(strings.TrimSpace(s))
	if err != nil {
		return fmt.Errorf("%s must be an integer, got: %q", field, s)
	}
	if v <= 0 {
		return fmt.Errorf("%s must be a positive integer, got: %d", field, v)
	}
	return nil
}

func validateNonNegativeInt(s, field string) error {
	if s == "" {
		return nil // use default
	}
	v, err := strconv.Atoi(strings.TrimSpace(s))
	if err != nil {
		return fmt.Errorf("%s must be an integer, got: %q", field, s)
	}
	if v < 0 {
		return fmt.Errorf("%s must be >= 0, got: %d", field, v)
	}
	return nil
}
