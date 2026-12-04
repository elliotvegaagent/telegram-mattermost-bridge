package emojibridge

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"strings"

	"github.com/elliotvegaagent/telegram-mattermost-bridge/internal/model"
	"github.com/elliotvegaagent/telegram-mattermost-bridge/internal/platform"
)

type APIError struct {
	Platform model.Platform
	Status   int
}

func (e *APIError) Error() string { return fmt.Sprintf("%s emoji API HTTP %d", e.Platform, e.Status) }
func (s *Service) request(ctx context.Context, p model.Platform, method, path, contentType string, body io.Reader, limit int64) ([]byte, error) {
	base := s.settings.MMURL
	if p == model.RocketChat {
		base = s.settings.RCURL
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(base, "/")+path, body)
	if err != nil {
		return nil, fmt.Errorf("invalid emoji endpoint")
	}
	if p == model.Mattermost {
		req.Header.Set("Authorization", "Bearer "+s.settings.MMBotToken)
	} else {
		req.Header.Set("X-User-Id", s.settings.RCUserID)
		req.Header.Set("X-Auth-Token", s.settings.RCAuthToken)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("emoji API unavailable")
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, &APIError{p, resp.StatusCode}
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil || int64(len(raw)) > limit {
		return nil, fmt.Errorf("emoji response too large or interrupted")
	}
	return raw, nil
}
func (s *Service) list(ctx context.Context, p model.Platform) ([]Entry, error) {
	entries := []Entry{}
	if p == model.Mattermost {
		seen := map[string]bool{}
		for page := 0; page < 50; page++ {
			raw, err := s.request(ctx, p, "GET", fmt.Sprintf("/api/v4/emoji?per_page=200&page=%d&sort=name", page), "", nil, 2<<20)
			if err != nil {
				return nil, err
			}
			var data []struct {
				ID       string `json:"id"`
				Name     string `json:"name"`
				DeleteAt int64  `json:"delete_at"`
			}
			if json.Unmarshal(raw, &data) != nil {
				return nil, fmt.Errorf("invalid emoji catalog")
			}
			for _, d := range data {
				if d.DeleteAt == 0 && platform.ValidReactionCode(d.Name) {
					if seen[d.ID] {
						return nil, fmt.Errorf("repeated emoji catalog page")
					}
					seen[d.ID] = true
					entries = append(entries, Entry{Name: d.Name, ID: d.ID})
				}
			}
			if len(data) < 200 {
				return entries, nil
			}
		}
		return nil, fmt.Errorf("emoji catalog exceeds 10000 entries")
	}
	raw, err := s.request(ctx, p, "GET", "/api/v1/emoji-custom.list", "", nil, 4<<20)
	if err != nil {
		return nil, err
	}
	var data struct {
		Success bool `json:"success"`
		Emojis  struct {
			Update []struct {
				ID        string   `json:"_id"`
				Name      string   `json:"name"`
				Extension string   `json:"extension"`
				Aliases   []string `json:"aliases"`
			} `json:"update"`
		} `json:"emojis"`
	}
	if json.Unmarshal(raw, &data) != nil || !data.Success {
		return nil, fmt.Errorf("invalid emoji catalog")
	}
	if len(data.Emojis.Update) > 10000 {
		return nil, fmt.Errorf("emoji catalog exceeds 10000 entries")
	}
	for _, d := range data.Emojis.Update {
		if platform.ValidReactionCode(d.Name) {
			aliases := []string{}
			for _, a := range d.Aliases {
				if platform.ValidReactionCode(a) {
					aliases = append(aliases, a)
				}
			}
			entries = append(entries, Entry{Name: d.Name, ID: d.ID, Extension: d.Extension, Aliases: aliases})
		}
	}
	return entries, nil
}
func (s *Service) image(ctx context.Context, p model.Platform, e Entry) ([]byte, string, string, error) {
	path := "/api/v4/emoji/" + url.PathEscape(e.ID) + "/image"
	if p == model.RocketChat {
		switch e.Extension {
		case "png", "jpg", "jpeg", "gif":
		default:
			return nil, "", "", fmt.Errorf("only PNG, JPEG and GIF are supported")
		}
		path = "/emoji-custom/" + url.PathEscape(e.Name) + "." + e.Extension
	}
	raw, err := s.request(ctx, p, "GET", path, "", nil, maxImageBytes)
	if err != nil {
		return nil, "", "", err
	}
	return normalize(raw)
}
func (s *Service) create(ctx context.Context, p model.Platform, name, mime string, data []byte) error {
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	ext := "png"
	if mime == "image/gif" {
		ext = "gif"
	}
	field, path := "image", "/api/v4/emoji"
	if p == model.RocketChat {
		field = "emoji"
		path = "/api/v1/emoji-custom.create"
		form.WriteField("name", name)
	} else {
		raw, err := s.request(ctx, p, "GET", "/api/v4/users/me", "", nil, 64<<10)
		if err != nil {
			return err
		}
		var me struct {
			ID string `json:"id"`
		}
		if json.Unmarshal(raw, &me) != nil || me.ID == "" {
			return fmt.Errorf("invalid emoji creator")
		}
		meta, _ := json.Marshal(map[string]string{"name": name, "creator_id": me.ID})
		form.WriteField("emoji", string(meta))
	}
	file, err := form.CreateFormFile(field, name+"."+ext)
	if err != nil {
		return err
	}
	if _, err = file.Write(data); err != nil {
		return err
	}
	if err = form.Close(); err != nil {
		return err
	}
	raw, err := s.request(ctx, p, "POST", path, form.FormDataContentType(), &body, 64<<10)
	if err != nil {
		return err
	}
	if p == model.RocketChat {
		var res struct {
			Success bool `json:"success"`
		}
		if json.Unmarshal(raw, &res) != nil || !res.Success {
			return fmt.Errorf("emoji creation was not confirmed")
		}
	}
	return nil
}

// A read-only capability hint. The create endpoint remains authoritative.
func (s *Service) rcPermission(ctx context.Context) string {
	raw, err := s.request(ctx, model.RocketChat, "GET", "/api/v1/me", "", nil, 64<<10)
	if err != nil {
		return "unknown"
	}
	var me struct {
		Roles []string `json:"roles"`
	}
	if json.Unmarshal(raw, &me) != nil {
		return "unknown"
	}
	raw, err = s.request(ctx, model.RocketChat, "GET", "/api/v1/permissions.listAll", "", nil, 1<<20)
	if err != nil {
		return "unknown"
	}
	var permissions struct {
		Update []struct {
			ID    string   `json:"_id"`
			Roles []string `json:"roles"`
		} `json:"update"`
	}
	if json.Unmarshal(raw, &permissions) != nil {
		return "unknown"
	}
	for _, p := range permissions.Update {
		if p.ID == "manage-emoji" {
			for _, role := range p.Roles {
				for _, mine := range me.Roles {
					if role == mine {
						return "allowed"
					}
				}
			}
			return "denied"
		}
	}
	return "unknown"
}
