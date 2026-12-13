package logger

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestGetLoggerSingleton is declared first on purpose: the singleton is
// created by the first GetLogger call, and every later call returns the same
// instance regardless of its arguments.
func TestGetLoggerSingleton(t *testing.T) {
	dir := t.TempDir()

	l1 := GetLogger(dir, 7)
	if l1 == nil {
		t.Fatal("GetLogger returned nil")
	}

	// A second call with a different (even unwritable) path must return the
	// same instance and must not panic.
	l2 := GetLogger(filepath.Join(t.TempDir(), "missing"), 1)
	if l1 != l2 {
		t.Error("GetLogger returned a different instance")
	}

	today := time.Now().Format(dateLayout)
	if _, err := os.Stat(filepath.Join(dir, today+".log")); err != nil {
		t.Errorf("log file not created: %v", err)
	}

	t.Cleanup(l1.Close)
}

func TestNewLoggerPanicsOnBadDir(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Error("newLogger with unwritable dir should panic")
		}
	}()
	newLogger(filepath.Join(t.TempDir(), "missing"), 7)
}

func TestFileWriterWriteBeforeOpen(t *testing.T) {
	w := &fileWriter{}
	if _, err := w.Write([]byte("x")); !errors.Is(err, io.ErrClosedPipe) {
		t.Errorf("err = %v, want ErrClosedPipe", err)
	}
}

func TestFileWriterOpenWriteClose(t *testing.T) {
	dir := t.TempDir()
	w := &fileWriter{}

	if err := w.open(dir, "2026-01-01"); err != nil {
		t.Fatalf("open: %v", err)
	}
	if got, want := w.currentPath(), filepath.Join(dir, "2026-01-01.log"); got != want {
		t.Errorf("currentPath = %q, want %q", got, want)
	}

	n, err := w.Write([]byte("hello"))
	if err != nil || n != 5 {
		t.Errorf("Write = (%d, %v), want (5, nil)", n, err)
	}
	if data, err := os.ReadFile(filepath.Join(dir, "2026-01-01.log")); err != nil || string(data) != "hello" {
		t.Errorf("file content = %q (err %v), want %q", data, err, "hello")
	}

	w.close()
	if _, err := w.Write([]byte("x")); !errors.Is(err, io.ErrClosedPipe) {
		t.Errorf("Write after close: err = %v, want ErrClosedPipe", err)
	}
	if err := w.open(dir, "2026-01-02"); !errors.Is(err, io.ErrClosedPipe) {
		t.Errorf("open after close: err = %v, want ErrClosedPipe", err)
	}
}

func TestFileWriterOpenBadDir(t *testing.T) {
	w := &fileWriter{}
	err := w.open(filepath.Join(t.TempDir(), "missing"), "2026-01-01")
	if err == nil {
		t.Error("open with missing dir should fail")
	}
}

func TestRotateDaily(t *testing.T) {
	dir := t.TempDir()
	l := newLogger(dir, 7)
	t.Cleanup(l.Close)

	// Simulate a stale current file (e.g. midnight passed before the
	// rotation tick fired).
	today := time.Now().Format(dateLayout)
	l.w.mu.Lock()
	l.w.path = filepath.Join(dir, "stale.log")
	l.w.mu.Unlock()

	l.rotateDaily()
	if got, want := l.w.currentPath(), filepath.Join(dir, today+".log"); got != want {
		t.Errorf("currentPath = %q, want %q", got, want)
	}

	// A second rotation on the same day is a no-op.
	l.rotateDaily()
}

func TestCleanupOldLogs(t *testing.T) {
	dir := t.TempDir()

	// Date-stamped logs plus decoys that must survive cleanup.
	dated := []string{"2020-01-01.log", "2020-01-02.log", "2020-01-03.log"}
	decoys := []string{"notes.txt", "2020-1-1.log", "2020-13-45.log"}
	for _, name := range dated {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o666); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
	for _, name := range decoys {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o666); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}

	l := newLogger(dir, 2) // also creates today's log file
	t.Cleanup(l.Close)
	l.cleanupOldLogs()

	// keep=2: the two newest date logs survive (today + 2020-01-03).
	today := time.Now().Format(dateLayout) + ".log"
	for _, name := range []string{today, "2020-01-03.log"} {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			t.Errorf("%s should survive, got %v", name, err)
		}
	}
	for _, name := range []string{"2020-01-01.log", "2020-01-02.log"} {
		if _, err := os.Stat(filepath.Join(dir, name)); !os.IsNotExist(err) {
			t.Errorf("%s should be deleted, stat err = %v", name, err)
		}
	}
	for _, name := range decoys {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			t.Errorf("decoy %s should survive, got %v", name, err)
		}
	}
}

func TestCloseStopsRotationAndIsIdempotent(t *testing.T) {
	l := newLogger(t.TempDir(), 7)

	l.Close()
	l.Close() // must not panic (closeOnce)

	select {
	case <-l.stop:
	default:
		t.Error("stop channel not closed")
	}
	if _, err := l.w.Write([]byte("x")); !errors.Is(err, io.ErrClosedPipe) {
		t.Errorf("Write after close: err = %v, want ErrClosedPipe", err)
	}
}

func TestLogWritesToFile(t *testing.T) {
	dir := t.TempDir()
	l := newLogger(dir, 7)
	t.Cleanup(l.Close)

	l.Log().Info("ping-test", "key", "value")

	data, err := os.ReadFile(filepath.Join(dir, time.Now().Format(dateLayout)+".log"))
	if err != nil {
		t.Fatalf("read log file: %v", err)
	}
	if !strings.Contains(string(data), "ping-test") {
		t.Errorf("log file = %q, want containing %q", data, "ping-test")
	}
}
