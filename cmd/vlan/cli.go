package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"

	"github.com/zephyr-zdz/vlan/internal/service"
)

// command is one command of the program. Its name can have two words.
type command struct {
	name    string
	args    string // as shown in the help
	maxArgs int
	summary string
	details string
	// setup defines the flags and returns what runs after they are parsed.
	setup func(*flag.FlagSet) runner
}

type runner func(ctx context.Context, args []string, out io.Writer) error

// group is a part of the overview.
type group struct {
	title    string
	commands []command
}

func groups() []group {
	return []group{
		{"See what is going on", []command{
			{name: "status", summary: "show this device and its connections", setup: statusCommand,
				details: "Works without administrator rights for the user who installed or started the node."},
			{name: "doctor", args: "DEVICE | --offline-readiness", maxArgs: 1, summary: "find out why a device or one of its services cannot be reached", setup: doctorCommand,
				details: "DEVICE is the name or the virtual IP of another device. This changes nothing, and\n" +
					"connects to the device only if -tcp names a port. With --offline-readiness, omit DEVICE\n" +
					"and -tcp to inspect local memory and saved membership without network probes."},
			{name: "netcheck", summary: "show the public address, NAT, UPnP and country of this device", setup: netcheckCommand,
				details: "Asks servers of Cloudflare how they see this device, and the local network for a router\n" +
					"with UPnP. It changes nothing and needs no running node."},
			{name: "nc", args: "DEVICE PORT", maxArgs: 2, summary: "connect input and output to a TCP port of a device", setup: ncCommand,
				details: "This is for a node with \"userspace\", whose devices other programs cannot reach by\n" +
					"themselves, but it works with every node. For SSH, add this to ~/.ssh/config:\n\n" +
					"  Host *.vlan\n      ProxyCommand vlan nc %h %p"},
			{name: "logs", args: "[node|server]", maxArgs: 1, summary: "show the log of the background service", setup: logsCommand},
		}},
		{"Set up", []command{
			{name: "init server", summary: "create the key and configuration of the server, on the VPS", setup: initServerCommand,
				details: "Creates server.key and server.json in the current directory. It never overwrites files."},
			{name: "init node", args: "SERVER-KEY@ADDRESS", maxArgs: 1, summary: "create the key and configuration of this device", setup: initNodeCommand,
				details: "Creates node.key and node.json in the current directory. It never overwrites files.\n" +
					"\"vlan init server\" prints the key of the server. ADDRESS is the name or IP address of\n" +
					"the VPS, with :PORT if that is not " + defaultPort + ".\n" +
					"With -relay-only, have the server operator approve the key before running vlan node.\n" +
					"This device only forwards between members. It cannot also use -userspace."},
			{name: "init wake-helper", summary: "reserve local helper state once on Linux", setup: initWakeCommand,
				details: "For the owner of the installed node with wake_helper configured. No path options.\n" +
					"Never resets an existing slot. This does not enable wake requests or delivery."},
			{name: "wake", args: "ALIAS | -audit", maxArgs: 1, setup: wakeCommand,
				summary: "request a named wake as the Linux requester owner",
				details: "Example: vlan wake desktop. Requires a running Linux requester started with -wake.\n" +
					"Exit 0 for a confirmed helper write or a successful audit read. No result proves boot."},
			{name: "relay init", summary: "initialize the configured local relay budget once", setup: initBudgetCommand,
				details: "Set relay_budget.network and relay_budget.bytes_per_utc_hour first (minimum 2132).\n" +
					"Run as the node owner in the same private state directory. Never overwrites a ledger."},
			{name: "relay pause", args: "DURATION", maxArgs: 1, summary: "pause forwarding for 1s to 24h", setup: pauseCommand, details: pauseDetails},
			{name: "relay resume", summary: "clear a local pause without resetting the budget", setup: resumeCommand, details: pauseDetails},
			{name: "service install", args: "[node|server]", maxArgs: 1, summary: "run in the background and start with the machine", setup: installCommand,
				details: "Uses node.json or server.json in the current directory unless -config names a file.\n" +
					"Run it again to update the program or to replace the configuration.\n" +
					"With -user it needs no sudo. The node then has no network interface, so node.json needs\n" +
					"\"userspace\": true or \"no_interface\": true. Without user systemd, a supervisor\n" +
					"restarts the node on failure. Use -reboot to also request a crontab entry in that case."},
			{name: "update", summary: "install the newest version", setup: updateCommand,
				details: "Downloads the program that was published last, checks it and restarts the services of\n" +
					"this machine with it. Configuration and keys stay as they are.\n" +
					"If Homebrew has installed this program, it takes the version of Homebrew instead of\n" +
					"downloading one. Run first: brew upgrade vlan"},
			{name: "service restart", args: "[node|server]", maxArgs: 1, summary: "restart it, for example after a change", setup: restartCommand},
			{name: "service uninstall", args: "[node|server]", maxArgs: 1, summary: "stop it for good; keeps configuration and key", setup: uninstallCommand},
		}},
		{"Manage the devices, on the VPS", []command{
			{name: "member status", summary: "show live membership confirmations on the VPS", setup: memberStatusCommand,
				details: "Use sudo for the installed Linux server. Slots follow the loaded configuration order.\n" +
					"Applied means a recent report of the compact list and removals. Offline enforcement is unknown."},
			{name: "member list", summary: "list the devices of the virtual LAN", setup: memberListCommand, details: memberDetails},
			{name: "member add", args: "NAME PUBLIC-KEY [IP]", maxArgs: 3, summary: "let a device in; picks a free IP by default", setup: memberAddCommand, details: memberDetails},
			{name: "member rename", args: "OLD NEW", maxArgs: 2, summary: "rename a device and keep its key and IP", setup: memberRenameCommand, details: memberDetails},
			{name: "member remove", args: "NAME", maxArgs: 1, summary: "remove a device", setup: memberRemoveCommand, details: memberDetails},
		}},
		{"Run in this terminal", []command{
			{name: "gateway", summary: "run one restricted virtual TCP gateway until Ctrl-C", setup: gatewayCommand,
				details: "Requires an explicit gateway file and server policy. See docs/service-gateway.md."},
			{name: "node", summary: "run a node until Ctrl-C", setup: func(f *flag.FlagSet) runner { return runCommand(f, service.Node) },
				details: "Needs administrator rights, to create the network interface, unless node.json has\n" +
					"\"userspace\": true or \"no_interface\": true."},
			{name: "server", summary: "run the server until Ctrl-C", setup: func(f *flag.FlagSet) runner { return runCommand(f, service.Server) }},
		}},
		{"Other", []command{
			{name: "pubkey", summary: "print the public key of a private key file", setup: pubkeyCommand},
			{name: "keygen", summary: "create a private key and print its public key", setup: keygenCommand},
			{name: "version", summary: "print the version of this program", setup: versionCommand},
		}},
	}
}

func commands() []command {
	var all []command
	for _, g := range groups() {
		all = append(all, g.commands...)
	}
	return all
}

func run(ctx context.Context, args []string, out io.Writer) error {
	if len(args) > 0 && (args[0] == "help" || isHelp(args[0])) {
		args = args[1:]
		if len(args) > 0 {
			return showHelp(args, out)
		}
	}
	if len(args) == 0 {
		return overview(out)
	}
	if args[0] == "--version" || args[0] == "-version" {
		args = []string{"version"}
	}
	c, rest, err := find(args)
	if err != nil {
		return err
	}
	if c == nil {
		return showHelp(args[:1], out) // the first word of a command with two
	}
	flags := flag.NewFlagSet(c.name, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	runner := c.setup(flags)
	positional, err := parse(flags, rest)
	if errors.Is(err, flag.ErrHelp) {
		return commandHelp(*c, out)
	}
	if err == nil && len(positional) > c.maxArgs {
		err = fmt.Errorf("unexpected argument %q", positional[c.maxArgs])
	}
	if c.name == "wake" && err != nil {
		return errWakeArgs
	}
	if c.name == "init wake-helper" && err != nil {
		return errors.New("invalid helper initialization arguments, see vlan help init wake-helper")
	}
	if c.name == "gateway" && err != nil {
		return errors.New("invalid gateway arguments, see vlan help gateway")
	}
	// A missing flag value could consume --offline-readiness. Never fall
	// through to a live examination or echo argument values in this mode.
	if c.name == "doctor" {
		for _, arg := range rest {
			name, _, _ := strings.Cut(strings.TrimLeft(arg, "-"), "=")
			if name == "offline-readiness" && strings.HasPrefix(arg, "-") && (err != nil || flags.Lookup(name).Value.String() != "true") {
				return errors.New("invalid offline readiness arguments, see vlan help doctor")
			}
		}
	}
	if err != nil {
		return fmt.Errorf("%w\nSee: vlan help %s", err, c.name)
	}
	return runner(ctx, positional, out)
}

func isHelp(arg string) bool { return arg == "-h" || arg == "-help" || arg == "--help" }

// parse accepts flags before, between and after the arguments.
func parse(flags *flag.FlagSet, args []string) ([]string, error) {
	var positional []string
	for {
		if err := flags.Parse(args); err != nil {
			return nil, err
		}
		if flags.NArg() == 0 {
			return positional, nil
		}
		positional = append(positional, flags.Arg(0))
		args = flags.Args()[1:]
	}
}

// find returns the command and the arguments after its name. The command is nil if
// only the first of two words is given.
func find(args []string) (*command, []string, error) {
	var second []string // possible second words
	for _, c := range commands() {
		first, last, two := strings.Cut(c.name, " ")
		if first != args[0] {
			continue
		}
		if !two {
			return &c, args[1:], nil
		}
		if len(args) > 1 && args[1] == last {
			return &c, args[2:], nil
		}
		second = append(second, last)
	}
	switch {
	case second == nil:
		var names []string
		for _, c := range commands() {
			first, _, _ := strings.Cut(c.name, " ")
			names = append(names, first)
		}
		return nil, nil, unknown(args[0], "", names, "vlan help")
	case len(args) > 1 && !isHelp(args[1]):
		return nil, nil, unknown(args[1], args[0]+" ", second, "vlan help "+args[0])
	}
	return nil, nil, nil
}

func unknown(word, prefix string, names []string, help string) error {
	hint := ""
	best := 3 // more differences are no typo
	for _, name := range names {
		if d := distance(word, name); d < best {
			best, hint = d, fmt.Sprintf(" Did you mean \"vlan %s%s\"?", prefix, name)
		}
	}
	return fmt.Errorf("unknown command %q.%s\nSee: %s", prefix+word, hint, help)
}

// distance counts the insertions, deletions and replacements between two words.
func distance(a, b string) int {
	row := make([]int, len(b)+1)
	for j := range row {
		row[j] = j
	}
	for i := range len(a) {
		diagonal := row[0]
		row[0] = i + 1
		for j := range len(b) {
			cost := diagonal
			if a[i] != b[j] {
				cost++
			}
			diagonal = row[j+1]
			row[j+1] = min(cost, row[j]+1, row[j+1]+1)
		}
	}
	return row[len(b)]
}

func overview(out io.Writer) error {
	fmt.Fprint(out, "vlan connects your own devices in a virtual LAN.\n\nUsage: vlan COMMAND\n")
	for _, g := range groups() {
		fmt.Fprintf(out, "\n%s:\n", g.title)
		for _, c := range g.commands {
			fmt.Fprintf(out, "  %-19s%s\n", c.name, c.summary)
		}
	}
	_, err := fmt.Fprint(out, "\nDetails and options of a command: vlan help COMMAND\n")
	return err
}

func showHelp(args []string, out io.Writer) error {
	c, _, err := find(args)
	if err != nil {
		return err
	}
	if c != nil {
		return commandHelp(*c, out)
	}
	fmt.Fprintf(out, "Usage: vlan %s COMMAND\n\n", args[0])
	for _, c := range commands() {
		if strings.HasPrefix(c.name, args[0]+" ") {
			fmt.Fprintf(out, "  %-40s%s\n", strings.TrimSpace(c.name+" "+c.args), c.summary)
		}
	}
	return nil
}

func commandHelp(c command, out io.Writer) error {
	flags := flag.NewFlagSet(c.name, flag.ContinueOnError)
	c.setup(flags)
	var options strings.Builder
	flags.VisitAll(func(f *flag.Flag) {
		value, usage := flag.UnquoteUsage(f)
		if usage != "" { // flags without a description are for services
			fmt.Fprintf(&options, "  %-19s%s\n", strings.TrimSpace("-"+f.Name+" "+value), usage)
		}
	})
	line := strings.TrimSpace("vlan " + c.name + " " + c.args)
	if options.Len() > 0 {
		line += " [options]"
	}
	fmt.Fprintf(out, "Usage: %s\n\n%s%s.\n", line, strings.ToUpper(c.summary[:1]), c.summary[1:])
	if c.details != "" {
		fmt.Fprintf(out, "\n%s\n", c.details)
	}
	if options.Len() > 0 {
		fmt.Fprintf(out, "\nOptions:\n%s", &options)
	}
	return nil
}

func runCommand(flags *flag.FlagSet, role service.Role) runner {
	config := flags.String("config", string(role)+".json", "configuration `FILE` (default: "+string(role)+".json)")
	wake := flags.Bool("wake", false, "opt in to configured Linux wake rules (see docs/wake-helper.md)")
	verbose := flags.Bool("v", false, "log more details")
	logTo := flags.String("log", "", "log to `FILE` instead of the terminal")
	socketUser := -1
	var protocols *[]string
	if role == service.Node {
		protocols = routerFlag(flags)
		if uid, err := strconv.Atoi(os.Getenv("SUDO_UID")); err == nil {
			socketUser = uid
		}
		flags.IntVar(&socketUser, "socket-user", socketUser, "")
	}
	return func(ctx context.Context, _ []string, _ io.Writer) error {
		if !exists(*config) {
			return fmt.Errorf("there is no file %s; change to its directory, use -config FILE, or create it with: vlan init %s", *config, role)
		}
		options := &slog.HandlerOptions{Level: slog.LevelInfo}
		if *verbose {
			options.Level = slog.LevelDebug
		}
		var target io.Writer = os.Stderr
		if *logTo != "" {
			file, err := openLog(*logTo)
			if err != nil {
				return err
			}
			target = file
		} else if os.Getenv("JOURNAL_STREAM") != "" && !isTerminal(os.Stderr) {
			// The journal of systemd adds the time itself.
			options.ReplaceAttr = func(groups []string, a slog.Attr) slog.Attr {
				if len(groups) == 0 && a.Key == slog.TimeKey {
					return slog.Attr{}
				}
				return a
			}
		}
		log := slog.New(slog.NewTextHandler(target, options))
		var err error
		var platform wakePlatform
		if *wake {
			platform = nativeWake()
			if !platform.trusted(*config, string(role)) {
				log.Warn("wake unavailable: requires a supported private installation")
				platform = wakePlatform{}
			}
		}
		if role == service.Server {
			err = runConfiguredServer(ctx, *config, log, platform.owner != nil)
		} else {
			err = runNodeWithProtocols(ctx, *config, socketUser, log, *protocols, platform)
		}
		if err != nil && *logTo != "" {
			log.Error("stopped", "err", err)
		}
		return err
	}
}

func logsCommand(flags *flag.FlagSet) runner {
	follow := flags.Bool("f", false, "keep showing new lines until Ctrl-C")
	return func(ctx context.Context, args []string, out io.Writer) error {
		role, err := installedRole(args)
		if err != nil {
			return err
		}
		return showLogs(ctx, role, *follow, out)
	}
}

func installCommand(flags *flag.FlagSet) runner {
	config := flags.String("config", "", "configuration `FILE` to install")
	reboot := flags.Bool("reboot", false, "with -user and no user systemd, add a crontab @reboot entry")
	byUser := flags.Bool("user", false, "install a node for this user only, without root rights (Linux)")
	return func(ctx context.Context, args []string, out io.Writer) error {
		role, path, err := roleToInstall(args, *config)
		if err != nil {
			return err
		}
		if *reboot && (!*byUser || role != service.Node) {
			return errors.New("-reboot requires a user node (-user)")
		}
		return installService(ctx, role, path, *byUser, *reboot, out)
	}
}

func restartCommand(*flag.FlagSet) runner {
	return func(ctx context.Context, args []string, out io.Writer) error {
		role, err := installedRole(args)
		if err != nil {
			return err
		}
		return restartService(ctx, role, out)
	}
}

func uninstallCommand(*flag.FlagSet) runner {
	return func(_ context.Context, args []string, out io.Writer) error {
		role, err := installedRole(args)
		if err != nil {
			return err
		}
		return uninstallService(role, out)
	}
}

func keygenCommand(flags *flag.FlagSet) runner {
	file := flags.String("out", "", "`FILE` to create (required)")
	return func(_ context.Context, _ []string, out io.Writer) error {
		if *file == "" {
			return errors.New("add the file to create, for example: vlan keygen -out node.key")
		}
		return keygen(*file, out)
	}
}

func pubkeyCommand(flags *flag.FlagSet) runner {
	file := flags.String("key", "", "private key `FILE` (required)")
	return func(_ context.Context, _ []string, out io.Writer) error {
		if *file == "" {
			return errors.New("add the private key file, for example: vlan pubkey -key node.key")
		}
		id, err := loadIdentity(*file)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(out, id.Public())
		return err
	}
}

func versionCommand(*flag.FlagSet) runner {
	return func(_ context.Context, _ []string, out io.Writer) error {
		revision, date, changed := "unknown", "", ""
		if info, ok := debug.ReadBuildInfo(); ok {
			for _, s := range info.Settings {
				switch s.Key {
				case "vcs.revision":
					revision = s.Value[:min(len(s.Value), 12)]
				case "vcs.time":
					date = " of " + s.Value
				case "vcs.modified":
					if s.Value == "true" {
						changed = " with changes"
					}
				}
			}
		}
		_, err := fmt.Fprintf(out, "vlan %s, commit %s%s%s, %s, %s/%s\n", version(), revision, date, changed, runtime.Version(), runtime.GOOS, runtime.GOARCH)
		return err
	}
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return !errors.Is(err, os.ErrNotExist)
}

func isTerminal(file *os.File) bool {
	info, err := file.Stat()
	return err == nil && info.Mode()&os.ModeCharDevice != 0
}
