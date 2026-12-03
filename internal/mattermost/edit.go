package mattermost

import (
	"context"
	"github.com/elliotvegaagent/telegram-mattermost-bridge/internal/model"
	"github.com/elliotvegaagent/telegram-mattermost-bridge/internal/platform"
	"github.com/elliotvegaagent/telegram-mattermost-bridge/internal/textutil"
	"time"
)

func (a *Adapter) EditLinked(ctx context.Context, e model.Event, ids []string, onSent platform.SentCallback) error {
	e.Kind = model.Message
	chunks := textutil.Split(textutil.Render(e, model.Mattermost, "", true), 16000)
	a.mu.Lock()
	self := a.selfUserID
	a.mu.Unlock()
	root := ""
	index := 0
	for pos, id := range ids {
		var p Post
		if err := a.jsonRequest(ctx, "GET", "/posts/"+id, nil, nil, &p, 30*time.Second); err != nil {
			return err
		}
		if p.UserID != self || p.ChannelID != a.channelIDs[e.RouteID] {
			return model.Permanent("Mattermost refusing to edit another author's message")
		}
		if root == "" {
			root = p.RootID
			if root == "" {
				root = p.ID
			}
		}
		if pos > 0 && len(p.FileIDs) > 0 {
			continue
		}
		text := "[Продолжение удалено]"
		if index < len(chunks) {
			text = chunks[index]
		}
		index++
		if err := a.jsonRequest(ctx, "PUT", "/posts/"+id+"/patch", nil, map[string]string{"message": text}, nil, 30*time.Second); err != nil {
			return err
		}
	}
	for i := index; i < len(chunks); i++ {
		var p Post
		if err := a.jsonRequest(ctx, "POST", "/posts", nil, map[string]any{"channel_id": a.channelIDs[e.RouteID], "root_id": root, "message": chunks[i], "props": map[string]any{"from_telegram_mattermost_bridge": true}}, &p, 30*time.Second); err != nil {
			return err
		}
		if err := onSent(model.SentMessage{MessageID: p.ID, RootID: root, PartIndex: len(ids) + i - index}); err != nil {
			return err
		}
	}
	return nil
}
