package gui

import (
	"testing"
)

func TestNewFont(t *testing.T) {
	font, err := NewFont(14)
	if err != nil {
		t.Fatalf("NewFont: %v", err)
	}
	if font.Ascent() <= 0 {
		t.Fatalf("ascent = %d, want positive", font.Ascent())
	}
	if font.Height() <= 0 {
		t.Fatalf("height = %d, want positive", font.Height())
	}
	if font.Ascent() >= font.Height() {
		t.Fatalf("ascent %d must be below height %d", font.Ascent(), font.Height())
	}
}

func TestNewFontBold(t *testing.T) {
	bold, err := NewFontBold(14)
	if err != nil {
		t.Fatalf("NewFontBold: %v", err)
	}
	regular, err := NewFont(14)
	if err != nil {
		t.Fatalf("NewFont: %v", err)
	}
	if bold.Advance('W') != regular.Advance('W') {
		// Monospace: bold and regular share the advance width.
		t.Fatalf("bold advance %d != regular advance %d", bold.Advance('W'), regular.Advance('W'))
	}
}

func TestFontMeasure(t *testing.T) {
	font, err := NewFont(14)
	if err != nil {
		t.Fatalf("NewFont: %v", err)
	}
	if got := font.Measure(""); got != 0 {
		t.Fatalf("empty measure = %d, want 0", got)
	}
	single := font.Advance('A')
	if single <= 0 {
		t.Fatalf("advance('A') = %d, want positive", single)
	}
	if got, want := font.Measure("AAAA"), 4*single; got != want {
		t.Fatalf("measure(AAAA) = %d, want %d (monospace)", got, want)
	}
}

func TestFontUnknownRuneFallsBack(t *testing.T) {
	font, err := NewFont(14)
	if err != nil {
		t.Fatalf("NewFont: %v", err)
	}
	question, ok := font.Glyph('?')
	if !ok {
		t.Fatal("question mark missing from the atlas")
	}
	// A rune outside the charset (CJK) must fall back to the question mark.
	fallback, ok := font.Glyph(0x4e2d)
	if !ok {
		t.Fatal("fallback glyph lookup failed")
	}
	if fallback != question {
		t.Fatalf("unknown rune glyph %+v != question mark %+v", fallback, question)
	}
	if font.Advance(0x4e2d) != font.Advance('?') {
		t.Fatal("unknown rune advance differs from the fallback")
	}
}

func TestFontSpaceAdvance(t *testing.T) {
	font, err := NewFont(14)
	if err != nil {
		t.Fatalf("NewFont: %v", err)
	}
	entry, ok := font.Glyph(' ')
	if !ok {
		t.Fatal("space missing from the atlas")
	}
	if entry.advance <= 0 {
		t.Fatalf("space advance = %d, want positive", entry.advance)
	}
	if entry.w != 0 {
		t.Fatalf("space glyph width = %d, want 0 (spacing only)", entry.w)
	}
}

func TestFontInvalidBytes(t *testing.T) {
	if _, err := NewFontFrom([]byte("not a font"), 14); err == nil {
		t.Fatal("NewFontFrom accepted invalid bytes")
	}
}
