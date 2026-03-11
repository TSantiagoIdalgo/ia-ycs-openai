package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/mattermost/mattermost/server/public/model"
	"github.com/mattermost/mattermost/server/public/plugin"
	"github.com/pkg/errors"
)

// Plugin implements the Mattermost plugin interface and is the central struct
// that wires together configuration, the AI Gateway client, and all hooks.
type Plugin struct {
	plugin.MattermostPlugin

	// cfgManager provides thread-safe access to the plugin configuration.
	cfgManager *configurationManager

	// mentionHandler processes @ia mentions in channel posts.
	mentionHandler *MentionHandler

	// botUserID is the ID of the registered bot user used to post AI replies.
	botUserID string

	// lastSwaggerURLs tracks the last-ingested swagger URL string so we only
	// re-ingest when the value actually changes.
	lastSwaggerURLs string
}

// ---------------------------------------------------------------------------
// Lifecycle hooks
// ---------------------------------------------------------------------------

// OnActivate is called when the plugin is loaded or re-enabled.
// All initialisation happens here.
func (p *Plugin) OnActivate() error {
	// Ensure cfgManager exists (OnConfigurationChange may have already created it).
	if p.cfgManager == nil {
		p.cfgManager = newConfigurationManager()
	}

	// Load current saved configuration (validates and applies defaults).
	if err := p.OnConfigurationChange(); err != nil {
		return errors.Wrap(err, "plugin: failed to load initial configuration")
	}

	cfg := p.cfgManager.getConfiguration()
	if err := cfg.IsValid(); err != nil {
		// Config is still invalid after defaults — log a warning but don't block activation.
		// The admin must fill in the required fields in the System Console.
		p.API.LogWarn("plugin: configuration incomplete, plugin running in degraded mode", "error", err.Error())
	}

	// Initialise the mention handler (includes rate-limiter).
	p.mentionHandler = newMentionHandler(p)

	// Register the bot user that will be used to post AI replies.
	// EnsureBotUser is idempotent — creates the bot if it doesn't exist, returns its ID either way.
	botUserID, err := p.API.EnsureBotUser(&model.Bot{
		Username:    "ia-ycs",
		DisplayName: "IA Gateway Bot",
		Description: "AI assistant powered by the IA Gateway.",
	})
	if err != nil {
		return errors.Wrap(err, "plugin: failed to ensure bot user")
	}
	p.botUserID = botUserID
	p.API.LogInfo("IA Gateway bot user ready.", "bot_user_id", botUserID)

	// Register the /ia slash command.
	if err := p.registerSlashCommand(); err != nil {
		return errors.Wrap(err, "plugin: failed to register slash command")
	}

	// Trigger Swagger ingestion for all configured URLs in the background.
	go p.ingestSwaggerURLs(cfg)

	p.API.LogInfo("IA Gateway Plugin activated successfully.")
	return nil
}

// OnDeactivate is called when the plugin is disabled or the server shuts down.
func (p *Plugin) OnDeactivate() error {
	p.API.LogInfo("IA Gateway Plugin deactivated.")
	return nil
}

// OnConfigurationChange is called whenever the plugin settings are updated in
// the System Console. It is also called by Mattermost before OnActivate.
func (p *Plugin) OnConfigurationChange() error {
	// Ensure cfgManager is initialised — this hook may be called before OnActivate.
	if p.cfgManager == nil {
		p.cfgManager = newConfigurationManager()
	}

	var newCfg Configuration
	if err := p.API.LoadPluginConfiguration(&newCfg); err != nil {
		return errors.Wrap(err, "plugin: failed to reload configuration")
	}

	// Apply defaults before validation so partial configs still work.
	p.loadDefaults(&newCfg)

	// Store config regardless of validation; if invalid the admin needs to fix it.
	p.cfgManager.setConfiguration(&newCfg)

	// Propagate rate-limit changes to the handler without restarting it.
	if p.mentionHandler != nil {
		p.mentionHandler.rateLimiter.update(newCfg.RateLimit())
	}

	// Re-ingest Swagger URLs if they changed.
	if newCfg.SwaggerURLs != p.lastSwaggerURLs {
		go p.ingestSwaggerURLs(&newCfg)
	}

	p.API.LogInfo("IA Gateway Plugin configuration loaded.")
	return nil
}

// loadDefaults applies safe defaults to empty numeric/optional fields.
func (p *Plugin) loadDefaults(cfg *Configuration) {
	if cfg.RequestTimeoutSeconds == "" {
		cfg.RequestTimeoutSeconds = "600"
	}
	if cfg.MaxMessageLength == "" {
		cfg.MaxMessageLength = "4000"
	}
	if cfg.MaxRequestsPerMinute == "" {
		cfg.MaxRequestsPerMinute = "10"
	}
	if cfg.MaxRetries == "" {
		cfg.MaxRetries = "2"
	}
}

// loadConfig validates the configuration and applies defaults.
func (p *Plugin) loadConfig(cfg *Configuration) error {
	p.loadDefaults(cfg)
	return cfg.IsValid()
}

// ---------------------------------------------------------------------------
// Post hook — @ia mention detection
// ---------------------------------------------------------------------------

// MessageHasBeenPosted is a Mattermost plugin hook called after every post.
// We use it to detect @ia mentions.
func (p *Plugin) MessageHasBeenPosted(_ *plugin.Context, post *model.Post) {
	// Ignore posts that don't contain the @ia trigger to avoid unnecessary work.
	if !strings.Contains(strings.ToLower(post.Message), iaMention) {
		return
	}

	channel, appErr := p.API.GetChannel(post.ChannelId)
	if appErr != nil {
		p.API.LogError("plugin: failed to get channel for message hook", "channel_id", post.ChannelId, "error", appErr.Error())
		return
	}

	p.mentionHandler.Handle(post, channel)
}

// ---------------------------------------------------------------------------
// Swagger auto-ingestion
// ---------------------------------------------------------------------------

// ingestSwaggerURLs posts all configured Swagger source URLs to the gateway's
// /ingest/swagger-url endpoint. It is called on activation and whenever
// SwaggerURLs changes in the System Console. Runs in a goroutine — failures
// are logged but do not block the plugin.
func (p *Plugin) ingestSwaggerURLs(cfg *Configuration) {
	sources := cfg.SwaggerSourceList()
	if len(sources) == 0 {
		return
	}

	type sourcePayload struct {
		URL         string `json:"url"`
		ServiceName string `json:"service_name"`
	}
	type requestBody struct {
		Sources []sourcePayload `json:"sources"`
	}

	body := requestBody{}
	for _, s := range sources {
		body.Sources = append(body.Sources, sourcePayload{
			URL:         s.URL,
			ServiceName: s.Name,
		})
	}

	payload, err := json.Marshal(body)
	if err != nil {
		p.API.LogError("plugin: failed to marshal swagger ingest payload", "error", err.Error())
		return
	}

	gatewayURL := strings.TrimRight(cfg.EffectiveGatewayURL(), "/") + "/ingest/swagger-url"
	req, err := http.NewRequest(http.MethodPost, gatewayURL, bytes.NewReader(payload))
	if err != nil {
		p.API.LogError("plugin: failed to build swagger ingest request", "error", err.Error())
		return
	}
	req.Header.Set("Content-Type", "application/json")
	if cfg.GatewayAPIKey != "" {
		req.Header.Set("Authorization", "Bearer "+cfg.GatewayAPIKey)
	}

	httpClient := &http.Client{Timeout: time.Duration(cfg.TimeoutSeconds()) * time.Second}
	resp, err := httpClient.Do(req)
	if err != nil {
		p.API.LogError("plugin: swagger ingest request failed", "url", gatewayURL, "error", err.Error())
		return
	}
	defer resp.Body.Close()
	respBody, _ := io.ReadAll(resp.Body)

	if resp.StatusCode >= 300 {
		p.API.LogError("plugin: swagger ingest returned error",
			"status", resp.StatusCode, "body", string(respBody))
		return
	}

	// Record the URLs that were successfully submitted.
	p.lastSwaggerURLs = cfg.SwaggerURLs
	p.API.LogInfo("plugin: swagger ingest requested",
		"sources", len(sources), "response", string(respBody))
}

// ---------------------------------------------------------------------------
// Plugin HTTP handler (optional internal endpoints)
// ---------------------------------------------------------------------------

// ServeHTTP exposes an internal health endpoint at /plugins/<pluginID>/health
// so orchestration tools can check the plugin is alive.
func (p *Plugin) ServeHTTP(_ *plugin.Context, w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/health" {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(map[string]string{"status": "ok"})
		return
	}
	http.NotFound(w, r)
}

// ---------------------------------------------------------------------------
// Entry point
// ---------------------------------------------------------------------------

func main() {
	plugin.ClientMain(&Plugin{})
}

// ---------------------------------------------------------------------------
// Ensure interface compliance at compile time
// ---------------------------------------------------------------------------

// Verify that *Plugin implements the hooks interfaces used by this plugin.
var (
	_ interface {
		OnActivate() error
	} = (*Plugin)(nil)
	_ interface {
		MessageHasBeenPosted(*plugin.Context, *model.Post)
	} = (*Plugin)(nil)
)

// Sanity-check helper used by tests.
func (p *Plugin) configSummary() string {
	cfg := p.cfgManager.getConfiguration()
	return fmt.Sprintf("GatewayURL=%s Timeout=%ds",
		cfg.EffectiveGatewayURL(),
		cfg.TimeoutSeconds(),
	)
}
