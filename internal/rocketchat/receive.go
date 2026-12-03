package rocketchat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/elliotvegaagent/telegram-mattermost-bridge/internal/model"
	"github.com/elliotvegaagent/telegram-mattermost-bridge/internal/platform"
	"github.com/gorilla/websocket"
)

type AcceptFunc func(context.Context, model.Event) (bool, error)

// Resolve source dependencies before enqueueing. REST pages and socket delivery
// can contain a reply before its root; enqueue order alone is not causal order.
func (a *Adapter) acceptMessage(ctx context.Context, m Message, accept AcceptFunc) error {
	route, ok := a.rooms[m.Room]
	if !ok || m.ID == "" {
		return nil
	}
	chain := []Message{m}
	seen := map[string]bool{m.ID: true}
	quote := ""
	for current := m; current.Thread != ""; {
		known, err := a.store.HasSourceMessage(ctx, route, model.RocketChat, current.Thread)
		if err != nil {
			return err
		}
		linked, err := a.store.IsBridgeCopy(ctx, route, model.RocketChat, current.Thread)
		if err != nil {
			return err
		}
		if known || linked {
			break
		}
		if seen[current.Thread] || len(chain) >= 32 {
			_, err = accept(ctx, model.Event{EventID: "rc:" + m.Room + ":" + m.ID + ":invalid-parent", Platform: model.RocketChat, RouteID: route, MessageID: m.ID, Kind: model.Unsupported, ContentType: "thread", DiagnosticReason: "invalid_parent_chain"})
			return err
		}
		parent, err := a.getMessage(ctx, current.Thread)
		if err != nil {
			var ae *apiError
			if errors.As(err, &ae) && (ae.status == 400 || ae.status == 404) {
				break
			}
			return err
		}
		if parent.ID != current.Thread || parent.Room != m.Room {
			return model.Permanent("Rocket.Chat parent outside source room")
		}
		if len(chain) == 1 {
			quote = parent.Text
		}
		start, err := a.store.GetState(ctx, "rocketchat_start_ms:"+route, "0")
		if err != nil {
			return err
		}
		startMS, _ := strconv.ParseInt(start, 10, 64)
		if parent.TS.UnixMilli() < startMS {
			break
		}
		chain = append(chain, parent)
		seen[parent.ID] = true
		current = parent
	}
	for i := len(chain) - 1; i >= 0; i-- {
		q := ""
		if i == 0 {
			q = quote
		}
		if err := a.acceptSnapshot(ctx, chain[i], q, accept); err != nil {
			return err
		}
	}
	return nil
}

func (a *Adapter) acceptSnapshot(ctx context.Context, m Message, quote string, accept AcceptFunc) error {
	a.reactionMu.Lock()
	defer a.reactionMu.Unlock()
	route, ok := a.rooms[m.Room]
	if !ok || m.ID == "" {
		return nil
	}
	start, err := a.store.GetState(ctx, "rocketchat_start_ms:"+route, "0")
	if err != nil {
		return err
	}
	startMS, _ := strconv.ParseInt(start, 10, 64)
	// Do not import old history when it receives a later reaction/edit.
	if m.TS.UnixMilli() < startMS {
		return nil
	}
	version := m.Updated.UnixMilli()
	if m.Updated.IsZero() {
		version = m.TS.UnixMilli()
	}
	previousVersion, err := a.store.SourceVersion(ctx, route, model.RocketChat, m.ID)
	if err != nil {
		return err
	}
	if version < previousVersion {
		return nil
	}
	e := model.Event{Platform: model.RocketChat, RouteID: route, MessageID: m.ID, MessageIDs: []string{m.ID}, AuthorID: m.User.ID, AuthorName: m.User.Name, AuthorUsername: m.User.Username, Text: m.Text, RootID: m.Thread, ReplyToID: m.Thread, CreatedAtMS: m.TS.UnixMilli(), Kind: model.Message}
	if e.AuthorName == "" {
		e.AuthorName = m.User.Username
	}
	if e.AuthorName == "" {
		e.AuthorName = "Rocket.Chat"
	}
	seenFiles := map[string]bool{}
	for _, attachment := range m.Attachments {
		if attachment.Type == "file" && attachment.URL != "" {
			if seenFiles[attachment.URL] {
				continue
			}
			seenFiles[attachment.URL] = true
			file := model.Attachment{FileID: attachment.URL, FileName: attachment.Title, SourceMessageID: m.ID}
			// Only title_link originals are used. Image preview URLs/files are not attachments.
			for _, f := range append(m.Files, func() []File {
				if m.File != nil {
					return []File{*m.File}
				}
				return nil
			}()...) {
				if strings.Contains(attachment.URL, "/"+f.ID+"/") {
					size := f.Size
					file.Size = &size
					file.MimeType = f.Type
					file.FileName = f.Name
					break
				}
			}
			e.Attachments = append(e.Attachments, file)
		}
	}
	own, err := a.isBridgeMessage(ctx, route, m)
	if err != nil {
		return err
	}
	e.ReplyQuote = quote
	if m.Thread != "" {
		dependency, err := a.store.GetState(ctx, "rc_owned_event:"+m.Room+":"+m.Thread, "")
		if err != nil {
			return err
		}
		e.DependencyEventID = dependency
	}
	if own {
		// Reactions belong to this visible copy, not to its thread parent.
		dependency, err := a.store.GetState(ctx, "rc_owned_event:"+m.Room+":"+m.ID, "")
		if err != nil {
			return err
		}
		e.DependencyEventID = dependency
	}
	e.EventID = "rc:" + m.Room + ":" + m.ID + ":message"
	e.Snapshot = &model.SourceSnapshot{VersionMS: version, SuppressContent: own, IncludeReactions: true}
	if m.Type != "" {
		e.Kind = model.Ignored
	}
	if m.Type == "e2e" || (m.Type == "" && strings.TrimSpace(e.Text) == "" && len(e.Attachments) == 0) {
		e.Kind = model.Unsupported
		e.ContentType = m.Type
		if e.ContentType == "" {
			e.ContentType = "empty_or_unsupported"
		}
		e.DiagnosticReason = "no_supported_content"
	}
	claims, err := a.loadClaims(ctx, route, m)
	if err != nil {
		return err
	}
	currentSelf := a.selfReactions(m)
	if version > claims.BeforeVersion {
		changed := false
		for emoji := range claims.Names {
			if !currentSelf[emoji] {
				delete(claims.Names, emoji)
				changed = true
			}
		}
		if changed {
			if err = a.saveClaims(ctx, m, claims); err != nil {
				return err
			}
		}
	}
	snapshot := map[string][]string{}
	for key, r := range m.Reactions {
		emoji, ok := platform.ReactionEmoji(model.RocketChat, strings.Trim(key, ":"))
		if !ok {
			continue
		}
		for _, u := range r.Usernames {
			if u != a.username || !claims.Names[emoji] {
				snapshot[emoji] = append(snapshot[emoji], u)
			}
		}
		sort.Strings(snapshot[emoji])
	}
	e.ReactionSnapshot = snapshot
	_, err = accept(ctx, e)
	return err
}
func (a *Adapter) acceptDelete(ctx context.Context, route, id string, accept AcceptFunc) error {
	if id == "" {
		return nil
	}
	_, err := accept(ctx, model.Event{EventID: "rc:" + route + ":" + id + ":delete", Platform: model.RocketChat, RouteID: route, MessageID: id, Kind: model.Delete})
	return err
}

// CatchUp advances the watermark only after every page is durable. A fixed
// start boundary and overlap prevent both history import and reconnect gaps.
func (a *Adapter) CatchUp(ctx context.Context, accept AcceptFunc) error {
	for id, r := range a.routes {
		now := time.Now().UnixMilli()
		start, err := a.store.GetState(ctx, "rocketchat_start_ms:"+id, "")
		if err != nil {
			return err
		}
		if start == "" {
			return fmt.Errorf("Rocket.Chat route must be initialized")
		}
		checkpoint, err := a.store.GetState(ctx, "rocketchat_checkpoint_ms:"+id, start)
		if err != nil {
			return err
		}
		since, err := strconv.ParseInt(checkpoint, 10, 64)
		if err != nil {
			return err
		}
		startMS, _ := strconv.ParseInt(start, 10, 64)
		since = max(startMS, since-300000)
		query := url.Values{"roomId": {r.RCRoomID}, "lastUpdate": {time.UnixMilli(since).UTC().Format(time.RFC3339Nano)}, "fromTs": {time.UnixMilli(startMS).UTC().Format(time.RFC3339Nano)}, "count": {"100"}}
		pending := []url.Values{query}
		seen := map[string]bool{}
		for len(pending) > 0 {
			q := pending[0]
			pending = pending[1:]
			encoded := q.Encode()
			if seen[encoded] {
				return model.Retryable("Rocket.Chat repeated pagination cursor", 0)
			}
			seen[encoded] = true
			var res struct {
				Result struct {
					Updated []Message `json:"updated"`
					Deleted []struct {
						ID string `json:"_id"`
					} `json:"deleted"`
					Cursor struct {
						Next json.RawMessage `json:"next"`
					} `json:"cursor"`
				} `json:"result"`
			}
			if err = a.api(ctx, "GET", "chat.syncMessages?"+encoded, nil, &res); err != nil {
				return err
			}
			sort.SliceStable(res.Result.Updated, func(i, j int) bool { return res.Result.Updated[i].Updated.Before(res.Result.Updated[j].Updated.Time) })
			for _, m := range res.Result.Updated {
				if err = a.acceptMessage(ctx, m, accept); err != nil {
					return err
				}
			}
			for _, m := range res.Result.Deleted {
				if err = a.acceptDelete(ctx, id, m.ID, accept); err != nil {
					return err
				}
			}
			// 8.x returns a complete result; newer servers can supply per-type cursors.
			var next string
			var byType map[string]string
			if json.Unmarshal(res.Result.Cursor.Next, &next) == nil && next != "" {
				types := []string{q.Get("type")}
				if types[0] == "" {
					types = []string{"UPDATED", "DELETED"}
				}
				for _, typ := range types {
					n := queryClone(query)
					n.Set("next", next)
					n.Set("type", typ)
					pending = append(pending, n)
				}
			} else if json.Unmarshal(res.Result.Cursor.Next, &byType) == nil {
				for typ, cursor := range byType {
					if cursor != "" {
						n := queryClone(query)
						n.Set("next", cursor)
						n.Set("type", strings.ToUpper(typ))
						pending = append(pending, n)
					}
				}
			}
		}
		if err = a.store.SetState(ctx, "rocketchat_checkpoint_ms:"+id, strconv.FormatInt(now, 10)); err != nil {
			return err
		}
	}
	return nil
}
func queryClone(q url.Values) url.Values {
	n := url.Values{}
	for k, v := range q {
		n[k] = append([]string(nil), v...)
	}
	return n
}

func (a *Adapter) Run(ctx context.Context, accept AcceptFunc) error {
	delay := time.Second
	for ctx.Err() == nil {
		err := a.consume(ctx, accept)
		if ctx.Err() != nil {
			return nil
		}
		a.health(false)
		a.log.Warn("rocketchat_reconnect", "delay_seconds", int(delay.Seconds()), "error_type", fmt.Sprintf("%T", err))
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(delay):
		}
		delay = min(60*time.Second, delay*2)
	}
	return nil
}

type envelope struct {
	Subs       []string        `json:"subs"`
	Msg        string          `json:"msg"`
	ID         string          `json:"id"`
	Collection string          `json:"collection"`
	Error      json.RawMessage `json:"error"`
	Fields     struct {
		Event string            `json:"eventName"`
		Args  []json.RawMessage `json:"args"`
	} `json:"fields"`
}

func (a *Adapter) consume(ctx context.Context, accept AcceptFunc) error {
	u, err := url.Parse(a.base)
	if err != nil {
		return err
	}
	if u.Scheme == "https" {
		u.Scheme = "wss"
	} else {
		u.Scheme = "ws"
	}
	u.Path = strings.TrimRight(u.Path, "/") + "/websocket"
	conn, resp, err := (&websocket.Dialer{HandshakeTimeout: 20 * time.Second}).DialContext(ctx, u.String(), nil)
	if resp != nil {
		resp.Body.Close()
	}
	if err != nil {
		return model.Retryable("Rocket.Chat WebSocket unavailable", 0)
	}
	defer conn.Close()
	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-ctx.Done():
			conn.Close()
		case <-done:
		}
	}()
	write := func(v any) error { conn.SetWriteDeadline(time.Now().Add(10 * time.Second)); return conn.WriteJSON(v) }
	if err = write(map[string]any{"msg": "connect", "version": "1", "support": []string{"1"}}); err != nil {
		return err
	}
	conn.SetReadDeadline(time.Now().Add(20 * time.Second))
	for {
		var initial envelope
		if err = conn.ReadJSON(&initial); err != nil {
			return err
		}
		if initial.Msg == "connected" {
			break
		}
		if initial.Msg == "failed" {
			return model.Permanent("Rocket.Chat DDP handshake rejected")
		}
		if initial.Msg == "ping" {
			if err = write(map[string]string{"msg": "pong", "id": initial.ID}); err != nil {
				return err
			}
		}
		// Meteor may send server_id metadata before the DDP connected frame.
	}
	if err = write(map[string]any{"msg": "method", "method": "login", "id": "auth", "params": []any{map[string]string{"resume": a.token}}}); err != nil {
		return err
	}
	for {
		var auth envelope
		if err = conn.ReadJSON(&auth); err != nil {
			return err
		}
		if auth.Msg == "ping" {
			if err = write(map[string]string{"msg": "pong", "id": auth.ID}); err != nil {
				return err
			}
		}
		if auth.Msg == "result" && auth.ID == "auth" {
			if len(auth.Error) > 0 && string(auth.Error) != "null" {
				return model.Permanent("Rocket.Chat WebSocket authentication rejected")
			}
			break
		}
	}
	for id, r := range a.routes {
		for _, sub := range []struct{ name, event string }{{"stream-room-messages", r.RCRoomID}, {"stream-notify-room", r.RCRoomID + "/deleteMessage"}} {
			if err = write(map[string]any{"msg": "sub", "id": id + sub.name, "name": sub.name, "params": []any{sub.event, false}}); err != nil {
				return err
			}
		}
	}
	messages := make(chan envelope, 256)
	readErr := make(chan error, 1)
	go func() {
		for {
			conn.SetReadDeadline(time.Now().Add(90 * time.Second))
			var e envelope
			if err := conn.ReadJSON(&e); err != nil {
				readErr <- err
				return
			}
			select {
			case messages <- e:
			case <-done:
				return
			case <-ctx.Done():
				return
			}
		}
	}()
	if err = a.CatchUp(ctx, accept); err != nil {
		return err
	}
	readySubscriptions := map[string]bool{}
	ticker := time.NewTicker(25 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case err := <-readErr:
			return err
		case <-ticker.C:
			if len(readySubscriptions) != 2*len(a.routes) {
				return model.Retryable("Rocket.Chat subscriptions not acknowledged", 0)
			}
			if err = write(map[string]string{"msg": "ping", "id": "heartbeat"}); err != nil {
				return err
			}
			if err = a.CatchUp(ctx, accept); err != nil {
				return err
			}
		case e := <-messages:
			switch e.Msg {
			case "ping":
				if err = write(map[string]string{"msg": "pong", "id": e.ID}); err != nil {
					return err
				}
				a.health(len(readySubscriptions) == 2*len(a.routes))
			case "pong":
				a.health(len(readySubscriptions) == 2*len(a.routes))
			case "ready":
				for _, id := range e.Subs {
					readySubscriptions[id] = true
				}
				a.health(len(readySubscriptions) == 2*len(a.routes))
			case "nosub":
				return model.Permanent("Rocket.Chat subscription rejected")
			}
			if e.Collection == "stream-room-messages" {
				for _, raw := range e.Fields.Args {
					var m Message
					if json.Unmarshal(raw, &m) == nil && m.ID != "" {
						if err = a.acceptMessage(ctx, m, accept); err != nil {
							return err
						}
					}
				}
			}
			if e.Collection == "stream-notify-room" {
				room := strings.TrimSuffix(e.Fields.Event, "/deleteMessage")
				if route, ok := a.rooms[room]; ok {
					for _, raw := range e.Fields.Args {
						var m struct {
							ID string `json:"_id"`
						}
						if json.Unmarshal(raw, &m) == nil {
							if err = a.acceptDelete(ctx, route, m.ID, accept); err != nil {
								return err
							}
						}
					}
				}
			}
		}
	}
}
