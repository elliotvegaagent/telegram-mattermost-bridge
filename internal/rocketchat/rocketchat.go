// Package rocketchat implements Rocket.Chat REST delivery and DDP ingestion.
package rocketchat

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/elliotvegaagent/telegram-mattermost-bridge/internal/config"
	"github.com/elliotvegaagent/telegram-mattermost-bridge/internal/model"
	"github.com/elliotvegaagent/telegram-mattermost-bridge/internal/platform"
	"github.com/elliotvegaagent/telegram-mattermost-bridge/internal/textutil"
)

type StateStore interface {
	SourceVersion(context.Context, string, model.Platform, string) (int64, error)
	GetState(context.Context, string, string) (string, error)
	SetState(context.Context, string, string) error
	HasSourceMessage(context.Context, string, model.Platform, string) (bool, error)
	IsBridgeCopy(context.Context, string, model.Platform, string) (bool, error)
	MirroredPeerReactions(context.Context, string, string) ([]string, error)
}
type Adapter struct {
	reactionTranslator platform.ReactionTranslator
	// Serialize self-reaction attribution with outgoing reaction operations.
	reactionMu          sync.Mutex
	client              *http.Client
	base, userID, token string
	username            string // initialized before the worker starts
	routes              map[string]config.Route
	rooms               map[string]string
	health              func(bool)
	log                 *slog.Logger
	store               StateStore
}

func New(client *http.Client, base, userID, token string, routes []config.Route, state StateStore, health func(bool), log *slog.Logger) *Adapter {
	if client == nil {
		client = &http.Client{}
	}
	safeClient := *client
	safeClient.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	if health == nil {
		health = func(bool) {}
	}
	if log == nil {
		log = slog.Default()
	}
	a := &Adapter{client: &safeClient, base: strings.TrimRight(base, "/"), userID: userID, token: token, store: state, health: health, log: log, routes: map[string]config.Route{}, rooms: map[string]string{}}
	for _, r := range routes {
		a.routes[r.ID] = r
		a.rooms[r.RCRoomID] = r.ID
	}
	return a
}
func (a *Adapter) SetReactionTranslator(fn platform.ReactionTranslator) { a.reactionTranslator = fn }
func (a *Adapter) Platform() model.Platform                             { return model.RocketChat }

type apiError struct {
	status int
	*model.DeliveryError
}

func (e *apiError) Unwrap() error { return e.DeliveryError }
func (a *Adapter) request(ctx context.Context, method, path, contentType string, body io.Reader, out any) error {
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, a.base+path, body)
	if err != nil {
		return model.Permanent("Rocket.Chat invalid endpoint")
	}
	req.Header.Set("X-User-Id", a.userID)
	req.Header.Set("X-Auth-Token", a.token)
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	resp, err := a.client.Do(req)
	if err != nil {
		a.health(false)
		return model.Retryable("Rocket.Chat network error", 0)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		op := strings.Split(strings.TrimPrefix(path, "/api/v1/"), "/")[0]
		op = strings.Split(op, "?")[0]
		detail := ""
		var problem struct {
			Type  string `json:"errorType"`
			Error string `json:"error"`
		}
		_ = json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&problem)
		if method == "POST" && op == "chat.react" && resp.StatusCode == 400 && problem.Type == "error-not-allowed" &&
			(problem.Error == "Invalid emoji provided." || problem.Error == "Invalid emoji provided. [error-not-allowed]") {
			return platform.ErrUnsupportedReaction
		}
		switch problem.Type {
		case "error-invalid-file-type":
			detail = "; тип файла запрещён настройками Rocket.Chat"
		case "error-file-too-large":
			detail = "; файл превышает лимит Rocket.Chat"
		}
		retry := resp.StatusCode == 429 || resp.StatusCode >= 500
		delay := time.Duration(0)
		if v, e := strconv.Atoi(resp.Header.Get("Retry-After")); e == nil {
			delay = time.Duration(v) * time.Second
		} else if t, e := http.ParseTime(resp.Header.Get("Retry-After")); e == nil {
			delay = time.Until(t)
		}
		a.health(false)
		return &apiError{resp.StatusCode, &model.DeliveryError{Message: fmt.Sprintf("Rocket.Chat HTTP %d (%s)%s", resp.StatusCode, op, detail), Retryable: retry, RetryAfter: delay}}
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return model.Retryable("Rocket.Chat response interrupted", 0)
	}
	var envelope struct {
		Success *bool `json:"success"`
	}
	if json.Unmarshal(raw, &envelope) != nil {
		return model.Retryable("Rocket.Chat invalid JSON", 0)
	}
	if envelope.Success != nil && !*envelope.Success {
		return model.Permanent("Rocket.Chat rejected operation")
	}
	if out != nil {
		if err = json.Unmarshal(raw, out); err != nil {
			return model.Retryable("Rocket.Chat invalid response", 0)
		}
	}
	return nil
}
func (a *Adapter) api(ctx context.Context, method, path string, body, out any) error {
	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(data)
	}
	return a.request(ctx, method, "/api/v1/"+path, "application/json", reader, out)
}

type User struct {
	ID       string `json:"_id"`
	Username string `json:"username"`
	Name     string `json:"name"`
}
type File struct {
	ID   string `json:"_id"`
	Name string `json:"name"`
	Type string `json:"type"`
	Size int64  `json:"size"`
}

// DDP uses EJSON dates; REST uses RFC3339 strings.
type Date struct{ time.Time }

func (d *Date) UnmarshalJSON(b []byte) error {
	if string(b) == "null" {
		return nil
	}
	if len(b) > 0 && b[0] == '{' {
		var v struct {
			MS int64 `json:"$date"`
		}
		if err := json.Unmarshal(b, &v); err != nil {
			return err
		}
		d.Time = time.UnixMilli(v.MS)
		return nil
	}
	return json.Unmarshal(b, &d.Time)
}

type Message struct {
	ID          string `json:"_id"`
	Room        string `json:"rid"`
	Text        string `json:"msg"`
	Thread      string `json:"tmid"`
	Type        string `json:"t"`
	User        User   `json:"u"`
	TS          Date   `json:"ts"`
	Updated     Date   `json:"_updatedAt"`
	Edited      Date   `json:"editedAt"`
	File        *File  `json:"file"`
	Files       []File `json:"files"`
	Attachments []struct {
		Type  string `json:"type"`
		Title string `json:"title"`
		URL   string `json:"title_link"`
		Text  string `json:"text"`
	} `json:"attachments"`
	Reactions map[string]struct {
		Usernames []string `json:"usernames"`
	} `json:"reactions"`
}

func (a *Adapter) GetMe(ctx context.Context) (User, error) {
	var u User
	err := a.api(ctx, "GET", "me", nil, &u)
	if err == nil {
		if u.ID != a.userID {
			return u, model.Permanent("Rocket.Chat user ID mismatch")
		}
		a.username = u.Username
	}
	return u, err
}
func (a *Adapter) CheckRoom(ctx context.Context, route string) error {
	r, ok := a.routes[route]
	if !ok {
		return model.Permanent("unknown Rocket.Chat route")
	}
	var data struct {
		Room struct {
			ID        string `json:"_id"`
			ReadOnly  bool   `json:"ro"`
			Archived  bool   `json:"archived"`
			Encrypted bool   `json:"encrypted"`
		} `json:"room"`
	}
	if err := a.api(ctx, "GET", "rooms.info?roomId="+url.QueryEscape(r.RCRoomID), nil, &data); err != nil {
		return err
	}
	if data.Room.ID != r.RCRoomID || data.Room.Archived || data.Room.ReadOnly || data.Room.Encrypted {
		return model.Permanent("Rocket.Chat room is not writable or is encrypted")
	}
	// Membership, not merely discoverability of a public room.
	var subs struct {
		Update []struct {
			Room string `json:"rid"`
		} `json:"update"`
	}
	if err := a.api(ctx, "GET", "subscriptions.get", nil, &subs); err != nil {
		return err
	}
	for _, s := range subs.Update {
		if s.Room == r.RCRoomID {
			return nil
		}
	}
	return model.Permanent("Rocket.Chat account is not a room member")
}
func (a *Adapter) getMessage(ctx context.Context, id string) (Message, error) {
	var res struct {
		Message Message `json:"message"`
	}
	err := a.api(ctx, "GET", "chat.getMessage?msgId="+url.QueryEscape(id), nil, &res)
	return res.Message, err
}
func hash(v any) string { b, _ := json.Marshal(v); return fmt.Sprintf("%x", sha256.Sum256(b)) }
func (a *Adapter) sendText(ctx context.Context, event model.Event, room, root, text string, part int) (Message, error) {
	id := "bridge-" + hash([]any{event.RouteID, event.EventID, part})[:40]
	if err := a.store.SetState(ctx, "rc_owned:"+room+":"+id, "true"); err != nil {
		return Message{}, err
	}
	if err := a.store.SetState(ctx, "rc_owned_event:"+room+":"+id, event.EventID); err != nil {
		return Message{}, err
	}
	if existing, err := a.getMessage(ctx, id); err == nil && existing.ID != "" {
		if existing.Room != room || existing.User.ID != a.userID {
			return Message{}, model.Permanent("Rocket.Chat message ID collision")
		}
		return existing, nil
	} else if err != nil {
		var e *apiError
		if !errors.As(err, &e) || (e.status != 400 && e.status != 404) {
			return Message{}, err
		}
	}
	body := map[string]any{"_id": id, "rid": room, "msg": text}
	if root != "" {
		body["tmid"] = root
	}
	var res struct {
		Message Message `json:"message"`
	}
	err := a.api(ctx, "POST", "chat.sendMessage", map[string]any{"message": body}, &res)
	return res.Message, err
}
func (a *Adapter) Send(ctx context.Context, e model.Event, d model.DeliveryContext, files []model.MaterializedAttachment, warnings []string, completed int, onSent platform.SentCallback, _ *model.MaterializedAttachment) error {
	r, ok := a.routes[e.RouteID]
	if !ok {
		return model.Permanent("unknown Rocket.Chat route")
	}
	e.Kind = model.Message
	chunks := textutil.RocketParts(e, d.UnknownReplyQuote, warnings, 4000)
	root := d.AnchorID
	for i, chunk := range chunks {
		if i < completed {
			continue
		}
		m, err := a.sendText(ctx, e, r.RCRoomID, root, chunk, i)
		if err != nil {
			return err
		}
		if m.ID == "" {
			return model.Retryable("Rocket.Chat returned no message ID", 0)
		}
		if root == "" {
			root = m.ID
		}
		if err = onSent(model.SentMessage{MessageID: m.ID, RootID: root, PartIndex: i}); err != nil {
			return err
		}
	}
	for i, f := range files {
		part := len(chunks) + i
		if part < completed {
			continue
		}
		key := "rc_upload:" + hash([]any{e.RouteID, e.EventID, part})
		fileID, err := a.store.GetState(ctx, key, "")
		if err != nil {
			return err
		}
		if fileID != "" {
			// mediaConfirm is not idempotent. Recover its result before retrying.
			found, err := a.findUploadedMessage(ctx, r.RCRoomID, fileID, root)
			if err != nil {
				return err
			}
			if found.ID != "" {
				if err = onSent(model.SentMessage{MessageID: found.ID, RootID: root, PartIndex: part}); err != nil {
					return err
				}
				continue
			}
		}
		if fileID == "" {
			var b bytes.Buffer
			w := multipart.NewWriter(&b)
			mimeType := f.MimeType
			if mimeType == "" {
				mimeType = http.DetectContentType(f.Data)
			}
			header := textproto.MIMEHeader{}
			header.Set("Content-Disposition", mime.FormatMediaType("form-data", map[string]string{"name": "file", "filename": textutil.SafeFilename(f.FileName)}))
			header.Set("Content-Type", mimeType)
			p, err := w.CreatePart(header)
			if err != nil {
				return err
			}
			if _, err = p.Write(f.Data); err != nil {
				return err
			}
			if err = w.Close(); err != nil {
				return err
			}
			var uploaded struct {
				File File `json:"file"`
			}
			if err = a.request(ctx, "POST", "/api/v1/rooms.media/"+url.PathEscape(r.RCRoomID), w.FormDataContentType(), &b, &uploaded); err != nil {
				return err
			}
			fileID = uploaded.File.ID
			if fileID == "" {
				return model.Retryable("Rocket.Chat returned no file ID", 0)
			}
			if err = a.store.SetState(ctx, key, fileID); err != nil {
				return err
			}
		}
		var confirmed struct {
			Message Message `json:"message"`
		}
		body := map[string]any{"msg": "", "tmid": root}
		// Persist ownership before confirmation: the socket can see the file
		// message before the REST response and message link are saved.
		if err = a.store.SetState(ctx, "rc_owned_file:"+r.RCRoomID+":"+fileID, "true"); err != nil {
			return err
		}
		err = a.api(ctx, "POST", "rooms.mediaConfirm/"+url.PathEscape(r.RCRoomID)+"/"+url.PathEscape(fileID), body, &confirmed)
		if err != nil {
			return err
		}
		if confirmed.Message.ID == "" {
			return model.Retryable("Rocket.Chat returned no file message ID", 0)
		}
		if err = onSent(model.SentMessage{MessageID: confirmed.Message.ID, RootID: root, PartIndex: part}); err != nil {
			return err
		}
	}
	return nil
}

func (a *Adapter) findUploadedMessage(ctx context.Context, room, fileID, root string) (Message, error) {
	// Every upload is a reply to the already delivered text anchor. Searching
	// that thread avoids unsafe query filters and unrelated channel history.
	offset := 0
	for {
		q := url.Values{"tmid": {root}, "count": {"100"}, "offset": {strconv.Itoa(offset)}}
		var res struct {
			Messages []Message `json:"messages"`
			Total    int       `json:"total"`
		}
		if err := a.api(ctx, "GET", "chat.getThreadMessages?"+q.Encode(), nil, &res); err != nil {
			return Message{}, err
		}
		for _, m := range res.Messages {
			if m.Room != room || m.User.ID != a.userID {
				continue
			}
			if m.File != nil && m.File.ID == fileID {
				return m, nil
			}
			for _, f := range m.Files {
				if f.ID == fileID {
					return m, nil
				}
			}
		}
		offset += len(res.Messages)
		if len(res.Messages) == 0 || offset >= res.Total {
			return Message{}, nil
		}
	}
}
func (a *Adapter) FetchAttachment(ctx context.Context, f model.Attachment, max int64) (model.MaterializedAttachment, error) {
	reject := func() (model.MaterializedAttachment, error) {
		return model.MaterializedAttachment{}, &model.AttachmentRejected{Reason: "файл превышает допустимый размер или недоступен для безопасного скачивания"}
	}
	if f.Size != nil && *f.Size > max {
		return reject()
	}
	base, _ := url.Parse(a.base + "/")
	ref, err := url.Parse(f.FileID)
	if err != nil {
		return reject()
	}
	u := base.ResolveReference(ref)
	if u.Scheme != base.Scheme || u.Host != base.Host || !strings.HasPrefix(u.Path, "/file-upload/") {
		return reject()
	}
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", u.String(), nil)
	if err != nil {
		return reject()
	}
	req.Header.Set("X-Auth-Token", a.token)
	req.Header.Set("X-User-Id", a.userID)
	resp, err := a.client.Do(req)
	if err != nil {
		return model.MaterializedAttachment{}, model.Retryable("Rocket.Chat file network error", 0)
	}
	defer resp.Body.Close()
	if resp.StatusCode == 429 || resp.StatusCode >= 500 {
		return model.MaterializedAttachment{}, model.Retryable("Rocket.Chat file temporarily unavailable", 5*time.Second)
	}
	if resp.StatusCode != 200 || resp.ContentLength > max {
		return reject()
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, max+1))
	if err != nil {
		return model.MaterializedAttachment{}, model.Retryable("Rocket.Chat file interrupted", 0)
	}
	if int64(len(data)) > max {
		return reject()
	}
	return model.MaterializedAttachment{FileName: textutil.SafeFilename(f.FileName), MimeType: f.MimeType, Data: data, SourceMessageID: f.SourceMessageID}, nil
}
func (a *Adapter) FetchAuthorAvatar(context.Context, model.Event, int64) (*model.MaterializedAttachment, error) {
	return nil, nil
}
func (a *Adapter) AcknowledgeDelivery(context.Context, model.Event) error { return nil }
func (a *Adapter) SendFailureNotice(ctx context.Context, e model.Event, reason string) error {
	r, ok := a.routes[e.RouteID]
	if !ok {
		return nil
	}
	e.EventID += "-failure"
	root := e.RootID
	if root == "" {
		root = e.MessageID
	}
	_, err := a.sendText(ctx, e, r.RCRoomID, root, "⚠️ Сообщение не доставлено в Mattermost: "+reason, 0)
	return err
}
func (a *Adapter) Edit(ctx context.Context, e model.Event, id string) error {
	r := a.routes[e.RouteID]
	e.Kind = model.Message
	return a.api(ctx, "POST", "chat.update", map[string]any{"roomId": r.RCRoomID, "msgId": id, "text": textutil.Render(e, model.RocketChat, "", true)}, nil)
}
func (a *Adapter) Delete(ctx context.Context, e model.Event, ids []string) error {
	for _, id := range ids {
		m, err := a.getMessage(ctx, id)
		if err != nil {
			var ae *apiError
			if errors.As(err, &ae) && (ae.status == 400 || ae.status == 404) {
				continue
			}
			return err
		}
		if m.User.ID != a.userID || m.Room != a.routes[e.RouteID].RCRoomID {
			return model.Permanent("Rocket.Chat refusing to delete another author's message")
		}
		var thread struct {
			Messages []Message `json:"messages"`
		}
		if err = a.api(ctx, "GET", "chat.getThreadMessages?tmid="+url.QueryEscape(id)+"&count=1", nil, &thread); err != nil {
			return err
		}
		if len(thread.Messages) > 0 {
			err = a.api(ctx, "POST", "chat.update", map[string]any{"roomId": m.Room, "msgId": id, "text": "[Сообщение удалено]"}, nil)
		} else {
			err = a.api(ctx, "POST", "chat.delete", map[string]any{"roomId": m.Room, "msgId": id}, nil)
		}
		if err != nil {
			return err
		}
	}
	return nil
}
func (a *Adapter) SyncReactions(ctx context.Context, e model.Event, id string, desired []string) error {
	a.reactionMu.Lock()
	defer a.reactionMu.Unlock()
	m, err := a.getMessage(ctx, id)
	if err != nil {
		return err
	}
	if m.Room != a.routes[e.RouteID].RCRoomID {
		return model.Permanent("Rocket.Chat reaction outside route")
	}
	claims, err := a.loadClaims(ctx, e.RouteID, m)
	if err != nil {
		return err
	}
	wanted := map[string]bool{}
	for _, emoji := range desired {
		if a.reactionTranslator != nil {
			name, ok := platform.ReactionName(model.RocketChat, emoji)
			if !ok {
				continue
			}
			name, err = a.reactionTranslator(ctx, model.Mattermost, name)
			if err != nil {
				return err
			}
			emoji, ok = platform.ReactionEmoji(model.RocketChat, name)
			if !ok {
				continue
			}
		}
		wanted[emoji] = true
	}
	current := a.selfReactions(m)
	names := map[string]string{}
	for emoji := range wanted {
		if name, ok := platform.ReactionName(model.RocketChat, emoji); ok {
			names[emoji] = name
		}
	}
	for emoji := range claims.Names {
		if name, ok := platform.ReactionName(model.RocketChat, emoji); ok {
			names[emoji] = name
		}
	}
	keys := make([]string, 0, len(names))
	for emoji := range names {
		keys = append(keys, emoji)
	}
	sort.Strings(keys)
	for _, emoji := range keys {
		if wanted[emoji] {
			if current[emoji] {
				continue
			} // Do not claim a reaction a person already placed.
			claims.Names[emoji] = true
			claims.BeforeVersion = m.Updated.UnixMilli()
			if err = a.saveClaims(ctx, m, claims); err != nil {
				return err
			}
			if err = a.api(ctx, "POST", "chat.react", map[string]any{"messageId": id, "emoji": names[emoji], "shouldReact": true}, nil); err != nil {
				var delivery *model.DeliveryError
				unsupported := errors.Is(err, platform.ErrUnsupportedReaction)
				if unsupported || (errors.As(err, &delivery) && !delivery.Retryable) {
					delete(claims.Names, emoji)
					if saveErr := a.saveClaims(ctx, m, claims); saveErr != nil {
						return saveErr
					}
				}
				if unsupported {
					a.log.Warn("reaction_unsupported", "platform", "rocketchat", "emoji_code", names[emoji])
					continue
				}
				return err
			}
		} else if claims.Names[emoji] {
			if current[emoji] {
				if err = a.api(ctx, "POST", "chat.react", map[string]any{"messageId": id, "emoji": names[emoji], "shouldReact": false}, nil); err != nil && !errors.Is(err, platform.ErrUnsupportedReaction) {
					return err
				}
			}
			delete(claims.Names, emoji)
			if err = a.saveClaims(ctx, m, claims); err != nil {
				return err
			}
		}
	}
	return nil
}
