package model

import (
	"encoding/json"
	"fmt"
	"time"
)

type Platform string

const (
	Telegram   Platform = "telegram"
	Mattermost Platform = "mattermost"
	RocketChat Platform = "rocketchat"
)

func (p Platform) Opposite() Platform {
	if p == Telegram {
		return Mattermost
	}
	return Telegram
}

type EventKind string

const (
	Message         EventKind = "message"
	Edit            EventKind = "edit"
	Delete          EventKind = "delete"
	ReactionAdded   EventKind = "reaction_added"
	ReactionRemoved EventKind = "reaction_removed"
	Reactions       EventKind = "reactions"
	Ignored         EventKind = "ignored"
	Unsupported     EventKind = "unsupported"
)

type Attachment struct {
	FileID          string `json:"file_id"`
	FileName        string `json:"file_name"`
	MimeType        string `json:"mime_type"`
	Size            *int64 `json:"size,omitempty"`
	SourceMessageID string `json:"source_message_id,omitempty"`
}

type MaterializedAttachment struct {
	FileName        string
	MimeType        string
	Data            []byte
	SourceMessageID string
}

// SourceSnapshot asks the durable inbox to classify a source observation as
// create/edit/duplicate and commit that decision together with its watermark.
type SourceSnapshot struct {
	Stream           string `json:"stream,omitempty"`
	VersionMS        int64  `json:"version_ms"`
	SuppressContent  bool   `json:"suppress_content,omitempty"`
	IncludeReactions bool   `json:"include_reactions,omitempty"`
}

type Event struct {
	DependencyEventID string              `json:"dependency_event_id,omitempty"`
	Snapshot          *SourceSnapshot     `json:"snapshot,omitempty"`
	Target            Platform            `json:"target,omitempty"`
	EventID           string              `json:"event_id"`
	Platform          Platform            `json:"platform"`
	Kind              EventKind           `json:"kind"`
	MessageID         string              `json:"message_id"`
	MessageIDs        []string            `json:"message_ids"`
	AuthorID          string              `json:"author_id"`
	AuthorName        string              `json:"author_name"`
	RouteID           string              `json:"route_id"`
	AuthorUsername    string              `json:"author_username,omitempty"`
	Text              string              `json:"text"`
	ContentType       string              `json:"content_type,omitempty"`
	DiagnosticReason  string              `json:"diagnostic_reason,omitempty"`
	ReplyToID         string              `json:"reply_to_id,omitempty"`
	ReplyQuote        string              `json:"reply_quote,omitempty"`
	RootID            string              `json:"root_id,omitempty"`
	CreatedAtMS       int64               `json:"created_at_ms"`
	Attachments       []Attachment        `json:"attachments"`
	Reaction          string              `json:"reaction,omitempty"`
	CheckpointKey     string              `json:"checkpoint_key,omitempty"`
	CheckpointValue   *string             `json:"checkpoint_value,omitempty"`
	ReactionSnapshot  map[string][]string `json:"reaction_snapshot,omitempty"`
}

func (e Event) JSON() ([]byte, error) {
	if len(e.MessageIDs) == 0 {
		e.MessageIDs = []string{e.MessageID}
	}
	if e.RouteID == "" {
		e.RouteID = "default"
	}
	if e.Attachments == nil {
		e.Attachments = []Attachment{}
	}
	return json.Marshal(e)
}

type MessageLink struct {
	MMPostID          string
	TGChatID          int64
	TGMessageID       string
	MMRootID          string
	TGAnchorMessageID string
	PartIndex         int
}

type DeliveryContext struct {
	ReplyToID         string
	RootID            string
	AnchorID          string
	UnknownReplyQuote string
	EditTargetID      string
	DeleteTargetIDs   []string
	EditTargetIDs     []string
}

// PeerLink scopes opaque platform IDs to a route and records which side owns
// the original. Destructive operations are allowed only on bridge copies.
type PeerLink struct {
	RouteID, PeerRoom, MMPostID, PeerMessageID, MMRootID, PeerRootID string
	PeerPlatform, Origin                                             Platform
	PartIndex                                                        int
}

type SentMessage struct {
	MessageID string
	RootID    string
	PartIndex int
}

type OutboxJob struct {
	ID       int64
	EventID  string
	Target   Platform
	Attempts int
	Progress map[string]any
}

type DeliveryError struct {
	Message    string
	Retryable  bool
	RetryAfter time.Duration
}

func (e *DeliveryError) Error() string { return e.Message }

func Retryable(message string, retryAfter time.Duration) error {
	return &DeliveryError{Message: message, Retryable: true, RetryAfter: retryAfter}
}

func Permanent(message string) error {
	return &DeliveryError{Message: message, Retryable: false}
}

type AttachmentRejected struct{ Reason string }

func (e *AttachmentRejected) Error() string { return e.Reason }

func RequiredString(value any, name string) (string, error) {
	s, ok := value.(string)
	if !ok || s == "" {
		return "", fmt.Errorf("%s is missing", name)
	}
	return s, nil
}
