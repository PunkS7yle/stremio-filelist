//go:build !windows

package main

import (
	"context"
	"errors"
)

func runMain(args []string) error { return run(context.Background(), args) }

func serviceCommand([]string) error {
	return errors.New("the service command is only available on Windows")
}
