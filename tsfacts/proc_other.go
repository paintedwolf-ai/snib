//go:build !unix

package tsfacts

import "os/exec"

func configureProcessGroup(_ *exec.Cmd) {}
