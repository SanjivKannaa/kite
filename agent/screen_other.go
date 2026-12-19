//go:build !windows

package main

import "errors"

const screenSupported = false

func captureScreen(maxW, quality int, primary bool) ([]byte, error) {
	return nil, errors.New("screen capture is only available on Windows")
}
