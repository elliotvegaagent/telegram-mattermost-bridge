package config

import "testing"

func TestRocketChatOnlyNeedsNoTelegramToken(t *testing.T) {
	t.Setenv("MM_URL", "https://mm.example.com")
	t.Setenv("MM_BOT_TOKEN", "test")
	t.Setenv("RC_URL", "https://rc.example.com")
	t.Setenv("RC_USER_ID", "bot")
	t.Setenv("RC_AUTH_TOKEN", "test")
	t.Setenv("TG_BOT_TOKEN", "")
	t.Setenv("BRIDGE_PAIRS", `[{"id":"rc","type":"rocketchat","rc_room_id":"room","mm_channel_id":"channel"}]`)
	s, err := FromEnv()
	if err != nil {
		t.Fatal(err)
	}
	if s.Routes[0].PeerRoom() != "room" {
		t.Fatal("wrong room")
	}
	t.Setenv("RC_AUTH_TOKEN", "")
	if _, err = FromEnv(); err == nil {
		t.Fatal("missing token accepted")
	}
}

func TestFromEnvMultipleRoutes(t *testing.T) {
	t.Setenv("MM_URL", "https://mattermost.example.com/")
	t.Setenv("MM_BOT_TOKEN", "mm-secret")
	t.Setenv("TG_BOT_TOKEN", "tg-secret")
	t.Setenv("BRIDGE_PAIRS", `[{"id":"a","tg_chat_id":-1001,"mm_channel_id":"c1"},{"id":"b","tg_chat_id":-1002,"mm_channel_id":"c2","mm_to_tg_author_mode":"hidden"}]`)
	settings, err := FromEnv()
	if err != nil {
		t.Fatal(err)
	}
	if len(settings.Routes) != 2 || settings.MMURL != "https://mattermost.example.com" {
		t.Fatalf("settings %#v", settings)
	}
	if settings.Routes[0].MMToTGAuthorMode != MMToTGAuthorName || !settings.Routes[0].IncludeMMToTGAuthor() {
		t.Fatalf("default author mode %#v", settings.Routes[0])
	}
	if settings.Routes[1].MMToTGAuthorMode != MMToTGAuthorHidden || settings.Routes[1].IncludeMMToTGAuthor() {
		t.Fatalf("hidden author mode %#v", settings.Routes[1])
	}
}

func TestFromEnvRejectsDuplicateRoute(t *testing.T) {
	t.Setenv("MM_URL", "https://mattermost.example.com")
	t.Setenv("MM_BOT_TOKEN", "x")
	t.Setenv("TG_BOT_TOKEN", "x")
	t.Setenv("BRIDGE_PAIRS", `[{"id":"a","tg_chat_id":-1,"mm_channel_id":"c1"},{"id":"a","tg_chat_id":-2,"mm_channel_id":"c2"}]`)
	if _, err := FromEnv(); err == nil {
		t.Fatal("expected duplicate error")
	}
}

func TestFromEnvRejectsUnknownAuthorMode(t *testing.T) {
	t.Setenv("MM_URL", "https://mattermost.example.com")
	t.Setenv("MM_BOT_TOKEN", "x")
	t.Setenv("TG_BOT_TOKEN", "x")
	t.Setenv("BRIDGE_PAIRS", `[{"id":"a","tg_chat_id":-1,"mm_channel_id":"c1","mm_to_tg_author_mode":"anonymous"}]`)
	if _, err := FromEnv(); err == nil {
		t.Fatal("expected author mode error")
	}
}
