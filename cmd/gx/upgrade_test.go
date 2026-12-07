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
