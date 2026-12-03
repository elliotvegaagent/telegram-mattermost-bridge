package config

import (
	"encoding/json"
	"fmt"
	"github.com/elliotvegaagent/telegram-mattermost-bridge/internal/model"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

type Route struct {
	Name             string `json:"name,omitempty"`
	StartAtMS        int64  `json:"start_at_ms,omitempty"`
	Type             string `json:"type,omitempty"`
	RCRoomID         string `json:"rc_room_id,omitempty"`
	ID               string `json:"id"`
	TGChatID         int64  `json:"tg_chat_id"`
	MMChannelID      string `json:"mm_channel_id"`
	MMToTGAuthorMode string `json:"mm_to_tg_author_mode,omitempty"`
}

func (r Route) Peer() model.Platform {
	if r.Type == "rocketchat" {
		return model.RocketChat
	}
	return model.Telegram
}
func (r Route) PeerRoom() string {
	if r.Peer() == model.RocketChat {
		return r.RCRoomID
	}
	return strconv.FormatInt(r.TGChatID, 10)
}
func (s Settings) For(p model.Platform) []Route {
	var result []Route
	for _, r := range s.Routes {
		if r.Peer() == p {
			result = append(result, r)
		}
	}
	return result
}

const (
	MMToTGAuthorName   = "name"
	MMToTGAuthorHidden = "hidden"
)

func (r Route) IncludeMMToTGAuthor() bool {
	return r.MMToTGAuthorMode != MMToTGAuthorHidden
}

type Settings struct {
	RCURL, RCUserID, RCAuthToken string
	MMURL                        string
	MMBotToken                   string
	TGBotToken                   string
	Routes                       []Route
	DBPath                       string
	HTTPBind                     string
	ControlTokenFile             string
	LogLevel                     string
	MaxAttachmentBytes           int64
	TGAPIBase                    string
}

func required(name string) (string, error) {
	value := strings.TrimSpace(os.Getenv(name))
	if value == "" {
		return "", fmt.Errorf("%s is required", name)
	}
	return value, nil
}

func FromEnv() (Settings, error) {
	mmURL, err := required("MM_URL")
	if err != nil {
		return Settings{}, err
	}
	mmToken, err := required("MM_BOT_TOKEN")
	if err != nil {
		return Settings{}, err
	}
	tgToken := strings.TrimSpace(os.Getenv("TG_BOT_TOKEN"))

	bind := strings.TrimSpace(envOr("HTTP_BIND", "0.0.0.0:8080"))
	_, portText, err := net.SplitHostPort(bind)
	if err != nil {
		return Settings{}, fmt.Errorf("HTTP_BIND must have the form host:port")
	}
	port, err := strconv.Atoi(portText)
	if err != nil || port < 1 || port > 65535 {
		return Settings{}, fmt.Errorf("HTTP_BIND contains an invalid port")
	}

	maxBytes, err := strconv.ParseInt(envOr("MAX_ATTACHMENT_BYTES", "26214400"), 10, 64)
	if err != nil || maxBytes <= 0 {
		return Settings{}, fmt.Errorf("MAX_ATTACHMENT_BYTES must be positive integer")
	}
	routes, err := routesFromEnv()
	if err != nil {
		return Settings{}, err
	}
	for _, r := range routes {
		keys := []string{"TG_BOT_TOKEN"}
		if r.Peer() == model.RocketChat {
			keys = []string{"RC_URL", "RC_USER_ID", "RC_AUTH_TOKEN"}
		}
		for _, key := range keys {
			if _, err := required(key); err != nil {
				return Settings{}, err
			}
		}
	}

	return Settings{
		RCURL: strings.TrimRight(os.Getenv("RC_URL"), "/"), RCUserID: os.Getenv("RC_USER_ID"), RCAuthToken: os.Getenv("RC_AUTH_TOKEN"),
		MMURL: strings.TrimRight(mmURL, "/"), MMBotToken: mmToken, TGBotToken: tgToken,
		Routes: routes, DBPath: filepath.Clean(envOr("DB_PATH", "/data/bridge.db")),
		ControlTokenFile: os.Getenv("CONTROL_TOKEN_FILE"),
		HTTPBind:         bind, LogLevel: strings.ToUpper(envOr("LOG_LEVEL", "INFO")),
		MaxAttachmentBytes: maxBytes,
		TGAPIBase:          strings.TrimRight(envOr("TG_API_BASE", "https://api.telegram.org"), "/"),
	}, nil
}

func routesFromEnv() ([]Route, error) {
	var routes []Route
	if raw := strings.TrimSpace(os.Getenv("BRIDGE_PAIRS")); raw != "" {
		if err := json.Unmarshal([]byte(raw), &routes); err != nil || len(routes) == 0 {
			return nil, fmt.Errorf("BRIDGE_PAIRS must be a non-empty valid JSON array")
		}
	} else {
		chatText, err := required("TG_CHAT_ID")
		if err != nil {
			return nil, err
		}
		chatID, err := strconv.ParseInt(chatText, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("TG_CHAT_ID must be an integer")
		}
		channelID, err := required("MM_CHANNEL_ID")
		if err != nil {
			return nil, err
		}
		routes = []Route{{ID: "default", TGChatID: chatID, MMChannelID: channelID}}
	}
	return ValidateRoutes(routes)
}

// ValidateRoutes returns a normalized copy; callers keep immutable generations.
func ValidateRoutes(input []Route) ([]Route, error) {
	if len(input) == 0 || len(input) > 200 {
		return nil, fmt.Errorf("configure between 1 and 200 routes")
	}
	routes := append([]Route(nil), input...)
	ids, chats, channels := map[string]bool{}, map[string]bool{}, map[string]bool{}
	for i, route := range routes {
		route.Name = strings.TrimSpace(route.Name)
		route.RCRoomID = strings.TrimSpace(route.RCRoomID)
		if len(route.Name) > 120 || len(route.ID) > 100 || len(route.MMChannelID) > 100 || len(route.RCRoomID) > 100 {
			return nil, fmt.Errorf("route field too long")
		}
		route.ID = strings.TrimSpace(route.ID)
		route.MMChannelID = strings.TrimSpace(route.MMChannelID)
		route.MMToTGAuthorMode = strings.ToLower(strings.TrimSpace(route.MMToTGAuthorMode))
		if route.MMToTGAuthorMode == "" {
			route.MMToTGAuthorMode = MMToTGAuthorName
		}
		if route.Type != "" && route.Type != "telegram" && route.Type != "rocketchat" {
			return nil, fmt.Errorf("invalid route type")
		}
		if route.ID == "" || route.MMChannelID == "" || (route.Peer() == model.Telegram && route.TGChatID == 0) || (route.Peer() == model.RocketChat && (route.RCRoomID == "" || route.TGChatID != 0)) {
			return nil, fmt.Errorf("BRIDGE_PAIRS[%d] requires id, tg_chat_id and mm_channel_id", i)
		}
		if route.MMToTGAuthorMode != MMToTGAuthorName && route.MMToTGAuthorMode != MMToTGAuthorHidden {
			return nil, fmt.Errorf("BRIDGE_PAIRS[%d].mm_to_tg_author_mode must be name or hidden", i)
		}
		peerKey := string(route.Peer()) + ":" + route.PeerRoom()
		if ids[route.ID] || chats[peerKey] || channels[route.MMChannelID] {
			return nil, fmt.Errorf("BRIDGE_PAIRS contains duplicate id, Telegram chat or Mattermost channel")
		}
		ids[route.ID], chats[peerKey], channels[route.MMChannelID] = true, true, true
		routes[i] = route
	}
	return routes, nil
}

func envOr(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}
