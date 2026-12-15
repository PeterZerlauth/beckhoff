package gui

// Frame is one immediate-mode frame: an ARGB framebuffer plus the clip
// stack, the current input and the persistent widget state — the RAD
// Debugger draw-layer equivalent. Widgets render into it each frame; nothing
// is retained between frames except the state map.
type Frame struct {
	width     int
	height    int
	pix       []uint32 // ARGB, row-major
	clip      Rect
	clipStack []Rect
	font      *Font
	Theme     Theme
	Input     Input

	focus  uint64 // focused widget ID; 0 is none
	hover  uint64 // widget under the mouse; 0 is none
	states map[uint64]*widgetState
	// typedText collects text keys for the focused field during the frame.
	typedText []rune
}

// widgetState is the persistent per-widget state: text-field cursor, list
// scroll and the pressed/hover interaction flags.
type widgetState struct {
	cursor  int
	scrollY int
	active  bool
	hover   bool
	// value remembers the last rendered value for change detection.
	value string
}

// NewFrame creates a frame with the given pixel size, font and theme. The
// framebuffer starts opaque black.
func NewFrame(width, height int, font *Font, theme Theme) *Frame {
	pix := make([]uint32, width*height)
	black := packColor(Black)
	for i := range pix {
		pix[i] = black
	}
	return &Frame{
		width:  width,
		height: height,
		pix:    pix,
		clip:   Rect{W: width, H: height},
		font:   font,
		Theme:  theme,
		states: make(map[uint64]*widgetState),
	}
}

// Width is the framebuffer width in pixels.
func (f *Frame) Width() int { return f.width }

// Height is the framebuffer height in pixels.
func (f *Frame) Height() int { return f.height }

// Pixels returns the ARGB framebuffer (row-major, width*height entries).
func (f *Frame) Pixels() []uint32 { return f.pix }

// Pixel returns the color of one pixel (clipped reads return black).
func (f *Frame) Pixel(x, y int) Color {
	if x < 0 || y < 0 || x >= f.width || y >= f.height {
		return Black
	}
	p := f.pix[y*f.width+x]
	return Color{R: uint8(p >> 16), G: uint8(p >> 8), B: uint8(p), A: uint8(p >> 24)}
}

// Font returns the frame font.
func (f *Frame) Font() *Font { return f.font }

// Focus is the focused widget ID (0 is none); widgets set it by clicking a
// text field.
func (f *Frame) Focus() uint64 { return f.focus }

// SetFocus moves the keyboard focus.
func (f *Frame) SetFocus(id uint64) { f.focus = id }

// BeginFrame starts a new frame with the given input.
func (f *Frame) BeginFrame(input Input) {
	f.Input = input
	f.clip = Rect{W: f.width, H: f.height}
	f.clipStack = f.clipStack[:0]
	f.hover = 0
	f.typedText = f.typedText[:0]
	for _, event := range input.Keys {
		if event.Rune != 0 {
			f.typedText = append(f.typedText, event.Rune)
		}
	}
}

// widget returns the persistent state of a widget, creating it on first use.
func (f *Frame) widget(id uint64) *widgetState {
	state, ok := f.states[id]
	if !ok {
		state = &widgetState{}
		f.states[id] = state
	}
	return state
}

// FillRect fills a rectangle, clipped to the current clip.
func (f *Frame) FillRect(r Rect, c Color) {
	r = f.clipIntersection(r)
	if r.W <= 0 || r.H <= 0 {
		return
	}
	packed := packColor(c)
	for y := r.Y; y < r.Y+r.H; y++ {
		row := f.pix[y*f.width : y*f.width+f.width]
		for x := r.X; x < r.X+r.W; x++ {
			row[x] = packed
		}
	}
}

// StrokeRect outlines a rectangle with one-pixel lines, clipped.
func (f *Frame) StrokeRect(r Rect, c Color) {
	f.FillRect(Rect{r.X, r.Y, r.W, 1}, c)
	f.FillRect(Rect{r.X, r.Y + r.H - 1, r.W, 1}, c)
	f.FillRect(Rect{r.X, r.Y, 1, r.H}, c)
	f.FillRect(Rect{r.X + r.W - 1, r.Y, 1, r.H}, c)
}

// Line draws a one-pixel line (Bresenham), clipped.
func (f *Frame) Line(x0, y0, x1, y1 int, c Color) {
	dx, dy := abs(x1-x0), abs(y1-y0)
	sx, sy := step(x0, x1), step(y0, y1)
	err := dx - dy
	for {
		f.putPixel(x0, y0, c)
		if x0 == x1 && y0 == y1 {
			return
		}
		e2 := 2 * err
		if e2 > -dy {
			err -= dy
			x0 += sx
		}
		if e2 < dx {
			err += dx
			y0 += sy
		}
	}
}

// PushClip intersects the current clip with r.
func (f *Frame) PushClip(r Rect) {
	f.clipStack = append(f.clipStack, f.clip)
	f.clip = f.clipIntersection(r)
}

// PopClip restores the previous clip.
func (f *Frame) PopClip() {
	if len(f.clipStack) == 0 {
		return
	}
	f.clip = f.clipStack[len(f.clipStack)-1]
	f.clipStack = f.clipStack[:len(f.clipStack)-1]
}

// Text renders text with the pen at (x, y) — y is the baseline — and returns
// the rendered width in pixels.
func (f *Frame) Text(x, y int, text string, c Color) int {
	penX := x
	for _, r := range text {
		entry, ok := f.font.Glyph(r)
		if !ok {
			penX += f.font.Advance(r)
			continue
		}
		if entry.w > 0 {
			f.blitGlyph(entry, penX+entry.offX, y+entry.offY, c)
		}
		penX += entry.advance
	}
	return penX - x
}

// MeasureText returns the rendered width of a string.
func (f *Frame) MeasureText(text string) int { return f.font.Measure(text) }

// TextBaseline returns the baseline Y that vertically centers one line of
// text inside area.
func (f *Frame) TextBaseline(area Rect) int {
	return area.Y + (area.H-f.font.Height())/2 + f.font.Ascent()
}

// blitGlyph alpha-blends one atlas glyph into the framebuffer, clipped. The
// framebuffer is opaque (the app fills the background first), so the blend
// keeps the destination alpha at 255.
func (f *Frame) blitGlyph(entry glyphEntry, x, y int, c Color) {
	r := f.clipIntersection(Rect{x, y, entry.w, entry.h})
	if r.W <= 0 || r.H <= 0 {
		return
	}
	atlas := f.font.atlas
	atlasW := f.font.atlasW
	cA := uint32(c.A)
	for gy := r.Y; gy < r.Y+r.H; gy++ {
		atlasY := entry.y + (gy - y)
		for gx := r.X; gx < r.X+r.W; gx++ {
			atlasX := entry.x + (gx - x)
			p := f.pix[gy*f.width+gx]
			coverage := uint32(atlas[atlasY*atlasW+atlasX]) >> 24
			if coverage == 0 {
				continue
			}
			effA := cA * coverage / 255
			if effA == 0 {
				continue
			}
			dr, dg, db := (p>>16)&0xff, (p>>8)&0xff, p&0xff
			invA := 255 - effA
			nr := (uint32(c.R)*effA + dr*invA) / 255
			ng := (uint32(c.G)*effA + dg*invA) / 255
			nb := (uint32(c.B)*effA + db*invA) / 255
			f.pix[gy*f.width+gx] = 0xff000000 | nr<<16 | ng<<8 | nb
		}
	}
}

// putPixel writes one pixel, clipped.
func (f *Frame) putPixel(x, y int, c Color) {
	if x < f.clip.X || y < f.clip.Y || x >= f.clip.X+f.clip.W || y >= f.clip.Y+f.clip.H {
		return
	}
	f.pix[y*f.width+x] = packColor(c)
}

// clipIntersection intersects r with the current clip.
func (f *Frame) clipIntersection(r Rect) Rect {
	x0, y0 := max(r.X, f.clip.X), max(r.Y, f.clip.Y)
	x1, y1 := min(r.X+r.W, f.clip.X+f.clip.W), min(r.Y+r.H, f.clip.Y+f.clip.H)
	if x1 <= x0 || y1 <= y0 {
		return Rect{}
	}
	return Rect{X: x0, Y: y0, W: x1 - x0, H: y1 - y0}
}

// packColor packs a Color into ARGB.
func packColor(c Color) uint32 {
	return uint32(c.A)<<24 | uint32(c.R)<<16 | uint32(c.G)<<8 | uint32(c.B)
}

func abs(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

func step(from, to int) int {
	if from < to {
		return 1
	}
	return -1
}
