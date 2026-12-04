package emojibridge

import (
	"context"
	"fmt"
	"sort"
	"time"

	"github.com/elliotvegaagent/telegram-mattermost-bridge/internal/model"
	"github.com/elliotvegaagent/telegram-mattermost-bridge/internal/platform"
)

func (s *Service) catalogs(ctx context.Context) (map[model.Platform][]Entry, error) {
	out := map[model.Platform][]Entry{}
	for _, p := range []model.Platform{model.Mattermost, model.RocketChat} {
		list, err := s.list(ctx, p)
		if err != nil {
			return nil, err
		}
		out[p] = list
	}
	return out, nil
}
func (s *Service) Catalog(ctx context.Context) (Catalog, error) {
	lists, err := s.catalogs(ctx)
	if err != nil {
		return Catalog{}, err
	}
	mappings, err := s.mappings(ctx)
	if err != nil {
		return Catalog{}, err
	}
	out := Catalog{Rows: []Row{}, Mappings: mappings, Standards: standards, Permissions: map[string]string{"rocketchat": s.rcPermission(ctx), "mattermost": "unknown"}}
	for _, p := range []model.Platform{model.RocketChat, model.Mattermost} {
		target := names(lists[other(p)])
		for _, e := range lists[p] {
			row := Row{Entry: e, Source: p, TargetName: e.Name, Status: "missing"}
			if _, ok := target[e.Name]; ok {
				row.Status = "compare"
			}
			for _, m := range mappings {
				sourceName, targetName := m.RocketChat, m.Mattermost
				if p == model.Mattermost {
					sourceName, targetName = m.Mattermost, m.RocketChat
				}
				if e.Name == sourceName {
					row.Status = m.Status
					row.TargetName = targetName
					if _, ok := target[targetName]; !ok && m.Status == "active" {
						row.Status = "missing"
					}
				}
			}
			out.Rows = append(out.Rows, row)
		}
	}
	sort.Slice(out.Rows, func(i, j int) bool {
		return string(out.Rows[i].Source)+out.Rows[i].Name < string(out.Rows[j].Source)+out.Rows[j].Name
	})
	return out, nil
}

// Plan always re-reads both catalogs and images; the browser cannot choose an
// upload URL, a filename, image bytes, or a code to overwrite on the destination.
func (s *Service) prepare(ctx context.Context, req Request) (Plan, []byte, string, Entry, error) {
	p := Plan{Source: req.Source, Name: req.Name}
	if !valid(req.Source, req.Name) {
		return p, nil, "", Entry{}, fmt.Errorf("invalid emoji selection")
	}
	catalogs, err := s.catalogs(ctx)
	if err != nil {
		return p, nil, "", Entry{}, err
	}
	source, ok := names(catalogs[req.Source])[req.Name]
	if !ok || source.Name != req.Name {
		return p, nil, "", Entry{}, fmt.Errorf("source emoji no longer exists")
	}
	// These legacy aliases intentionally share persisted keys with +1/-1.
	// Reject a custom override rather than map it onto an unrelated reaction.
	canonical, _ := platform.ReactionEmoji(model.RocketChat, source.Name)
	code, _ := platform.ReactionName(model.RocketChat, canonical)
	if code != source.Name {
		return p, nil, "", source, fmt.Errorf("custom code is a reserved legacy alias")
	}
	data, mime, hash, err := s.image(ctx, req.Source, source)
	if err != nil {
		return p, nil, "", source, err
	}
	p.SourceHash = hash
	targets := names(catalogs[other(req.Source)])
	p.TargetName = importedName(req.Source, req.Name, hash)
	p.Status = "import"
	// A previously imported mapping also works in the reverse direction.
	mappings, err := s.mappings(ctx)
	if err != nil {
		return p, nil, "", source, err
	}
	for _, m := range mappings {
		a, b := m.RocketChat, m.Mattermost
		if req.Source == model.Mattermost {
			a, b = m.Mattermost, m.RocketChat
		}
		if a == req.Name {
			if target, ok := targets[b]; ok {
				_, _, th, e := s.image(ctx, other(req.Source), target)
				if e != nil {
					return p, nil, "", source, e
				}
				if th == hash {
					p.TargetName = target.Name
					p.Status = "linked"
					p.Fingerprint = fingerprint(p)
					return p, data, mime, source, nil
				}
			}
		}
	}
	if target, ok := targets[req.Name]; ok {
		_, _, th, e := s.image(ctx, other(req.Source), target)
		if e != nil {
			return p, nil, "", source, e
		}
		if hash == th {
			p.TargetName = target.Name
			p.Status = "reuse"
		} else {
			p.Status = "conflict"
		}
	}
	if target, ok := targets[p.TargetName]; ok {
		_, _, th, e := s.image(ctx, other(req.Source), target)
		if e != nil {
			return p, nil, "", source, e
		}
		if th != hash {
			return p, nil, "", source, fmt.Errorf("reserved import name is already occupied")
		}
		p.Status = "reuse"
	}
	p.Fingerprint = fingerprint(p)
	return p, data, mime, source, nil
}
func (s *Service) Plan(ctx context.Context, req Request) (Plan, error) {
	p, _, _, _, err := s.prepare(ctx, req)
	if err == nil && other(req.Source) == model.RocketChat {
		p.Permission = s.rcPermission(ctx)
	}
	return p, err
}
func (s *Service) Preview(ctx context.Context, p model.Platform, name string) ([]byte, string, error) {
	if !valid(p, name) {
		return nil, "", fmt.Errorf("invalid emoji selection")
	}
	list, err := s.list(ctx, p)
	if err != nil {
		return nil, "", err
	}
	e, ok := names(list)[name]
	if !ok {
		return nil, "", fmt.Errorf("emoji no longer exists")
	}
	data, mime, _, err := s.image(ctx, p, e)
	return data, mime, err
}
func (s *Service) Import(ctx context.Context, req Request) (Plan, error) {
	s.imports.Lock()
	defer s.imports.Unlock()
	p, data, mime, source, err := s.prepare(ctx, req)
	if err != nil {
		return p, err
	}
	if req.Fingerprint == "" || req.Fingerprint != p.Fingerprint {
		return p, fmt.Errorf("emoji changed; preview again before importing")
	}
	if p.Status == "linked" {
		return p, nil
	}
	list, err := s.mappings(ctx)
	if err != nil {
		return p, err
	}
	m := Mapping{Source: req.Source, SourceHash: p.SourceHash, Status: "pending", UpdatedAt: time.Now().UnixMilli()}
	if req.Source == model.RocketChat {
		m.RocketChat = req.Name
		m.Mattermost = p.TargetName
		m.RCAliases = source.Aliases
	} else {
		m.Mattermost = req.Name
		m.RocketChat = p.TargetName
	}
	// Name mappings must remain unambiguous in both directions. Never silently
	// repoint a code already paired with another image or source account.
	index := -1
	for i, old := range list {
		if old.Mattermost == m.Mattermost || old.RocketChat == m.RocketChat {
			if old.Mattermost != m.Mattermost || old.RocketChat != m.RocketChat {
				return p, fmt.Errorf("emoji already has a different mapping")
			}
			index = i
		}
	}
	if index < 0 {
		list = append(list, m)
		index = len(list) - 1
	} else {
		list[index] = m
	}
	if err = s.save(ctx, list); err != nil {
		return p, err
	}
	if p.Status != "reuse" {
		if err = s.create(ctx, other(req.Source), p.TargetName, mime, data); err != nil {
			return p, err
		}
	}
	// Verify the stored image, including a retry after an upload succeeded but
	// the response or database commit was lost. Pending entries are never used.
	targets, err := s.list(ctx, other(req.Source))
	if err != nil {
		return p, err
	}
	target, ok := names(targets)[p.TargetName]
	if !ok {
		return p, fmt.Errorf("created emoji not visible yet; retry import")
	}
	_, _, hash, err := s.image(ctx, other(req.Source), target)
	if err != nil {
		return p, err
	}
	if hash != p.SourceHash {
		return p, fmt.Errorf("uploaded emoji differs from preview; mapping remains pending")
	}
	if req.Source == model.Mattermost {
		list[index].RCAliases = target.Aliases
	}
	list[index].Status = "active"
	list[index].UpdatedAt = time.Now().UnixMilli()
	if err = s.save(ctx, list); err != nil {
		return p, err
	}
	p.Status = "linked"
	return p, nil
}
