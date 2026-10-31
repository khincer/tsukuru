package nodeapp

import (
	"context"
	"io"
)

// run is the test-only shape the moved tests were written against: one Node on the given
// stderr and stdin, with today's defaults.
func run(ctx context.Context, stderr io.Writer, stdin io.Reader) int {
	return Run(ctx, Options{Stderr: stderr, Stdin: stdin})
}
