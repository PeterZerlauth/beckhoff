// Package gui implements the AdsUtil immediate-mode user interface: a small
// hand-rolled draw/UI/font stack in the spirit of the RAD Debugger's
// ui/draw/font_cache layers — every frame, widgets render draw commands
// into an ARGB framebuffer, input is translated to per-frame events, and
// persistent widget state (cursor, scroll, focus) lives in a state map keyed
// by widget ID. The X11 backend (gui/x11) presents the framebuffer and feeds
// input events; this package is display-free and fully testable.
package gui

// Color is an ARGB color.
type Color struct{ R, G, B, A uint8 }

// Black is the fully opaque black color.
var Black = Color{A: 255}

// White is the fully opaque white color.
var White = Color{R: 255, G: 255, B: 255, A: 255}

// PackColor packs RGBA components into a Color.
func PackColor(r, g, b, a uint8) Color { return Color{R: r, G: g, B: b, A: a} }

// Point is an integer pixel coordinate.
type Point struct{ X, Y int }

// Rect is an integer pixel rectangle.
type Rect struct{ X, Y, W, H int }

// Contains reports whether p lies inside r (top-left inclusive, bottom-right
// exclusive).
func (r Rect) Contains(p Point) bool {
	return p.X >= r.X && p.X < r.X+r.W && p.Y >= r.Y && p.Y < r.Y+r.H
}

// Insets returns r shrunk by the given margins on every side.
func (r Rect) Insets(left, top, right, bottom int) Rect {
	return Rect{X: r.X + left, Y: r.Y + top, W: r.W - left - right, H: r.H - top - bottom}
}

// Key is a normalized special key.
type Key int

// Keys the immediate-mode UI understands beyond text input.
const (
	KeyNone Key = iota
	KeyEnter
	KeyEscape
	KeyTab
	KeyBacktab
	KeyBackspace
	KeyDelete
	KeyUp
	KeyDown
	KeyLeft
	KeyRight
	KeyHome
	KeyEnd
	KeyPageUp
	KeyPageDown
)

// KeyEvent is one key press; Rune carries the character when the key
// produces text (the backend collapses key events into it).
type KeyEvent struct {
	Key  Key
	Rune rune
}

// Input carries one frame's worth of user input into the UI.
type Input struct {
	// Mouse is the cursor position in pixels.
	Mouse Point
	// MouseDown is true while the primary button is held.
	MouseDown bool
	// MousePressed is true on the frame the button went down.
	MousePressed bool
	// MouseReleased is true on the frame the button came up.
	MouseReleased bool
	// Scroll is the wheel delta in lines (positive = up).
	Scroll float64
	// Keys holds the keys pressed this frame, in event order.
	Keys []KeyEvent
}

// HashID derives a stable widget ID from a string seed.
func HashID(seed string) uint64 {
	var hash uint64 = 1469598103934665603
	for i := 0; i < len(seed); i++ {
		hash ^= uint64(seed[i])
		hash *= 1099511628211
	}
	if hash == 0 {
		hash = 1
	}
	return hash
}
