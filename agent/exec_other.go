//go:build !windows

package main

import (
	"context"
	"os"
	"os/exec"
)

func command(ctx context.Context, name string, args ...string) *exec.Cmd {
	return exec.CommandContext(ctx, name, args...)
}

func fileExists(p string) bool { _, err := os.Stat(p); return err == nil }
