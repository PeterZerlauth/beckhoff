package gui

import (
	"testing"
)

// click sends one press+release frame pair at p and calls widget between
// the press and the release.
func click(t *testing.T, f *Frame, p Point, widget func()) {
	t.Helper()
	f.BeginFrame(Input{Mouse: p, MouseDown: true, MousePressed: true})
	widget()
	f.BeginFrame(Input{Mouse: p, MouseReleased: true})
	widget()
}

func TestButton(t *testing.T) {
	f := testFrame(t, 200, 60)
	area := Rect{X: 10, Y: 10, W: 80, H: 24}
	id := HashID("button")

	// Click inside fires once.
	fires := 0
	click(t, f, Point{X: 20, Y: 20}, func() {
		if f.Button(id, area, "OK") {
			fires++
		}
	})
	if fires != 1 {
		t.Fatalf("button fired %d times, want 1", fires)
	}

	// Press inside, release outside: no fire.
	fires = 0
	f.BeginFrame(Input{Mouse: Point{X: 20, Y: 20}, MouseDown: true, MousePressed: true})
	f.Button(id, area, "OK")
	f.BeginFrame(Input{Mouse: Point{X: 150, Y: 50}, MouseReleased: true})
	if f.Button(id, area, "OK") {
		fires++
	}
	if fires != 0 {
		t.Fatalf("button fired on press-inside/release-outside")
	}

	// Release without a prior press inside: no fire.
	fires = 0
	f.BeginFrame(Input{Mouse: Point{X: 20, Y: 20}, MouseReleased: true})
	if f.Button(id, area, "OK") {
		fires++
	}
	if fires != 0 {
		t.Fatalf("button fired without a press")
	}
}

func TestTextFieldEditing(t *testing.T) {
	f := testFrame(t, 300, 60)
	area := Rect{X: 10, Y: 10, W: 200, H: 26}
	id := HashID("field")
	value := ""

	// Click focuses the field.
	f.BeginFrame(Input{Mouse: Point{X: 20, Y: 20}, MouseDown: true, MousePressed: true})
	f.TextField(id, area, &value, "placeholder")
	if f.Focus() != id {
		t.Fatalf("focus = %d, want the field id", f.Focus())
	}

	// Type "abc".
	f.BeginFrame(Input{Keys: []KeyEvent{{Rune: 'a'}, {Rune: 'b'}, {Rune: 'c'}}})
	var result TextFieldResult
	result = f.TextField(id, area, &value, "placeholder")
	if value != "abc" {
		t.Fatalf("value = %q, want abc", value)
	}
	if !result.Changed {
		t.Fatal("typing did not report a change")
	}

	// Backspace removes the last rune.
	f.BeginFrame(Input{Keys: []KeyEvent{{Key: KeyBackspace}}})
	f.TextField(id, area, &value, "placeholder")
	if value != "ab" {
		t.Fatalf("value after backspace = %q, want ab", value)
	}

	// Cursor home + delete removes the first rune.
	f.BeginFrame(Input{Keys: []KeyEvent{{Key: KeyHome}, {Key: KeyDelete}}})
	f.TextField(id, area, &value, "placeholder")
	if value != "b" {
		t.Fatalf("value after home+delete = %q, want b", value)
	}

	// Enter reports once while focused.
	f.BeginFrame(Input{Keys: []KeyEvent{{Key: KeyEnter}}})
	result = f.TextField(id, area, &value, "placeholder")
	if !result.Enter {
		t.Fatal("Enter not reported")
	}

	// Escape defocuses.
	f.BeginFrame(Input{Keys: []KeyEvent{{Key: KeyEscape}}})
	result = f.TextField(id, area, &value, "placeholder")
	if !result.Escape || f.Focus() != 0 {
		t.Fatalf("escape: result=%+v focus=%d", result, f.Focus())
	}

	// Unfocused fields ignore typing.
	f.BeginFrame(Input{Keys: []KeyEvent{{Rune: 'x'}}})
	f.TextField(id, area, &value, "placeholder")
	if value != "b" {
		t.Fatalf("unfocused field changed to %q", value)
	}
}

func TestTextFieldCursorInsertion(t *testing.T) {
	f := testFrame(t, 300, 60)
	area := Rect{X: 10, Y: 10, W: 200, H: 26}
	id := HashID("field")
	value := "ac"

	// Focus, move the cursor to the middle, type: insertion, not append.
	f.BeginFrame(Input{Mouse: Point{X: 20, Y: 20}, MouseDown: true, MousePressed: true})
	f.TextField(id, area, &value, "")
	f.BeginFrame(Input{Keys: []KeyEvent{{Key: KeyHome}, {Key: KeyRight}}})
	f.TextField(id, area, &value, "")
	f.BeginFrame(Input{Keys: []KeyEvent{{Rune: 'b'}}})
	f.TextField(id, area, &value, "")
	if value != "abc" {
		t.Fatalf("value = %q, want abc (insert at cursor)", value)
	}
}

func TestCheckBox(t *testing.T) {
	f := testFrame(t, 200, 40)
	area := Rect{X: 10, Y: 10, W: 150, H: 20}
	id := HashID("check")
	checked := false

	f.BeginFrame(Input{Mouse: Point{X: 15, Y: 18}, MouseDown: true, MousePressed: true})
	next, changed := f.CheckBox(id, area, "enable", checked)
	if next != false || changed {
		t.Fatalf("press alone: next=%v changed=%v", next, changed)
	}
	f.BeginFrame(Input{Mouse: Point{X: 15, Y: 18}, MouseReleased: true})
	next, changed = f.CheckBox(id, area, "enable", checked)
	if next != true || !changed {
		t.Fatalf("click: next=%v changed=%v, want true/true", next, changed)
	}
}

func TestRadioRow(t *testing.T) {
	f := testFrame(t, 400, 40)
	area := Rect{X: 10, Y: 10, W: 380, H: 24}
	id := HashID("radio")
	options := []string{"Project", "Static", "Temporary"}
	selected := 0

	// Press on the second option's segment selects it immediately.
	f.BeginFrame(Input{Mouse: Point{X: 120, Y: 20}, MouseDown: true, MousePressed: true})
	next, changed := f.RadioRow(id, area, options, selected)
	if !changed || next != 1 {
		t.Fatalf("radio press: next=%d changed=%v, want 1/true", next, changed)
	}

	// Press on the already-selected option reports no change.
	f.BeginFrame(Input{Mouse: Point{X: 120, Y: 20}, MouseDown: true, MousePressed: true})
	_, changed = f.RadioRow(id, area, options, next)
	if changed {
		t.Fatal("re-pressing the selected option reported a change")
	}
}

func TestTableSelectionAndScroll(t *testing.T) {
	f := testFrame(t, 400, 200)
	area := Rect{X: 10, Y: 10, W: 380, H: 180}
	id := HashID("table")
	columns := []TableColumn{{Title: "Name", Width: 100}, {Title: "Value"}}
	var rows [][]string
	for i := range 50 {
		rows = append(rows, []string{itoaTable(i), "x"})
	}

	// Click on the first visible row selects it.
	result := f.Table(id, area, columns, rows, -1)
	if result.Selected >= 0 {
		t.Fatalf("no click selected row %d", result.Selected)
	}
	f.BeginFrame(Input{Mouse: Point{X: 50, Y: area.Y + 30}, MouseDown: true, MousePressed: true})
	result = f.Table(id, area, columns, rows, -1)
	if result.Selected != 0 {
		t.Fatalf("selected = %d, want row 0", result.Selected)
	}

	// Many rows: scroll the selection into view via the wheel.
	selected := 40
	f.BeginFrame(Input{Mouse: Point{X: 200, Y: area.Y + 100}, Scroll: 5})
	f.Table(id, area, columns, rows, selected)
	// Scroll down (negative delta) then check rendering stays clipped.
	f.BeginFrame(Input{Mouse: Point{X: 200, Y: area.Y + 100}, Scroll: -100})
	f.Table(id, area, columns, rows, selected)

	// Header click reports the column.
	f.BeginFrame(Input{Mouse: Point{X: 50, Y: area.Y + 5}, MouseDown: true, MousePressed: true})
	result = f.Table(id, area, columns, rows, selected)
	if result.HeaderClicked != 0 {
		t.Fatalf("header click = %d, want column 0", result.HeaderClicked)
	}
}

func TestPanelAndLabel(t *testing.T) {
	f := testFrame(t, 300, 100)
	f.BeginFrame(Input{})
	var inner Rect
	f.Panel(Rect{X: 10, Y: 10, W: 200, H: 80}, "Routes", func(area Rect) {
		inner = area
	})
	if inner.W <= 0 || inner.H <= 0 {
		t.Fatalf("panel inner area = %+v, want positive", inner)
	}
	if inner.X < 10 || inner.Y < 10 {
		t.Fatalf("panel inner area = %+v, inside the panel", inner)
	}
	// Label draws without panicking and clips.
	f.Label(Rect{X: 0, Y: 0, W: 50, H: 20}, "clipped-label-text", White)
}

func TestWidgetStatePersistsAcrossFrames(t *testing.T) {
	f := testFrame(t, 300, 60)
	area := Rect{X: 10, Y: 10, W: 200, H: 26}
	id := HashID("field")
	value := "ab"

	// Focus the field, then render many empty frames: the cursor state must
	// survive (no crash, value unchanged).
	f.BeginFrame(Input{Mouse: Point{X: 20, Y: 20}, MouseDown: true, MousePressed: true})
	f.TextField(id, area, &value, "")
	for range 10 {
		f.BeginFrame(Input{})
		f.TextField(id, area, &value, "")
	}
	if value != "ab" {
		t.Fatalf("value = %q, want ab", value)
	}
}

// itoaTable formats a small non-negative integer for test rows.
func itoaTable(value int) string {
	if value == 0 {
		return "0"
	}
	var digits []byte
	for value > 0 {
		digits = append([]byte{byte('0' + value%10)}, digits...)
		value /= 10
	}
	return string(digits)
}
