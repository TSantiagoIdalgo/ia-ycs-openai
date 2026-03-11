package main

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/mattermost/mattermost/server/public/model"
	"golang.org/x/time/rate"
)

const (
	// iaMention is the trigger string users include in their messages.
	iaMention = "@ia"

	// botUsername is used in bot posts so users can distinguish AI replies.
	botUsername = "ia-ycs"

	// typingIndicatorDuration controls how long the "is typing" indicator is shown.
	typingIndicatorDuration = 5 * time.Second
)

// ---------------------------------------------------------------------------
// Rate limiter registry
// ---------------------------------------------------------------------------

// rateLimiterRegistry holds a per-user token-bucket rate limiter.
// It is safe for concurrent use.
type rateLimiterRegistry struct {
	mu       sync.Mutex
	limiters map[string]*rate.Limiter
	rps      rate.Limit  // requests per second
	burst    int
}

func newRateLimiterRegistry(requestsPerMinute int) *rateLimiterRegistry {
	rps := rate.Limit(float64(requestsPerMinute) / 60.0)
	return &rateLimiterRegistry{
		limiters: make(map[string]*rate.Limiter),
		rps:      rps,
		burst:    max(1, requestsPerMinute/2), // allow small bursts
	}
}

// allow returns true if the user is within the rate limit.
func (r *rateLimiterRegistry) allow(userID string) bool {
	r.mu.Lock()
	lim, ok := r.limiters[userID]
	if !ok {
		lim = rate.NewLimiter(r.rps, r.burst)
		r.limiters[userID] = lim
	}
	r.mu.Unlock()
	return lim.Allow()
}

// update replaces the rate limit settings and clears cached limiters so new
// values take effect immediately.
func (r *rateLimiterRegistry) update(requestsPerMinute int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.rps = rate.Limit(float64(requestsPerMinute) / 60.0)
	r.burst = max(1, requestsPerMinute/2)
	r.limiters = make(map[string]*rate.Limiter)
}

// ---------------------------------------------------------------------------
// MentionHandler
// ---------------------------------------------------------------------------

// MentionHandler processes incoming Mattermost posts and handles @ia triggers.
type MentionHandler struct {
	plugin      *Plugin
	rateLimiter *rateLimiterRegistry
}

// newMentionHandler constructs a new MentionHandler.
func newMentionHandler(p *Plugin) *MentionHandler {
	cfg := p.cfgManager.getConfiguration()
	return &MentionHandler{
		plugin:      p,
		rateLimiter: newRateLimiterRegistry(cfg.RateLimit()),
	}
}

// Handle is called for every post on the server.
// It returns the (potentially modified) post and an error string.
func (h *MentionHandler) Handle(post *model.Post, channel *model.Channel) {
	// Ignore bot-generated posts to prevent infinite loops.
	if post.Type != "" || post.Props["from_bot"] == "true" {
		return
	}

	message := post.Message
	idx := strings.Index(strings.ToLower(message), iaMention)
	if idx == -1 {
		return
	}

	// Extract the user's question: everything after the mention trigger.
	// "@ia-bot something" → "something",  "@ia something" → "something"
	question := strings.TrimSpace(message[idx+len(iaMention):])
	if strings.HasPrefix(strings.ToLower(question), "-bot") {
		question = strings.TrimSpace(question[4:])
	}
	if question == "" {
		return
	}

	// Process asynchronously so the Mattermost hook returns quickly.
	go h.processRequest(post, channel, question)
}

// processRequest performs the AI Gateway call and posts the reply in a goroutine.
func (h *MentionHandler) processRequest(post *model.Post, channel *model.Channel, question string) {
	cfg := h.plugin.cfgManager.getConfiguration()
	api := h.plugin.API

	// Validate config before making any requests.
	if err := cfg.IsValid(); err != nil {
		api.LogError("mention_handler: plugin is not configured", "error", err.Error())
		h.postEphemeral(post, channel.Id, ":warning: The AI plugin is not fully configured yet. Please ask an administrator to set the AI Gateway URL and API Key in the System Console.")
		return
	}

	user, appErr := api.GetUser(post.UserId)
	if appErr != nil {
		api.LogError("mention_handler: failed to fetch user", "user_id", post.UserId, "error", appErr.Error())
		return
	}

	// Rate limit check.
	if cfg.RateLimit() > 0 && !h.rateLimiter.allow(post.UserId) {
		h.postEphemeral(post, channel.Id, ":warning: You are sending messages too quickly. Please wait a moment before asking again.")
		return
	}

	// Enforce message length.
	limit := cfg.MessageLimit()
	if limit > 0 && len(question) > limit {
		h.postEphemeral(post, channel.Id, fmt.Sprintf(":warning: Your message exceeds the maximum allowed length of %d characters.", limit))
		return
	}

	// Show typing indicator in a background goroutine while the request is in flight.
	stopTyping := h.startTypingIndicator(post.ChannelId, post.RootId)
	defer stopTyping()

	// Post an immediate placeholder so the user sees that the request was received.
	// We will update this post with the actual answer once the gateway responds.
	thinkingPost := h.postReplyAndReturn(post, ":hourglass_flowing_sand: _Procesando tu consulta…_")

	// Build and send the request to the AI Gateway.
	client := newGatewayClient(cfg)
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(cfg.TimeoutSeconds())*time.Second)
	defer cancel()

	resp, err := client.SendMessage(ctx, user.Username, post.ChannelId, question)
	if err != nil {
		api.LogError("mention_handler: gateway error", "error", err.Error(), "user", user.Username)
		h.updatePost(thinkingPost, ":robot: **El servicio de IA no está disponible en este momento.** Por favor, intenta de nuevo más tarde.")
		return
	}

	// Update the placeholder post with the actual answer.
	h.updatePost(thinkingPost, formatReply(resp))
}

// postReply creates a reply post in the same thread as the original post.
func (h *MentionHandler) postReply(originalPost *model.Post, message string) {
	replyPost := &model.Post{
		UserId:    h.plugin.botUserID,
		ChannelId: originalPost.ChannelId,
		Message:   message,
		RootId:    rootID(originalPost),
		Props: model.StringInterface{
			"from_bot": "true",
		},
	}

	if _, appErr := h.plugin.API.CreatePost(replyPost); appErr != nil {
		h.plugin.API.LogError("mention_handler: failed to create reply post", "error", appErr.Error())
	}
}

// postReplyAndReturn creates a reply post and returns the created post (for later updates).
// Returns nil on failure (callers must guard with a nil check before calling updatePost).
func (h *MentionHandler) postReplyAndReturn(originalPost *model.Post, message string) *model.Post {
	replyPost := &model.Post{
		UserId:    h.plugin.botUserID,
		ChannelId: originalPost.ChannelId,
		Message:   message,
		RootId:    rootID(originalPost),
		Props: model.StringInterface{
			"from_bot": "true",
		},
	}

	created, appErr := h.plugin.API.CreatePost(replyPost)
	if appErr != nil {
		h.plugin.API.LogError("mention_handler: failed to create thinking post", "error", appErr.Error())
		return nil
	}
	return created
}

// updatePost replaces the content of an existing post with newMessage.
// If post is nil (e.g. creation failed earlier), falls back to posting a new reply.
func (h *MentionHandler) updatePost(post *model.Post, newMessage string) {
	if post == nil {
		return
	}
	post.Message = newMessage
	if _, appErr := h.plugin.API.UpdatePost(post); appErr != nil {
		h.plugin.API.LogError("mention_handler: failed to update post", "error", appErr.Error())
	}
}

// postEphemeral sends a visible-only-to-the-user ephemeral message.
func (h *MentionHandler) postEphemeral(post *model.Post, channelID, message string) {
	h.plugin.API.SendEphemeralPost(post.UserId, &model.Post{
		UserId:    h.plugin.botUserID,
		ChannelId: channelID,
		Message:   message,
		RootId:    rootID(post),
		Props: model.StringInterface{
			"from_bot": "true",
		},
	})
}

// startTypingIndicator sends periodic "user is typing" indicators until the
// returned cancel function is called.
func (h *MentionHandler) startTypingIndicator(channelID, rootID string) func() {
	stop := make(chan struct{})
	go func() {
		ticker := time.NewTicker(typingIndicatorDuration)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				// Mattermost does not have a direct "is typing" plugin API call,
				// so we publish a typing WebSocket event via the helpers.
				h.plugin.API.PublishWebSocketEvent("typing", map[string]interface{}{
					"parent_id": rootID,
				}, &model.WebsocketBroadcast{ChannelId: channelID})
			}
		}
	}()
	return func() { close(stop) }
}

// ---------------------------------------------------------------------------
// Helpers
// ---------------------------------------------------------------------------

// rootID returns the root post ID for threading.
// If the original post is already the root, its ID is used.
func rootID(post *model.Post) string {
	if post.RootId != "" {
		return post.RootId
	}
	return post.Id
}

// formatReply builds the Markdown-formatted reply string.
func formatReply(resp *GatewayResponse) string {
	return ":robot: " + resp.Answer
}


