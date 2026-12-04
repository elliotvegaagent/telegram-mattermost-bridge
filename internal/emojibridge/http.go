package emojibridge

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/elliotvegaagent/telegram-mattermost-bridge/internal/model"
)

// Handler is mounted behind the worker's existing bearer authentication.
func (s *Service) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /control/emojis", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 55*time.Second)
		defer cancel()
		result, err := s.Catalog(ctx)
		respond(w, result, err)
	})
	mux.HandleFunc("GET /control/emojis/image", func(w http.ResponseWriter, r *http.Request) {
		data, mime, err := s.Preview(r.Context(), model.Platform(r.URL.Query().Get("source")), r.URL.Query().Get("name"))
		if err != nil {
			respond(w, nil, err)
			return
		}
		w.Header().Set("Content-Type", mime)
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Cache-Control", "no-store")
		w.Write(data)
	})
	for _, action := range []string{"plan", "import"} {
		mux.HandleFunc("POST /control/emojis/"+action, func(w http.ResponseWriter, r *http.Request) {
			r.Body = http.MaxBytesReader(w, r.Body, 4096)
			var req Request
			d := json.NewDecoder(r.Body)
			d.DisallowUnknownFields()
			if d.Decode(&req) != nil {
				respond(w, nil, errors.New("invalid request"))
				return
			}
			ctx, cancel := context.WithTimeout(r.Context(), 55*time.Second)
			defer cancel()
			var p Plan
			var err error
			if action == "import" {
				p, err = s.Import(ctx, req)
			} else {
				p, err = s.Plan(ctx, req)
			}
			respond(w, p, err)
		})
	}
	return mux
}
func respond(w http.ResponseWriter, result any, err error) {
	status := 200
	if err != nil {
		status = 422
		msg := "Операция не выполнена. Обновите каталог и предпросмотр; поддерживаются PNG/JPEG и GIF до 128×128, не более 1 МиБ."
		switch err.Error() {
		case "custom code is a reserved legacy alias":
			status = 409
			msg = "Этот код зарезервирован для стандартной реакции (thumbsup/thumbsdown). Задайте пользовательскому эмодзи уникальное имя перед импортом."
		case "emoji changed; preview again before importing":
			status = 409
			msg = "Каталог изменился. Откройте предпросмотр заново перед импортом."
		case "emoji already has a different mapping":
			status = 409
			msg = "Для этого кода уже сохранено другое соответствие. Оно не было перезаписано."
		case "reserved import name is already occupied":
			status = 409
			msg = "Имя для импорта занято другой картинкой. Существующий эмодзи не изменён."
		case "created emoji not visible yet; retry import":
			status = 409
			msg = "Загрузка завершена, но каталог ещё не обновился. Повторите импорт позже; лишняя копия не создастся."
		case "uploaded emoji differs from preview; mapping remains pending":
			status = 409
			msg = "Сервер изменил изображение при загрузке. Соответствие оставлено неактивным до проверки."
		}
		var upstream *APIError
		if errors.As(err, &upstream) {
			if upstream.Status == 401 || upstream.Status == 403 {
				status = 403
				msg = "Недостаточно прав у технической учётки " + string(upstream.Platform) + ". Для импорта в Rocket.Chat требуется manage-emoji; в Mattermost — разрешение создавать пользовательские эмодзи."
			} else {
				status = 502
				msg = "API эмодзи временно недоступен. Повторите операцию позже."
			}
		}
		result = map[string]string{"error": msg}
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(result)
}
