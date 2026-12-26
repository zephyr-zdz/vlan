//go:build !darwin

package discovery

import (
	"context"
	"log/slog"

	"github.com/zephyr-zdz/vlan/internal/node"
)

// Show does nothing on this system yet. The node still tells others about its services.
func Show(context.Context, func() node.Status, *slog.Logger) {}
