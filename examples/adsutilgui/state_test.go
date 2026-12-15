package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/PeterZerlauth/beckhoff/adsutility"
	"github.com/PeterZerlauth/beckhoff/ams"
)

// testState creates an AppState over a settings file in a temp dir.
func testState(t *testing.T, content string) *AppState {
	t.Helper()
	path := filepath.Join(t.TempDir(), "settings.json")
	if content != "" {
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatalf("write settings: %v", err)
		}
	}
	return NewAppState(path)
}

const twoRoutes = `{
  "AmsRouter": {
    "RemoteConnections": [
      {
        "Name": "PLC-1",
        "Address": "192.168.1.10",
        "NetId": "192.168.1.10.1.1",
        "Type": "TCP_IP",
        "Timeout": 10,
        "MaxFragment": 3072
      },
      {
        "Name": "PLC-2",
        "Address": "plc-2.example.com",
        "NetId": "192.168.1.11.1.1",
        "Type": "TCP_IP",
        "AutoConnect": true,
        "AutoConnectDelay": 5000
      }
    ]
  }
}`

func TestNewAppStateMissingFile(t *testing.T) {
	state := testState(t, "")
	if len(state.Routes()) != 0 {
		t.Fatalf("routes = %v, want empty", state.Routes())
	}
	if state.RoutesErr() != "" {
		t.Fatalf("RoutesErr = %q, want empty", state.RoutesErr())
	}
	if state.SelectedRoute() != -1 || state.TargetIndex() != -1 {
		t.Fatal("selections must start at -1")
	}
	// The form starts with the official dialog's defaults.
	form := state.Form()
	if form.TimeoutSeconds != "10" || form.MaxFragmentBytes != "3072" || form.AutoConnectDelay != "2000" {
		t.Fatalf("form defaults = %+v", form)
	}
}

func TestNewAppStateLoadsRoutes(t *testing.T) {
	state := testState(t, twoRoutes)
	routes := state.Routes()
	if len(routes) != 2 {
		t.Fatalf("routes = %d, want 2", len(routes))
	}
	if routes[0].Name != "PLC-1" || routes[0].Timeout != 10 || routes[0].MaxFragment != 3072 {
		t.Fatalf("route 0 = %+v", routes[0])
	}
	if !routes[1].AutoConnect || routes[1].AutoConnectDelay != 5000 {
		t.Fatalf("route 1 = %+v", routes[1])
	}
	if state.RoutesErr() != "" {
		t.Fatalf("RoutesErr = %q, want empty", state.RoutesErr())
	}
}

func TestNewAppStateBrokenFile(t *testing.T) {
	state := testState(t, "{not json")
	if state.RoutesErr() == "" {
		t.Fatal("broken file must report an error")
	}
	if len(state.Routes()) != 0 {
		t.Fatalf("routes = %v, want empty", state.Routes())
	}
}

func TestSaveRouteAdd(t *testing.T) {
	state := testState(t, "")
	form := state.Form()
	form.RouteName = "PLC-9"
	form.NetID = "192.168.1.9.1.1"
	form.Address = "192.168.1.9"
	form.TimeoutSeconds = "15"
	form.MaxFragmentBytes = "2048"
	form.AutoConnect = true
	form.AutoConnectDelay = "3000"
	form.Unidirectional = true

	if err := state.SaveRoute(); err != nil {
		t.Fatalf("SaveRoute: %v", err)
	}
	if !strings.Contains(state.Message(), "added") {
		t.Fatalf("message = %q, want an add confirmation", state.Message())
	}

	routeFile, err := adsutility.LoadRouteFile(state.RouteFilePath())
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	routes, err := routeFile.Routes()
	if err != nil {
		t.Fatalf("routes: %v", err)
	}
	if len(routes) != 1 {
		t.Fatalf("routes = %d, want 1", len(routes))
	}
	route := routes[0]
	if route.Name != "PLC-9" || route.Address != "192.168.1.9" || route.NetID.String() != "192.168.1.9.1.1" {
		t.Fatalf("route = %+v", route)
	}
	if route.Type != "TCP_IP" || route.Timeout != 15 || route.MaxFragment != 2048 {
		t.Fatalf("route fields = %+v", route)
	}
	if !route.AutoConnect || route.AutoConnectDelay != 3000 || !route.Unidirectional {
		t.Fatalf("route flags = %+v", route)
	}
}

func TestSaveRouteEdit(t *testing.T) {
	state := testState(t, twoRoutes)
	state.SelectRoute(0)
	if state.Form().RouteName != "PLC-1" || state.Form().Address != "192.168.1.10" {
		t.Fatalf("form after select = %+v", state.Form())
	}
	form := state.Form()
	form.Address = "10.0.0.10"
	if err := state.SaveRoute(); err != nil {
		t.Fatalf("SaveRoute: %v", err)
	}
	if !strings.Contains(state.Message(), "updated") {
		t.Fatalf("message = %q, want an update confirmation", state.Message())
	}
	routes := state.Routes()
	if routes[0].Address != "10.0.0.10" {
		t.Fatalf("route 0 address = %q, want 10.0.0.10", routes[0].Address)
	}
	if routes[1].Address != "plc-2.example.com" {
		t.Fatalf("route 1 changed unexpectedly: %+v", routes[1])
	}
}

func TestSaveRouteEditCannotRename(t *testing.T) {
	state := testState(t, twoRoutes)
	state.SelectRoute(0)
	state.Form().RouteName = "Renamed"
	err := state.SaveRoute()
	if err == nil || !strings.Contains(err.Error(), "cannot change") {
		t.Fatalf("SaveRoute error = %v, want a rename rejection", err)
	}
}

func TestSaveRouteValidation(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(form *RouteForm)
		want   string
	}{
		{"no name", func(form *RouteForm) { form.RouteName = "" }, "name is required"},
		{"no address", func(form *RouteForm) { form.Address = "" }, "address is required"},
		{"no netid", func(form *RouteForm) { form.NetID = "" }, "netid"},
		{"bad netid", func(form *RouteForm) { form.NetID = "nope" }, "netid"},
		{"bad timeout", func(form *RouteForm) { form.TimeoutSeconds = "ten" }, "timeout"},
		{"bad fragment", func(form *RouteForm) { form.MaxFragmentBytes = "big" }, "fragment"},
		{"bad delay", func(form *RouteForm) {
			form.AutoConnect = true
			form.AutoConnectDelay = "slow"
		}, "delay"},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			state := testState(t, "")
			form := state.Form()
			form.RouteName, form.NetID, form.Address = "PLC-1", "192.168.1.1.1.1", "192.168.1.1"
			testCase.mutate(form)
			err := state.SaveRoute()
			if err == nil || !strings.Contains(err.Error(), testCase.want) {
				t.Fatalf("SaveRoute error = %v, want %q", err, testCase.want)
			}
		})
	}
}

func TestSaveRouteDuplicateName(t *testing.T) {
	state := testState(t, twoRoutes)
	form := state.Form()
	form.RouteName = "PLC-1"
	form.NetID = "10.0.0.1.1.1"
	form.Address = "10.0.0.1"
	err := state.SaveRoute()
	if err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("SaveRoute error = %v, want a duplicate rejection", err)
	}
}

func TestRemoveRoute(t *testing.T) {
	state := testState(t, twoRoutes)
	if err := state.RemoveRoute(); err == nil {
		t.Fatal("RemoveRoute without selection must fail")
	}
	state.SelectRoute(1)
	if err := state.RemoveRoute(); err != nil {
		t.Fatalf("RemoveRoute: %v", err)
	}
	if len(state.Routes()) != 1 || state.Routes()[0].Name != "PLC-1" {
		t.Fatalf("routes after removal = %v", state.Routes())
	}
	if !strings.Contains(state.Message(), "removed") {
		t.Fatalf("message = %q, want a removal confirmation", state.Message())
	}
	if state.SelectedRoute() != -1 {
		t.Fatal("selection must clear after removal")
	}
}

func TestSelectTargetPrefillsForm(t *testing.T) {
	state := testState(t, "")
	state.targets = []Target{
		{HostName: "PLC-3", Address: "192.168.1.12", NetID: mustNetID(t, "192.168.1.12.1.1")},
		{HostName: "PLC-4", Address: "plc-4.example.com"},
	}
	state.SelectTarget(0)
	form := state.Form()
	if form.RouteName != "PLC-3" || form.NetID != "192.168.1.12.1.1" || form.Address != "192.168.1.12" {
		t.Fatalf("form = %+v", form)
	}
	if !form.AddressByIP {
		t.Fatal("IP addresses must select the IP kind")
	}
	if state.SelectedRoute() != -1 {
		t.Fatal("target selection must leave add mode")
	}

	state.SelectTarget(1)
	if state.Form().AddressByIP {
		t.Fatal("host names must select the host-name kind")
	}
	if state.Form().RouteName != "PLC-4" {
		t.Fatalf("route name = %q, want PLC-4", state.Form().RouteName)
	}

	state.SelectTarget(99)
	if state.TargetIndex() != -1 {
		t.Fatalf("target index = %d, want -1 for out of range", state.TargetIndex())
	}
}

func TestSelectTargetNoHostName(t *testing.T) {
	state := testState(t, "")
	state.targets = []Target{{Address: "10.0.0.1"}}
	state.SelectTarget(0)
	if state.Form().RouteName != "10.0.0.1" {
		t.Fatalf("route name = %q, want the address as fallback", state.Form().RouteName)
	}
}

func TestSelectRouteLoadsForm(t *testing.T) {
	state := testState(t, twoRoutes)
	state.SelectRoute(1)
	form := state.Form()
	if form.RouteName != "PLC-2" || form.Address != "plc-2.example.com" {
		t.Fatalf("form = %+v", form)
	}
	if form.NetID != "192.168.1.11.1.1" {
		t.Fatalf("netid = %q", form.NetID)
	}
	if !form.AutoConnect || form.AutoConnectDelay != "5000" {
		t.Fatalf("auto-connect fields = %+v", form)
	}
	if form.TimeoutSeconds != "10" || form.MaxFragmentBytes != "3072" {
		t.Fatalf("defaults lost: %+v", form)
	}
	if form.AddressByIP {
		t.Fatal("host-name addresses must not select the IP kind")
	}
}

func TestClearRouteSelection(t *testing.T) {
	state := testState(t, twoRoutes)
	state.SelectRoute(0)
	state.ClearRouteSelection()
	if state.SelectedRoute() != -1 {
		t.Fatal("selection must clear")
	}
	form := state.Form()
	if form.RouteName != "" || form.NetID != "" || form.Address != "" {
		t.Fatalf("form not reset: %+v", form)
	}
	if form.TimeoutSeconds != "10" || form.MaxFragmentBytes != "3072" || form.AutoConnectDelay != "2000" {
		t.Fatalf("defaults lost: %+v", form)
	}
}

func TestToggleAdvanced(t *testing.T) {
	state := testState(t, "")
	if state.AdvancedOpen() {
		t.Fatal("advanced settings start closed")
	}
	state.ToggleAdvanced()
	if !state.AdvancedOpen() {
		t.Fatal("toggle must open the advanced settings")
	}
	state.ToggleAdvanced()
	if state.AdvancedOpen() {
		t.Fatal("toggle must close the advanced settings")
	}
}

func TestParseIntField(t *testing.T) {
	if value, err := parseIntField(""); err != nil || value != 0 {
		t.Fatalf("empty = %d, %v", value, err)
	}
	if value, err := parseIntField("  42 "); err != nil || value != 42 {
		t.Fatalf("42 = %d, %v", value, err)
	}
	if _, err := parseIntField("-x"); err == nil {
		t.Fatal("garbage must fail")
	}
}

func TestTcVersion(t *testing.T) {
	message := &adsutility.Message{Tags: []adsutility.Tag{
		{ID: adsutility.TagTcVersion, Value: []byte{3, 1, 0x0F, 0xB8}}, // 3.1.4024
	}}
	if got := tcVersion(message); got != "3.1.4024" {
		t.Fatalf("tcVersion = %q, want 3.1.4024", got)
	}
	if got := tcVersion(nil); got != "" {
		t.Fatalf("nil message = %q, want empty", got)
	}
	short := &adsutility.Message{Tags: []adsutility.Tag{{ID: adsutility.TagTcVersion, Value: []byte{3}}}}
	if got := tcVersion(short); got != "" {
		t.Fatalf("short tag = %q, want empty", got)
	}
}

func TestTargetOS(t *testing.T) {
	message := &adsutility.Message{Tags: []adsutility.Tag{
		{ID: adsutility.TagTargetOs, Value: []byte{0x0a, 0xff}},
	}}
	if got := targetOS(message); got != "0aff" {
		t.Fatalf("targetOS = %q, want 0aff", got)
	}
	if got := targetOS(nil); got != "" {
		t.Fatalf("nil message = %q, want empty", got)
	}
}

func TestApplyBroadcastResult(t *testing.T) {
	state := testState(t, "")
	netID1 := mustNetID(t, "192.168.1.10.1.1")
	netID2 := mustNetID(t, "192.168.1.11.1.1")
	state.applyResult(operationResult{kind: resultBroadcast, infos: []adsutility.Info{
		{NetID: netID1, Address: "192.168.1.10", ComputerName: "PLC-1"},
		{NetID: netID2, Address: "192.168.1.11", ComputerName: "PLC-2"},
	}})
	if len(state.targets) != 2 {
		t.Fatalf("targets = %d, want 2", len(state.targets))
	}
	if state.targets[0].HostName != "PLC-1" || state.targets[0].Address != "192.168.1.10" {
		t.Fatalf("target 0 = %+v", state.targets[0])
	}
	if !strings.Contains(state.Message(), "2 target(s)") {
		t.Fatalf("message = %q", state.Message())
	}

	// Re-broadcasting the same NetId updates, never duplicates.
	state.applyResult(operationResult{kind: resultBroadcast, infos: []adsutility.Info{
		{NetID: netID1, Address: "10.0.0.10", ComputerName: "PLC-1-renamed"},
	}})
	if len(state.targets) != 2 {
		t.Fatalf("targets after dedupe = %d, want 2", len(state.targets))
	}
	if state.targets[0].Address != "10.0.0.10" || state.targets[0].HostName != "PLC-1-renamed" {
		t.Fatalf("target 0 after dedupe = %+v", state.targets[0])
	}
}

func TestApplyBroadcastError(t *testing.T) {
	state := testState(t, "")
	state.applyResult(operationResult{kind: resultBroadcast, err: fmt.Errorf("boom")})
	if !strings.Contains(state.Message(), "boom") {
		t.Fatalf("message = %q, want the error", state.Message())
	}
}

func TestApplySearchResult(t *testing.T) {
	state := testState(t, "")
	state.applyResult(operationResult{kind: resultSearch, host: "plc.example.com",
		result: &adsutility.ProbeResult{Host: "plc.example.com", Reachable: false, Err: fmt.Errorf("nope")}})
	if len(state.targets) != 0 || !strings.Contains(state.Message(), "nope") {
		t.Fatalf("unreachable: targets = %v message = %q", state.targets, state.Message())
	}

	state.applyResult(operationResult{kind: resultSearch, host: "plc.example.com",
		result: &adsutility.ProbeResult{Host: "plc.example.com", Reachable: true, ResolveIP: "192.168.1.20"}})
	if len(state.targets) != 1 {
		t.Fatalf("targets = %v, want one", state.targets)
	}
	target := state.targets[0]
	if target.HostName != "plc.example.com" || target.Address != "192.168.1.20" ||
		!target.Connected || !target.Probed {
		t.Fatalf("target = %+v", target)
	}

	// Searching the same host again updates, never duplicates.
	state.applyResult(operationResult{kind: resultSearch, host: "plc.example.com",
		result: &adsutility.ProbeResult{Host: "plc.example.com", Reachable: true}})
	if len(state.targets) != 1 {
		t.Fatalf("targets after re-search = %v, want one", state.targets)
	}
}

func TestApplyRefreshResult(t *testing.T) {
	state := testState(t, "")
	state.targets = []Target{
		{HostName: "PLC-1", Address: "192.168.1.10"},
		{HostName: "PLC-2", Address: "192.168.1.11"},
	}
	state.applyResult(operationResult{kind: resultRefresh, probes: map[string]adsutility.ProbeResult{
		"192.168.1.10": {Host: "192.168.1.10", Reachable: true},
		"192.168.1.11": {Host: "192.168.1.11", Reachable: false},
	}})
	if !state.targets[0].Connected || !state.targets[0].Probed {
		t.Fatalf("target 0 = %+v", state.targets[0])
	}
	if state.targets[1].Connected || !state.targets[1].Probed {
		t.Fatalf("target 1 = %+v", state.targets[1])
	}
	if !strings.Contains(state.Message(), "refreshed") {
		t.Fatalf("message = %q", state.Message())
	}
}

func TestStartGuards(t *testing.T) {
	state := testState(t, "")

	// Empty search host: no operation.
	state.StartSearchHost("   ")
	if state.Busy() {
		t.Fatal("empty search host must not start an operation")
	}

	// Refresh without targets: message, no operation.
	state.StartRefreshStatus()
	if state.Busy() {
		t.Fatal("refresh without targets must not start an operation")
	}
	if !strings.Contains(state.Message(), "No targets") {
		t.Fatalf("message = %q, want the no-targets hint", state.Message())
	}

	// A real search host starts an operation (the probe of the loopback
	// AMS port succeeds or fails fast; the outcome settles the app).
	state.StartSearchHost("127.0.0.1")
	if !state.Busy() {
		t.Fatal("search must mark the app busy")
	}
	deadline := time.Now().Add(10 * time.Second)
	for state.Busy() && time.Now().Before(deadline) {
		state.DrainResults()
		time.Sleep(time.Millisecond)
	}
	if state.Busy() {
		t.Fatal("operation must settle")
	}
	if !strings.Contains(state.Message(), "Search 127.0.0.1") {
		t.Fatalf("message = %q, want the search outcome", state.Message())
	}
}

func TestDrainResultsBusyFlag(t *testing.T) {
	state := testState(t, "")
	state.results <- operationResult{kind: resultRefresh, probes: map[string]adsutility.ProbeResult{}}
	state.busy = true
	state.DrainResults()
	if state.Busy() {
		t.Fatal("busy must clear after draining")
	}
}

func TestSearchHostAccessor(t *testing.T) {
	state := testState(t, "")
	*state.SearchHost() = "plc.example.com"
	if *state.SearchHost() != "plc.example.com" {
		t.Fatal("SearchHost must bind the state field")
	}
}

func TestTargetStatus(t *testing.T) {
	if got := targetStatus(Target{}); got != "" {
		t.Fatalf("unprobed = %q, want empty", got)
	}
	if got := targetStatus(Target{Probed: true, Connected: true}); got != "yes" {
		t.Fatalf("probed+connected = %q, want yes", got)
	}
	if got := targetStatus(Target{Probed: true}); got != "no" {
		t.Fatalf("probed = %q, want no", got)
	}
}

func TestIpSuffix(t *testing.T) {
	if got := ipSuffix(""); got != "" {
		t.Fatalf("empty suffix = %q", got)
	}
	if got := ipSuffix("10.0.0.1"); got != " (10.0.0.1)" {
		t.Fatalf("suffix = %q", got)
	}
}

// mustNetID parses a NetId or fails the test.
func mustNetID(t *testing.T, text string) ams.NetId {
	t.Helper()
	netID, err := ams.ParseNetId(text)
	if err != nil {
		t.Fatalf("ParseNetId(%q): %v", text, err)
	}
	return netID
}
