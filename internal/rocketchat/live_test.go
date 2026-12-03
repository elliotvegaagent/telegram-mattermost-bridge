package rocketchat

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/png"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/elliotvegaagent/telegram-mattermost-bridge/internal/config"
	"github.com/elliotvegaagent/telegram-mattermost-bridge/internal/mattermost"
	"github.com/elliotvegaagent/telegram-mattermost-bridge/internal/model"
	"github.com/elliotvegaagent/telegram-mattermost-bridge/internal/storage"
)

// Explicit opt-in; use only with a private configuration for test channels.
// Normal `go test` never connects to real services or requires credentials.
func TestLiveRocketChatMattermost(t *testing.T) {
	if os.Getenv("BRIDGE_LIVE_TEST") != "1" {
		t.Skip("explicit live-test opt-in required")
	}
	settings, err := config.FromEnv()
	if err != nil {
		t.Fatal(err)
	}
	if len(settings.Routes) != 1 || settings.Routes[0].Peer() != model.RocketChat {
		t.Fatal("live test requires exactly one RocketChat test route")
	}
	route := settings.Routes[0]
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	store, err := storage.Open(filepath.Join(t.TempDir(), "smoke.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err = store.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	rc := New(nil, settings.RCURL, settings.RCUserID, settings.RCAuthToken, settings.Routes, store, nil, logger)
	mm := mattermost.New(nil, settings.MMURL, settings.MMBotToken, settings.Routes, nil, logger)
	if _, err = rc.GetMe(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err = mm.GetMe(ctx); err != nil {
		t.Fatal(err)
	}
	if err = rc.CheckRoom(ctx, route.ID); err != nil {
		t.Fatal(err)
	}
	stamp := strconv.FormatInt(time.Now().UnixNano(), 10)
	event := model.Event{EventID: "acceptance-" + stamp, Platform: model.Mattermost, Target: model.RocketChat, RouteID: route.ID, Kind: model.Message, AuthorName: "Проверка моста", Text: "Тест файлов, ответов, правок и реакций. Будет удалён автоматически."}
	var rcIDs, mmIDs []string
	defer func() {
		cleanup, stop := context.WithTimeout(context.Background(), 60*time.Second)
		defer stop()
		// Delete descendants first, then roots, without touching unrelated messages.
		for i := len(rcIDs) - 1; i >= 0; i-- {
			if err := rc.Delete(cleanup, event, []string{rcIDs[i]}); err != nil {
				t.Errorf("Rocket.Chat cleanup: %v", err)
			}
		}
		e := event
		e.Platform = model.RocketChat
		for i := len(mmIDs) - 1; i >= 0; i-- {
			if err := mm.Delete(cleanup, e, []string{mmIDs[i]}); err != nil {
				t.Errorf("Mattermost cleanup: %v", err)
			}
		}
	}()
	var pngData bytes.Buffer
	if err = png.Encode(&pngData, image.NewRGBA(image.Rect(0, 0, 16, 16))); err != nil {
		t.Fatal(err)
	}
	attachment := model.MaterializedAttachment{FileName: "bridge-test.png", MimeType: "image/png", Data: pngData.Bytes()}
	if err = rc.Send(ctx, event, model.DeliveryContext{}, []model.MaterializedAttachment{attachment}, nil, 0, func(m model.SentMessage) error { rcIDs = append(rcIDs, m.MessageID); return nil }, nil); err != nil {
		t.Fatal(err)
	}
	if len(rcIDs) != 2 {
		t.Fatal("expected text and file")
	}
	text, err := rc.getMessage(ctx, rcIDs[0])
	if err != nil || !strings.Contains(text.Text, "Проверка моста") {
		t.Fatal("Rocket.Chat text readback failed", err)
	}
	file, err := rc.getMessage(ctx, rcIDs[1])
	if err != nil || file.Thread != rcIDs[0] {
		t.Fatal("Rocket.Chat attachment thread failed", err)
	}
	if len(file.Attachments) == 0 {
		t.Fatal("missing file metadata")
	}
	downloaded, err := rc.FetchAttachment(ctx, model.Attachment{FileID: file.Attachments[0].URL, FileName: attachment.FileName, MimeType: attachment.MimeType}, settings.MaxAttachmentBytes)
	if err != nil || string(downloaded.Data) != string(attachment.Data) {
		t.Fatal("Rocket.Chat download failed", err)
	}
	// Transport the downloaded RC attachment through the Mattermost adapter.
	incoming := event
	incoming.EventID += "-incoming"
	incoming.Platform = model.RocketChat
	incoming.Target = model.Mattermost
	incoming.AuthorName = "RocketChat test"
	if err = mm.Send(ctx, incoming, model.DeliveryContext{}, []model.MaterializedAttachment{downloaded}, nil, 0, func(m model.SentMessage) error { mmIDs = append(mmIDs, m.MessageID); return nil }, nil); err != nil {
		t.Fatal(err)
	}
	getMM := func(path string, out any) {
		t.Helper()
		req, _ := http.NewRequestWithContext(ctx, "GET", settings.MMURL+"/api/v4"+path, nil)
		req.Header.Set("Authorization", "Bearer "+settings.MMBotToken)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal("Mattermost readback network failure")
		}
		defer resp.Body.Close()
		if resp.StatusCode != 200 {
			t.Fatalf("Mattermost readback HTTP %d", resp.StatusCode)
		}
		if err = json.NewDecoder(resp.Body).Decode(out); err != nil {
			t.Fatal(err)
		}
	}
	var post mattermost.Post
	getMM("/posts/"+mmIDs[0], &post)
	if !strings.HasPrefix(post.Message, "*RocketChat test:*") || len(post.FileIDs) != 1 {
		t.Fatal("Mattermost author/file readback failed")
	}
	downloadedBack, err := mm.FetchAttachment(ctx, model.Attachment{FileID: post.FileIDs[0], FileName: attachment.FileName}, settings.MaxAttachmentBytes)
	if err != nil || string(downloadedBack.Data) != string(attachment.Data) {
		t.Fatal("Mattermost file round trip failed", err)
	}
	// Text editing and reactions use the same adapter methods as durable jobs.
	event.Text = "Исправленный тест"
	if err = rc.EditLinked(ctx, event, rcIDs, func(m model.SentMessage) error { rcIDs = append(rcIDs, m.MessageID); return nil }); err != nil {
		t.Fatal(err)
	}
	text, err = rc.getMessage(ctx, rcIDs[0])
	if err != nil || !strings.Contains(text.Text, event.Text) {
		t.Fatal("Rocket.Chat edit readback failed", err)
	}
	incoming.Text = event.Text
	if err = mm.EditLinked(ctx, incoming, mmIDs, func(m model.SentMessage) error { mmIDs = append(mmIDs, m.MessageID); return nil }); err != nil {
		t.Fatal(err)
	}
	getMM("/posts/"+mmIDs[0], &post)
	if !strings.Contains(post.Message, event.Text) {
		t.Fatal("Mattermost edit readback failed")
	}
	for _, emoji := range [][]string{{"👍"}, {}} {
		if err = rc.SyncReactions(ctx, event, rcIDs[0], emoji); err != nil {
			t.Fatal(err)
		}
		if err = mm.SyncReactions(ctx, incoming, mmIDs[0], emoji); err != nil {
			t.Fatal(err)
		}
		m, err := rc.getMessage(ctx, rcIDs[0])
		if err != nil {
			t.Fatal(err)
		}
		has := false
		for key, r := range m.Reactions {
			if strings.Trim(key, ":") == "+1" {
				for _, u := range r.Usernames {
					has = has || u == rc.username
				}
			}
		}
		if has != (len(emoji) > 0) {
			t.Fatal("Rocket.Chat reaction readback failed")
		}
		var reactions []mattermost.Reaction
		getMM("/posts/"+mmIDs[0]+"/reactions", &reactions)
		if (len(reactions) > 0) != (len(emoji) > 0) {
			t.Fatal("Mattermost reaction readback failed")
		}
	}
	t.Log("Live text, author, attachment round trip, thread, edits and reactions verified; cleanup follows")
}

func TestLiveRocketChatWebSocket(t *testing.T) {
	if os.Getenv("BRIDGE_LIVE_TEST") != "1" {
		t.Skip("explicit live-test opt-in required")
	}
	settings, err := config.FromEnv()
	if err != nil {
		t.Fatal(err)
	}
	if len(settings.Routes) != 1 || settings.Routes[0].Peer() != model.RocketChat {
		t.Fatal("one Rocket.Chat test route required")
	}
	s, err := storage.Open(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err = s.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if err = s.SetState(ctx, "rocketchat_start_ms:"+settings.Routes[0].ID, strconv.FormatInt(time.Now().UnixMilli(), 10)); err != nil {
		t.Fatal(err)
	}
	healthy := make(chan bool, 1)
	a := New(nil, settings.RCURL, settings.RCUserID, settings.RCAuthToken, settings.Routes, s, func(ok bool) {
		if ok {
			select {
			case healthy <- true:
			default:
			}
		}
	}, nil)
	if _, err = a.GetMe(ctx); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- a.consume(ctx, func(context.Context, model.Event) (bool, error) { return true, nil }) }()
	select {
	case <-healthy:
		cancel()
		<-done
		t.Log("Live WebSocket login, acknowledged subscriptions and REST recovery succeeded")
	case err := <-done:
		t.Fatalf("WebSocket stopped: %v", err)
	case <-ctx.Done():
		t.Fatal("WebSocket did not become ready")
	}
}
