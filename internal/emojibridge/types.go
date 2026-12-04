// Package emojibridge owns emoji inspection, explicit imports and durable name
// translations. It never imports images as a side effect of receiving a message.
package emojibridge

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/elliotvegaagent/telegram-mattermost-bridge/internal/config"
	"github.com/elliotvegaagent/telegram-mattermost-bridge/internal/model"
	"github.com/elliotvegaagent/telegram-mattermost-bridge/internal/platform"
)

type StateStore interface {
	GetState(context.Context, string, string) (string, error)
	SetState(context.Context, string, string) error
}
type Entry struct {
	Name      string   `json:"name"`
	ID        string   `json:"-"`
	Extension string   `json:"-"`
	Aliases   []string `json:"aliases,omitempty"`
}
type Mapping struct {
	Mattermost string         `json:"mattermost"`
	RocketChat string         `json:"rocketchat"`
	RCAliases  []string       `json:"rc_aliases,omitempty"`
	Source     model.Platform `json:"source"`
	SourceHash string         `json:"source_hash"`
	Status     string         `json:"status"`
	UpdatedAt  int64          `json:"updated_at"`
}
type Row struct {
	Entry
	Source     model.Platform `json:"source"`
	TargetName string         `json:"target_name"`
	Status     string         `json:"status"`
}
type Catalog struct {
	Permissions map[string]string `json:"permissions"`
	Rows        []Row             `json:"rows"`
	Mappings    []Mapping         `json:"mappings"`
	Standards   []Standard        `json:"standards"`
}
type Plan struct {
	Permission  string         `json:"permission,omitempty"`
	Source      model.Platform `json:"source"`
	Name        string         `json:"name"`
	TargetName  string         `json:"target_name"`
	SourceHash  string         `json:"source_hash"`
	Status      string         `json:"status"`
	Fingerprint string         `json:"fingerprint"`
}
type Request struct {
	Source      model.Platform `json:"source"`
	Name        string         `json:"name"`
	Fingerprint string         `json:"fingerprint,omitempty"`
}
type Service struct {
	catalogMu  sync.Mutex
	cached     map[model.Platform][]Entry
	cacheUntil time.Time
	settings   config.Settings
	store      StateStore
	client     *http.Client
	key        string
	imports    sync.Mutex
}

func New(settings config.Settings, store StateStore) *Service {
	key := fmt.Sprintf("emoji_mappings:v1:%x", sha256.Sum256([]byte(settings.MMURL+"\n"+settings.RCURL)))
	return &Service{settings: settings, store: store, key: key, client: &http.Client{Timeout: 20 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
}
func other(p model.Platform) model.Platform {
	if p == model.Mattermost {
		return model.RocketChat
	}
	return model.Mattermost
}
func valid(p model.Platform, name string) bool {
	return (p == model.Mattermost || p == model.RocketChat) && platform.ValidReactionCode(name)
}
func (s *Service) mappings(ctx context.Context) ([]Mapping, error) {
	raw, err := s.store.GetState(ctx, s.key, "[]")
	if err != nil {
		return nil, err
	}
	var list []Mapping
	if err = json.Unmarshal([]byte(raw), &list); err != nil {
		return nil, fmt.Errorf("invalid stored emoji mappings")
	}
	return list, nil
}
func (s *Service) save(ctx context.Context, list []Mapping) error {
	raw, err := json.Marshal(list)
	if err != nil {
		return err
	}
	return s.store.SetState(ctx, s.key, string(raw))
}

// Translate is directional: source reaction keys stay unchanged in the inbox.
// This also keeps pre-import reaction claims and restart deduplication valid.
func (s *Service) Translate(ctx context.Context, source model.Platform, code string) (string, error) {
	list, err := s.mappings(ctx)
	if err != nil {
		return "", err
	}
	for _, m := range list {
		if m.Status != "active" {
			continue
		}
		if source == model.Mattermost && code == m.Mattermost {
			return m.RocketChat, nil
		}
		if source == model.RocketChat {
			if code == m.RocketChat {
				return m.Mattermost, nil
			}
			for _, alias := range m.RCAliases {
				if code == alias {
					return m.Mattermost, nil
				}
			}
		}
	}
	translated := standardName(other(source), code)
	if translated != code {
		// Custom names take precedence over a static standard alias, on either
		// server. Cache only this rare alias lookup; direct codes need no API.
		s.catalogMu.Lock()
		defer s.catalogMu.Unlock()
		if s.cached == nil || time.Now().After(s.cacheUntil) {
			catalogs, err := s.catalogs(ctx)
			if err != nil {
				return "", err
			}
			s.cached = catalogs
			s.cacheUntil = time.Now().Add(time.Minute)
		}
		if _, ok := names(s.cached[source])[code]; ok {
			return code, nil
		}
		if _, ok := names(s.cached[other(source)])[code]; ok {
			return code, nil
		}
	}
	return translated, nil
}
func names(entries []Entry) map[string]Entry {
	out := map[string]Entry{}
	for _, e := range entries {
		out[e.Name] = e
		for _, a := range e.Aliases {
			out[a] = e
		}
	}
	return out
}
func fingerprint(p Plan) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(string(p.Source)+"\n"+p.Name+"\n"+p.TargetName+"\n"+p.SourceHash)))
}
func importedName(source model.Platform, name, hash string) string {
	prefix := "rc_"
	if source == model.Mattermost {
		prefix = "mm_"
	}
	if len(name) > 48 {
		name = name[:48]
	}
	return prefix + strings.Trim(name, "_-") + "_" + hash[:8]
}
