package workspace

import (
	"os"
	"slices"
	"testing"

	"gx/internal/profile"
)

func TestDirectoryGroupTurnSnapshots(t *testing.T) {
	root, storage, flag, added := t.TempDir(), t.TempDir(), t.TempDir(), t.TempDir()
	var group DirectoryGroup
	launch := profile.DirectoryLaunch{Added: []string{flag}}
	open := func() *Workspace {
		w, err := group.OpenConfigured(root, "", storage, root, launch)
		if err != nil {
			t.Fatal(err)
		}
		return w
	}
	first, second := open(), open()
	old := first.AdditionalDirectories[0]
	child := second.ChildWorkspace()
	if changed, restore, err := first.ChangeDirectories(storage, "remove", old); err != nil || changed || !restore {
		t.Fatal(changed, restore, err)
	}
	if _, _, err := first.ChangeDirectories(storage, "add", added); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(second.AdditionalDirectories, []string{old}) {
		t.Fatal("running turn changed")
	}
	second.SyncDirectories()
	if !slices.Equal(second.AdditionalDirectories, first.AdditionalDirectories) || len(second.AdditionalDirectories) != 1 || second.AdditionalDirectories[0] == old {
		t.Fatal(second.AdditionalDirectories)
	}
	if !slices.Equal(child.AdditionalDirectories, []string{old}) {
		t.Fatal("child snapshot changed")
	}
	if _, _, err := second.ChangeDirectories(storage, "clear", ""); err != nil {
		t.Fatal(err)
	}
	if len(open().AdditionalDirectories) != 0 {
		t.Fatal("new instance restored removed launch flag")
	}
	if _, err := group.OpenConfigured(root, "", storage, t.TempDir(), launch); err == nil {
		t.Fatal("shared access across independent roots")
	}
	independent, err := OpenConfigured(root, "", storage, root, launch)
	if err != nil || !slices.Equal(independent.AdditionalDirectories, []string{old}) {
		t.Fatal("independent launch", err)
	}
}

func TestDirectoryGroupConcurrentEdits(t *testing.T) {
	root, storage := t.TempDir(), t.TempDir()
	var group DirectoryGroup
	var instances []*Workspace
	for range 3 {
		w, err := group.OpenConfigured(root, "", storage, root, profile.DirectoryLaunch{})
		if err != nil {
			t.Fatal(err)
		}
		instances = append(instances, w)
	}
	done := make(chan error, len(instances))
	for _, w := range instances {
		dir := t.TempDir()
		go func() { _, _, err := w.ChangeDirectories(storage, "add", dir); done <- err }()
	}
	for range instances {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	for _, w := range instances {
		w.SyncDirectories()
		if len(w.AdditionalDirectories) != len(instances) || !slices.Equal(w.AdditionalDirectories, instances[0].AdditionalDirectories) {
			t.Fatal(w.AdditionalDirectories)
		}
	}
}

func TestDirectoryGroupAvailabilityAndSuppression(t *testing.T) {
	root, storage, extra, flag := t.TempDir(), t.TempDir(), t.TempDir(), t.TempDir()
	var group DirectoryGroup
	open := func() *Workspace {
		w, err := group.OpenConfigured(root, "", storage, root, profile.DirectoryLaunch{Added: []string{flag}, SuppressSaved: true})
		if err != nil {
			t.Fatal(err)
		}
		return w
	}
	a, b := open(), open()
	if _, _, err := a.ChangeDirectories(storage, "add", extra); err != nil {
		t.Fatal(err)
	}
	b.SyncDirectories()
	if len(b.DirectoryRows) != 2 || !b.DirectoryRows[0].Saved || b.DirectoryRows[0].Active || len(b.AdditionalDirectories) != 1 {
		t.Fatal(b.DirectoryRows)
	}
	if err := os.Remove(flag); err != nil {
		t.Fatal(err)
	}
	if _, _, err := b.ChangeDirectories(storage, "add", flag); err == nil {
		t.Fatal("accepted missing directory")
	}
	a.SyncDirectories()
	if len(a.AdditionalDirectories) != 1 {
		t.Fatal("failed edit published a change")
	}
	if _, err := b.RefreshDirectories(); err != nil {
		t.Fatal(err)
	}
	a.SyncDirectories()
	if len(a.AdditionalDirectories) != 0 || a.DirectoryRows[1].Available {
		t.Fatal(a.DirectoryRows)
	}
}
