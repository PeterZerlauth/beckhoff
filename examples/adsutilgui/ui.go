package main

import (
	"strings"

	"github.com/PeterZerlauth/beckhoff/adsutility/gui"
)

// Layout constants (pixels) of the 1200x780 window.
const (
	margin     = 16
	leftWidth  = 420
	rightX     = 452
	rightWidth = 732
)

// drawUI renders one frame of the AdsUtil window and reports whether the app
// keeps running (false = Close).
func drawUI(f *gui.Frame, state *AppState) bool {
	state.DrainResults()
	theme := f.Theme

	f.FillRect(gui.Rect{X: 0, Y: 0, W: f.Width(), H: f.Height()}, theme.Background)
	drawTitle(f, state)
	drawRoutesPanel(f, state)
	drawSearchRow(f, state)
	drawTargetsPanel(f, state)
	drawRouteForm(f, state)
	drawAdvancedSettings(f, state)
	if !drawBottomButtons(f, state) {
		return false
	}
	drawStatusBar(f, state)
	return true
}

// drawTitle renders the title row: app name plus the edited settings file.
func drawTitle(f *gui.Frame, state *AppState) {
	baseline := f.TextBaseline(gui.Rect{X: margin, Y: 8, H: 24})
	f.Text(margin, baseline, "AdsUtil — AMS Route Manager", f.Theme.Text)
	path := state.RouteFilePath()
	f.Text(f.Width()-margin-f.MeasureText(path), baseline, path, f.Theme.TextDim)
}

// drawRoutesPanel renders the AMS Routes table with the route actions.
func drawRoutesPanel(f *gui.Frame, state *AppState) {
	f.Panel(gui.Rect{X: margin, Y: 44, W: leftWidth, H: 600}, "AMS Routes", func(inner gui.Rect) {
		routes := state.Routes()
		columns := []gui.TableColumn{
			{Title: "Name", Width: 110},
			{Title: "Address", Width: 140},
			{Title: "NetId"},
			{Title: "Type", Width: 56},
		}
		rows := make([][]string, 0, len(routes))
		for _, route := range routes {
			rows = append(rows, []string{route.Name, route.Address, route.NetID.String(), route.Type})
		}
		result := f.Table(gui.HashID("routes-table"), inner.Insets(6, 6, 6, 6), columns, rows, state.SelectedRoute())
		if result.Selected >= 0 {
			state.SelectRoute(result.Selected)
		}
	})
	newArea := gui.Rect{X: margin, Y: 652, W: 130, H: 30}
	removeArea := gui.Rect{X: margin + 138, Y: 652, W: 130, H: 30}
	if f.Button(gui.HashID("new-route"), newArea, "New Route") {
		state.ClearRouteSelection()
	}
	if f.Button(gui.HashID("remove-route"), removeArea, "Remove Route") {
		if err := state.RemoveRoute(); err != nil {
			state.SetMessage("Error: " + err.Error())
		}
	}
}

// drawSearchRow renders the single-target search row and the broadcast
// search button.
func drawSearchRow(f *gui.Frame, state *AppState) {
	f.Label(gui.Rect{X: rightX, Y: 44, W: 106, H: 28}, "Host name / IP", f.Theme.Text)
	searchField := gui.Rect{X: rightX + 110, Y: 44, W: 356, H: 28}
	searchResult := f.TextField(gui.HashID("search-host"), searchField, state.SearchHost(), "host name or IP")
	if f.Button(gui.HashID("search"), gui.Rect{X: rightX + 474, Y: 44, W: 110, H: 28}, "Search") ||
		searchResult.Enter {
		state.StartSearchHost(*state.SearchHost())
	}
	if f.Button(gui.HashID("refresh"), gui.Rect{X: rightX + 592, Y: 44, W: 140, H: 28}, "Refresh Status") {
		state.StartRefreshStatus()
	}
	if f.Button(gui.HashID("broadcast"), gui.Rect{X: rightX, Y: 80, W: 160, H: 28}, "Broadcast Search") {
		state.StartBroadcastSearch()
	}
}

// drawTargetsPanel renders the discovered target list.
func drawTargetsPanel(f *gui.Frame, state *AppState) {
	f.Panel(gui.Rect{X: rightX, Y: 116, W: rightWidth, H: 168}, "Target systems", func(inner gui.Rect) {
		targets := state.Targets()
		columns := []gui.TableColumn{
			{Title: "Host Name", Width: 150},
			{Title: "Connected", Width: 84},
			{Title: "Address", Width: 118},
			{Title: "AmsNetId", Width: 150},
			{Title: "TwinCAT", Width: 84},
			{Title: "OS"},
		}
		rows := make([][]string, 0, len(targets))
		for _, target := range targets {
			rows = append(rows, []string{
				target.HostName,
				targetStatus(target),
				target.Address,
				target.NetID.String(),
				target.Version,
				target.OS,
			})
		}
		result := f.Table(gui.HashID("targets-table"), inner.Insets(6, 6, 6, 6), columns, rows, state.TargetIndex())
		if result.Selected >= 0 {
			state.SelectTarget(result.Selected)
		}
	})
}

// targetStatus renders the Connected column: empty until probed.
func targetStatus(target Target) string {
	if !target.Probed {
		return ""
	}
	if target.Connected {
		return "yes"
	}
	return "no"
}

// drawRouteForm renders the "Data of selected target system" form.
func drawRouteForm(f *gui.Frame, state *AppState) {
	form := state.Form()
	f.Panel(gui.Rect{X: rightX, Y: 292, W: rightWidth, H: 236}, "Data of selected target system", func(inner gui.Rect) {
		labelX := inner.X + 8
		fieldX := inner.X + 216
		rowHeight := (inner.H - 6) / 6
		rowY := func(index int) int { return inner.Y + 6 + index*rowHeight }
		fieldH := rowHeight - 4

		// Row label helper: dim label on the left, field content via drawField.
		label := func(index int, text string) {
			f.Label(gui.Rect{X: labelX, Y: rowY(index), W: 200, H: fieldH}, text, f.Theme.TextDim)
		}

		label(0, "Route name (target)")
		f.TextField(gui.HashID("form-name"),
			gui.Rect{X: fieldX, Y: rowY(0), W: 280, H: fieldH}, &form.RouteName, "")

		label(1, "AmsNetId")
		f.TextField(gui.HashID("form-netid"),
			gui.Rect{X: fieldX, Y: rowY(1), W: 160, H: fieldH}, &form.NetID, "")

		label(2, "Transport type")
		f.Label(gui.Rect{X: fieldX, Y: rowY(2), W: 160, H: fieldH}, "TCP/IP", f.Theme.Text)

		label(3, "Address info")
		f.TextField(gui.HashID("form-address"),
			gui.Rect{X: fieldX, Y: rowY(3), W: 170, H: fieldH}, &form.Address, "")
		addressKind := 0
		if form.AddressByIP {
			addressKind = 1
		}
		kind, changed := f.RadioRow(gui.HashID("address-kind"),
			gui.Rect{X: fieldX + 182, Y: rowY(3), W: 300, H: fieldH},
			[]string{"Host name", "IP address"}, addressKind)
		if changed {
			form.AddressByIP = kind == 1
		}

		label(4, "Connection timeout (s)")
		f.TextField(gui.HashID("form-timeout"),
			gui.Rect{X: fieldX, Y: rowY(4), W: 100, H: fieldH}, &form.TimeoutSeconds, "")

		label(5, "Max fragment size (bytes)")
		f.TextField(gui.HashID("form-maxfragment"),
			gui.Rect{X: fieldX, Y: rowY(5), W: 100, H: fieldH}, &form.MaxFragmentBytes, "")
	})
}

// drawAdvancedSettings renders the "Route related settings" row and, when
// expanded, the advanced route options.
func drawAdvancedSettings(f *gui.Frame, state *AppState) {
	f.Label(gui.Rect{X: rightX, Y: 536, W: 300, H: 26}, "Route related settings", f.Theme.TextDim)
	if f.Button(gui.HashID("advanced-toggle"),
		gui.Rect{X: rightX + rightWidth - 150, Y: 536, W: 150, H: 26}, "Advanced settings") {
		state.ToggleAdvanced()
	}
	if !state.AdvancedOpen() {
		return
	}
	form := state.Form()
	f.Panel(gui.Rect{X: rightX, Y: 568, W: rightWidth, H: 116}, "", func(inner gui.Rect) {
		unidirectional, changed := f.CheckBox(gui.HashID("unidirectional"),
			gui.Rect{X: inner.X + 8, Y: inner.Y + 6, W: 150, H: 24}, "Unidirectional", form.Unidirectional)
		if changed {
			form.Unidirectional = unidirectional
		}
		f.Label(gui.Rect{X: inner.X + 170, Y: inner.Y + 6, W: 540, H: 24},
			"calls from the peer are not created", f.Theme.TextDim)

		autoConnect, changed := f.CheckBox(gui.HashID("autoconnect"),
			gui.Rect{X: inner.X + 8, Y: inner.Y + 34, W: 150, H: 24}, "Auto-connect", form.AutoConnect)
		if changed {
			form.AutoConnect = autoConnect
		}

		f.Label(gui.Rect{X: inner.X + 8, Y: inner.Y + 62, W: 240, H: 24},
			"Auto-connect delay (ms)", f.Theme.TextDim)
		f.TextField(gui.HashID("autoconnect-delay"),
			gui.Rect{X: inner.X + 256, Y: inner.Y + 62, W: 110, H: 24}, &form.AutoConnectDelay, "")
	})
}

// drawBottomButtons renders the Add/Save Route and Close buttons.
func drawBottomButtons(f *gui.Frame, state *AppState) bool {
	addLabel := "Add Route"
	if state.SelectedRoute() >= 0 {
		addLabel = "Save Route"
	}
	if f.Button(gui.HashID("add-route"),
		gui.Rect{X: rightX + rightWidth - 234, Y: 692, W: 120, H: 32}, addLabel) {
		if err := state.SaveRoute(); err != nil {
			state.SetMessage("Error: " + err.Error())
		}
	}
	if f.Button(gui.HashID("close"),
		gui.Rect{X: rightX + rightWidth - 106, Y: 692, W: 106, H: 32}, "Close") {
		return false
	}
	return true
}

// drawStatusBar renders the bottom status line; errors show in the error
// color, an empty state reports "Ready".
func drawStatusBar(f *gui.Frame, state *AppState) {
	statusBar := gui.Rect{X: 0, Y: 740, W: f.Width(), H: 40}
	f.FillRect(statusBar, f.Theme.Panel)
	f.Line(0, statusBar.Y, f.Width(), statusBar.Y, f.Theme.PanelBorder)
	message, color := state.Message(), f.Theme.Text
	switch {
	case state.RoutesErr() != "":
		message, color = state.RoutesErr(), f.Theme.Error
	case strings.HasPrefix(message, "Error:"):
		color = f.Theme.Error
	case message == "":
		message, color = "Ready", f.Theme.TextDim
	}
	f.Label(gui.Rect{X: margin, Y: statusBar.Y + 8, W: f.Width() - 2*margin, H: 24}, message, color)
}
