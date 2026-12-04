package emojibridge

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/gif"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/elliotvegaagent/telegram-mattermost-bridge/internal/config"
	"github.com/elliotvegaagent/telegram-mattermost-bridge/internal/model"
	"github.com/elliotvegaagent/telegram-mattermost-bridge/internal/storage"
)

func picture(c color.Color) []byte {
	im := image.NewNRGBA(image.Rect(0, 0, 8, 8))
	for y := 0; y < 8; y++ {
		for x := 0; x < 8; x++ {
			im.Set(x, y, c)
		}
	}
	var b bytes.Buffer
	png.Encode(&b, im)
	return b.Bytes()
}

type fakeWorkspace struct {
	mu        sync.Mutex
	images    map[string][]byte
	creates   int
	denied    bool
	loseReply bool
}

func (f *fakeWorkspace) handler(p model.Platform) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if p == model.Mattermost && r.Header.Get("Authorization") != "Bearer TEST_SECRET" {
			http.Error(w, "auth", 401)
			return
		}
		if p == model.RocketChat && r.Header.Get("X-Auth-Token") != "TEST_SECRET" {
			http.Error(w, "auth", 401)
			return
		}
		path := r.URL.Path
		if path == "/api/v4/users/me" {
			fmt.Fprint(w, `{"id":"creator"}`)
			return
		}
		if r.Method == "POST" {
			if f.denied {
				http.Error(w, "SECRET body", 403)
				return
			}
			if err := r.ParseMultipartForm(2 << 20); err != nil {
				http.Error(w, "body", 400)
				return
			}
			name := r.FormValue("name")
			field := "emoji"
			if p == model.Mattermost {
				var meta map[string]string
				json.Unmarshal([]byte(r.FormValue("emoji")), &meta)
				name = meta["name"]
				if meta["creator_id"] != "creator" {
					http.Error(w, "creator", 400)
					return
				}
				field = "image"
			}
			file, _, err := r.FormFile(field)
			if err != nil {
				http.Error(w, "image", 400)
				return
			}
			defer file.Close()
			raw, _ := io.ReadAll(file)
			if _, ok := f.images[name]; ok {
				http.Error(w, "duplicate", 400)
				return
			}
			f.images[name] = raw
			f.creates++
			if f.loseReply {
				f.loseReply = false
				http.Error(w, "lost response SECRET", 503)
				return
			}
			fmt.Fprint(w, `{"success":true}`)
			return
		}
		if path == "/api/v4/emoji" {
			entries := []map[string]string{}
			if r.URL.Query().Get("page") == "0" {
				for n := range f.images {
					entries = append(entries, map[string]string{"id": n, "name": n})
				}
			}
			json.NewEncoder(w).Encode(entries)
			return
		}
		if path == "/api/v1/emoji-custom.list" {
			entries := []map[string]any{}
			for n := range f.images {
				entries = append(entries, map[string]any{"_id": n, "name": n, "extension": "png", "aliases": []string{}})
			}
			json.NewEncoder(w).Encode(map[string]any{"success": true, "emojis": map[string]any{"update": entries}})
			return
		}
		name := strings.TrimSuffix(strings.TrimPrefix(path, "/emoji-custom/"), ".png")
		if p == model.Mattermost {
			name = strings.TrimSuffix(strings.TrimPrefix(path, "/api/v4/emoji/"), "/image")
		}
		raw, ok := f.images[name]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Write(raw)
	}
}
func setup(t *testing.T) (*Service, *fakeWorkspace, *fakeWorkspace, *storage.Store) {
	t.Helper()
	mm := &fakeWorkspace{images: map[string][]byte{}}
	rc := &fakeWorkspace{images: map[string][]byte{}}
	m := httptest.NewServer(mm.handler(model.Mattermost))
	r := httptest.NewServer(rc.handler(model.RocketChat))
	t.Cleanup(m.Close)
	t.Cleanup(r.Close)
	st, err := storage.Open(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	if err = st.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
	cfg := config.Settings{MMURL: m.URL, MMBotToken: "TEST_SECRET", RCURL: r.URL, RCUserID: "creator", RCAuthToken: "TEST_SECRET"}
	return New(cfg, st), mm, rc, st
}
func TestImportConflictRestartAndDirectionalMappings(t *testing.T) {
	for _, source := range []model.Platform{model.RocketChat, model.Mattermost} {
		t.Run(string(source), func(t *testing.T) {
			s, mm, rc, st := setup(t)
			ctx := context.Background()
			from, to := rc, mm
			if source == model.Mattermost {
				from, to = mm, rc
			}
			from.images["team"] = picture(color.Black)
			to.images["team"] = picture(color.White)
			p, err := s.Plan(ctx, Request{Source: source, Name: "team"})
			if err != nil {
				t.Fatal(err)
			}
			if p.Status != "conflict" || p.TargetName == "team" {
				t.Fatal(p)
			}
			req := Request{Source: source, Name: "team", Fingerprint: p.Fingerprint}
			if _, err = s.Import(ctx, req); err != nil {
				t.Fatal(err)
			}
			// Recreate the service to prove persistence and retry idempotency.
			s = New(s.settings, st)
			if _, err = s.Import(ctx, req); err != nil {
				t.Fatal(err)
			}
			if to.creates != 1 || !bytes.Equal(to.images["team"], picture(color.White)) {
				t.Fatal("overwrote source or duplicated upload")
			}
			got, err := s.Translate(ctx, source, "team")
			if err != nil || got != p.TargetName {
				t.Fatal(got, err)
			}
			got, err = s.Translate(ctx, other(source), p.TargetName)
			if err != nil || got != "team" {
				t.Fatal(got, err)
			}
		})
	}
}
func TestImportRecoversLostReplyAndNeverActivatesDeniedUpload(t *testing.T) {
	s, mm, rc, _ := setup(t)
	ctx := context.Background()
	rc.images["team"] = picture(color.Black)
	p, err := s.Plan(ctx, Request{Source: model.RocketChat, Name: "team"})
	if err != nil {
		t.Fatal(err)
	}
	req := Request{Source: model.RocketChat, Name: "team", Fingerprint: p.Fingerprint}
	mm.denied = true
	if _, err = s.Import(ctx, req); err == nil {
		t.Fatal("permission failure hidden")
	}
	got, _ := s.Translate(ctx, model.RocketChat, "team")
	if got != "team" {
		t.Fatal("pending mapping activated")
	}
	mm.denied = false
	mm.loseReply = true
	if _, err = s.Import(ctx, req); err == nil {
		t.Fatal("lost response hidden")
	}
	if _, err = s.Import(ctx, req); err != nil {
		t.Fatal(err)
	}
	if mm.creates != 1 {
		t.Fatal("retry duplicated upload")
	}
}
func TestReuseIdenticalImagesAndRejectStalePreview(t *testing.T) {
	s, mm, rc, _ := setup(t)
	ctx := context.Background()
	rc.images["team"] = picture(color.Black)
	mm.images["team"] = picture(color.Black)
	p, err := s.Plan(ctx, Request{Source: model.RocketChat, Name: "team"})
	if err != nil || p.Status != "reuse" {
		t.Fatal(p, err)
	}
	req := Request{Source: model.RocketChat, Name: "team", Fingerprint: p.Fingerprint}
	rc.images["team"] = picture(color.White)
	if _, err = s.Import(ctx, req); err == nil {
		t.Fatal("stale preview accepted")
	}
	if mm.creates != 0 {
		t.Fatal("unexpected upload")
	}
	rc.images["team"] = picture(color.Black)
	if _, err = s.Import(ctx, req); err != nil {
		t.Fatal(err)
	}
	if mm.creates != 0 {
		t.Fatal("existing identical image copied")
	}
}
func TestStandardAliasesDoNotOverrideCustomNames(t *testing.T) {
	s, mm, _, _ := setup(t)
	ctx := context.Background()
	got, err := s.Translate(ctx, model.RocketChat, "table_tennis")
	if err != nil || got != "ping_pong" {
		t.Fatal(got, err)
	}
	mm.images["table_tennis"] = picture(color.Black)
	s.cached = nil
	got, err = s.Translate(ctx, model.RocketChat, "table_tennis")
	if err != nil || got != "table_tennis" {
		t.Fatal("custom alias overridden", got, err)
	}
	if len(standards) < 2000 {
		t.Fatal("standard metadata missing")
	}
}
func TestImageValidation(t *testing.T) {
	for _, raw := range [][]byte{[]byte(`<svg onload="alert(1)"></svg>`), make([]byte, maxImageBytes+1), []byte("not an image")} {
		if _, _, _, err := normalize(raw); err == nil {
			t.Fatal("invalid image accepted")
		}
	}
	g := &gif.GIF{Image: []*image.Paletted{}, Delay: []int{}}
	for i := 0; i < 129; i++ {
		g.Image = append(g.Image, image.NewPaletted(image.Rect(0, 0, 1, 1), color.Palette{color.Black}))
		g.Delay = append(g.Delay, 1)
	}
	var b bytes.Buffer
	gif.EncodeAll(&b, g)
	if boundedGIF(b.Bytes()) {
		t.Fatal("unbounded frames allowed")
	}
	if _, _, _, err := normalize(b.Bytes()); err == nil {
		t.Fatal("too many frames accepted")
	}
}

func TestCustomLegacyAliasCannotBecomeWrongReaction(t *testing.T) {
	s, _, rc, _ := setup(t)
	rc.images["thumbsup"] = picture(color.Black)
	if _, err := s.Plan(context.Background(), Request{Source: model.RocketChat, Name: "thumbsup"}); err == nil {
		t.Fatal("ambiguous custom alias accepted")
	}
}
