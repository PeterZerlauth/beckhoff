package gui

import (
	"testing"
)

func TestHashID(t *testing.T) {
	if HashID("routes") != HashID("routes") {
		t.Fatal("HashID is not stable")
	}
	if HashID("routes") == HashID("search") {
		t.Fatal("different seeds collide")
	}
	if HashID("") == 0 {
		t.Fatal("HashID must never be zero (zero is no widget)")
	}
}

func TestRectContains(t *testing.T) {
	r := Rect{X: 10, Y: 10, W: 20, H: 20}
	if !r.Contains(Point{X: 10, Y: 10}) {
		t.Fatal("top-left corner must be inside")
	}
	if !r.Contains(Point{X: 29, Y: 29}) {
		t.Fatal("bottom-right-1 must be inside")
	}
	if r.Contains(Point{X: 30, Y: 10}) {
		t.Fatal("right edge must be outside")
	}
	if r.Contains(Point{X: 10, Y: 30}) {
		t.Fatal("bottom edge must be outside")
	}
	if r.Contains(Point{X: 9, Y: 10}) {
		t.Fatal("left of the rect must be outside")
	}
}

func TestRectInsets(t *testing.T) {
	r := Rect{X: 10, Y: 10, W: 40, H: 30}.Insets(4, 5, 6, 7)
	want := Rect{X: 14, Y: 15, W: 30, H: 18}
	if r != want {
		t.Fatalf("insets = %+v, want %+v", r, want)
	}
}

// testFrame creates a frame with the real font for widget tests.
func testFrame(t testing.TB, width, height int) *Frame {
	t.Helper()
	font, err := NewFont(14)
	if err != nil {
		t.Fatalf("font: %v", err)
	}
	return NewFrame(width, height, font, DarkTheme())
}

func TestFillRect(t *testing.T) {
	f := testFrame(t, 40, 30)
	f.BeginFrame(Input{})
	f.FillRect(Rect{X: 5, Y: 5, W: 10, H: 10}, PackColor(1, 2, 3, 255))
	if got := f.Pixel(5, 5); got != (PackColor(1, 2, 3, 255)) {
		t.Fatalf("pixel(5,5) = %+v", got)
	}
	if got := f.Pixel(15, 5); got != Black {
		t.Fatalf("pixel right of the fill = %+v, want black", got)
	}
	if got := f.Pixel(5, 15); got != Black {
		t.Fatalf("pixel below the fill = %+v, want black", got)
	}
}

func TestFillRectClips(t *testing.T) {
	f := testFrame(t, 40, 30)
	f.BeginFrame(Input{})
	f.PushClip(Rect{X: 0, Y: 0, W: 10, H: 10})
	f.FillRect(Rect{X: 5, Y: 5, W: 20, H: 20}, PackColor(9, 9, 9, 255))
	f.PopClip()
	if got := f.Pixel(9, 9); got != PackColor(9, 9, 9, 255) {
		t.Fatalf("clipped fill pixel = %+v", got)
	}
	if got := f.Pixel(10, 5); got != Black {
		t.Fatalf("pixel past the clip = %+v, want black", got)
	}
}

func TestStrokeRect(t *testing.T) {
	f := testFrame(t, 40, 30)
	f.BeginFrame(Input{})
	f.StrokeRect(Rect{X: 5, Y: 5, W: 10, H: 10}, White)
	for _, p := range []Point{{5, 5}, {14, 5}, {5, 14}, {14, 14}, {9, 5}, {5, 9}} {
		if got := f.Pixel(p.X, p.Y); got != White {
			t.Fatalf("pixel %+v = %+v, want white border", p, got)
		}
	}
	if got := f.Pixel(9, 9); got != Black {
		t.Fatalf("interior pixel = %+v, want black", got)
	}
}

func TestLine(t *testing.T) {
	f := testFrame(t, 40, 30)
	f.BeginFrame(Input{})
	f.Line(2, 2, 10, 2, White)   // horizontal
	f.Line(2, 4, 2, 10, White)   // vertical
	f.Line(2, 12, 10, 20, White) // diagonal
	for _, p := range []Point{{2, 2}, {10, 2}, {2, 4}, {2, 10}, {2, 12}, {10, 20}, {6, 16}} {
		if got := f.Pixel(p.X, p.Y); got != White {
			t.Fatalf("pixel %+v = %+v, want white line", p, got)
		}
	}
}

func TestPixelOutOfRange(t *testing.T) {
	f := testFrame(t, 10, 10)
	if got := f.Pixel(-1, 0); got != Black {
		t.Fatalf("negative x = %+v, want black", got)
	}
	if got := f.Pixel(0, 10); got != Black {
		t.Fatalf("y past the end = %+v, want black", got)
	}
}

func TestTextRendering(t *testing.T) {
	f := testFrame(t, 200, 30)
	f.BeginFrame(Input{})
	width := f.Text(5, 20, "AdsUtil", White)
	if width <= 0 {
		t.Fatalf("text width = %d, want positive", width)
	}
	// Some pixel of the rendered text must be lit.
	lit := false
	for y := 5; y < 25 && !lit; y++ {
		for x := 5; x < 5+width && !lit; x++ {
			if f.Pixel(x, y) != Black {
				lit = true
			}
		}
	}
	if !lit {
		t.Fatal("rendered text lit no pixel")
	}
}

func TestTextClips(t *testing.T) {
	f := testFrame(t, 40, 20)
	f.BeginFrame(Input{})
	f.PushClip(Rect{X: 0, Y: 0, W: 5, H: 20})
	f.Text(0, 15, "WWWWWWWWWW", White)
	f.PopClip()
	// Nothing past x=5 may be lit.
	for x := 5; x < 40; x++ {
		if got := f.Pixel(x, 12); got != Black {
			t.Fatalf("pixel (%d,12) = %+v lit past the clip", x, got)
		}
	}
}

func TestTextBaseline(t *testing.T) {
	f := testFrame(t, 100, 40)
	baseline := f.TextBaseline(Rect{Y: 10, H: 20})
	if baseline <= 10 || baseline > 10+20+f.Font().Height() {
		t.Fatalf("baseline = %d, want within the area", baseline)
	}
}
