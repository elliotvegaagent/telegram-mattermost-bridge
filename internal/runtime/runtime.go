package runtime

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"strconv"
	"sync"
	"time"

	"github.com/elliotvegaagent/telegram-mattermost-bridge/internal/config"
	"github.com/elliotvegaagent/telegram-mattermost-bridge/internal/emojibridge"
	"github.com/elliotvegaagent/telegram-mattermost-bridge/internal/gateway"
	"github.com/elliotvegaagent/telegram-mattermost-bridge/internal/health"
	"github.com/elliotvegaagent/telegram-mattermost-bridge/internal/mattermost"
	"github.com/elliotvegaagent/telegram-mattermost-bridge/internal/model"
	"github.com/elliotvegaagent/telegram-mattermost-bridge/internal/platform"
	"github.com/elliotvegaagent/telegram-mattermost-bridge/internal/rocketchat"
	"github.com/elliotvegaagent/telegram-mattermost-bridge/internal/storage"
	"github.com/elliotvegaagent/telegram-mattermost-bridge/internal/telegram"
)

type Parts struct {
	RocketChat *rocketchat.Adapter
	Telegram   *telegram.Adapter
	Mattermost *mattermost.Adapter
	Health     *health.State
}

func NewParts(settings config.Settings, store *storage.Store, logger *slog.Logger) Parts {
	names := []string{"mattermost"}
	for _, p := range []model.Platform{model.Telegram, model.RocketChat} {
		if len(settings.For(p)) > 0 {
			names = append(names, string(p))
		}
	}
	state := health.New(names...)
	client := &http.Client{Transport: &http.Transport{Proxy: http.ProxyFromEnvironment, MaxIdleConns: 100, MaxIdleConnsPerHost: 20, IdleConnTimeout: 90 * time.Second}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	parts := Parts{Health: state, Mattermost: mattermost.New(client, settings.MMURL, settings.MMBotToken, settings.Routes, state.Callback("mattermost"), logger.With("adapter", "mattermost"), store)}
	if routes := settings.For(model.Telegram); len(routes) > 0 {
		parts.Telegram = telegram.New(client, settings.TGBotToken, settings.TGAPIBase, routes, state.Callback("telegram"), logger.With("adapter", "telegram"))
	}
	if routes := settings.For(model.RocketChat); len(routes) > 0 {
		parts.RocketChat = rocketchat.New(client, settings.RCURL, settings.RCUserID, settings.RCAuthToken, routes, store, state.Callback("rocketchat"), logger.With("adapter", "rocketchat"))
	}
	if parts.RocketChat != nil {
		emojis := emojibridge.New(settings, store)
		parts.Mattermost.SetReactionTranslator(emojis.Translate)
		parts.RocketChat.SetReactionTranslator(emojis.Translate)
	}
	return parts
}
func (p Parts) Adapters() map[model.Platform]platform.Adapter {
	result := map[model.Platform]platform.Adapter{model.Mattermost: p.Mattermost}
	if p.Telegram != nil {
		result[model.Telegram] = p.Telegram
	}
	if p.RocketChat != nil {
		result[model.RocketChat] = p.RocketChat
	}
	return result
}
func Doctor(ctx context.Context, settings config.Settings, store *storage.Store, logger *slog.Logger) (map[string]any, error) {
	parts := NewParts(settings, store, logger)
	mm, err := parts.Mattermost.GetMe(ctx)
	if err != nil {
		return nil, err
	}
	var tgID int64
	result := map[string]any{"status": "ok", "mattermost_bot": mm.Username, "implementation": "go"}
	if parts.Telegram != nil {
		me, err := parts.Telegram.GetMe(ctx)
		if err != nil {
			return nil, err
		}
		tgID = me.ID
		result["telegram_bot"] = me.Username
	}
	if parts.RocketChat != nil {
		me, err := parts.RocketChat.GetMe(ctx)
		if err != nil {
			return nil, err
		}
		result["rocketchat_bot"] = me.Username
	}
	pairs := []map[string]any{}
	for _, r := range settings.Routes {
		ch, err := parts.Mattermost.GetChannel(ctx, r.ID)
		if err != nil {
			return nil, err
		}
		if _, err = parts.Mattermost.GetChannelMember(ctx, r.ID, mm.ID); err != nil {
			return nil, err
		}
		if r.Peer() == model.Telegram {
			if _, err = parts.Telegram.GetChat(ctx, r.ID); err != nil {
				return nil, err
			}
			if _, err = parts.Telegram.GetChatMember(ctx, r.ID, tgID); err != nil {
				return nil, err
			}
		} else {
			if err = parts.RocketChat.CheckRoom(ctx, r.ID); err != nil {
				return nil, err
			}
		}
		pairs = append(pairs, map[string]any{"id": r.ID, "peer": r.Peer(), "mattermost_channel": ch.DisplayName})
	}
	if err = store.SetState(ctx, "doctor_last_run_ms", strconv.FormatInt(time.Now().UnixMilli(), 10)); err != nil {
		return nil, err
	}
	initialized, err := store.IsInitialized(ctx)
	if err != nil {
		return nil, err
	}
	result["initialized"] = initialized
	result["pairs"] = pairs
	return result, nil
}

func Initialize(ctx context.Context, settings config.Settings, store *storage.Store, logger *slog.Logger, force bool) (map[string]any, error) {
	initialized, err := store.IsInitialized(ctx)
	if err != nil {
		return nil, err
	}
	if initialized && !force {
		return nil, fmt.Errorf("bridge is already initialized; use --force to reset checkpoints")
	}
	result, err := Doctor(ctx, settings, store, logger)
	if err != nil {
		return nil, err
	}
	parts := NewParts(settings, store, logger)
	if parts.Telegram != nil {
		if err := parts.Telegram.DropPendingUpdates(ctx); err != nil {
			return nil, err
		}
	}
	routeIDs := make([]string, len(settings.Routes))
	for i, route := range settings.Routes {
		routeIDs[i] = route.ID
	}
	now := time.Now().UnixMilli()
	if err := store.Initialize(ctx, now, 0, routeIDs, parts.Telegram != nil); err != nil {
		return nil, err
	}
	for _, r := range settings.For(model.RocketChat) {
		for _, prefix := range []string{"mattermost_start_ms:", "rocketchat_start_ms:", "rocketchat_checkpoint_ms:"} {
			if err = store.SetState(ctx, prefix+r.ID, strconv.FormatInt(now, 10)); err != nil {
				return nil, err
			}
		}
	}
	result["initialized"] = true
	result["history_policy"] = "configured routes start now; pending Telegram updates dropped only when Telegram is enabled"
	return result, nil
}

// Smoke runs in an isolated maintenance invocation, never alongside another
// worker using the same database. All created test copies are cleaned up.
func Smoke(ctx context.Context, settings config.Settings, store *storage.Store, logger *slog.Logger) (result map[string]any, retErr error) {
	initialized, err := store.IsInitialized(ctx)
	if err != nil {
		return nil, err
	}
	if !initialized {
		return nil, fmt.Errorf("bridge is not initialized")
	}
	parts := NewParts(settings, store, logger)
	if _, err = parts.Mattermost.GetMe(ctx); err != nil {
		return nil, err
	}
	if parts.RocketChat != nil {
		if _, err = parts.RocketChat.GetMe(ctx); err != nil {
			return nil, err
		}
	}
	adapters := parts.Adapters()
	gw, err := gateway.New(store, adapters, settings.Routes, settings.MaxAttachmentBytes, logger)
	if err != nil {
		return nil, err
	}
	events := []model.Event{}
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- gw.Run(runCtx) }()
	defer func() {
		cancel()
		<-done
		cleanupCtx, stop := context.WithTimeout(context.Background(), 60*time.Second)
		defer stop()
		for _, e := range events {
			if err := store.CancelEvent(cleanupCtx, e.EventID); err != nil {
				retErr = fmt.Errorf("smoke cancellation failed: %w", err)
			}
			links, err := store.PeerLinks(cleanupCtx, e.RouteID, e.Platform, e.MessageID, false)
			if err != nil {
				retErr = err
				continue
			}
			ids := []string{}
			for _, l := range links {
				if e.Platform == model.Mattermost {
					ids = append(ids, l.PeerMessageID)
				} else {
					ids = append(ids, l.MMPostID)
				}
			}
			if err := adapters[e.Target].Delete(cleanupCtx, e, ids); err != nil {
				retErr = fmt.Errorf("smoke cleanup failed: %w", err)
			}
		}
	}()
	now := time.Now().UnixMilli()
	for _, r := range settings.Routes {
		for _, source := range []model.Platform{model.Mattermost, r.Peer()} {
			target := model.Mattermost
			if source == model.Mattermost {
				target = r.Peer()
			}
			id := fmt.Sprintf("smoke-%s-%s-%d", r.ID, source, now)
			e := model.Event{EventID: id, Platform: source, Target: target, Kind: model.Message, MessageID: id, RouteID: r.ID, AuthorID: "smoke", AuthorName: "Проверка моста", Text: "Проверка пересылки: " + string(source) + " → " + string(target), CreatedAtMS: now}
			events = append(events, e)
			if _, err = gw.Accept(ctx, e); err != nil {
				return nil, err
			}
		}
	}
	deadline := time.NewTimer(60 * time.Second)
	defer deadline.Stop()
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-deadline.C:
			return nil, fmt.Errorf("smoke delivery timed out")
		case <-ticker.C:
		}
		complete := true
		for _, e := range events {
			status, err := store.EventStatus(ctx, e.EventID)
			if err != nil {
				return nil, err
			}
			if status == "dead" {
				return nil, fmt.Errorf("smoke delivery failed")
			}
			complete = complete && status == "completed"
		}
		if complete {
			return map[string]any{"status": "ok", "delivered": len(events), "cleanup": "automatic"}, nil
		}
	}
}

func Run(ctx context.Context, settings config.Settings, store *storage.Store, logger *slog.Logger) error {
	if settings.ControlTokenFile != "" {
		return runManaged(ctx, settings, store, logger)
	}
	return runOnce(ctx, settings, store, logger, nil)
}

func runOnce(ctx context.Context, settings config.Settings, store *storage.Store, logger *slog.Logger, publishHealth func(http.Handler)) error {
	initialized, err := store.IsInitialized(ctx)
	if err != nil {
		return err
	}
	if !initialized {
		return fmt.Errorf("bridge is not initialized; run `bridge init` first")
	}
	parts := NewParts(settings, store, logger)
	if publishHealth != nil {
		publishHealth(health.Handler(parts.Health, store))
	}
	var tgID int64
	if parts.Telegram != nil {
		tgMe, err := parts.Telegram.GetMe(ctx)
		if err != nil {
			return err
		}
		tgID = tgMe.ID
	}
	if parts.RocketChat != nil {
		if _, err := parts.RocketChat.GetMe(ctx); err != nil {
			return err
		}
	}
	mmMe, err := parts.Mattermost.GetMe(ctx)
	if err != nil {
		return err
	}
	adapters := parts.Adapters()
	gw, err := gateway.New(store, adapters, settings.Routes, settings.MaxAttachmentBytes, logger.With("module", "gateway"))
	if err != nil {
		return err
	}
	offsetText, err := store.GetState(ctx, "telegram_offset", "0")
	if err != nil {
		return err
	}
	offset, err := strconv.ParseInt(offsetText, 10, 64)
	if err != nil {
		return err
	}
	startup := time.Now().UnixMilli()
	legacyText, err := store.GetState(ctx, "mattermost_checkpoint_ms", strconv.FormatInt(startup, 10))
	if err != nil {
		return err
	}
	legacy, _ := strconv.ParseInt(legacyText, 10, 64)
	checkpoints := map[string]int64{}
	for _, route := range settings.Routes {
		key := "mattermost_checkpoint_ms:" + route.ID
		value, err := store.GetState(ctx, key, "")
		if err != nil {
			return err
		}
		if value == "" {
			checkpoint := startup
			if route.ID == "default" {
				checkpoint = legacy
			}
			if err := store.SetState(ctx, key, strconv.FormatInt(checkpoint, 10)); err != nil {
				return err
			}
			checkpoints[route.ID] = checkpoint
		} else {
			checkpoint, parseErr := strconv.ParseInt(value, 10, 64)
			if parseErr != nil {
				return parseErr
			}
			checkpoints[route.ID] = checkpoint
		}
	}
	logger.Info("bridge_started", "implementation", "go", "routes", len(settings.Routes))
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	errors := make(chan error, 5)
	var tasks sync.WaitGroup
	start := func(fn func() error) { tasks.Add(1); go func() { defer tasks.Done(); errors <- fn() }() }
	defer func() { cancel(); tasks.Wait() }()
	start(func() error { return gw.Run(runCtx) })
	if parts.Telegram != nil {
		start(func() error { return parts.Telegram.RunPolling(runCtx, offset, tgID, gw.Accept) })
	}
	if parts.RocketChat != nil {
		start(func() error { return parts.RocketChat.Run(runCtx, gw.Accept) })
	}
	start(func() error { return parts.Mattermost.RunWebSocket(runCtx, checkpoints, mmMe.ID, gw.Accept) })
	if publishHealth == nil {
		start(func() error { return health.RunServer(runCtx, settings.HTTPBind, health.Handler(parts.Health, store)) })
	}
	select {
	case <-ctx.Done():
		cancel()
		return nil
	case err := <-errors:
		cancel()
		return err
	}
}

func PrintJSON(value any) error {
	encoder := json.NewEncoder(os.Stdout)
	encoder.SetIndent("", "  ")
	encoder.SetEscapeHTML(false)
	return encoder.Encode(value)
}
func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}
