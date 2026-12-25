//go:build !windows

package main

import (
	"context"
	"os"
)

func supervise(program func(context.Context) error) error { return interactive(program) }

// enableEscapes reports whether a terminal understands escape sequences.
func enableEscapes(*os.File) bool { return true }
