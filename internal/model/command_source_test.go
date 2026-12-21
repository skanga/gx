package model

import "testing"

func TestWorkspaceCommandDisplay(t *testing.T) {
	for command, want := range map[string]string{
		"cd . && printf first":              "printf first",
		"cd . &&":                           "cd . &&",
		"cd /repo/sub && pwd":               "cd ./sub && pwd",
		"cd /repo-backup && pwd":            "cd /repo-backup && pwd",
		"cat '/repo/my file' /other/repo/x": "cat './my file' /other/repo/x",
		"cat /repo/a\n   /repo/b":           "cat ./a ./b",
	} {
		if got := CommandSourceText(command, "/repo/"); got != want {
			t.Errorf("%q: %q", command, got)
		}
	}
	if got := WorkspacePathText("cd . && echo /repo\n  /repo/dir", "/repo"); got != "cd . && echo .\n  ./dir" {
		t.Fatal(got)
	}
	if got := WorkspacePathText("/usr/bin", "/"); got != "/usr/bin" {
		t.Fatal(got)
	}
}
