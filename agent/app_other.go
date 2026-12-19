//go:build !windows

package main

import (
	"context"
	"log"
	"os"
	"os/signal"
	"syscall"
)

func setupLogging(string)             { log.SetFlags(log.LstdFlags) }
func showError(string)                {}
func alreadyRunning(addr string) bool { return false }
func beforeServe(*Config, bool) bool  { return false }

func runApp(ctx context.Context, cfg *Config, cfgPath string, created bool) {
	ch := make(chan os.Signal, 1)
	signal.Notify(ch, syscall.SIGINT, syscall.SIGTERM)
	<-ch
	logf("stopping")
}
