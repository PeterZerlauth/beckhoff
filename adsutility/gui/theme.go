package gui

// Theme is the dark RAD Debugger-style palette: near-black backgrounds,
// light-gray text, a blue selection accent and muted borders.
type Theme struct {
	// Background is the window background.
	Background Color
	// Panel is the panel fill, one step above the background.
	Panel Color
	// PanelBorder is the panel outline.
	PanelBorder Color
	// Text is the default foreground.
	Text Color
	// TextDim is secondary text (placeholders, disabled controls).
	TextDim Color
	// Accent marks focus, selection and active controls.
	Accent Color
	// AccentText is the foreground on an accent fill.
	AccentText Color
	// Button is the button fill; ButtonHover and ButtonActive are the
	// hover/pressed steps.
	Button       Color
	ButtonHover  Color
	ButtonActive Color
	// Field is the text-field fill; FieldFocus is the focused step.
	Field      Color
	FieldFocus Color
	// Header is the table header fill.
	Header Color
	// RowAlternate tints even table rows.
	RowAlternate Color
	// Error is the error-message foreground.
	Error Color
}

// DarkTheme returns the default dark theme.
func DarkTheme() Theme {
	return Theme{
		Background:   Color{R: 0x1e, G: 0x1e, B: 0x1e, A: 255},
		Panel:        Color{R: 0x25, G: 0x25, B: 0x26, A: 255},
		PanelBorder:  Color{R: 0x3f, G: 0x3f, B: 0x46, A: 255},
		Text:         Color{R: 0xd4, G: 0xd4, B: 0xd4, A: 255},
		TextDim:      Color{R: 0x8a, G: 0x8a, B: 0x8a, A: 255},
		Accent:       Color{R: 0x0e, G: 0x63, B: 0xb3, A: 255},
		AccentText:   Color{R: 0xff, G: 0xff, B: 0xff, A: 255},
		Button:       Color{R: 0x33, G: 0x33, B: 0x35, A: 255},
		ButtonHover:  Color{R: 0x3f, G: 0x3f, B: 0x43, A: 255},
		ButtonActive: Color{R: 0x1a, G: 0x5c, B: 0x99, A: 255},
		Field:        Color{R: 0x2d, G: 0x2d, B: 0x30, A: 255},
		FieldFocus:   Color{R: 0x1a, G: 0x3d, B: 0x5c, A: 255},
		Header:       Color{R: 0x2a, G: 0x2d, B: 0x32, A: 255},
		RowAlternate: Color{R: 0x28, G: 0x28, B: 0x2a, A: 255},
		Error:        Color{R: 0xe0, G: 0x6c, B: 0x5a, A: 255},
	}
}
