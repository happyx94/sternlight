// Command sternlight is a command line tool for the Frigate NVR HTTP API.
package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"github.com/happyx94/sternlight/internal/cli"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := cli.Run(ctx, os.Args[1:], cli.Env{
		Stdin:  os.Stdin,
		Stdout: os.Stdout,
		Stderr: os.Stderr,
		Getenv: os.Getenv,
	})
	stop()
	os.Exit(code)
}
