package telegram

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/elliotvegaagent/telegram-mattermost-bridge/internal/config"
	"github.com/elliotvegaagent/telegram-mattermost-bridge/internal/model"
)

func TestPhotoDimensionsFallbackResumesWithoutRepeatingText(t *testing.T) {
	data := []byte("original image bytes")
	var requests []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests = append(requests, r.URL.Path)
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			t.Error(err)
			w.WriteHeader(500)
			return
		}
		defer r.MultipartForm.RemoveAll()
		if r.FormValue("chat_id") != "-1" || r.FormValue("reply_parameters") != `{"allow_sending_without_reply":true,"message_id":41}` {
			t.Errorf("lost destination or reply: %v", r.MultipartForm.Value)
		}
		field := "photo"
		if r.URL.Path == "/bottest/sendDocument" {
			field = "document"
		}
		file, header, err := r.FormFile(field)
		if err != nil {
			t.Error(err)
			w.WriteHeader(500)
			return
		}
		defer file.Close()
		got, _ := io.ReadAll(file)
		if !bytes.Equal(got, data) || header.Filename != "wide.png" {
			t.Error("file changed during fallback")
		}
		if field == "photo" {
			w.WriteHeader(400)
			fmt.Fprint(w, `{"ok":false,"description":"Bad Request: PHOTO_INVALID_DIMENSIONS"}`)
			return
		}
		fmt.Fprint(w, `{"ok":true,"result":{"message_id":42}}`)
	}))
	defer server.Close()
	a := New(server.Client(), "test", server.URL, []config.Route{{ID: "default", TGChatID: -1}}, nil, nil)
	var sent []model.SentMessage
	err := a.Send(context.Background(), model.Event{Platform: model.Mattermost, RouteID: "default", Text: "Already delivered"},
		model.DeliveryContext{ReplyToID: "41"}, []model.MaterializedAttachment{{FileName: "wide.png", MimeType: "image/png", Data: data}}, nil, 1,
		func(m model.SentMessage) error { sent = append(sent, m); return nil }, nil)
	if err != nil {
		t.Fatalf("photo was not recovered as document: %v", err)
	}
	if !reflect.DeepEqual(requests, []string{"/bottest/sendPhoto", "/bottest/sendDocument"}) {
		t.Fatalf("unexpected sends: %v", requests)
	}
	if len(sent) != 1 || sent[0].MessageID != "42" || sent[0].PartIndex != 1 {
		t.Fatalf("incorrect delivery progress: %#v", sent)
	}
}

func TestPhotoFallbackOnlyAfterExplicitDimensionRejection(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		status     int
		retryable  bool
	}{
		{"normal_photo", `{"ok":true,"result":{"message_id":42}}`, 200, false},
		{"other_bad_request", `{"ok":false,"description":"Bad Request: chat not found"}`, 400, false},
		{"forbidden", `{"ok":false,"description":"Bad Request: PHOTO_INVALID_DIMENSIONS"}`, 403, false},
		{"rate_limit", `{"ok":false,"description":"Bad Request: PHOTO_INVALID_DIMENSIONS","parameters":{"retry_after":7}}`, 429, true},
		{"server_error", `{"ok":false,"description":"Bad Request: PHOTO_INVALID_DIMENSIONS"}`, 500, true},
		{"invalid_response", `{`, 200, true},
		{"network_error", "", 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var requests []string
			var mu sync.Mutex
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				requests = append(requests, r.URL.Path)
				mu.Unlock()
				if tc.status == 0 {
					conn, _, err := w.(http.Hijacker).Hijack()
					if err != nil {
						t.Error(err)
						return
					}
					conn.Close()
					return
				}
				w.WriteHeader(tc.status)
				fmt.Fprint(w, tc.body)
			}))
			defer server.Close()
			a := New(server.Client(), "test", server.URL, []config.Route{{ID: "default", TGChatID: -1}}, nil, nil)
			sent := 0
			err := a.Send(context.Background(), model.Event{Platform: model.Mattermost, RouteID: "default", Text: "Already delivered"}, model.DeliveryContext{},
				[]model.MaterializedAttachment{{FileName: "image.png", MimeType: "image/png", Data: []byte("image")}}, nil, 1,
				func(model.SentMessage) error { sent++; return nil }, nil)
			mu.Lock()
			observed := append([]string(nil), requests...)
			mu.Unlock()
			if !reflect.DeepEqual(observed, []string{"/bottest/sendPhoto"}) {
				t.Fatalf("unexpected fallback: %v", observed)
			}
			if tc.name == "normal_photo" {
				if err != nil || sent != 1 {
					t.Fatalf("normal photo: sent=%d error=%v", sent, err)
				}
				return
			}
			var deliveryErr *model.DeliveryError
			if !errors.As(err, &deliveryErr) || deliveryErr.Retryable != tc.retryable || sent != 0 {
				t.Fatalf("changed error classification/progress: sent=%d err=%v", sent, err)
			}
			if tc.status == 429 && deliveryErr.RetryAfter != 7*time.Second {
				t.Fatal("Retry-After lost")
			}
		})
	}
}

func TestPhotoFallbackRetryPreservesProgress(t *testing.T) {
	for _, status := range []int{403, 429, 503} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			var requests []string
			documents := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests = append(requests, r.URL.Path)
				switch r.URL.Path {
				case "/bottest/sendMessage":
					fmt.Fprint(w, `{"ok":true,"result":{"message_id":41}}`)
				case "/bottest/sendPhoto":
					w.WriteHeader(400)
					fmt.Fprint(w, `{"ok":false,"description":"Bad Request: PHOTO_INVALID_DIMENSIONS"}`)
				case "/bottest/sendDocument":
					documents++
					if documents == 1 {
						w.WriteHeader(status)
						fmt.Fprint(w, `{"ok":false,"description":"Rejected","parameters":{"retry_after":7}}`)
					} else {
						fmt.Fprint(w, `{"ok":true,"result":{"message_id":42}}`)
					}
				default:
					t.Errorf("unexpected request %s", r.URL.Path)
				}
			}))
			defer server.Close()
			a := New(server.Client(), "test", server.URL, []config.Route{{ID: "default", TGChatID: -1}}, nil, nil)
			completed := 0
			var sent []string
			send := func() error {
				return a.Send(context.Background(), model.Event{Platform: model.Mattermost, RouteID: "default", Text: "Hello"}, model.DeliveryContext{},
					[]model.MaterializedAttachment{{FileName: "wide.png", MimeType: "image/png", Data: []byte("image")}}, nil, completed,
					func(m model.SentMessage) error {
						completed = m.PartIndex + 1
						sent = append(sent, m.MessageID)
						return nil
					}, nil)
			}
			err := send()
			var deliveryErr *model.DeliveryError
			if !errors.As(err, &deliveryErr) || deliveryErr.Retryable != (status != 403) || completed != 1 {
				t.Fatalf("bad retry state: %d %v", completed, err)
			}
			if status == 429 && deliveryErr.RetryAfter != 7*time.Second {
				t.Fatal("document retry delay lost")
			}
			if status == 403 {
				return
			}
			if err = send(); err != nil {
				t.Fatal(err)
			}
			if completed != 2 || !reflect.DeepEqual(sent, []string{"41", "42"}) {
				t.Fatalf("duplicate or missing part: %v", sent)
			}
			if !reflect.DeepEqual(requests, []string{"/bottest/sendMessage", "/bottest/sendPhoto", "/bottest/sendDocument", "/bottest/sendPhoto", "/bottest/sendDocument"}) {
				t.Fatalf("text repeated: %v", requests)
			}
			if err = send(); err != nil || len(requests) != 5 {
				t.Fatal("completed delivery resent")
			}
		})
	}
}
