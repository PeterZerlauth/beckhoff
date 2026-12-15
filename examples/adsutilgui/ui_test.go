package main

import (
	"path/filepath"
	"testing"

	"github.com/PeterZerlauth/beckhoff/adsutility/gui"
)

// uiFrame creates a frame at the app's window size.
func uiFrame(t testing.TB) *gui.Frame {
	t.Helper()
	font, err := gui.NewFont(14)
	if err != nil {
		t.Fatalf("font: %v", err)
	}
	return gui.NewFrame(1200, 780, font, gui.DarkTheme())
}

// tableRowCenter returns the center point of the given body row of a table
// inside a panel at the given area, mirroring the Table widget's row layout.
func tableRowCenter(f *gui.Frame, panel gui.Rect, row int) gui.Point {
	fontHeight := f.Font().Height()
	titleHeight := fontHeight + 8
	inner := panel.Insets(8, 8+titleHeight, 8, 8)
	tableArea := inner.Insets(6, 6, 6, 6)
	headerHeight := fontHeight + 8
	rowHeight := fontHeight + 6
	y := tableArea.Y + headerHeight + row*rowHeight + rowHeight/2
	return gui.Point{X: tableArea.X + 50, Y: y}
}

// click sends a press frame and a release frame at p through drawUI.
func click(t *testing.T, f *gui.Frame, state *AppState, p gui.Point) bool {
	t.Helper()
	quit := false
	f.BeginFrame(gui.Input{Mouse: p, MouseDown: true, MousePressed: true})
	quit = drawUI(f, state)
	f.BeginFrame(gui.Input{Mouse: p, MouseReleased: true})
	quit = drawUI(f, state) || quit
	return quit
}

func TestDrawUIRenders(t *testing.T) {
	state := testState(t, twoRoutes)
	f := uiFrame(t)
	f.BeginFrame(gui.Input{})
	if !drawUI(f, state) {
		t.Fatal("drawUI must keep running")
	}
}

func TestDrawUICloseButton(t *testing.T) {
	state := testState(t, "")
	f := uiFrame(t)
	// The Close button sits at {1078, 692, 106, 32}.
	if !click(t, f, state, gui.Point{X: 1131, Y: 708}) {
		t.Fatal("Close button must end the app")
	}
}

func TestDrawUIAddRouteButton(t *testing.T) {
	state := testState(t, "")
	form := state.Form()
	form.RouteName, form.NetID, form.Address = "PLC-9", "192.168.1.9.1.1", "192.168.1.9"
	f := uiFrame(t)
	// The Add Route button sits at {950, 692, 120, 32}.
	click(t, f, state, gui.Point{X: 1010, Y: 708})
	if len(state.Routes()) != 1 || state.Routes()[0].Name != "PLC-9" {
		t.Fatalf("routes = %v, want PLC-9 added", state.Routes())
	}
}

func TestDrawUIClickRouteRow(t *testing.T) {
	state := testState(t, twoRoutes)
	f := uiFrame(t)
	panel := gui.Rect{X: margin, Y: 44, W: leftWidth, H: 600}
	point := tableRowCenter(f, panel, 0)
	f.BeginFrame(gui.Input{Mouse: point, MouseDown: true, MousePressed: true})
	drawUI(f, state)
	if state.SelectedRoute() != 0 {
		t.Fatalf("selected route = %d, want 0", state.SelectedRoute())
	}
	if state.Form().RouteName != "PLC-1" {
		t.Fatalf("form name = %q, want PLC-1", state.Form().RouteName)
	}
}

func TestDrawUIClickTargetRow(t *testing.T) {
	state := testState(t, "")
	state.targets = []Target{{HostName: "PLC-1", Address: "192.168.1.10"}}
	f := uiFrame(t)
	panel := gui.Rect{X: rightX, Y: 116, W: rightWidth, H: 168}
	point := tableRowCenter(f, panel, 0)
	f.BeginFrame(gui.Input{Mouse: point, MouseDown: true, MousePressed: true})
	drawUI(f, state)
	if state.TargetIndex() != 0 {
		t.Fatalf("target index = %d, want 0", state.TargetIndex())
	}
	if state.Form().Address != "192.168.1.10" {
		t.Fatalf("form address = %q", state.Form().Address)
	}
}

func TestDrawUISearchFieldFocus(t *testing.T) {
	state := testState(t, "")
	f := uiFrame(t)
	// The search field sits at {562, 44, 356, 28}.
	f.BeginFrame(gui.Input{Mouse: gui.Point{X: 700, Y: 58}, MouseDown: true, MousePressed: true})
	drawUI(f, state)
	if f.Focus() != gui.HashID("search-host") {
		t.Fatalf("focus = %d, want the search field", f.Focus())
	}
}

func TestDrawUIAdvancedToggle(t *testing.T) {
	state := testState(t, "")
	f := uiFrame(t)
	// The Advanced settings button sits at {1034, 536, 150, 26}.
	click(t, f, state, gui.Point{X: 1109, Y: 549})
	if !state.AdvancedOpen() {
		t.Fatal("advanced settings must open")
	}
	// Render once with the panel open (exercises the checkbox/field draws).
	f.BeginFrame(gui.Input{})
	drawUI(f, state)
}

func TestDrawUIBroadcastButton(t *testing.T) {
	state := testState(t, "")
	f := uiFrame(t)
	// The Broadcast Search button sits at {452, 80, 160, 28}. Clicking it
	// starts a real (time-boxed) broadcast search; the busy flag flips
	// synchronously. The test does not wait out the search timeout — the
	// background operation settles on its own into the results channel.
	if !click(t, f, state, gui.Point{X: 530, Y: 94}) {
		t.Fatal("broadcast search must not close the app")
	}
	if !state.Busy() {
		t.Fatal("broadcast search must mark the app busy")
	}
}

func TestDrawUIMissingFileMessage(t *testing.T) {
	state := testState(t, "")
	f := uiFrame(t)
	f.BeginFrame(gui.Input{})
	drawUI(f, state)
	if state.RoutesErr() != "" {
		t.Fatalf("RoutesErr = %q, want empty for a missing file", state.RoutesErr())
	}
}

func TestAppStateRouteFilePath(t *testing.T) {
	state := testState(t, "")
	if filepath.Base(state.RouteFilePath()) != "settings.json" {
		t.Fatalf("route file path = %q", state.RouteFilePath())
	}
}

func BenchmarkDrawUI(b *testing.B) {
	font, err := gui.NewFont(14)
	if err != nil {
		b.Fatalf("font: %v", err)
	}
	state := NewAppState(filepath.Join(b.TempDir(), "settings.json"))
	for _, route := range []string{"PLC-1", "PLC-2", "PLC-3"} {
		form := state.Form()
		form.RouteName, form.NetID, form.Address = route, "192.168.1.1.1", "192.168.1.1"
		form.NetID = "192.168.1.1." + route[4:] + ".1"
		if err := state.SaveRoute(); err != nil {
			b.Fatalf("seed route: %v", err)
		}
	}
	state.targets = []Target{
		{HostName: "PLC-1", Address: "192.168.1.10", Probed: true, Connected: true},
		{HostName: "PLC-2", Address: "192.168.1.11", Probed: true},
	}
	frame := gui.NewFrame(1200, 780, font, gui.DarkTheme())
	b.ReportAllocs()
	for b.Loop() {
		frame.BeginFrame(gui.Input{})
		drawUI(frame, state)
	}
}
