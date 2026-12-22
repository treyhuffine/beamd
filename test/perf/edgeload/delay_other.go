//go:build !linux

package main

import (
	"errors"
	"time"
)

func addDelay(string, time.Duration) error { return errors.New("only works on Linux") }
