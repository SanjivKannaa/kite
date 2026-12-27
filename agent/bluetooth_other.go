//go:build !linux && !windows

package main

import (
	"context"
	"errors"
)

type noBT struct{}

func newBTBackend() btBackend { return noBT{} }

func (noBT) state(context.Context) BTState {
	return BTState{Error: "Bluetooth is not supported on this system"}
}
func (noBT) do(context.Context, string, string) error {
	return errors.New("Bluetooth is not supported on this system")
}
func (noBT) scan(context.Context) error {
	return errors.New("Bluetooth is not supported on this system")
}
