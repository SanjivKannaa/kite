//go:build !linux && !windows

package main

import "context"

type otherPlatform struct{}

func newPlatform(cfg *Config) platform                          { return otherPlatform{} }
func (otherPlatform) extras(ctx context.Context) platformExtras { return platformExtras{} }
