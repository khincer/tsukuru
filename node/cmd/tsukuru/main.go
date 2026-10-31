// Command tsukuru is the Node: it wires signals and the standard streams around
// nodeapp.Run and exits with its code.
package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"tsukuru/node/nodeapp"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := nodeapp.Run(ctx, nodeapp.Options{Stderr: os.Stderr, Stdin: os.Stdin})
	stop()
	os.Exit(code)
}
