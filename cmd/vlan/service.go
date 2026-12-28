package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"os/user"
	"runtime"
	"time"

	"github.com/zephyr-zdz/vlan/internal/control"
	"github.com/zephyr-zdz/vlan/internal/coord"
	"github.com/zephyr-zdz/vlan/internal/node"
	"github.com/zephyr-zdz/vlan/internal/service"
	"github.com/zephyr-zdz/vlan/internal/wire"
)

const startTimeout = 15 * time.Second

func installService(ctx context.Context, role service.Role, config string, byUser, reboot bool, out io.Writer) error {
	if err := checkConfig(role, config); err != nil {
		return err
	}
	if byUser && role == service.Node {
		if err := checkRights(config); err != nil {
			return err
		}
	}
	if role == service.Node && (!service.Installed(role) || byUser && !service.ByUser()) {
		socket, err := serviceSocket(byUser)
		if err != nil {
			return err
		}
		if _, err := control.Status(ctx, socket); err == nil {
			return errors.New("a node is running already, probably in a terminal; stop it there with Ctrl-C first")
		}
	}
	err := service.Install(service.Options{Role: role, Config: config, User: statusUser(), ByUser: byUser})
	if err != nil && !errors.Is(err, service.ErrNotReady) {
		return err
	}
	starts := "It starts with the machine."
	if byUser && service.Daemon() {
		starts = "The built-in supervisor restarts the node on failure. Logout policies may stop it."
		if reboot {
			if cronErr := service.EnableReboot(); cronErr != nil {
				return fmt.Errorf("the supervisor started, but automatic startup failed: %w", cronErr)
			}
			starts += " Added @reboot to your crontab."
		} else {
			starts += " To request automatic startup, install again with -user -reboot."
		}
	} else if byUser {
		starts = "It starts with the machine, without a login."
		if lingerErr := service.Linger(); lingerErr != nil {
			starts = "It runs only while you are logged in, because this machine does not let you change that:\n" +
				lingerErr.Error() + "\nAn administrator can, with: sudo loginctl enable-linger " + userName()
		}
	}
	fmt.Fprintf(out, "Installed the %s service. %s\nIts configuration is now %s\n", role, starts, service.ConfigFile(role))
	if byUser {
		if _, lookErr := exec.LookPath("vlan"); lookErr != nil {
			fmt.Fprintf(out, "The program is %s. Add its directory to PATH to run it as vlan.\n", service.Program())
		}
	}
	if err != nil {
		return explainNotReady(err)
	}
	return waitForService(ctx, role, out)
}

// checkRights makes sure that a node can work without root rights.
func checkRights(path string) error {
	var config nodeConfig
	if err := loadConfig(path, &config); err != nil {
		return err
	}
	if !config.Userspace && !config.NoInterface {
		return fmt.Errorf("%s: a network interface needs root rights. Add \"userspace\": true to do without one", path)
	}
	return nil
}

// serviceSocket returns the socket of the node that runs as a service.
func serviceSocket(byUser bool) (string, error) {
	if byUser {
		return control.ListenSocket()
	}
	return control.SystemSocket()
}

func userName() string {
	if u, err := user.Current(); err == nil {
		return u.Username
	}
	return "USER"
}

func restartService(ctx context.Context, role service.Role, out io.Writer) error {
	if err := service.Restart(role, checkRestartConfig); errors.Is(err, service.ErrNotReady) {
		return explainNotReady(err)
	} else if err != nil {
		return err
	}
	fmt.Fprintf(out, "Restarted the %s service.\n", role)
	return waitForService(ctx, role, out)
}

func explainNotReady(err error) error {
	return fmt.Errorf("%w; see why with: sudo vlan logs server", err)
}

func uninstallService(role service.Role, out io.Writer) error {
	dir, err := service.Uninstall(role)
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "Removed the %s service. Its configuration and key remain in %s\n", role, dir)
	return nil
}

// checkRestartConfig runs after the manager has selected the installed service.
// Keep paths and values from the configuration out of restart diagnostics.
func checkRestartConfig(role service.Role, path string, byUser bool) error {
	info, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("not restarted: the installed %s.json is missing. Restore it and try again", role)
	}
	if err != nil || !info.Mode().IsRegular() {
		return fmt.Errorf("not restarted: check that the installed %s.json is a readable regular file", role)
	}
	if err := checkConfig(role, path); err != nil {
		return fmt.Errorf("not restarted: check the installed %s.json and its key file for errors and read permissions", role)
	}
	if byUser && checkRights(path) != nil {
		return errors.New("not restarted: check node.json. A user service needs userspace or no_interface")
	}
	return nil
}

// installedRole returns the given role or else the one that is installed.
func installedRole(args []string) (service.Role, error) {
	if role, err := givenRole(args); role != "" || err != nil {
		return role, err
	}
	node, server := service.Installed(service.Node), service.Installed(service.Server)
	switch {
	case node && server:
		return "", errors.New("both services are installed; add node or server to the command")
	case node:
		return service.Node, nil
	case server:
		return service.Server, nil
	}
	return "", errors.New("no service is installed on this machine; install one with: vlan service install")
}

// roleToInstall finds out what to install from what is given and from the files in
// the current directory.
func roleToInstall(args []string, config string) (service.Role, string, error) {
	role, err := givenRole(args)
	if err != nil {
		return "", "", err
	}
	if role == "" && config != "" {
		var fields struct {
			Server  any `json:"server"`
			Network any `json:"network"`
		}
		data, err := os.ReadFile(config)
		if err != nil {
			return "", "", err
		}
		if err := json.Unmarshal(data, &fields); err != nil {
			return "", "", fmt.Errorf("%s: %w", config, err)
		}
		if (fields.Server != nil) == (fields.Network != nil) {
			return "", "", fmt.Errorf("cannot tell what %s is for; add node or server to the command", config)
		}
		if role = service.Node; fields.Network != nil {
			role = service.Server
		}
	}
	if role == "" {
		node, server := exists(nodeFile), exists(serverFile)
		switch {
		case node && server:
			return "", "", fmt.Errorf("this directory has both %s and %s; add node or server to the command", nodeFile, serverFile)
		case node:
			role = service.Node
		case server:
			role = service.Server
		default:
			return "", "", fmt.Errorf("there is no %s or %s in this directory; change to the right directory, use -config FILE, or create one with: vlan init", nodeFile, serverFile)
		}
	}
	if config == "" {
		config = string(role) + ".json"
	}
	return role, config, nil
}

func givenRole(args []string) (service.Role, error) {
	if len(args) == 0 {
		return "", nil
	}
	if role := service.Role(args[0]); role == service.Node || role == service.Server {
		return role, nil
	}
	return "", fmt.Errorf("unknown service %q; use node or server", args[0])
}

func showLogs(ctx context.Context, role service.Role, follow bool, out io.Writer) error {
	command := service.LogCommand(role, follow)
	program := exec.CommandContext(ctx, command[0], command[1:]...)
	program.Stdout, program.Stderr = out, os.Stderr
	if err := program.Run(); err != nil && ctx.Err() == nil {
		return fmt.Errorf("cannot show the log: %w", err)
	}
	return nil
}

// checkConfig finds mistakes before a working service is replaced.
func checkConfig(role service.Role, path string) error {
	if role == service.Node {
		config := nodeConfig{Listen: ":0"}
		if err := loadConfig(path, &config); err != nil {
			return err
		}
		if _, err := listenAddress(config.Listen); err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		if err := config.check(); err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		if config.Server.Address == "" || config.Server.PublicKey == (wire.Key{}) {
			return fmt.Errorf("%s: the server needs an address and a public_key", path)
		}
		if _, _, err := node.ParseServerAddress(config.Server.Address); err != nil {
			return fmt.Errorf("%s: server.address: %w", path, err)
		}
		id, err := loadIdentity(beside(path, config.PrivateKeyFile))
		if err != nil {
			return err
		}
		return config.checkWakeIdentity(id)
	}
	config := serverConfig{Listen: ":" + defaultPort}
	if err := loadConfig(path, &config); err != nil {
		return err
	}
	if _, err := listenAddress(config.Listen); err != nil {
		return fmt.Errorf("%s: %w", path, err)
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

func waitForService(ctx context.Context, role service.Role, out io.Writer) error {
	if role == service.Server {
		fmt.Fprintln(out, "It is running.") // or there would have been an error
		return nil
	}
	socket, err := serviceSocket(service.ByUser())
	if err != nil {
		return err
	}
	var status node.Status
	for deadline := time.Now().Add(startTimeout); time.Now().Before(deadline) && ctx.Err() == nil; time.Sleep(500 * time.Millisecond) {
		if status, err = control.Status(ctx, socket); err == nil && status.Connected {
			break
		}
	}
	if err != nil {
		return errors.New("the service is installed but the node does not run; see why with: vlan logs")
	}
	fmt.Fprintln(out)
	writeStatus(out, status, statusStyle{color: useColor(out)})
	return nil
}
