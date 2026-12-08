package profile

import (
	"encoding/json"
	"errors"
)

const CredentialSource = "credential_source"
const GeminiAPIKey = "gemini_api_key"
const GoogleSubscription = "google_subscription"

func SavedCredentialSource(storage string) (string, error) {
	data, err := SettingsJSON(storage)
	if err != nil || data == nil {
		return "", err
	}
	var settings struct {
		Source string `json:"credential_source"`
	}
	err = json.Unmarshal(data, &settings)
	return settings.Source, err
}

func SetGoogleCredentialSource(storage, source string) (bool, error) {
	if source != "" && source != GeminiAPIKey && source != GoogleSubscription {
		return false, errors.New("credential_source must be gemini_api_key or google_subscription")
	}
	return editSettings(storage, nil, source != "", func(doc map[string]any) (bool, error) {
		old, exists := doc[CredentialSource]
		if source == "" {
			if old != GeminiAPIKey && old != GoogleSubscription {
				return false, nil
			}
			delete(doc, CredentialSource)
			return true, nil
		}
		doc[CredentialSource] = source
		return !exists || old != source, nil
	})
}
