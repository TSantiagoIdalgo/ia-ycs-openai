package main

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/mattermost/mattermost/server/public/model"
	"github.com/mattermost/mattermost/server/public/plugin"
)

// ---------------------------------------------------------------------------
// Slash command registration
// ---------------------------------------------------------------------------

const (
	slashCommand        = "/ia"
	slashCommandTrigger = "ia"
)

// registerSlashCommand registers the /ia slash command on the Mattermost server.
func (p *Plugin) registerSlashCommand() error {
	cmd := &model.Command{
		Trigger:          slashCommandTrigger,
		AutoComplete:     true,
		AutoCompleteDesc: "Ask the AI a question or give a task (powered by AI Gateway)",
		AutoCompleteHint: "<your question or task>",
		DisplayName:      "IA Gateway",
		Description:      "Interact with the AI Gateway directly from any channel.",
	}
	if err := p.API.RegisterCommand(cmd); err != nil {
		return fmt.Errorf("api: failed to register /%s command: %w", slashCommandTrigger, err)
	}
	return nil
}

// ---------------------------------------------------------------------------
// ExecuteCommandHook — processes /ia slash command invocations
// ---------------------------------------------------------------------------

// ExecuteCommand is part of the plugin.CommandHooks interface.
// It is called whenever a user runs the /ia command.
func (p *Plugin) ExecuteCommand(c *plugin.Context, args *model.CommandArgs) (*model.CommandResponse, *model.AppError) {
	if args == nil || !strings.HasPrefix(args.Command, "/"+slashCommandTrigger) {
		return &model.CommandResponse{}, nil
	}

	// Strip the command trigger and trim whitespace.
	question := strings.TrimSpace(strings.TrimPrefix(args.Command, "/"+slashCommandTrigger))

	// Provide contextual help if no argument given.
	if question == "" {
		return &model.CommandResponse{
			ResponseType: model.CommandResponseTypeEphemeral,
			Text:         ":robot: **Usage:** `/ia <your question or task>`\n\nExample: `/ia explain how the payment API works`",
		}, nil
	}

	cfg := p.cfgManager.getConfiguration()

	// Validate config before making any requests.
	if err := cfg.IsValid(); err != nil {
		return &model.CommandResponse{
			ResponseType: model.CommandResponseTypeEphemeral,
			Text:         ":warning: The AI plugin is not fully configured yet. Please ask an administrator to set the AI Gateway URL and API Key in the System Console.",
		}, nil
	}

	// Rate limit check.
	if cfg.RateLimit() > 0 && !p.mentionHandler.rateLimiter.allow(args.UserId) {
		return &model.CommandResponse{
			ResponseType: model.CommandResponseTypeEphemeral,
			Text:         ":warning: You are sending messages too quickly. Please wait a moment before trying again.",
		}, nil
	}

	// Enforce message length.
	limit := cfg.MessageLimit()
	if limit > 0 && len(question) > limit {
		return &model.CommandResponse{
			ResponseType: model.CommandResponseTypeEphemeral,
			Text:         fmt.Sprintf(":warning: Your message exceeds the maximum allowed length of %d characters.", limit),
		}, nil
	}

	user, appErr := p.API.GetUser(args.UserId)
	if appErr != nil {
		p.API.LogError("api: failed to get user for slash command", "user_id", args.UserId, "error", appErr.Error())
		return &model.CommandResponse{
			ResponseType: model.CommandResponseTypeEphemeral,
			Text:         ":robot: **AI service is currently unavailable.** Please try again later.",
		}, nil
	}

	// Acknowledge the command immediately so Mattermost doesn't time out.
	// The actual AI response is posted asynchronously as a new post in the channel.
	go p.processSlashCommand(args, user.Username, question)

	return &model.CommandResponse{
		ResponseType: model.CommandResponseTypeEphemeral,
		Text:         ":hourglass_flowing_sand: _Processing your request…_",
	}, nil
}

// processSlashCommand performs the AI Gateway request and posts the result.
func (p *Plugin) processSlashCommand(args *model.CommandArgs, username, question string) {
	cfg := p.cfgManager.getConfiguration()

	client := newGatewayClient(cfg)
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(cfg.TimeoutSeconds())*time.Second)
	defer cancel()

	resp, err := client.SendMessage(ctx, username, args.ChannelId, question)
	if err != nil {
		p.API.LogError("api: slash command gateway error", "error", err.Error(), "user", username)
		p.API.SendEphemeralPost(args.UserId, &model.Post{
			UserId:    p.botUserID,
			ChannelId: args.ChannelId,
			Message:   ":robot: **AI service is currently unavailable.** Please try again later.",
			Props:     model.StringInterface{"from_bot": "true"},
		})
		return
	}

	replyText := ":robot: " + resp.Answer

	// Post the reply in the channel (threaded if the command was invoked inside a thread).
	replyPost := &model.Post{
		UserId:    p.botUserID,
		ChannelId: args.ChannelId,
		Message:   replyText,
		RootId:    args.RootId,
		Props:     model.StringInterface{"from_bot": "true"},
	}
	if _, appErr := p.API.CreatePost(replyPost); appErr != nil {
		p.API.LogError("api: failed to post slash command reply", "error", appErr.Error())
	}
}

