//go:build !unix

package thirdparty

import "os/exec"

// killProcessGroup is a no-op outside unix: cancellation kills only the
// started process (exec.CommandContext's default).
func killProcessGroup(cmd *exec.Cmd) {}
