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
		Source json.RawMessage `json:"credential_source"`
	}
	if err := json.Unmarshal(data, &settings); err != nil || settings.Source == nil {
		return "", err
	}
	var source string
	if err := json.Unmarshal(settings.Source, &source); err != nil {
		return "", errors.New("credential_source must name a saved credential")
	}
	switch source {
	case GoogleSubscription, GeminiAPIKey, "vercel_oidc_token", "ai_gateway_api_key", "fx_login", "stored_key", "chatgpt_subscription", "grok_subscription":
		return source, nil
	default:
		return "", errors.New("unrecognized credential_source")
	}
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

// SetGatewayCredentialSource remembers a Gateway choice, or clears it on logout.
func SetGatewayCredentialSource(storage, source string) (bool, error) {
	if source != "" && !IsGatewayCredentialSource(source) {
		return false, errors.New("unrecognized Gateway credential source")
	}
	return editSettings(storage, nil, source != "", func(doc map[string]any) (bool, error) {
		old, _ := doc[CredentialSource].(string)
		if source == "" {
			if !IsGatewayCredentialSource(old) {
				return false, nil
			}
			delete(doc, CredentialSource)
		} else {
			doc[CredentialSource] = source
		}
		return old != source, nil
	})
}

func IsGatewayCredentialSource(source string) bool {
	switch source {
	case "fx_login", "stored_key", "ai_gateway_api_key", "vercel_oidc_token":
		return true
	default:
		return false
	}
}
