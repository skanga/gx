package profile

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"

	"gx/internal/jsonwire"
)

const maxHookTrustEntries = 4096

var errInvalidHookTrust = errors.New("is not a trust file gx wrote; gx runs no hook until you fix or remove it")

var (
	errHookNotRegular = errors.New("not a regular file")
	errHookWritable   = errors.New("other users can write this file")
	errHookTooLarge   = errors.New("hook file exceeds 1 MiB")
)

func trustRefusalMessage(err error) string {
	switch {
	case errors.Is(err, errInvalidHookTrust), errors.Is(err, errHookTooLarge):
		return errInvalidHookTrust.Error()
	case errors.Is(err, errHookNotRegular):
		return "this is not a regular file; gx runs no hook until you replace it with a file"
	case errors.Is(err, errHookWritable):
		return "other users can write this file; gx runs no hook until you run chmod go-w on it"
	default:
		return "could not read this file; gx runs no hook until it can"
	}
}

func emptyHookTrust() hookTrust {
	return hookTrust{Version: 1, Trusted: []json.RawMessage{}, Disabled: []disabledHook{}, Folders: []string{}, Approved: []HookApproval{}}
}

func trustDigest(value any) (string, bool) {
	text, ok := value.(string)
	if !ok || len(text) != sha256.Size*2 {
		return "", false
	}
	if _, err := hex.DecodeString(text); err != nil {
		return "", false
	}
	return strings.ToLower(text), true
}

// parseHookTrust validates the entire store before exposing an approval.
func parseHookTrust(data []byte) (hookTrust, error) {
	if !jsonwire.Valid(data) || !jsonwire.ValidWithinDepth(string(data), 10000) {
		return hookTrust{}, errInvalidHookTrust
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var doc map[string]any
	if err := dec.Decode(&doc); err != nil || doc["version"] != json.Number("1") {
		return hookTrust{}, errInvalidHookTrust
	}
	store := emptyHookTrust()
	folders := map[string]bool{}
	disabled := map[disabledHook]bool{}
	approvalIndex := map[hookSourceKey]int{}
	for _, key := range []string{"trusted", "folders", "approved", "disabled"} {
		v, present := doc[key]
		if !present {
			continue
		}
		items, ok := v.([]any)
		if !ok || len(items) > maxHookTrustEntries {
			return hookTrust{}, errInvalidHookTrust
		}
		for _, raw := range items {
			row, _ := raw.(map[string]any)
			switch key {
			case "trusted":
				digest, ok := trustDigest(row["digest"])
				_, label := row["label"].(string)
				if !ok || !label {
					return hookTrust{}, errInvalidHookTrust
				}
				if identity, exists := row["identity"]; exists {
					if _, ok := identity.(string); !ok {
						return hookTrust{}, errInvalidHookTrust
					}
				}
				if by, exists := row["by"]; exists && by != "agent" {
					return hookTrust{}, errInvalidHookTrust
				}
				row["digest"] = digest
				entry, err := json.Marshal(row)
				if err != nil {
					return hookTrust{}, err
				}
				store.Trusted = append(store.Trusted, entry)
			case "folders":
				path, ok := raw.(string)
				if !ok || path == "" {
					return hookTrust{}, errInvalidHookTrust
				}
				if !folders[path] {
					folders[path] = true
					store.Folders = append(store.Folders, path)
				}
			case "approved":
				path, _ := row["path"].(string)
				digest, ok := trustDigest(row["hooks_sha256"])
				if path == "" || !ok {
					return hookTrust{}, errInvalidHookTrust
				}
				a := HookApproval{Path: path, Digest: digest}
				if raw, exists := row["workspace"]; exists {
					workspace, ok := raw.(string)
					if !ok {
						return hookTrust{}, errInvalidHookTrust
					}
					a.Workspace = &workspace
				}
				source := a.sourceKey()
				if idx, found := approvalIndex[source]; found {
					store.Approved[idx] = a
				} else {
					approvalIndex[source] = len(store.Approved)
					store.Approved = append(store.Approved, a)
				}
			case "disabled":
				workspace, ok := row["workspace"].(string)
				id, hasID := row["id"].(string)
				if !ok || !hasID {
					return hookTrust{}, errInvalidHookTrust
				}
				h := disabledHook{workspace, id}
				if !disabled[h] {
					disabled[h] = true
					store.Disabled = append(store.Disabled, h)
				}
			}
		}
	}
	return store, nil
}
