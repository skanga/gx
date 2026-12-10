package profile

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"gx/internal/model"
	"strings"
)

const ModelsFile = "model-preferences.json"

func modelPreferences(root string) (map[string]string, error) {
	path := filepath.Join(root, ModelsFile)
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return map[string]string{}, nil
	}
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > 1<<20 {
		return nil, fmt.Errorf("invalid model preferences in %s", path)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var ids map[string]string
	if err := json.Unmarshal(data, &ids); err != nil || ids == nil {
		return nil, fmt.Errorf("invalid model preferences in %s", path)
	}
	return ids, nil
}

type ModelSetting struct{ Key, Value string }

type ModelSettings []ModelSetting

func (fields ModelSettings) Value(key string) string {
	for _, field := range fields {
		if field.Key == key {
			return field.Value
		}
	}
	return ""
}

// ReadModelSettings reads only the profile. Project files cannot choose which
// provider receives the conversation. Keep file order for gx config get models.
func ReadModelSettings(root string) (ModelSettings, error) {
	data, err := SettingsJSON(root)
	if err != nil || data == nil {
		return nil, err
	}
	if !json.Valid(data) {
		return nil, errors.New("invalid profile settings")
	}
	members, err := modMembers(data)
	if err != nil {
		return nil, fmt.Errorf("invalid profile settings: %w", err)
	}
	var fields ModelSettings
	readModel := func(key string, raw json.RawMessage) error {
		var id string
		if json.Unmarshal(raw, &id) != nil || !model.ValidModelID(id) {
			return fmt.Errorf("invalid model in profile setting %s", key)
		}
		fields = append(fields, ModelSetting{key, id})
		return nil
	}
	for _, m := range members {
		switch m.name {
		case "provider":
			var name string
			if json.Unmarshal(m.raw, &name) != nil || !ValidProviderName(name) {
				return nil, errors.New("invalid provider in profile settings")
			}
			fields = append(fields, ModelSetting{m.name, name})
		case "model", "codex_model", "grok_model":
			if err := readModel(m.name, m.raw); err != nil {
				return nil, err
			}
		case "models":
			models, err := modMembers(m.raw)
			if err != nil {
				return nil, errors.New("models must be an object containing provider model names")
			}
			for _, entry := range models {
				if !ValidProviderName(entry.name) {
					return nil, errors.New("invalid provider in models setting")
				}
				if err := readModel("models."+entry.name, entry.raw); err != nil {
					return nil, err
				}
			}
		}
	}
	return fields, nil
}

func canonicalProvider(name string) string {
	switch lower := strings.ToLower(name); lower {
	case "codex", "gateway", "grok", "google":
		return lower
	}
	return name
}

func ValidProviderName(name string) bool { return len(name) <= 64 && providerID.MatchString(name) }

func legacyModelKey(name string) string {
	switch name {
	case "gateway":
		return "model"
	case "codex", "grok":
		return name + "_model"
	}
	return ""
}

func Model(root, connection string) (string, error) {
	fields, err := ReadModelSettings(root)
	if err != nil {
		return "", err
	}
	name, _, _ := strings.Cut(connection, ":")
	for i := len(fields) - 1; i >= 0; i-- {
		k, ok := strings.CutPrefix(fields[i].Key, "models.")
		if ok && canonicalProvider(k) == name {
			return fields[i].Value, nil
		}
	}
	if id := fields.Value(legacyModelKey(name)); id != "" {
		return id, nil
	}
	ids, err := modelPreferences(root)
	return ids[connection], err
}

func SaveModel(root, connection, id string) error {
	return SaveModelWithEffort(root, connection, id, "")
}

// SaveModelWithEffort commits a picker selection in one settings write.
// An empty effort leaves the existing preference in place.
func SaveModelWithEffort(root, connection, id, effort string) error {
	return SaveModelSelection(root, connection, id, effort, nil)
}

func SaveModelSelection(root, connection, id, effort string, fast *bool) error {
	if effort != "" {
		var err error
		effort, err = model.ParseEffort(effort)
		if err != nil {
			return err
		}
	}
	return saveModelChoice(root, connection, id, modelChoiceOptions{effort: effort, fast: fast})
}

type modelChoiceOptions struct {
	protocol, source, effort string
	fast                     *bool
}

func SelectProvider(root, protocol, connection, id string) error {
	return saveModelChoice(root, connection, id, modelChoiceOptions{protocol: protocol})
}

// SelectGatewaySource commits the provider, model and credential choice together.
func SelectGatewaySource(root, connection, id, source string) error {
	if !IsGatewayCredentialSource(source) {
		return errors.New("unrecognized Gateway credential source")
	}
	return saveModelChoice(root, connection, id, modelChoiceOptions{protocol: "gateway", source: source})
}

func SelectedProvider(root string) (string, error) {
	fields, err := ReadModelSettings(root)
	if err != nil {
		return "", err
	}
	if name := fields.Value("provider"); name != "" {
		return canonicalProvider(name), nil
	}
	ids, err := modelPreferences(root)
	return ids["provider"], err
}

func saveModelChoice(root, connection, id string, opts modelChoiceOptions) error {
	name, _, _ := strings.Cut(connection, ":")
	if !ValidProviderName(name) || !model.ValidModelID(id) || opts.protocol != "" && opts.protocol != name {
		return errors.New("invalid provider or model selection")
	}
	_, err := editSettings(root, nil, true, func(doc map[string]any) (bool, error) {
		models, ok := doc["models"].(map[string]any)
		if _, exists := doc["models"]; exists && !ok {
			return false, errors.New("models must be an object containing provider model names")
		}
		if models == nil {
			models = make(map[string]any)
			doc["models"] = models
		}
		changed := models[name] != id
		if opts.fast != nil {
			changed = removeWorkspaceOverrides("fast_mode", doc) || changed
			changed = removeWorkspaceOverrides("fast_mode_model_bound", doc) || changed
			changed = changed || doc["fast_mode"] != *opts.fast || doc["fast_mode_model_bound"] != true
			doc["fast_mode"], doc["fast_mode_model_bound"] = *opts.fast, true
		} else {
			changed = clearFastBindings(doc, true) || changed
		}
		models[name] = id
		if opts.protocol != "" && doc["provider"] != opts.protocol {
			doc["provider"] = opts.protocol
			changed = true
		}
		if opts.source != "" && doc[CredentialSource] != opts.source {
			doc[CredentialSource] = opts.source
			changed = true
		}
		if opts.effort != "" && doc["effort"] != opts.effort {
			doc["effort"] = opts.effort
			changed = true
		}
		if key := legacyModelKey(name); key != "" {
			if _, ok := doc[key]; ok {
				delete(doc, key)
				changed = true
			}
		}
		return changed, nil
	})
	return err
}
