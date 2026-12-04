package runtime

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"strings"

	"github.com/elliotvegaagent/telegram-mattermost-bridge/internal/config"
	"github.com/elliotvegaagent/telegram-mattermost-bridge/internal/control"
	"github.com/elliotvegaagent/telegram-mattermost-bridge/internal/emojibridge"
	"github.com/elliotvegaagent/telegram-mattermost-bridge/internal/health"
	"github.com/elliotvegaagent/telegram-mattermost-bridge/internal/model"
	"github.com/elliotvegaagent/telegram-mattermost-bridge/internal/storage"
)

func runManaged(ctx context.Context, settings config.Settings, s *storage.Store, logger *slog.Logger) error {
	raw, err := os.ReadFile(settings.ControlTokenFile)
	if err != nil {
		return fmt.Errorf("read control token file: %w", err)
	}
	// This upgrade preserves existing Telegram message/thread links.
	for _, r := range settings.Routes {
		if r.StartAtMS == 0 {
			if err = s.ImportLegacyLinks(ctx, r); err != nil {
				return err
			}
		}
	}
	manager, err := control.New(ctx, s, settings.Routes, strings.TrimSpace(string(raw)), func(c context.Context, routes []config.Route, publish func(http.Handler)) error {
		copy := settings
		copy.Routes = routes
		return runOnce(c, copy, s, logger, publish)
	}, func(c context.Context, r config.Route) (control.CheckResult, error) {
		return checkRoute(c, settings, s, logger, r)
	})
	if err != nil {
		return err
	}
	if len(settings.For(model.RocketChat)) > 0 {
		manager.SetEmojiHandler(emojibridge.New(settings, s).Handler())
	}
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	results := make(chan error, 2)
	go func() { results <- manager.Run(runCtx) }()
	go func() { results <- health.RunServer(runCtx, settings.HTTPBind, manager.Handler()) }()
	first := <-results
	cancel()
	second := <-results
	if first != nil {
		return first
	}
	return second
}
func checkRoute(ctx context.Context, settings config.Settings, s *storage.Store, logger *slog.Logger, r config.Route) (control.CheckResult, error) {
	settings.Routes = []config.Route{r}
	p := NewParts(settings, s, logger)
	mm, err := p.Mattermost.GetMe(ctx)
	if err != nil {
		return control.CheckResult{}, err
	}
	ch, err := p.Mattermost.GetChannel(ctx, r.ID)
	if err != nil {
		return control.CheckResult{}, err
	}
	if _, err = p.Mattermost.GetChannelMember(ctx, r.ID, mm.ID); err != nil {
		return control.CheckResult{}, err
	}
	result := control.CheckResult{Mattermost: ch.DisplayName}
	if r.Peer() == model.Telegram {
		me, err := p.Telegram.GetMe(ctx)
		if err != nil {
			return result, err
		}
		chat, err := p.Telegram.GetChat(ctx, r.ID)
		if err != nil {
			return result, err
		}
		result.Peer = chat.Title
		member, err := p.Telegram.GetChatMember(ctx, r.ID, me.ID)
		if err != nil {
			return result, err
		}
		if member["status"] == "left" || member["status"] == "kicked" {
			return result, fmt.Errorf("Telegram bot is not a member")
		}
		if member["status"] == "restricted" && member["can_send_messages"] != true {
			return result, fmt.Errorf("Telegram bot cannot send")
		}
	} else {
		if _, err = p.RocketChat.GetMe(ctx); err != nil {
			return result, err
		}
		if err = p.RocketChat.CheckRoom(ctx, r.ID); err != nil {
			return result, err
		}
		result.Peer = r.RCRoomID
	}
	return result, nil
}
