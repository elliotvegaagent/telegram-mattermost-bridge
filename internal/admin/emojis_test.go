package admin

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestEmojiProxyAuthCSRFAndBoundedImages(t *testing.T) {
	calls := 0
	worker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.Header.Get("Authorization") != "Bearer "+strings.Repeat("t", 32) {
			t.Error("worker token missing")
		}
		if r.URL.Path == "/control/emojis/image" {
			w.Header().Set("Content-Type", "image/svg+xml")
			fmt.Fprint(w, "<svg/>")
			return
		}
		fmt.Fprint(w, `{"rows":[],"status":"linked"}`)
	}))
	defer worker.Close()
	token := filepath.Join(t.TempDir(), "token")
	os.WriteFile(token, []byte(strings.Repeat("t", 32)), 0600)
	panel, err := New([]Backend{{ID: "rc", URL: worker.URL, TokenFile: token}}, strings.Repeat("p", 32))
	if err != nil {
		t.Fatal(err)
	}
	h := panel.Handler()
	run := func(method, path, origin string, auth bool) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "http://localhost:8082"+path, strings.NewReader(`{"backend":"rc","source":"rocketchat","name":"team","fingerprint":"expected"}`))
		if auth {
			r.SetBasicAuth("admin", strings.Repeat("p", 32))
		}
		r.Header.Set("Origin", origin)
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-Bridge-Request", "1")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	if w := run("GET", "/api/emojis?backend=rc", "", false); w.Code != 401 {
		t.Fatal(w.Code)
	}
	if w := run("POST", "/api/emojis/import", "https://evil.example", true); w.Code != 403 {
		t.Fatal(w.Code)
	}
	if calls != 0 {
		t.Fatal("unauthorized call reached worker")
	}
	if w := run("POST", "/api/emojis/import", "http://localhost:8082", true); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	if w := run("GET", "/api/emojis?backend=unknown", "", true); w.Code != 400 {
		t.Fatal(w.Code)
	}
	if w := run("GET", "/api/emojis/image?backend=rc&source=rocketchat&name=team", "", true); w.Code != 422 || strings.Contains(w.Body.String(), "<svg") {
		t.Fatal("unsafe image proxied")
	}
}
