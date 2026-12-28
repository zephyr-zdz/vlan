//go:build !linux && !darwin

package main

import (
	"context"
	"flag"
	"io"
)

func initWakeCommand(*flag.FlagSet) runner {
	return func(context.Context, []string, io.Writer) error { return errWake }
}
