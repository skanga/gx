// Package subprocess configures cancellation for a child process tree.
package subprocess

import "os/exec"

// JavaScript hosts cannot start operating system processes with os/exec.
func Configure(*exec.Cmd) {}
