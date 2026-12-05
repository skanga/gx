//go:build !linux && !darwin

package workspace

func processActivity(int) (shellActivity, bool) { return shellActivity{}, false }
