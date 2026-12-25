//go:build !windows

package main

import "context"

func supervise(program func(context.Context) error) error { return interactive(program) }
