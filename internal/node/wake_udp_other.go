//go:build !linux && !darwin

package node

import (
	"context"

	"github.com/zephyr-zdz/vlan/internal/wire"
)

func registeredWakeWriter(Conn, context.Context, wire.Key) wakeWriter { return nil }
