//go:build !windows

package note

import "os/exec"

func hideCmdWindow(_ *exec.Cmd) {}
