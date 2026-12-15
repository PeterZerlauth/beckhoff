package gui

// Button draws a button and reports a click.
func (f *Frame) Button(id uint64, area Rect, label string) bool {
	state := f.widget(id)
	inside := area.Contains(f.Input.Mouse)
	if inside {
		f.hover = id
	}
	if f.Input.MousePressed && inside {
		state.active = true
	}
	clicked := false
	if f.Input.MouseReleased {
		if state.active && inside {
			clicked = true
		}
		state.active = false
	}
	fill := f.Theme.Button
	switch {
	case state.active:
		fill = f.Theme.ButtonActive
	case inside:
		fill = f.Theme.ButtonHover
	}
	f.FillRect(area, fill)
	f.StrokeRect(area, f.Theme.PanelBorder)
	width := f.MeasureText(label)
	f.Text(area.X+(area.W-width)/2, f.TextBaseline(area), label, f.Theme.Text)
	return clicked
}

// TextFieldResult carries a text field's interactions for one frame.
type TextFieldResult struct {
	// Changed reports a value edit this frame.
	Changed bool
	// Enter reports the Enter key while focused.
	Enter bool
	// Escape reports the Escape key while focused.
	Escape bool
}

// TextField draws an editable field bound to value. The focused field
// consumes the frame's text keys (runes) and special keys; the cursor
// persists per field. Clicking a field focuses it; Escape defocuses.
func (f *Frame) TextField(id uint64, area Rect, value *string, placeholder string) TextFieldResult {
	var result TextFieldResult
	state := f.widget(id)
	focused := f.focus == id
	if area.Contains(f.Input.Mouse) {
		f.hover = id
		if f.Input.MousePressed {
			f.focus = id
			focused = true
			runes := []rune(*value)
			if state.cursor > len(runes) {
				state.cursor = len(runes)
			}
		}
	}
	if focused {
		runes := []rune(*value)
		for _, r := range f.typedText {
			runes = append(runes, 0)
			copy(runes[state.cursor+1:], runes[state.cursor:])
			runes[state.cursor] = r
			state.cursor++
			result.Changed = true
		}
		for _, event := range f.Input.Keys {
			switch event.Key {
			case KeyBackspace:
				if state.cursor > 0 {
					runes = append(runes[:state.cursor-1], runes[state.cursor:]...)
					state.cursor--
					result.Changed = true
				}
			case KeyDelete:
				if state.cursor < len(runes) {
					runes = append(runes[:state.cursor], runes[state.cursor+1:]...)
					result.Changed = true
				}
			case KeyLeft:
				if state.cursor > 0 {
					state.cursor--
				}
			case KeyRight:
				if state.cursor < len(runes) {
					state.cursor++
				}
			case KeyHome:
				state.cursor = 0
			case KeyEnd:
				state.cursor = len(runes)
			case KeyEnter:
				result.Enter = true
			case KeyEscape:
				f.focus = 0
				focused = false
				result.Escape = true
			}
		}
		if result.Changed {
			*value = string(runes)
		}
	}

	fill := f.Theme.Field
	if focused {
		fill = f.Theme.FieldFocus
	}
	f.FillRect(area, fill)
	f.StrokeRect(area, f.Theme.PanelBorder)
	const pad = 4
	text := *value
	color := f.Theme.Text
	if text == "" && !focused && placeholder != "" {
		text = placeholder
		color = f.Theme.TextDim
	}
	f.PushClip(area.Insets(pad, 0, pad, 0))
	baseline := f.TextBaseline(area)
	f.Text(area.X+pad, baseline, text, color)
	if focused {
		valueRunes := []rune(*value)
		cursorRunes := min(state.cursor, len(valueRunes))
		cursorX := area.X + pad + f.MeasureText(string(valueRunes[:cursorRunes]))
		if cursorX < area.X+area.W-pad {
			f.FillRect(Rect{cursorX, area.Y + 2, 1, area.H - 4}, f.Theme.Text)
		}
	}
	f.PopClip()
	return result
}

// CheckBox draws a labeled checkbox and returns the new checked state and
// whether it changed; the caller owns the checked state.
func (f *Frame) CheckBox(id uint64, area Rect, label string, checked bool) (bool, bool) {
	state := f.widget(id)
	inside := area.Contains(f.Input.Mouse)
	const boxSize = 13
	box := Rect{area.X, area.Y + (area.H-boxSize)/2, boxSize, boxSize}
	if inside {
		f.hover = id
	}
	if f.Input.MousePressed && inside {
		state.active = true
	}
	clicked := false
	if f.Input.MouseReleased {
		if state.active && inside {
			clicked = true
		}
		state.active = false
	}
	f.FillRect(box, f.Theme.Field)
	f.StrokeRect(box, f.Theme.PanelBorder)
	if checked {
		f.FillRect(box.Insets(3, 3, 3, 3), f.Theme.Accent)
	}
	f.Text(area.X+boxSize+6, f.TextBaseline(area), label, f.Theme.Text)
	return checked != clicked, clicked
}

// RadioRow draws a horizontal radio group and returns the new selection and
// whether it changed.
func (f *Frame) RadioRow(id uint64, area Rect, options []string, selected int) (int, bool) {
	const (
		circleDiameter = 11
		gap            = 18
	)
	changed := -1
	x := area.X
	baseline := f.TextBaseline(area)
	for i, option := range options {
		cx := x + circleDiameter/2
		cy := area.Y + area.H/2
		f.StrokeCircle(cx, cy, circleDiameter/2, f.Theme.PanelBorder)
		if i == selected {
			f.FillCircle(cx, cy, circleDiameter/2-3, f.Theme.Accent)
		}
		labelWidth := f.Text(x+circleDiameter+4, baseline, option, f.Theme.Text)
		segment := Rect{x, area.Y, circleDiameter + 4 + labelWidth + gap/2, area.H}
		if segment.Contains(f.Input.Mouse) {
			f.hover = id
			if f.Input.MousePressed && i != selected {
				changed = i
			}
		}
		x += circleDiameter + 4 + labelWidth + gap
	}
	if changed >= 0 {
		return changed, true
	}
	return selected, false
}

// TableColumn describes one table column; Width <= 0 shares the remaining
// width equally with the other flexible columns.
type TableColumn struct {
	Title string
	Width int
}

// TableResult carries a table's interactions for one frame.
type TableResult struct {
	// Selected is the row index clicked this frame, or -1 when none.
	Selected int
	// HeaderClicked is the header column index clicked, or -1.
	HeaderClicked int
}

// Table draws a scrollable table with a header row and text rows. selected
// is the current selection (-1: none); the scroll offset persists per table
// ID and the selected row is scrolled into view. Wheel-over scrolls the body.
func (f *Frame) Table(id uint64, area Rect, columns []TableColumn, rows [][]string, selected int) TableResult {
	result := TableResult{Selected: -1, HeaderClicked: -1}
	state := f.widget(id)
	fontHeight := f.font.Height()
	headerHeight := fontHeight + 8
	body := Rect{X: area.X, Y: area.Y + headerHeight, W: area.W, H: area.H - headerHeight}
	if body.H < fontHeight {
		body.H = fontHeight
	}
	rowHeight := fontHeight + 6
	visibleRows := body.H / rowHeight

	// Column widths: fixed columns keep their width, flexible columns share
	// what is left.
	widths := make([]int, len(columns))
	remaining := area.W
	flexCount := 0
	for i, column := range columns {
		if column.Width > 0 {
			widths[i] = column.Width
			remaining -= column.Width
		} else {
			flexCount++
		}
	}
	if flexCount > 0 {
		share := max(remaining/flexCount, 40)
		for i, column := range columns {
			if column.Width <= 0 {
				widths[i] = share
			}
		}
	}

	// Scroll the selection into view.
	if selected >= 0 && selected < len(rows) {
		if selected < state.scrollY {
			state.scrollY = selected
		}
		if selected >= state.scrollY+visibleRows && visibleRows > 0 {
			state.scrollY = selected - visibleRows + 1
		}
	}
	maxScroll := max(len(rows)-visibleRows, 0)
	if state.scrollY > maxScroll {
		state.scrollY = maxScroll
	}
	if state.scrollY < 0 {
		state.scrollY = 0
	}

	// Wheel scrolling over the body.
	if body.Contains(f.Input.Mouse) && f.Input.Scroll != 0 {
		state.scrollY += int(-f.Input.Scroll)
		if state.scrollY < 0 {
			state.scrollY = 0
		}
		if state.scrollY > maxScroll {
			state.scrollY = maxScroll
		}
	}

	// Header.
	f.FillRect(Rect{area.X, area.Y, area.W, headerHeight}, f.Theme.Header)
	if area.Contains(Point{f.Input.Mouse.X, f.Input.Mouse.Y}) && f.Input.MousePressed &&
		f.Input.Mouse.Y >= area.Y && f.Input.Mouse.Y < area.Y+headerHeight {
		x := area.X
		for i, width := range widths {
			if x <= f.Input.Mouse.X && f.Input.Mouse.X < x+width {
				result.HeaderClicked = i
				break
			}
			x += width
		}
	}
	x := area.X
	for i, column := range columns {
		f.PushClip(Rect{X: x, Y: area.Y, W: widths[i], H: headerHeight})
		f.Text(x+4, f.TextBaseline(Rect{Y: area.Y, H: headerHeight}), column.Title, f.Theme.Text)
		f.PopClip()
		x += widths[i]
	}
	f.FillRect(Rect{area.X, area.Y + headerHeight - 1, area.W, 1}, f.Theme.PanelBorder)

	// Body rows.
	f.PushClip(body)
	for row := state.scrollY; row < len(rows) && row < state.scrollY+visibleRows; row++ {
		y := body.Y + (row-state.scrollY)*rowHeight
		fg := f.Theme.Text
		switch {
		case row == selected:
			f.FillRect(Rect{area.X, y, area.W, rowHeight}, f.Theme.Accent)
			fg = f.Theme.AccentText
		case row%2 == 1:
			f.FillRect(Rect{area.X, y, area.W, rowHeight}, f.Theme.RowAlternate)
		}
		x := area.X
		for i, cell := range rows[row] {
			if i >= len(widths) {
				break
			}
			f.PushClip(Rect{X: x, Y: y, W: widths[i], H: rowHeight})
			f.Text(x+4, f.TextBaseline(Rect{Y: y, H: rowHeight}), cell, fg)
			f.PopClip()
			x += widths[i]
		}
	}
	f.PopClip()

	// Row clicks.
	if body.Contains(f.Input.Mouse) && f.Input.MousePressed {
		row := state.scrollY + (f.Input.Mouse.Y-body.Y)/rowHeight
		if row >= 0 && row < len(rows) {
			result.Selected = row
		}
	}
	return result
}

// Panel draws a titled panel and calls draw with the inner content rect.
func (f *Frame) Panel(area Rect, title string, draw func(inner Rect)) {
	f.FillRect(area, f.Theme.Panel)
	f.StrokeRect(area, f.Theme.PanelBorder)
	const pad = 8
	titleHeight := 0
	if title != "" {
		f.Text(area.X+pad, area.Y+pad+f.font.Height()/2+2, title, f.Theme.TextDim)
		titleHeight = f.font.Height() + pad
	}
	inner := area.Insets(pad, pad+titleHeight, pad, pad)
	draw(inner)
}

// Label draws left-aligned, vertically centered text, clipped to area.
func (f *Frame) Label(area Rect, text string, color Color) {
	f.PushClip(area)
	f.Text(area.X, f.TextBaseline(area), text, color)
	f.PopClip()
}

// FillCircle fills a disc with the given center and radius (pixel-exact via
// the distance check; good enough for radio/check indicators).
func (f *Frame) FillCircle(cx, cy, radius int, c Color) {
	r2 := radius * radius
	for y := cy - radius; y <= cy+radius; y++ {
		for x := cx - radius; x <= cx+radius; x++ {
			dx, dy := x-cx, y-cy
			if dx*dx+dy*dy <= r2 {
				f.putPixel(x, y, c)
			}
		}
	}
}

// StrokeCircle outlines a disc with a one-pixel ring.
func (f *Frame) StrokeCircle(cx, cy, radius int, c Color) {
	outer := (radius + 1) * (radius + 1)
	inner := (radius - 1) * (radius - 1)
	for y := cy - radius - 1; y <= cy+radius+1; y++ {
		for x := cx - radius - 1; x <= cx+radius+1; x++ {
			dx, dy := x-cx, y-cy
			d2 := dx*dx + dy*dy
			if d2 <= outer && d2 >= inner {
				f.putPixel(x, y, c)
			}
		}
	}
}
