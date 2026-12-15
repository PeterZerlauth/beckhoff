// Command adsutil is the command-line face of AdsUtil: it edits the AMS
// route table of a router settings file (the same schema the official
// TcpRouter reads), discovers routers and targets on the local network and
// probes route targets. Every command writes plain tab-separated lines to
// stdout and errors to stderr, so it composes in scripts; the exit code is
// 0 on success, 1 on failure and 2 on usage errors.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/PeterZerlauth/beckhoff/adsutility"
	"github.com/PeterZerlauth/beckhoff/ams"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

// run executes one CLI invocation and returns the process exit code.
func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		usage(stderr)
		return 2
	}
	command, rest := args[0], args[1:]
	var err error
	switch command {
	case "discover":
		err = runDiscover(rest, stdout)
	case "list":
		err = runList(rest, stdout)
	case "add":
		err = runAdd(rest, stdout)
	case "edit":
		err = runEdit(rest, stdout)
	case "remove":
		err = runRemove(rest, stdout)
	case "probe":
		err = runProbe(rest, stdout)
	case "help", "-h", "--help":
		usage(stdout)
		return 0
	default:
		fmt.Fprintf(stderr, "adsutil: unknown command %q\n\n", command)
		usage(stderr)
		return 2
	}
	if err != nil {
		fmt.Fprintf(stderr, "adsutil: %v\n", err)
		return 1
	}
	return 0
}

func usage(w io.Writer) {
	fmt.Fprint(w, `adsutil — AMS route manager (command-line face of AdsUtil)

Usage:
  adsutil <command> [flags] [arguments]

Commands:
  discover   search the local network for AMS routers and targets
  list       list the routes of the settings file
  add        add a route: adsutil add [-flags] <name> <address> <netid>
  edit       edit a route; flags that are not given stay unchanged
  remove     remove a route: adsutil remove [-file f] <name>
  probe      probe route targets: adsutil probe [-flags] <host>...
             (without hosts, every route target of the settings file)

Flags precede positional arguments. Run "adsutil <command> -h" for the
flags of a command.
`)
}

// runDiscover searches the local network for AMS targets.
func runDiscover(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("discover", flag.ContinueOnError)
	address := fs.String("address", "", "discovery endpoint host:port (default: IPv4 broadcast)")
	timeout := fs.Duration("timeout", 0, "search timeout (default 2s)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return errors.New("discover takes no arguments")
	}
	infos, err := adsutility.Discover(context.Background(), adsutility.Options{
		Address: *address,
		Timeout: *timeout,
	})
	if err != nil {
		return err
	}
	for _, info := range infos {
		fmt.Fprintf(stdout, "%s\t%s\t%s\t%s\n",
			info.NetID, info.Address, info.ComputerName, info.Description)
	}
	return nil
}

// runList prints the route table, one tab-separated line per route.
func runList(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("list", flag.ContinueOnError)
	path := fs.String("file", adsutility.DefaultRouteFile, "router settings file")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return errors.New("list takes no arguments")
	}
	routes, err := loadRoutes(*path)
	if err != nil {
		return err
	}
	fmt.Fprintln(stdout, "NAME\tADDRESS\tNETID\tTYPE")
	for _, route := range routes {
		fmt.Fprintf(stdout, "%s\t%s\t%s\t%s\n", route.Name, route.Address, route.NetID, route.Type)
	}
	return nil
}

// routeFlags binds the optional route flags shared by add and edit.
type routeFlags struct {
	fs               *flag.FlagSet
	path             *string
	routeType        *string
	autoConnect      *bool
	unidirectional   *bool
	autoConnectDelay *int
	timeout          *int
	maxFragment      *int
	amsCompression   *int
	flags            *int
	remoteNetID      *string
	remoteMask       *string
}

func newRouteFlags(command string) *routeFlags {
	fs := flag.NewFlagSet(command, flag.ContinueOnError)
	return &routeFlags{
		fs:               fs,
		path:             fs.String("file", adsutility.DefaultRouteFile, "router settings file"),
		routeType:        fs.String("type", "TCP_IP", "transport type"),
		autoConnect:      fs.Bool("autoconnect", false, "dial the route when the router starts"),
		unidirectional:   fs.Bool("unidirectional", false, "directed route (no inbound requests)"),
		autoConnectDelay: fs.Int("autoconnect-delay", 0, "reconnect delay in ms (0: router default)"),
		timeout:          fs.Int("timeout", 0, "route timeout in seconds (0: unset)"),
		maxFragment:      fs.Int("max-fragment", 0, "maximum fragment size in bytes (0: unset)"),
		amsCompression:   fs.Int("ams-compression", 0, "AMS compression setting (0: unset)"),
		flags:            fs.Int("flags", 0, "official route flag word (0: unset)"),
		remoteNetID:      fs.String("remote-netid", "", "reachable NetId range start (empty: unset)"),
		remoteMask:       fs.String("remote-mask", "", "reachable NetId range mask (empty: unset)"),
	}
}

// build assembles the Route from the bound flags.
func (rf *routeFlags) build() (adsutility.Route, error) {
	var route adsutility.Route
	var err error
	route.Type = *rf.routeType
	route.AutoConnect = *rf.autoConnect
	route.Unidirectional = *rf.unidirectional
	route.AutoConnectDelay = *rf.autoConnectDelay
	route.Timeout = *rf.timeout
	route.MaxFragment = *rf.maxFragment
	route.AmsCompression = *rf.amsCompression
	if *rf.flags < 0 || *rf.flags > 0xffff {
		return route, fmt.Errorf("flags %d out of range", *rf.flags)
	}
	route.Flags = uint16(*rf.flags)
	if route.RemoteNetID, err = parseOptionalNetID(*rf.remoteNetID); err != nil {
		return route, err
	}
	if route.RemoteMask, err = parseOptionalNetID(*rf.remoteMask); err != nil {
		return route, err
	}
	return route, nil
}

// runAdd appends a route from positional name, address and NetId arguments.
func runAdd(args []string, stdout io.Writer) error {
	rf := newRouteFlags("add")
	if err := rf.fs.Parse(args); err != nil {
		return err
	}
	if rf.fs.NArg() != 3 {
		return errors.New("usage: adsutil add [-file f] [-type TCP_IP] ... <name> <address> <netid>")
	}
	route, err := rf.build()
	if err != nil {
		return err
	}
	route.Name = rf.fs.Arg(0)
	route.Address = rf.fs.Arg(1)
	if route.NetID, err = ams.ParseNetId(rf.fs.Arg(2)); err != nil {
		return fmt.Errorf("netid: %w", err)
	}
	file, err := adsutility.LoadRouteFile(*rf.path)
	if err != nil {
		return err
	}
	if err := file.Add(route); err != nil {
		return err
	}
	if err := file.Save(); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "added route %q\n", route.Name)
	return nil
}

// runEdit applies the given flags to one route; flags that are not given
// keep their current value.
func runEdit(args []string, stdout io.Writer) error {
	rf := newRouteFlags("edit")
	addressFlag := rf.fs.String("address", "", "new target address")
	netIDFlag := rf.fs.String("netid", "", "new target NetId")
	if err := rf.fs.Parse(args); err != nil {
		return err
	}
	if rf.fs.NArg() != 1 {
		return errors.New("usage: adsutil edit [-file f] [-address a] [-netid n] ... <name>")
	}
	name := rf.fs.Arg(0)
	set := map[string]bool{}
	rf.fs.Visit(func(f *flag.Flag) { set[f.Name] = true })

	file, err := adsutility.LoadRouteFile(*rf.path)
	if err != nil {
		return err
	}
	err = file.Edit(name, func(route *adsutility.Route) {
		if set["address"] && *addressFlag != "" {
			route.Address = *addressFlag
		}
		if set["netid"] && *netIDFlag != "" {
			if netID, parseErr := ams.ParseNetId(*netIDFlag); parseErr == nil {
				route.NetID = netID
			}
		}
		if set["type"] {
			route.Type = *rf.routeType
		}
		if set["autoconnect"] {
			route.AutoConnect = *rf.autoConnect
		}
		if set["unidirectional"] {
			route.Unidirectional = *rf.unidirectional
		}
		if set["autoconnect-delay"] {
			route.AutoConnectDelay = *rf.autoConnectDelay
		}
		if set["timeout"] {
			route.Timeout = *rf.timeout
		}
		if set["max-fragment"] {
			route.MaxFragment = *rf.maxFragment
		}
		if set["ams-compression"] {
			route.AmsCompression = *rf.amsCompression
		}
		if set["flags"] && *rf.flags >= 0 && *rf.flags <= 0xffff {
			route.Flags = uint16(*rf.flags)
		}
		if set["remote-netid"] {
			if remoteNetID, parseErr := parseOptionalNetID(*rf.remoteNetID); parseErr == nil {
				route.RemoteNetID = remoteNetID
			}
		}
		if set["remote-mask"] {
			if remoteMask, parseErr := parseOptionalNetID(*rf.remoteMask); parseErr == nil {
				route.RemoteMask = remoteMask
			}
		}
	})
	if err != nil {
		return err
	}
	if err := file.Save(); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "edited route %q\n", name)
	return nil
}

// runRemove deletes one route.
func runRemove(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("remove", flag.ContinueOnError)
	path := fs.String("file", adsutility.DefaultRouteFile, "router settings file")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return errors.New("usage: adsutil remove [-file f] <name>")
	}
	file, err := adsutility.LoadRouteFile(*path)
	if err != nil {
		return err
	}
	name := fs.Arg(0)
	if err := file.Remove(name); err != nil {
		return err
	}
	if err := file.Save(); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "removed route %q\n", name)
	return nil
}

// runProbe probes the given hosts, or every route target of the settings
// file when no host is given. The exit code is 1 when any target is
// unreachable.
func runProbe(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("probe", flag.ContinueOnError)
	path := fs.String("file", adsutility.DefaultRouteFile, "settings file whose route targets are probed without host arguments")
	port := fs.Int("port", 0, "AMS router port (default 48898)")
	timeout := fs.Duration("timeout", 0, "per-target timeout (default 3s)")
	workers := fs.Int("workers", 0, "parallel probes (default: one per target)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	var hosts []string
	if fs.NArg() > 0 {
		hosts = fs.Args()
	} else {
		routes, err := loadRoutes(*path)
		if err != nil {
			return err
		}
		for _, route := range routes {
			hosts = append(hosts, route.Address)
		}
	}
	if len(hosts) == 0 {
		return errors.New("probe needs at least one target")
	}
	results := adsutility.ProbeAll(context.Background(), hosts, *port, *timeout, *workers)
	unreachable := 0
	for _, host := range hosts {
		result := results[host]
		status := "reachable"
		if !result.Reachable {
			status = "unreachable: " + result.Err.Error()
			unreachable++
		}
		fmt.Fprintf(stdout, "%s\tport=%d\t%s\tresolved=%s\n",
			host, result.Port, status, result.ResolveIP)
	}
	if unreachable > 0 {
		return fmt.Errorf("%d of %d targets unreachable", unreachable, len(hosts))
	}
	return nil
}

// loadRoutes reads the route table of the settings file.
func loadRoutes(path string) ([]adsutility.Route, error) {
	file, err := adsutility.LoadRouteFile(path)
	if err != nil {
		return nil, err
	}
	return file.Routes()
}

// parseOptionalNetID parses a NetId flag; empty text yields the zero NetId.
func parseOptionalNetID(text string) (ams.NetId, error) {
	if text == "" {
		return ams.NetId{}, nil
	}
	return ams.ParseNetId(text)
}
