package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/user"
	"runtime"
	"time"

	"github.com/zephyr-zdz/vlan/internal/control"
	"github.com/zephyr-zdz/vlan/internal/coord"
	"github.com/zephyr-zdz/vlan/internal/service"
	"github.com/zephyr-zdz/vlan/internal/wire"
)

const startTimeout = 15 * time.Second

func manageService(ctx context.Context, action string, role service.Role, config string, out io.Writer) error {
	if role != service.Node && role != service.Server {
		return fmt.Errorf("unknown service %q; use node or server", role)
	}
	if (config != "") != (action == "install") {
		return errors.New("-config is needed for install, and only for that")
	}
	switch action {
	case "install":
		if err := checkConfig(role, config); err != nil {
			return err
		}
		socket, err := control.SystemSocket()
		if err != nil {
			return err
		}
		if role == service.Node && !service.Installed(role) {
			if _, err := control.Status(ctx, socket); err == nil {
				return errors.New("a node is running already, probably in a terminal; stop it first")
			}
		}
		if err := service.Install(service.Options{Role: role, Config: config, User: statusUser()}); err != nil {
			return err
		}
		return waitForService(ctx, role, socket, out)
	case "restart":
		if err := service.Restart(role); err != nil {
			return err
		}
		socket, err := control.SystemSocket()
		if err != nil {
			return err
		}
		return waitForService(ctx, role, socket, out)
	case "uninstall":
		dir, err := service.Uninstall(role)
		if err != nil {
			return err
		}
		fmt.Fprintf(out, "The service is removed. Its configuration and key remain in %s\n", dir)
		return nil
	}
	return fmt.Errorf("unknown action %q; use install, restart or uninstall", action)
}

// checkConfig finds mistakes before a working service is replaced.
func checkConfig(role service.Role, path string) error {
	if role == service.Node {
		var config nodeConfig
		if err := loadConfig(path, &config); err != nil {
			return err
		}
		if config.Server.Address == "" || config.Server.PublicKey == (wire.Key{}) {
			return fmt.Errorf("%s: the server needs an address and a public_key", path)
		}
		_, err := loadIdentity(beside(path, config.PrivateKeyFile))
		return err
	}
	var config serverConfig
	if err := loadConfig(path, &config); err != nil {
		return err
	}
	id, err := loadIdentity(beside(path, config.PrivateKeyFile))
	if err != nil {
		return err
	}
	_, err = coord.New(id, config.coord(), slog.New(slog.DiscardHandler))
	return err
}

// statusUser is the person who installs the service and may read its status.
func statusUser() string {
	if runtime.GOOS != "windows" {
		return os.Getenv("SUDO_UID")
	}
	if u, err := user.Current(); err == nil {
		return u.Uid
	}
	return ""
}

func waitForService(ctx context.Context, role service.Role, socket string, out io.Writer) error {
	if role == service.Server {
		fmt.Fprintf(out, "The server is started and will start with the machine. For its log, %s\n", service.LogHint(role))
		return nil
	}
	var err error
	for deadline := time.Now().Add(startTimeout); time.Now().Before(deadline); time.Sleep(500 * time.Millisecond) {
		status, statusErr := control.Status(ctx, socket)
		if err = statusErr; err == nil && status.Connected {
			fmt.Fprintf(out, "The node is running as %s (%v) and will start with the machine.\n", status.Name, status.IP)
			return nil
		}
	}
	if err != nil {
		return fmt.Errorf("the service is installed but the node does not run; %s", service.LogHint(role))
	}
	fmt.Fprintf(out, "The node is running and will start with the machine, but it has not reached the server yet; %s\n", service.LogHint(role))
	return nil
}
