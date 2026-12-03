package gateway

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"sync"
	"time"

	"github.com/elliotvegaagent/telegram-mattermost-bridge/internal/config"
	"github.com/elliotvegaagent/telegram-mattermost-bridge/internal/model"
	"github.com/elliotvegaagent/telegram-mattermost-bridge/internal/platform"
	"github.com/elliotvegaagent/telegram-mattermost-bridge/internal/storage"
)

// Gateway is the deep module that owns durability, routing, retries and thread correlation.
// Callers only normalize external input and pass it to Accept.
type Gateway struct {
	attachmentSlot     chan struct{}
	store              *storage.Store
	adapters           map[model.Platform]platform.Adapter
	routes             map[string]config.Route
	maxAttachmentBytes int64
	log                *slog.Logger
}

func New(store *storage.Store, adapters map[model.Platform]platform.Adapter, routes []config.Route, maxAttachmentBytes int64, logger *slog.Logger) (*Gateway, error) {
	if len(routes) == 0 {
		return nil, fmt.Errorf("at least one bridge route is required")
	}
	if adapters[model.Mattermost] == nil {
		return nil, fmt.Errorf("both platform adapters are required")
	}
	byID := make(map[string]config.Route, len(routes))
	for _, route := range routes {
		if adapters[route.Peer()] == nil {
			return nil, fmt.Errorf("missing adapter for %s", route.Peer())
		}
		byID[route.ID] = route
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &Gateway{attachmentSlot: make(chan struct{}, 1), store: store, adapters: adapters, routes: byID, maxAttachmentBytes: maxAttachmentBytes, log: logger}, nil
}

func (g *Gateway) Accept(ctx context.Context, event model.Event) (bool, error) {
	if event.RouteID == "" {
		event.RouteID = "default"
	}
	if event.Kind != model.Ignored {
		route, err := g.route(event)
		if err != nil {
			return false, err
		}
		if event.Platform != model.Mattermost && event.Platform != route.Peer() {
			return false, model.Permanent("source outside route")
		}
		// New mappings start now; never replay an old message into a new audience.
		if route.StartAtMS > 0 && event.CreatedAtMS < route.StartAtMS {
			links, err := g.store.PeerLinks(ctx, route.ID, event.Platform, event.MessageID, false)
			if err != nil {
				return false, err
			}
			if len(links) == 0 {
				event.Kind = model.Ignored
				event.Snapshot = nil
			}
		}
		event.Target = model.Mattermost
		if event.Platform == model.Mattermost {
			event.Target = route.Peer()
		}
	}
	inserted, err := g.store.Enqueue(ctx, event)
	if err != nil {
		return false, err
	}
	g.log.Info("event_accepted", "event_id", event.EventID, "source", event.Platform, "kind", event.Kind, "duplicate", !inserted)
	if inserted && event.Kind == model.Unsupported {
		g.log.Warn("unsupported_event", "event_id", event.EventID, "route_id", event.RouteID, "message_id", event.MessageID, "content_type", event.ContentType, "reason", event.DiagnosticReason)
	}
	return inserted, nil
}

func (g *Gateway) Run(ctx context.Context) error {
	if err := g.store.RecoverDelivering(ctx); err != nil {
		return err
	}
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	var workers sync.WaitGroup
	failures := make(chan error, 4)
	for i := 0; i < 4; i++ {
		workers.Add(1)
		go func() {
			defer workers.Done()
			if err := g.work(runCtx); err != nil && runCtx.Err() == nil {
				failures <- err
				cancel()
			}
		}()
	}
	workers.Wait()
	select {
	case err := <-failures:
		return err
	default:
		return nil
	}
}
func (g *Gateway) work(ctx context.Context) error {
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for ctx.Err() == nil {
		job, err := g.store.FetchDueJob(ctx)
		if err != nil {
			return err
		}
		if job != nil {
			g.deliver(ctx, *job)
			continue
		}
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
	return nil
}

func (g *Gateway) deliver(ctx context.Context, job model.OutboxJob) {
	event, err := g.store.GetEvent(ctx, job.EventID)
	if err != nil {
		g.retryUnexpected(ctx, job, err)
		return
	}
	deliveryContext, err := g.resolveContext(ctx, event)
	if err != nil {
		g.handleDeliveryError(ctx, job, event, err)
		return
	}
	source, target := g.adapters[event.Platform], g.adapters[job.Target]

	if event.Kind == model.ReactionAdded || event.Kind == model.ReactionRemoved || event.Kind == model.Reactions {
		targetID, err := g.reactionTargetID(ctx, event)
		if err != nil {
			g.handleDeliveryError(ctx, job, event, err)
			return
		}
		if targetID != "" {
			reactions, err := g.store.LinkedReactions(ctx, event.Platform, event.RouteID, event.MessageID)
			if err == nil && job.Target == model.Telegram && len(reactions) > 1 {
				reactions = reactions[len(reactions)-1:]
			}
			if err == nil {
				err = target.SyncReactions(ctx, event, targetID, reactions)
			}
			if err != nil {
				g.handleDeliveryError(ctx, job, event, err)
				return
			}
		}
		if err := g.store.CompleteJob(ctx, job.ID, event.EventID); err != nil {
			g.log.Error("job_complete_failed", "event_id", event.EventID, "error", errType(err))
			return
		}
		g.log.Info("reactions_synchronized", "event_id", event.EventID, "target", job.Target)
		return
	}

	if event.Kind == model.Edit && deliveryContext.EditTargetID != "" {
		var editErr error
		route, _ := g.route(event)
		if editor, ok := target.(platform.LinkedEditor); ok && route.Peer() == model.RocketChat {
			state := map[string]string{"mm_root": deliveryContext.RootID, "tg_anchor": deliveryContext.AnchorID}
			editErr = editor.EditLinked(ctx, event, deliveryContext.EditTargetIDs, func(sent model.SentMessage) error { return g.recordLink(ctx, event, sent, state) })
		} else {
			editErr = target.Edit(ctx, event, deliveryContext.EditTargetID)
		}
		if err := editErr; err != nil {
			g.handleDeliveryError(ctx, job, event, err)
			return
		}
		if err := g.store.CompleteJob(ctx, job.ID, event.EventID); err != nil {
			g.log.Error("job_complete_failed", "event_id", event.EventID, "error", errType(err))
			return
		}
		g.log.Info("delivery_edited", "event_id", event.EventID, "target", job.Target)
		return
	}

	if event.Kind == model.Edit && deliveryContext.EditTargetID == "" {
		if err := g.store.CompleteJob(ctx, job.ID, event.EventID); err != nil {
			g.retryUnexpected(ctx, job, err)
		}
		return
	}
	if event.Kind == model.Delete {
		if len(deliveryContext.DeleteTargetIDs) > 0 {
			if err := target.Delete(ctx, event, deliveryContext.DeleteTargetIDs); err != nil {
				g.handleDeliveryError(ctx, job, event, err)
				return
			}
		}
		if err := g.store.CompleteJob(ctx, job.ID, event.EventID); err != nil {
			g.log.Error("job_complete_failed", "event_id", event.EventID, "error", errType(err))
			return
		}
		g.log.Info("delivery_deleted", "event_id", event.EventID, "target", job.Target)
		return
	}

	if len(event.Attachments) > 0 {
		select {
		case g.attachmentSlot <- struct{}{}:
			defer func() { <-g.attachmentSlot }()
		default:
			// Do not occupy all workers waiting for the shared attachment budget.
			// This is scheduling, not a failed delivery attempt.
			if err := g.store.DeferJob(ctx, job.ID, 100*time.Millisecond); err != nil {
				g.log.Error("attachment_schedule_failed", "error", errType(err))
			}
			return
		}
	}
	var avatar *model.MaterializedAttachment
	avatarLimit := g.maxAttachmentBytes
	if avatarLimit > 128*1024 {
		avatarLimit = 128 * 1024
	}
	if value, avatarErr := source.FetchAuthorAvatar(ctx, event, avatarLimit); avatarErr == nil {
		avatar = value
	} else {
		g.log.Warn("author_avatar_unavailable", "event_id", event.EventID, "source", event.Platform, "error", errType(avatarErr))
	}

	attachments := make([]model.MaterializedAttachment, 0, len(event.Attachments))
	warnings := []string{}
	for _, item := range event.Attachments {
		value, fetchErr := source.FetchAttachment(ctx, item, g.maxAttachmentBytes)
		if fetchErr == nil {
			attachments = append(attachments, value)
			continue
		}
		var rejected *model.AttachmentRejected
		if errors.As(fetchErr, &rejected) {
			warnings = append(warnings, rejected.Error())
			continue
		}
		g.handleDeliveryError(ctx, job, event, fetchErr)
		return
	}

	completedParts := progressInt(job.Progress["completed_parts"])
	linkState := map[string]string{"mm_root": deliveryContext.RootID, "tg_anchor": deliveryContext.AnchorID}
	onSent := func(sent model.SentMessage) error {
		if err := g.recordLink(ctx, event, sent, linkState); err != nil {
			return err
		}
		job.Progress["completed_parts"] = sent.PartIndex + 1
		return g.store.UpdateProgress(ctx, job.ID, job.Progress)
	}
	if err := target.Send(ctx, event, deliveryContext, attachments, warnings, completedParts, onSent, avatar); err != nil {
		g.handleDeliveryError(ctx, job, event, err)
		return
	}
	if err := g.store.CompleteJob(ctx, job.ID, event.EventID); err != nil {
		g.log.Error("job_complete_failed", "event_id", event.EventID, "error", errType(err))
		return
	}
	if err := source.AcknowledgeDelivery(ctx, event); err != nil {
		g.log.Warn("delivery_acknowledgement_failed", "event_id", event.EventID, "source", event.Platform, "error", errType(err))
	}
	g.log.Info("delivery_completed", "event_id", event.EventID, "target", job.Target)
}

func (g *Gateway) handleDeliveryError(ctx context.Context, job model.OutboxJob, event model.Event, err error) {
	var deliveryErr *model.DeliveryError
	if errors.As(err, &deliveryErr) && !deliveryErr.Retryable {
		if storeErr := g.store.DeadLetterJob(ctx, job, deliveryErr.Error()); storeErr != nil {
			g.log.Error("dead_letter_failed", "event_id", job.EventID, "error", errType(storeErr))
			return
		}
		if event.Kind != model.Delete {
			if noticeErr := g.adapters[event.Platform].SendFailureNotice(ctx, event, deliveryErr.Error()); noticeErr != nil {
				g.log.Error("failure_notice_failed", "event_id", job.EventID, "error", errType(noticeErr))
			}
		}
		g.log.Error("delivery_dead_letter", "event_id", job.EventID, "target", job.Target, "error", errType(err))
		return
	}
	delay := retryDelay(job.Attempts)
	if deliveryErr != nil && deliveryErr.RetryAfter > 0 {
		delay = deliveryErr.RetryAfter
	}
	if storeErr := g.store.RetryJob(ctx, job, errType(err), delay); storeErr != nil {
		g.log.Error("retry_schedule_failed", "event_id", job.EventID, "error", errType(storeErr))
		return
	}
	g.log.Warn("delivery_retry", "event_id", job.EventID, "target", job.Target, "delay_seconds", int(delay.Seconds()), "error", errType(err))
}

func (g *Gateway) retryUnexpected(ctx context.Context, job model.OutboxJob, err error) {
	delay := retryDelay(job.Attempts)
	if storeErr := g.store.RetryJob(ctx, job, errType(err), delay); storeErr != nil {
		g.log.Error("retry_schedule_failed", "event_id", job.EventID, "error", errType(storeErr))
		return
	}
	g.log.Error("delivery_unexpected_error", "event_id", job.EventID, "target", job.Target, "error", errType(err))
}

func retryDelay(attempts int) time.Duration {
	seconds := 5 * math.Pow(2, float64(min(attempts, 6)))
	if seconds > 300 {
		seconds = 300
	}
	return time.Duration(seconds) * time.Second
}

func (g *Gateway) route(event model.Event) (config.Route, error) {
	route, ok := g.routes[event.RouteID]
	if !ok {
		return config.Route{}, model.Permanent("unknown bridge route: " + event.RouteID)
	}
	return route, nil
}

func (g *Gateway) resolveContext(ctx context.Context, event model.Event) (model.DeliveryContext, error) {
	route, err := g.route(event)
	if err != nil {
		return model.DeliveryContext{}, err
	}
	if err = g.store.ImportLegacyLinks(ctx, route); err != nil {
		return model.DeliveryContext{}, err
	}
	existing, err := g.store.PeerLinks(ctx, route.ID, event.Platform, event.MessageID, false)
	if err != nil {
		return model.DeliveryContext{}, err
	}
	linked := existing
	parent := event.ReplyToID
	if parent == "" {
		parent = event.RootID
	}
	if len(linked) == 0 && parent != "" {
		linked, err = g.store.PeerLinks(ctx, route.ID, event.Platform, parent, false)
		if err != nil {
			return model.DeliveryContext{}, err
		}
		if len(linked) == 0 {
			linked, err = g.store.PeerLinks(ctx, route.ID, event.Platform, parent, true)
			if err != nil {
				return model.DeliveryContext{}, err
			}
		}
	}
	result := model.DeliveryContext{}
	if len(linked) > 0 {
		l := linked[0]
		result.RootID = l.MMRootID
		result.AnchorID = l.PeerRootID
		if event.Platform == model.Mattermost {
			result.ReplyToID = l.PeerRootID
		} else {
			result.ReplyToID = l.MMPostID
		}
	} else if event.Platform == model.Mattermost {
		result.RootID = event.RootID
	}
	if parent != "" && len(linked) == 0 {
		if err := g.pendingDependency(ctx, event); err != nil {
			return model.DeliveryContext{}, err
		}
		result.UnknownReplyQuote = event.ReplyQuote
	}
	seen := map[string]bool{}
	for _, l := range existing {
		id := l.MMPostID
		if event.Platform == model.Mattermost {
			id = l.PeerMessageID
		}
		if l.Origin != event.Platform || seen[id] {
			continue
		}
		seen[id] = true
		result.EditTargetIDs = append(result.EditTargetIDs, id)
		result.DeleteTargetIDs = append(result.DeleteTargetIDs, id)
	}
	if len(result.EditTargetIDs) > 0 {
		result.EditTargetID = result.EditTargetIDs[0]
	}
	return result, nil
}
func (g *Gateway) reactionTargetID(ctx context.Context, event model.Event) (string, error) {
	links, err := g.store.PeerLinks(ctx, event.RouteID, event.Platform, event.MessageID, false)
	if err != nil {
		return "", err
	}
	if len(links) == 0 {
		return "", g.pendingDependency(ctx, event)
	}
	if event.Platform == model.Mattermost {
		return links[0].PeerMessageID, nil
	}
	return links[0].MMPostID, nil
}

func (g *Gateway) pendingDependency(ctx context.Context, event model.Event) error {
	if event.DependencyEventID == "" {
		return nil
	}
	status, err := g.store.DependencyStatus(ctx, event.RouteID, event.DependencyEventID)
	if err != nil {
		return err
	}
	if status == "accepted" {
		return model.Retryable("dependent delivery is not linked yet", time.Second)
	}
	if status != "" {
		return model.Permanent("dependent delivery has no usable message link")
	}
	return nil
}
func (g *Gateway) recordLink(ctx context.Context, event model.Event, sent model.SentMessage, state map[string]string) error {
	r, err := g.route(event)
	if err != nil {
		return err
	}
	l := model.PeerLink{RouteID: r.ID, PeerPlatform: r.Peer(), PeerRoom: r.PeerRoom(), Origin: event.Platform, PartIndex: sent.PartIndex}
	if event.Platform == model.Mattermost {
		l.MMPostID = event.MessageID
		l.PeerMessageID = sent.MessageID
		l.MMRootID = event.RootID
		if l.MMRootID == "" {
			l.MMRootID = event.MessageID
		}
		l.PeerRootID = state["tg_anchor"]
		if l.PeerRootID == "" {
			l.PeerRootID = sent.RootID
		}
		if l.PeerRootID == "" {
			l.PeerRootID = sent.MessageID
		}
	} else {
		l.MMPostID = sent.MessageID
		l.PeerMessageID = event.MessageID
		l.MMRootID = state["mm_root"]
		if l.MMRootID == "" {
			l.MMRootID = sent.RootID
		}
		if l.MMRootID == "" {
			l.MMRootID = sent.MessageID
		}
		l.PeerRootID = state["tg_anchor"]
		if l.PeerRootID == "" {
			l.PeerRootID = event.RootID
		}
		if l.PeerRootID == "" {
			l.PeerRootID = event.ReplyToID
		}
		if l.PeerRootID == "" {
			l.PeerRootID = event.MessageID
		}
	}
	state["mm_root"], state["tg_anchor"] = l.MMRootID, l.PeerRootID
	ids := event.MessageIDs
	if len(ids) == 0 || event.Platform == model.Mattermost {
		ids = []string{l.PeerMessageID}
	}
	for _, id := range ids {
		l.PeerMessageID = id
		if err := g.store.AddPeerLink(ctx, l); err != nil {
			return err
		}
		if r.Peer() == model.Telegram {
			if err := g.store.AddLink(ctx, model.MessageLink{MMPostID: l.MMPostID, TGChatID: r.TGChatID, TGMessageID: id, MMRootID: l.MMRootID, TGAnchorMessageID: l.PeerRootID, PartIndex: l.PartIndex}); err != nil {
				return err
			}
		}
	}
	return nil
}

func progressInt(value any) int {
	switch v := value.(type) {
	case float64:
		return int(v)
	case int:
		return v
	case int64:
		return int(v)
	}
	return 0
}

func errType(err error) string {
	if err == nil {
		return ""
	}
	var deliveryErr *model.DeliveryError
	if errors.As(err, &deliveryErr) {
		if deliveryErr.Retryable {
			return "retryable_delivery_error"
		}
		return "permanent_delivery_error"
	}
	return fmt.Sprintf("%T", err)
}
