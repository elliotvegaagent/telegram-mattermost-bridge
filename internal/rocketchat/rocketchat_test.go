package rocketchat

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/elliotvegaagent/telegram-mattermost-bridge/internal/config"
	"github.com/elliotvegaagent/telegram-mattermost-bridge/internal/model"
	"github.com/elliotvegaagent/telegram-mattermost-bridge/internal/storage"
	"github.com/gorilla/websocket"
)

func testAdapter(t *testing.T, handler http.HandlerFunc) (*Adapter, *storage.Store) {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	s, err := storage.Open(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	if err = s.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
	a := New(srv.Client(), srv.URL, "bot", "TEST_SECRET", []config.Route{{ID: "rc", Type: "rocketchat", RCRoomID: "room", MMChannelID: "channel"}}, s, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	a.username = "bridge"
	if err = s.SetState(context.Background(), "rocketchat_start_ms:rc", "1"); err != nil {
		t.Fatal(err)
	}
	return a, s
}
func TestNormalizeEJSONEditsReactionsAndFiles(t *testing.T) {
	a, _ := testAdapter(t, func(w http.ResponseWriter, r *http.Request) { http.Error(w, "missing", 404) })
	if err := a.store.SetState(context.Background(), "rc_managed_reactions:room:one", `{"Names":{"👍":true},"BeforeVersion":1}`); err != nil {
		t.Fatal(err)
	}
	var m Message
	raw := `{"_id":"one","rid":"room","msg":"Hello @all","ts":{"$date":1000},"_updatedAt":{"$date":2000},"u":{"_id":"person","username":"alice","name":"Alice"},"file":{"_id":"original","name":"a.png","size":3,"type":"image/png"},"files":[{"_id":"preview","name":"thumb.png"}],"attachments":[{"type":"file","title":"a.png","title_link":"/file-upload/original/a.png"}],"reactions":{":+1:":{"usernames":["bob","bridge"]}}}`
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		t.Fatal(err)
	}
	var events []model.Event
	accept := func(_ context.Context, e model.Event) (bool, error) { events = append(events, e); return true, nil }
	for i := 0; i < 2; i++ {
		if err := a.acceptMessage(context.Background(), m, accept); err != nil {
			t.Fatal(err)
		}
	}
	if len(events) != 2 || events[0].Kind != model.Message || len(events[0].Attachments) != 1 || events[0].Attachments[0].FileName != "a.png" || len(events[1].ReactionSnapshot["👍"]) != 1 {
		t.Fatalf("unexpected normalization: %+v", events)
	}
	m.Updated.Time = time.UnixMilli(3000)
	m.Reactions = nil
	if err := a.acceptMessage(context.Background(), m, accept); err != nil {
		t.Fatal(err)
	}
	if len(events) != 3 || events[2].Kind != model.Reactions {
		t.Fatal("reaction change became a text edit")
	}
	m.Text = "edited"
	m.Updated.Time = time.UnixMilli(4000)
	if err := a.acceptMessage(context.Background(), m, accept); err != nil {
		t.Fatal(err)
	}
	if events[len(events)-1].Kind != model.Edit {
		t.Fatal("missing edit")
	}
	// Stale WebSocket event after REST recovery must not revert current text.
	m.Text = "old"
	m.Updated.Time = time.UnixMilli(1000)
	n := len(events)
	if err := a.acceptMessage(context.Background(), m, accept); err != nil {
		t.Fatal(err)
	}
	if len(events) != n {
		t.Fatal("stale replay")
	}
	m.Room = "foreign"
	m.Updated.Time = time.UnixMilli(5000)
	a.acceptMessage(context.Background(), m, accept)
	if len(events) != n {
		t.Fatal("foreign room accepted")
	}
}
func TestOwnMessageStillRelaysHumanReactions(t *testing.T) {
	a, _ := testAdapter(t, func(w http.ResponseWriter, r *http.Request) { http.Error(w, "missing", 404) })
	if err := a.store.SetState(context.Background(), "rc_owned:room:copy", "true"); err != nil {
		t.Fatal(err)
	}
	var m Message
	json.Unmarshal([]byte(`{"_id":"copy","rid":"room","msg":"bridge text","u":{"_id":"bot"},"ts":"2026-01-01T00:00:00Z","_updatedAt":"2026-01-01T00:00:01Z","reactions":{"heart":{"usernames":["person"]}}}`), &m)
	var kinds []model.EventKind
	err := a.acceptMessage(context.Background(), m, func(_ context.Context, e model.Event) (bool, error) { kinds = append(kinds, e.Kind); return true, nil })
	if err != nil || len(kinds) != 1 || kinds[0] != model.Reactions {
		t.Fatalf("%v %v", kinds, err)
	}
}

func TestUploadResumesAfterLostConfirmationWithoutDuplicate(t *testing.T) {
	uploads, confirms := 0, 0
	var root, copy Message
	a, _ := testAdapter(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/chat.getMessage":
			http.Error(w, "missing", 400)
		case "/api/v1/chat.sendMessage":
			root = Message{ID: "root", Room: "room", User: User{ID: "bot"}}
			json.NewEncoder(w).Encode(map[string]any{"success": true, "message": root})
		case "/api/v1/rooms.media/room":
			uploads++
			reader, err := r.MultipartReader()
			if err != nil {
				t.Error(err)
				return
			}
			part, err := reader.NextPart()
			if err != nil {
				t.Error(err)
				return
			}
			if part.Header.Get("Content-Type") != "image/png" {
				t.Error("MIME type lost")
			}
			data, _ := io.ReadAll(part)
			if string(data) != "PNG-BYTES" {
				t.Error("file changed")
			}
			w.Write([]byte(`{"success":true,"file":{"_id":"file"}}`))
		case "/api/v1/rooms.mediaConfirm/room/file":
			confirms++
			copy = Message{ID: "file-message", Room: "room", Thread: "root", User: User{ID: "bot"}, File: &File{ID: "file"}}
			http.Error(w, "lost response", 503)
		case "/api/v1/chat.getThreadMessages":
			json.NewEncoder(w).Encode(map[string]any{"success": true, "messages": []Message{copy}, "total": 1})
		default:
			t.Errorf("unexpected endpoint %s", r.URL.Path)
		}
	})
	e := model.Event{EventID: "upload", RouteID: "rc", Platform: model.Mattermost, Kind: model.Message, Text: "file"}
	files := []model.MaterializedAttachment{{FileName: "image.png", MimeType: "image/png", Data: []byte("PNG-BYTES")}}
	var sent []model.SentMessage
	callback := func(m model.SentMessage) error { sent = append(sent, m); return nil }
	if err := a.Send(context.Background(), e, model.DeliveryContext{}, files, nil, 0, callback, nil); err == nil {
		t.Fatal("expected temporary failure")
	}
	if err := a.Send(context.Background(), e, model.DeliveryContext{AnchorID: "root"}, files, nil, 1, callback, nil); err != nil {
		t.Fatal(err)
	}
	if uploads != 1 || confirms != 1 || len(sent) != 2 || sent[1].MessageID != "file-message" {
		t.Fatalf("uploads=%d confirms=%d sent=%+v", uploads, confirms, sent)
	}
}
func TestSendStableIDRetryAndSafeAuthor(t *testing.T) {
	var saved Message
	posts := 0
	a, _ := testAdapter(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Auth-Token") != "TEST_SECRET" {
			t.Error("missing auth")
		}
		switch r.URL.Path {
		case "/api/v1/chat.getMessage":
			if saved.ID == "" {
				http.Error(w, "missing", 400)
				return
			}
			json.NewEncoder(w).Encode(map[string]any{"success": true, "message": saved})
		case "/api/v1/chat.sendMessage":
			var in struct {
				Message Message `json:"message"`
			}
			json.NewDecoder(r.Body).Decode(&in)
			saved = in.Message
			saved.User.ID = "bot"
			posts++
			json.NewEncoder(w).Encode(map[string]any{"success": true, "message": saved})
		default:
			t.Errorf("unexpected %s", r.URL.Path)
		}
	})
	e := model.Event{EventID: "mm-one", RouteID: "rc", AuthorName: "Alice", Text: "Hi @all", Kind: model.Message, Platform: model.Mattermost}
	failed := errors.New("simulated crash after external send")
	err := a.Send(context.Background(), e, model.DeliveryContext{AnchorID: "root"}, nil, nil, 0, func(model.SentMessage) error { return failed }, nil)
	if !errors.Is(err, failed) {
		t.Fatal(err)
	}
	var got model.SentMessage
	if err = a.Send(context.Background(), e, model.DeliveryContext{AnchorID: "root"}, nil, nil, 0, func(s model.SentMessage) error { got = s; return nil }, nil); err != nil {
		t.Fatal(err)
	}
	if posts != 1 || saved.Thread != "root" || saved.Text != "_Alice:_ Hi @\u200ball" || got.MessageID == "" {
		t.Fatalf("posts=%d text=%q", posts, saved.Text)
	}
}
func TestHTTPFailuresAndCredentialRedaction(t *testing.T) {
	for _, status := range []int{403, 429, 503} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			a, _ := testAdapter(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Retry-After", "7")
				w.WriteHeader(status)
				w.Write([]byte("TEST_SECRET server sensitive body"))
			})
			_, err := a.GetMe(context.Background())
			var de *model.DeliveryError
			if !errors.As(err, &de) || de.Retryable != (status != 403) || strings.Contains(err.Error(), "TEST_SECRET") {
				t.Fatal(err)
			}
			if status == 429 && de.RetryAfter != 7*time.Second {
				t.Fatal("Retry-After lost")
			}
		})
	}
}
func TestAttachmentSizeAndRedirect(t *testing.T) {
	leaked := false
	external := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { leaked = true }))
	defer external.Close()
	a, _ := testAdapter(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "redirect") {
			http.Redirect(w, r, external.URL, 302)
		} else {
			w.Write([]byte("123456"))
		}
	})
	for _, path := range []string{"/file-upload/id/large", "/file-upload/id/redirect", external.URL} {
		_, err := a.FetchAttachment(context.Background(), model.Attachment{FileID: path}, 3)
		var rejected *model.AttachmentRejected
		if !errors.As(err, &rejected) {
			t.Fatal(err)
		}
	}
	if leaked {
		t.Fatal("credentials followed redirect")
	}
}
func TestCatchupDoesNotAdvanceOnFailedAccept(t *testing.T) {
	a, s := testAdapter(t, func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"success":true,"result":{"updated":[{"_id":"one","rid":"room","msg":"Hi","u":{"_id":"person"},"ts":"2026-01-01T00:00:00Z","_updatedAt":"2026-01-01T00:00:01Z"}],"deleted":[]}}`))
	})
	ctx := context.Background()
	err := a.CatchUp(ctx, func(context.Context, model.Event) (bool, error) { return false, errors.New("disk full") })
	if err == nil {
		t.Fatal("failure swallowed")
	}
	value, _ := s.GetState(ctx, "rocketchat_checkpoint_ms:rc", "")
	if value != "" {
		t.Fatal("advanced before commit")
	}
	n := 0
	if err = a.CatchUp(ctx, func(context.Context, model.Event) (bool, error) { n++; return true, nil }); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("events=%d", n)
	}
}
func TestWebSocketLoginSubscriptionsAndDelivery(t *testing.T) {
	var mu sync.Mutex
	subscriptions := 0
	a, _ := testAdapter(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/websocket" {
			w.Write([]byte(`{"success":true,"result":{"updated":[],"deleted":[]}}`))
			return
		}
		c, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer c.Close()
		var msg map[string]any
		c.ReadJSON(&msg)
		c.WriteJSON(map[string]string{"msg": "connected", "session": "test"})
		c.ReadJSON(&msg)
		if msg["method"] != "login" {
			t.Error("missing login")
		}
		c.WriteJSON(map[string]any{"msg": "result", "id": "auth", "result": map[string]string{"id": "bot"}})
		for i := 0; i < 2; i++ {
			if c.ReadJSON(&msg) != nil {
				return
			}
			mu.Lock()
			subscriptions++
			mu.Unlock()
		}
		c.WriteJSON(map[string]any{"msg": "changed", "collection": "stream-room-messages", "fields": map[string]any{"args": []any{map[string]any{"_id": "live", "rid": "room", "msg": "Hello", "u": map[string]string{"_id": "person"}, "ts": map[string]int64{"$date": 2000}, "_updatedAt": map[string]int64{"$date": 3000}}}}})
		for {
			if c.ReadJSON(&msg) != nil {
				return
			}
		}
	})
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	got := make(chan model.Event, 1)
	done := make(chan error, 1)
	go func() {
		done <- a.consume(ctx, func(_ context.Context, e model.Event) (bool, error) { got <- e; return true, nil })
	}()
	select {
	case e := <-got:
		if e.MessageID != "live" {
			t.Fatal(e.MessageID)
		}
	case <-ctx.Done():
		t.Fatal("no live message")
	}
	cancel()
	<-done
	mu.Lock()
	defer mu.Unlock()
	if subscriptions != 2 {
		t.Fatal(subscriptions)
	}
}

func TestReplyAttachmentKeepsExistingThread(t *testing.T) {
	a, _ := testAdapter(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/chat.getMessage":
			http.Error(w, "missing", 404)
		case "/api/v1/chat.sendMessage":
			var body struct {
				Message Message `json:"message"`
			}
			json.NewDecoder(r.Body).Decode(&body)
			if body.Message.Thread != "existing-root" {
				t.Error("text lost thread")
			}
			json.NewEncoder(w).Encode(map[string]any{"success": true, "message": body.Message})
		case "/api/v1/rooms.media/room":
			w.Write([]byte(`{"success":true,"file":{"_id":"file"}}`))
		case "/api/v1/rooms.mediaConfirm/room/file":
			var body map[string]any
			json.NewDecoder(r.Body).Decode(&body)
			if body["tmid"] != "existing-root" {
				t.Error("attachment lost thread")
			}
			w.Write([]byte(`{"success":true,"message":{"_id":"file-copy"}}`))
		default:
			t.Errorf("unexpected endpoint %s", r.URL.Path)
		}
	})
	err := a.Send(context.Background(), model.Event{EventID: "file-reply", RouteID: "rc", AuthorName: "Alice", Text: "Reply"}, model.DeliveryContext{AnchorID: "existing-root"}, []model.MaterializedAttachment{{FileName: "image.png", MimeType: "image/png", Data: []byte("PNG")}}, nil, 0, func(m model.SentMessage) error {
		if m.RootID != "existing-root" {
			t.Error("saved incorrect root")
		}
		return nil
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
}
