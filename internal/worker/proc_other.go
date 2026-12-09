//go:build !windows

package worker

import "os/exec"

func configureSubprocess(_ *exec.Cmd) {}
