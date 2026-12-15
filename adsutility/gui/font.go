package gui

import (
	_ "embed"
	"fmt"
	"image"
	"math"

	"golang.org/x/image/font"
	"golang.org/x/image/font/opentype"
	"golang.org/x/image/math/fixed"
)

// JetBrainsMonoRegular is the bundled JetBrains Mono face (SIL Open Font
// License 1.1 — see assets/OFL.txt), the RAD Debugger-style monospace font.
//
//go:embed assets/JetBrainsMono-Regular.ttf
var jetBrainsMonoRegular []byte

// JetBrainsMonoBold is the bundled bold JetBrains Mono face.
//
//go:embed assets/JetBrainsMono-Bold.ttf
var jetBrainsMonoBold []byte

// Font is a rasterized TrueType face: a glyph atlas plus per-glyph metrics,
// in the spirit of the RAD Debugger font_cache layer — every glyph is
// rasterized once at construction and blitted from the atlas per frame.
type Font struct {
	face   font.Face
	atlas  []uint32 // ARGB coverage atlas: coverage byte in every channel
	atlasW int
	glyphs map[rune]glyphEntry
	ascent int
	height int
}

// glyphEntry places one rasterized glyph inside the atlas. offX/offY are the
// pen-to-glyph offsets (the glyph's bounding box relative to the pen
// position at the baseline); w/h zero marks a spacing-only glyph (space).
type glyphEntry struct {
	x, y    int
	w, h    int
	offX    int
	offY    int
	advance int
}

// NewFont rasterizes the bundled JetBrains Mono Regular at the given pixel
// size into a glyph atlas covering ASCII, Latin-1 and common punctuation.
func NewFont(size float64) (*Font, error) {
	return NewFontFrom(jetBrainsMonoRegular, size)
}

// NewFontBold rasterizes the bundled JetBrains Mono Bold at the given pixel
// size.
func NewFontBold(size float64) (*Font, error) {
	return NewFontFrom(jetBrainsMonoBold, size)
}

// NewFontFrom rasterizes arbitrary TrueType bytes at the given pixel size.
func NewFontFrom(ttf []byte, size float64) (*Font, error) {
	parsed, err := opentype.Parse(ttf)
	if err != nil {
		return nil, fmt.Errorf("parse font: %w", err)
	}
	face, err := opentype.NewFace(parsed, &opentype.FaceOptions{
		Size:    size,
		DPI:     72,
		Hinting: font.HintingNone,
	})
	if err != nil {
		return nil, fmt.Errorf("font face: %w", err)
	}
	metrics := face.Metrics()
	font := &Font{
		face:   face,
		glyphs: make(map[rune]glyphEntry, 256),
		ascent: int(math.Ceil(float64(metrics.Ascent) / 64)),
		height: int(math.Ceil(float64(metrics.Height) / 64)),
	}
	if err := font.buildAtlas(); err != nil {
		return nil, err
	}
	return font, nil
}

// Ascent is the font's ascent in pixels (baseline to glyph top).
func (f *Font) Ascent() int { return f.ascent }

// Height is the font's line height in pixels.
func (f *Font) Height() int { return f.height }

// Advance returns the pen advance of a rune in pixels, falling back to the
// question-mark advance for unknown runes.
func (f *Font) Advance(r rune) int {
	if entry, ok := f.glyphs[r]; ok {
		return entry.advance
	}
	if entry, ok := f.glyphs['?']; ok {
		return entry.advance
	}
	return 0
}

// Glyph returns the atlas entry of a rune, falling back to the question-mark
// glyph for unknown runes.
func (f *Font) Glyph(r rune) (glyphEntry, bool) {
	if entry, ok := f.glyphs[r]; ok {
		return entry, true
	}
	entry, ok := f.glyphs['?']
	return entry, ok
}

// Measure returns the rendered width of a string in pixels.
func (f *Font) Measure(text string) int {
	width := 0
	for _, r := range text {
		width += f.Advance(r)
	}
	return width
}

// buildAtlas rasterizes the charset into a row-packed coverage atlas.
func (f *Font) buildAtlas() error {
	const (
		atlasWidth  = 512
		atlasHeight = 512
	)
	type rasterized struct {
		r        rune
		entry    glyphEntry
		coverage []uint8
	}
	var pending []rasterized
	for _, r := range fontCharset() {
		dr, mask, _, advance, ok := f.face.Glyph(fixed.P(0, 0), r)
		adv := int((advance + 32) >> 6)
		if !ok || mask == nil || dr.Dx() <= 0 || dr.Dy() <= 0 {
			// Spacing-only glyphs (e.g. space) carry an advance alone.
			if adv > 0 {
				f.glyphs[r] = glyphEntry{advance: adv}
			}
			continue
		}
		width, height := dr.Dx(), dr.Dy()
		// The opentype mask is an *image.Alpha whose Pix holds the glyph's
		// coverage in local (0,0)-based coordinates, Stride = width.
		alpha, isAlpha := mask.(*image.Alpha)
		if !isAlpha {
			return fmt.Errorf("unexpected glyph mask type %T", mask)
		}
		coverage := make([]uint8, 0, width*height)
		for ly := 0; ly < height; ly++ {
			row := alpha.Pix[ly*alpha.Stride : ly*alpha.Stride+width]
			coverage = append(coverage, row...)
		}
		pending = append(pending, rasterized{r: r, entry: glyphEntry{
			w: width, h: height, offX: dr.Min.X, offY: dr.Min.Y, advance: adv,
		}, coverage: coverage})
	}

	f.atlasW = atlasWidth
	f.atlas = make([]uint32, atlasWidth*atlasHeight)
	packerX, packerY, rowHeight := 0, 0, 0
	for _, item := range pending {
		if packerX+item.entry.w+1 > atlasWidth {
			packerX = 0
			packerY += rowHeight
			rowHeight = 0
		}
		if packerY+item.entry.h+1 > atlasHeight {
			return fmt.Errorf("font atlas overflow (%d rows needed)", packerY+item.entry.h)
		}
		item.entry.x, item.entry.y = packerX, packerY
		packerX += item.entry.w + 1
		if item.entry.h > rowHeight {
			rowHeight = item.entry.h
		}
		f.glyphs[item.r] = item.entry
		f.storeCoverage(item.entry, item.coverage)
	}
	return nil
}

// storeCoverage copies a glyph's coverage bytes into the atlas.
func (f *Font) storeCoverage(entry glyphEntry, coverage []uint8) {
	if entry.w == 0 || len(coverage) == 0 {
		return
	}
	for y := 0; y < entry.h; y++ {
		for x := 0; x < entry.w; x++ {
			c := uint32(coverage[y*entry.w+x])
			f.atlas[(entry.y+y)*f.atlasW+entry.x+x] = c | c<<8 | c<<16 | c<<24
		}
	}
}

// fontCharset is the rune set the atlas covers: printable ASCII, the Latin-1
// supplement and common punctuation.
func fontCharset() []rune {
	var runes []rune
	for r := rune(0x20); r <= 0x7e; r++ {
		runes = append(runes, r)
	}
	for r := rune(0xa0); r <= 0xff; r++ {
		runes = append(runes, r)
	}
	runes = append(runes, 0x2013, 0x2014, 0x2026, 0x00b7)
	return runes
}
