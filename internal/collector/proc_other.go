//go:build !windows

package collector

import "os/exec"

func hideCmdWindow(_ *exec.Cmd) {}
