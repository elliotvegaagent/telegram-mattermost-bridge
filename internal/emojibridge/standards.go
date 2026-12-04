package emojibridge

import (
	_ "embed"
	"encoding/json"

	"github.com/elliotvegaagent/telegram-mattermost-bridge/internal/model"
)

type Standard struct {
	Unicode    string   `json:"unicode"`
	Mattermost []string `json:"mattermost"`
	RocketChat []string `json:"rocketchat"`
}

//go:embed standards.json
var standardJSON []byte
var standards = func() []Standard {
	var entries []Standard
	if err := json.Unmarshal(standardJSON, &entries); err != nil {
		panic(err)
	}
	return entries
}()
var standardIndex = func() map[model.Platform]map[string]string {
	out := map[model.Platform]map[string]string{model.Mattermost: {}, model.RocketChat: {}}
	for _, item := range standards {
		for _, target := range []model.Platform{model.Mattermost, model.RocketChat} {
			from, to := item.RocketChat, item.Mattermost
			if target == model.RocketChat {
				from, to = item.Mattermost, item.RocketChat
			}
			for _, code := range to {
				out[target][code] = code
			}
			for _, code := range from {
				if _, ok := out[target][code]; !ok {
					out[target][code] = to[0]
				}
			}
		}
	}
	return out
}()

func standardName(target model.Platform, code string) string {
	if name, ok := standardIndex[target][code]; ok {
		return name
	}
	return code
}
