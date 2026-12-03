package rocketchat

import (
	"context"
	"github.com/elliotvegaagent/telegram-mattermost-bridge/internal/model"
	"github.com/elliotvegaagent/telegram-mattermost-bridge/internal/platform"
	"github.com/elliotvegaagent/telegram-mattermost-bridge/internal/textutil"
)

func (a *Adapter) EditLinked(ctx context.Context, e model.Event, ids []string, onSent platform.SentCallback) error {
	e.Kind = model.Message
	chunks := textutil.Split(textutil.Render(e, model.RocketChat, "", true), 4000)
	room := a.routes[e.RouteID].RCRoomID
	root := ""
	index := 0
	for _, id := range ids {
		m, err := a.getMessage(ctx, id)
		if err != nil {
			return err
		}
		if m.User.ID != a.userID || m.Room != room {
			return model.Permanent("Rocket.Chat refusing to edit another author's message")
		}
		if root == "" {
			root = m.Thread
			if root == "" {
				root = m.ID
			}
		}
		if m.File != nil || len(m.Files) > 0 {
			continue
		}
		text := "[Продолжение удалено]"
		if index < len(chunks) {
			text = chunks[index]
		}
		index++
		if err = a.api(ctx, "POST", "chat.update", map[string]any{"roomId": room, "msgId": id, "text": text}, nil); err != nil {
			return err
		}
	}
	for i := index; i < len(chunks); i++ {
		m, err := a.sendText(ctx, e, room, root, chunks[i], i)
		if err != nil {
			return err
		}
		if err = onSent(model.SentMessage{MessageID: m.ID, RootID: root, PartIndex: len(ids) + i - index}); err != nil {
			return err
		}
	}
	return nil
}
