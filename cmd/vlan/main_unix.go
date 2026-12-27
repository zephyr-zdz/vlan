//go:build !windows

package main

import (
	"context"
	"os"
	"path/filepath"
	"syscall"

	"github.com/zephyr-zdz/vlan/internal/service"
)

func supervise(program func(context.Context) error) error {
	if len(os.Args) == 2 {
		switch os.Args[1] {
		case "_boot":
			return service.Boot()
		case "_supervise":
			if !service.Daemon() {
				return interactive(program)
			}
			syscall.Umask(0o077)
			log, err := openLog(filepath.Join(filepath.Dir(service.ConfigFile(service.Node)), "vlan.log"))
			if err != nil {
				return err
			}
			return interactive(func(ctx context.Context) error { return service.Supervise(ctx, log) })
		}
	}
	return interactive(program)
}

// enableEscapes reports whether a terminal understands escape sequences.
func enableEscapes(*os.File) bool { return true }
