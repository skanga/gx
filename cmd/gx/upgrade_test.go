package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"testing"

	"gx/internal/profile"
	"gx/internal/upgrade"
)

func TestUpgradeRemembersChannel(t *testing.T) {
	storage := t.TempDir()
	var output bytes.Buffer
	count := 0
	execute := func(ctx context.Context, build upgrade.Build, channel string) (upgrade.Result, error) {
		count++
		if channel != "dev" {
			t.Fatalf("channel %q", channel)
		}
		return upgrade.Result{}, errors.New("fixture unavailable")
	}
	for _, args := range [][]string{{"--channel=nightly", "--json"}, {"--json", "--channel", "DEV"}, {"--json"}} {
		output.Reset()
		err := upgradeCommand(context.Background(), storage, args, &output, execute)
		var record map[string]string
		if err == nil || json.Unmarshal(output.Bytes(), &record) != nil || record["kind"] != "upgrade" {
			t.Fatal(output.String(), err)
		}
		saved, e := profile.SavedUpdateChannel(storage)
		if e != nil {
			t.Fatal(e)
		}
		if args[0] == "--channel=nightly" {
			if saved != "" || count != 0 || record["code"] != "InvalidUpgradeArgs" {
				t.Fatal(saved, count, record)
			}
		} else if saved != "dev" || record["error"] != "fixture unavailable" {
			t.Fatal(saved, record)
		}
	}
	if count != 2 {
		t.Fatal(count)
	}
}

func TestAutoUpgradeEnvironmentAndProfile(t *testing.T) {
	home := t.TempDir()
	var out bytes.Buffer
	t.Setenv("GX_AUTO_UPGRADE", "FALSE")
	for _, args := range [][]string{{"set", "auto_upgrade", "true"}, {"get", "auto_upgrade"}, {"list"}, {"get", "auto_upgrade", "--workspace"}} {
		out.Reset()
		err := configCommand(home, append(args, "--json"), &out)
		var result struct {
			Entries []configEntry
			Code    string
		}
		if e := json.Unmarshal(out.Bytes(), &result); e != nil {
			t.Fatal(e)
		}
		switch {
		case len(args) == 3 && args[2] == "--workspace":
			if err == nil || result.Code != "ConfigKeyNotSet" {
				t.Fatal(out.String(), err)
			}
		case err != nil:
			t.Fatal(err)
		case args[0] == "get":
			if len(result.Entries) != 1 || result.Entries[0].Origin != "global" || result.Entries[0].Value != true {
				t.Fatal(result)
			}
		case args[0] == "list":
			found := false
			for _, entry := range result.Entries {
				if entry.Key == profile.AutoUpgrade && entry.Variable == "GX_AUTO_UPGRADE" && entry.Value == false {
					found = true
				}
			}
			if !found {
				t.Fatal(result)
			}
		}
	}
	if !profile.AutoUpgradeDisabledByEnv() {
		t.Fatal("environment override ignored")
	}
}
