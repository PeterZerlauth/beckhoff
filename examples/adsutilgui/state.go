package main

import (
	"context"
	"encoding/binary"
	"fmt"
	"net"
	"os"
	"strings"
	"time"

	"github.com/PeterZerlauth/beckhoff/adsutility"
	"github.com/PeterZerlauth/beckhoff/ams"
)

// Defaults for the route form, mirroring the official dialog's suggestions.
const (
	defaultTimeoutSeconds = "10"
	defaultMaxFragment    = "3072"
	defaultConnectDelay   = "2000"
	// operationTimeout bounds every background network operation.
	operationTimeout = 2 * time.Second
)

// Target is one discovered or searched system in the target list.
type Target struct {
	// HostName is the target's computer name (empty when unknown).
	HostName string
	// Address is the IP (or name) the target answered on.
	Address string
	// NetID is the target's AMS NetId (zero when unknown).
	NetID ams.NetId
	// Description is the discovery description tag.
	Description string
	// Version is the decoded TwinCAT version, e.g. "3.1.4024".
	Version string
	// OS is the target OS info as reported by discovery (hex when opaque).
	OS string
	// Connected reports the last probe outcome.
	Connected bool
	// Probed reports whether a probe ran for this target.
	Probed bool
}

// RouteForm is the editable route form: the "Data of selected target
// system" fields plus the advanced route settings. Numeric fields are
// strings so the text fields can bind directly; they parse on save.
type RouteForm struct {
	// RouteName is the route's name in the table.
	RouteName string
	// NetID is the target's AMS NetId as text.
	NetID string
	// Address is the route target address (host name or IP).
	Address string
	// AddressByIP selects the address kind: store by IP instead of host
	// name (dialog parity; the schema stores the text either way).
	AddressByIP bool
	// TimeoutSeconds is the route connection timeout.
	TimeoutSeconds string
	// MaxFragmentBytes is the route's maximum fragment size.
	MaxFragmentBytes string
	// Unidirectional marks a directed route.
	Unidirectional bool
	// AutoConnect dials the route when the router starts.
	AutoConnect bool
	// AutoConnectDelay is the reconnect delay in milliseconds.
	AutoConnectDelay string
}

// operationResult carries one completed background operation back to the
// event loop, which owns the state.
type operationResult struct {
	kind   int
	result *adsutility.ProbeResult
	infos  []adsutility.Info
	host   string
	probes map[string]adsutility.ProbeResult
	err    error
}

const (
	resultBroadcast = iota
	resultSearch
	resultRefresh
)

// AppState is the GUI state. The event loop is the only writer/reader of
// the state (single-threaded by construction): background operations run
// on goroutines and deliver their outcome through results, which
// DrainResults applies before every frame.
type AppState struct {
	routeFilePath string
	routeFile     *adsutility.RouteFile
	routes        []adsutility.Route
	routesErr     string

	targets     []Target
	targetIndex int // selected target, -1: none

	searchHost string

	form          RouteForm
	selectedRoute int // route being edited, -1: add mode
	advancedOpen  bool
	message       string

	busy    bool
	results chan operationResult
}

// NewAppState loads the route table from path, creating an empty table
// when the file does not exist yet.
func NewAppState(path string) *AppState {
	state := &AppState{
		routeFilePath: path,
		targetIndex:   -1,
		selectedRoute: -1,
		results:       make(chan operationResult, 4),
		form: RouteForm{
			TimeoutSeconds:   defaultTimeoutSeconds,
			MaxFragmentBytes: defaultMaxFragment,
			AutoConnectDelay: defaultConnectDelay,
		},
	}
	state.reloadRoutes()
	return state
}

// RouteFilePath is the settings file the app edits.
func (s *AppState) RouteFilePath() string { return s.routeFilePath }

// Busy reports whether a background operation runs; the GUI ticks while
// it is true.
func (s *AppState) Busy() bool { return s.busy }

// Message is the status-line text.
func (s *AppState) Message() string { return s.message }

// SetMessage sets the status-line text.
func (s *AppState) SetMessage(text string) { s.message = text }

// Targets returns the target list.
func (s *AppState) Targets() []Target { return s.targets }

// TargetIndex is the selected target (-1: none).
func (s *AppState) TargetIndex() int { return s.targetIndex }

// SearchHost binds the single-target search input.
func (s *AppState) SearchHost() *string { return &s.searchHost }

// Form returns the current route form.
func (s *AppState) Form() *RouteForm { return &s.form }

// Routes returns the route table.
func (s *AppState) Routes() []adsutility.Route { return s.routes }

// RoutesErr is the route-table load error, when any.
func (s *AppState) RoutesErr() string { return s.routesErr }

// SelectedRoute is the route being edited (-1: add mode).
func (s *AppState) SelectedRoute() int { return s.selectedRoute }

// AdvancedOpen reports whether the advanced settings are expanded.
func (s *AppState) AdvancedOpen() bool { return s.advancedOpen }

// DrainResults applies completed background operations. The event loop
// calls it before every frame; tests call it to settle.
func (s *AppState) DrainResults() {
	for {
		select {
		case result := <-s.results:
			s.applyResult(result)
		default:
			return
		}
	}
}

// StartBroadcastSearch discovers targets on the subnet in the background.
func (s *AppState) StartBroadcastSearch() {
	if s.busy {
		return
	}
	s.busy = true
	s.message = "Broadcast search running..."
	go func() {
		infos, err := adsutility.Discover(context.Background(),
			adsutility.Options{Timeout: operationTimeout})
		s.results <- operationResult{kind: resultBroadcast, infos: infos, err: err}
	}()
}

// StartSearchHost resolves and probes one host in the background and adds
// it to the target list when reachable.
func (s *AppState) StartSearchHost(host string) {
	host = strings.TrimSpace(host)
	if host == "" || s.busy {
		return
	}
	s.busy = true
	s.message = "Searching " + host + "..."
	go func() {
		result := adsutility.Probe(context.Background(), host, 0, operationTimeout)
		s.results <- operationResult{kind: resultSearch, result: &result, host: host}
	}()
}

// StartRefreshStatus re-probes every listed target in the background.
func (s *AppState) StartRefreshStatus() {
	if s.busy {
		return
	}
	if len(s.targets) == 0 {
		s.message = "No targets to refresh — run a broadcast search first"
		return
	}
	hosts := make([]string, len(s.targets))
	for i := range s.targets {
		hosts[i] = s.targets[i].Address
	}
	s.busy = true
	s.message = "Refreshing status..."
	go func() {
		results := adsutility.ProbeAll(context.Background(), hosts, 0, operationTimeout, 0)
		s.results <- operationResult{kind: resultRefresh, probes: results}
	}()
}

// SelectTarget selects a target and prefills the route form from it.
func (s *AppState) SelectTarget(index int) {
	if index < 0 || index >= len(s.targets) {
		s.targetIndex = -1
		return
	}
	s.targetIndex = index
	s.selectedRoute = -1
	target := s.targets[index]
	s.form.RouteName = target.HostName
	if s.form.RouteName == "" {
		s.form.RouteName = target.Address
	}
	if target.NetID != (ams.NetId{}) {
		s.form.NetID = target.NetID.String()
	}
	s.form.Address = target.Address
	s.form.AddressByIP = net.ParseIP(target.Address) != nil
}

// SelectRoute loads a route into the form (edit mode).
func (s *AppState) SelectRoute(index int) {
	if index < 0 || index >= len(s.routes) {
		s.selectedRoute = -1
		return
	}
	s.selectedRoute = index
	s.targetIndex = -1
	route := s.routes[index]
	s.form = RouteForm{
		RouteName:        route.Name,
		NetID:            route.NetID.String(),
		Address:          route.Address,
		AddressByIP:      net.ParseIP(route.Address) != nil,
		TimeoutSeconds:   defaultTimeoutSeconds,
		MaxFragmentBytes: defaultMaxFragment,
		Unidirectional:   route.Unidirectional,
		AutoConnect:      route.AutoConnect,
		AutoConnectDelay: defaultConnectDelay,
	}
	if route.Timeout != 0 {
		s.form.TimeoutSeconds = fmt.Sprintf("%d", route.Timeout)
	}
	if route.MaxFragment != 0 {
		s.form.MaxFragmentBytes = fmt.Sprintf("%d", route.MaxFragment)
	}
	if route.AutoConnectDelay != 0 {
		s.form.AutoConnectDelay = fmt.Sprintf("%d", route.AutoConnectDelay)
	}
}

// ClearRouteSelection returns the form to add mode.
func (s *AppState) ClearRouteSelection() {
	s.selectedRoute = -1
	s.form = RouteForm{
		TimeoutSeconds:   defaultTimeoutSeconds,
		MaxFragmentBytes: defaultMaxFragment,
		AutoConnectDelay: defaultConnectDelay,
	}
}

// ToggleAdvanced expands or collapses the advanced route settings.
func (s *AppState) ToggleAdvanced() { s.advancedOpen = !s.advancedOpen }

// SaveRoute validates the form and writes it to the settings file: it
// updates the selected route in edit mode, otherwise adds a new one.
func (s *AppState) SaveRoute() error {
	route, err := s.form.buildRoute()
	if err != nil {
		return err
	}
	if s.selectedRoute >= 0 && s.selectedRoute < len(s.routes) {
		name := s.routes[s.selectedRoute].Name
		if route.Name != name {
			return fmt.Errorf("route names cannot change (%q); remove and re-add to rename", name)
		}
		err = s.routeFile.Edit(name, func(existing *adsutility.Route) {
			*existing = route
		})
	} else {
		err = s.routeFile.Add(route)
	}
	if err != nil {
		return err
	}
	if err := s.routeFile.Save(); err != nil {
		return err
	}
	s.reloadRoutes()
	if s.selectedRoute >= 0 && s.selectedRoute < len(s.routes) {
		s.message = fmt.Sprintf("Route %q updated", route.Name)
	} else {
		s.message = fmt.Sprintf("Route %q added", route.Name)
	}
	s.selectedRoute = -1
	return nil
}

// RemoveRoute deletes the selected route from the settings file.
func (s *AppState) RemoveRoute() error {
	if s.selectedRoute < 0 || s.selectedRoute >= len(s.routes) {
		return fmt.Errorf("no route selected")
	}
	name := s.routes[s.selectedRoute].Name
	if err := s.routeFile.Remove(name); err != nil {
		return err
	}
	if err := s.routeFile.Save(); err != nil {
		return err
	}
	s.reloadRoutes()
	s.selectedRoute = -1
	s.message = fmt.Sprintf("Route %q removed", name)
	return nil
}

// buildRoute validates the form fields and assembles the route entry.
func (f *RouteForm) buildRoute() (adsutility.Route, error) {
	route := adsutility.Route{
		Name:           strings.TrimSpace(f.RouteName),
		Address:        strings.TrimSpace(f.Address),
		Type:           "TCP_IP",
		Unidirectional: f.Unidirectional,
		AutoConnect:    f.AutoConnect,
	}
	if route.Name == "" {
		return route, fmt.Errorf("route name is required")
	}
	if route.Address == "" {
		return route, fmt.Errorf("route address is required")
	}
	netID, err := ams.ParseNetId(strings.TrimSpace(f.NetID))
	if err != nil {
		return route, fmt.Errorf("netid: %w", err)
	}
	route.NetID = netID
	timeout, err := parseIntField(f.TimeoutSeconds)
	if err != nil {
		return route, fmt.Errorf("connection timeout: %w", err)
	}
	route.Timeout = timeout
	maxFragment, err := parseIntField(f.MaxFragmentBytes)
	if err != nil {
		return route, fmt.Errorf("max fragment size: %w", err)
	}
	route.MaxFragment = maxFragment
	if f.AutoConnect {
		delay, delayErr := parseIntField(f.AutoConnectDelay)
		if delayErr != nil {
			return route, fmt.Errorf("auto-connect delay: %w", delayErr)
		}
		route.AutoConnectDelay = delay
	}
	return route, nil
}

// parseIntField parses a numeric form field; empty yields zero.
func parseIntField(text string) (int, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return 0, nil
	}
	var value int
	if _, err := fmt.Sscanf(text, "%d", &value); err != nil {
		return 0, fmt.Errorf("%q is not a number", text)
	}
	return value, nil
}

// reloadRoutes re-reads the route table from the settings file, starting
// from an empty table when the file does not exist yet.
func (s *AppState) reloadRoutes() {
	file, err := adsutility.LoadRouteFile(s.routeFilePath)
	if err != nil {
		if !os.IsNotExist(err) {
			s.routesErr = err.Error()
			return
		}
		if file, err = adsutility.ParseRouteFile([]byte("{}"), s.routeFilePath); err != nil {
			s.routesErr = err.Error()
			return
		}
	}
	routes, err := file.Routes()
	if err != nil {
		s.routesErr = err.Error()
		return
	}
	s.routeFile = file
	s.routes = routes
	s.routesErr = ""
}

// applyResult settles one background operation. Every operation delivers
// exactly one result, so applying it clears the busy flag.
func (s *AppState) applyResult(result operationResult) {
	s.busy = false
	switch result.kind {
	case resultBroadcast:
		if result.err != nil {
			s.message = "Broadcast search failed: " + result.err.Error()
			return
		}
		for _, info := range result.infos {
			s.upsertTarget(Target{
				HostName:    info.ComputerName,
				Address:     info.Address,
				NetID:       info.NetID,
				Description: info.Description,
				Version:     tcVersion(info.Message),
				OS:          targetOS(info.Message),
			})
		}
		s.message = fmt.Sprintf("Broadcast search found %d target(s)", len(result.infos))
	case resultSearch:
		probe := result.result
		if probe == nil || !probe.Reachable {
			errText := "unreachable"
			if probe != nil && probe.Err != nil {
				errText = probe.Err.Error()
			}
			s.message = "Search " + result.host + ": " + errText
			return
		}
		s.upsertSearchTarget(result.host, probe.ResolveIP)
		s.message = "Search " + result.host + ": reachable" +
			(ipSuffix(probe.ResolveIP))
	case resultRefresh:
		for i := range s.targets {
			if probe, ok := result.probes[s.targets[i].Address]; ok {
				s.targets[i].Connected = probe.Reachable
				s.targets[i].Probed = true
			}
		}
		s.message = "Status refreshed"
	}
}

// upsertTarget merges a discovered target, deduplicating by NetId.
func (s *AppState) upsertTarget(target Target) {
	for i := range s.targets {
		if s.targets[i].NetID == target.NetID && target.NetID != (ams.NetId{}) {
			s.targets[i] = target
			return
		}
	}
	s.targets = append(s.targets, target)
}

// upsertSearchTarget merges a searched (probed) target; the NetId stays
// unknown until a broadcast search or manual entry supplies it.
func (s *AppState) upsertSearchTarget(host, resolveIP string) {
	address := host
	if resolveIP != "" {
		address = resolveIP
	}
	for i := range s.targets {
		if s.targets[i].Address == address || s.targets[i].HostName == host {
			s.targets[i].Connected = true
			s.targets[i].Probed = true
			return
		}
	}
	s.targets = append(s.targets, Target{
		HostName:  host,
		Address:   address,
		Connected: true,
		Probed:    true,
	})
}

// ipSuffix renders the resolved-IP part of a status message.
func ipSuffix(resolveIP string) string {
	if resolveIP == "" {
		return ""
	}
	return " (" + resolveIP + ")"
}

// tcVersion decodes the discovery TwinCAT version tag (u8 version, u8
// revision, u16 build, big-endian) into "version.revision.build".
func tcVersion(message *adsutility.Message) string {
	if message == nil {
		return ""
	}
	tag, ok := message.Tag(adsutility.TagTcVersion)
	if !ok || len(tag.Value) < 4 {
		return ""
	}
	build := binary.BigEndian.Uint16(tag.Value[2:4])
	return fmt.Sprintf("%d.%d.%d", tag.Value[0], tag.Value[1], build)
}

// targetOS renders the discovery OS tag: empty when absent, otherwise the
// hex bytes (the blob layout is not part of the public schema).
func targetOS(message *adsutility.Message) string {
	if message == nil {
		return ""
	}
	tag, ok := message.Tag(adsutility.TagTargetOs)
	if !ok || len(tag.Value) == 0 {
		return ""
	}
	var builder strings.Builder
	for _, b := range tag.Value {
		fmt.Fprintf(&builder, "%02x", b)
	}
	return builder.String()
}
