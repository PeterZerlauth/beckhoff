package logger

import (
	"bytes"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestGetLoggerSingleton is declared first on purpose: the first GetLogger
// call creates the singleton; later calls return the same instance.
func TestGetLoggerSingleton(t *testing.T) {
	// Reset the singleton so repeated runs (-count>1) get a fresh one.
	saved := instance
	once = sync.Once{}
	instance = nil
	t.Cleanup(func() { instance = saved })

	dir := t.TempDir()

	l1 := GetLogger(dir, 7)
	if l1 == nil {
		t.Fatal("GetLogger returned nil")
	}

	// A different (even unwritable) path must return the same instance.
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

	// Simulate a stale current file (the date changed before the tick).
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

/* ===================== DEFAULT (QUIET) LOGGER ===================== */

// TestDefaultLoggerQuiet verifies the GetLogger("") default: no file, WARN
// and above to the sink, INFO suppressed.
func TestDefaultLoggerQuiet(t *testing.T) {
	t.Setenv(envLogDir, "")
	t.Setenv(envLogLevel, "")

	dir := t.TempDir()
	t.Chdir(dir)

	var buf bytes.Buffer
	restoreSink := defaultSink
	defaultSink = &buf
	t.Cleanup(func() { defaultSink = restoreSink })

	l := defaultLogger(7)
	t.Cleanup(l.Close)

	l.Log().Info("quiet-info", "k", "v")
	l.Log().Warn("quiet-warn", "k", "v")

	out := buf.String()
	if strings.Contains(out, "quiet-info") {
		t.Errorf("INFO must be suppressed by default, got %q", out)
	}
	if !strings.Contains(out, "quiet-warn") {
		t.Errorf("WARN must pass by default, got %q", out)
	}

	// No log file may appear in the working directory.
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read dir: %v", err)
	}
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".log") {
			t.Errorf("unexpected log file created: %s", e.Name())
		}
	}
}

// TestDefaultLoggerEnvLevel verifies BECKHOFF_ADS_LOG_LEVEL on the quiet
// (stderr) sink.
func TestDefaultLoggerEnvLevel(t *testing.T) {
	t.Setenv(envLogDir, "")
	t.Setenv(envLogLevel, "info")

	var buf bytes.Buffer
	restoreSink := defaultSink
	defaultSink = &buf
	t.Cleanup(func() { defaultSink = restoreSink })

	l := defaultLogger(7)
	t.Cleanup(l.Close)

	l.Log().Info("env-level-info")
	l.Log().Debug("env-level-debug")

	out := buf.String()
	if !strings.Contains(out, "env-level-info") {
		t.Errorf("INFO with level=info must pass, got %q", out)
	}
	if strings.Contains(out, "env-level-debug") {
		t.Errorf("DEBUG with level=info must be suppressed, got %q", out)
	}
}

// TestDefaultLoggerEnvDir verifies BECKHOFF_ADS_LOG_DIR restores daily file
// logging.
func TestDefaultLoggerEnvDir(t *testing.T) {
	dir := t.TempDir()
	t.Setenv(envLogDir, dir)
	t.Setenv(envLogLevel, "")

	cwd := t.TempDir()
	t.Chdir(cwd)

	l := defaultLogger(7)
	t.Cleanup(l.Close)

	l.Log().Info("env-dir-info")
	l.Log().Debug("env-dir-debug")

	data, err := os.ReadFile(filepath.Join(dir, time.Now().Format(dateLayout)+".log"))
	if err != nil {
		t.Fatalf("read env-dir log file: %v", err)
	}
	if !strings.Contains(string(data), "env-dir-info") {
		t.Errorf("log file = %q, want containing %q", data, "env-dir-info")
	}
	if strings.Contains(string(data), "env-dir-debug") {
		t.Errorf("log file = %q, want DEBUG suppressed at the default INFO level", data)
	}

	entries, err := os.ReadDir(cwd)
	if err != nil {
		t.Fatalf("read cwd: %v", err)
	}
	if len(entries) != 0 {
		t.Errorf("unexpected files in CWD: %v", entries)
	}
}

// TestDefaultLoggerEnvBadLevel verifies an unrecognized level falls back to
// the mode default (WARN for the quiet sink).
func TestDefaultLoggerEnvBadLevel(t *testing.T) {
	t.Setenv(envLogDir, "")
	t.Setenv(envLogLevel, "verbose")

	var buf bytes.Buffer
	restoreSink := defaultSink
	defaultSink = &buf
	t.Cleanup(func() { defaultSink = restoreSink })

	l := defaultLogger(7)
	t.Cleanup(l.Close)

	l.Log().Info("bad-level-info")
	l.Log().Warn("bad-level-warn")

	out := buf.String()
	if strings.Contains(out, "bad-level-info") {
		t.Errorf("invalid level should fall back to WARN: got %q", out)
	}
	if !strings.Contains(out, "bad-level-warn") {
		t.Errorf("WARN must pass with the fallback level, got %q", out)
	}
}

// TestQuietLoggerCloseIsSafe verifies Close on the diskless quiet logger
// does not panic and is idempotent.
func TestQuietLoggerCloseIsSafe(t *testing.T) {
	t.Setenv(envLogDir, "")
	t.Setenv(envLogLevel, "")

	restoreSink := defaultSink
	defaultSink = io.Discard
	t.Cleanup(func() { defaultSink = restoreSink })

	l := defaultLogger(7)
	l.Close()
	l.Close() // must not panic (closeOnce, nil writer)

	select {
	case <-l.stop:
	default:
		t.Error("stop channel not closed")
	}
}

func TestParseLevel(t *testing.T) {
	cases := []struct {
		name     string
		fallback slog.Level
		want     slog.Level
	}{
		{"debug", slog.LevelInfo, slog.LevelDebug},
		{"info", slog.LevelWarn, slog.LevelInfo},
		{"warn", slog.LevelInfo, slog.LevelWarn},
		{"warning", slog.LevelInfo, slog.LevelWarn},
		{"error", slog.LevelInfo, slog.LevelError},
		{"", slog.LevelWarn, slog.LevelWarn},
		{"trace", slog.LevelError, slog.LevelError},
	}
	for _, c := range cases {
		if got := parseLevel(c.name, c.fallback); got != c.want {
			t.Errorf("parseLevel(%q, %v) = %v, want %v", c.name, c.fallback, got, c.want)
		}
	}
}

func TestGetLoggerEmptyPath(t *testing.T) {
	t.Setenv(envLogDir, "")
	t.Setenv(envLogLevel, "")

	// Reset the singleton so the empty-path branch of GetLogger runs.
	saved := instance
	once = sync.Once{}
	instance = nil

	l := GetLogger("", 3)
	if l == nil {
		t.Fatal(`GetLogger("") = nil`)
	}
	t.Cleanup(func() {
		l.Close()
		instance = saved
	})
	if l.w != nil {
		t.Error("the default logger must not write files")
	}
}

func TestStartRotationTicker(t *testing.T) {
	saved := rotationInterval
	rotationInterval = 10 * time.Millisecond
	t.Cleanup(func() { rotationInterval = saved })

	dir := t.TempDir()
	l := newLogger(dir, 7)
	t.Cleanup(l.Close)

	// Pretend midnight passed under an open file; the ticker must switch.
	today := time.Now().Format(dateLayout)
	l.w.mu.Lock()
	l.w.path = filepath.Join(dir, "stale.log")
	l.w.mu.Unlock()

	l.startRotation()
	deadline := time.Now().Add(2 * time.Second)
	for l.w.currentPath() != filepath.Join(dir, today+".log") && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if got := l.w.currentPath(); got != filepath.Join(dir, today+".log") {
		t.Errorf("ticker rotation did not switch the file, currentPath = %q", got)
	}
}

func TestRotateDailyOpenFailure(t *testing.T) {
	// An unopenable directory: rotateDaily must give up quietly.
	l := &Logger{dir: filepath.Join(t.TempDir(), "missing"), w: &fileWriter{}}
	l.rotateDaily()
	if l.w.currentPath() != "" {
		t.Errorf("currentPath = %q, want empty", l.w.currentPath())
	}
}

func TestCleanupOldLogsBadDir(t *testing.T) {
	// ReadDir fails: cleanup must return without panicking.
	l := &Logger{dir: filepath.Join(t.TempDir(), "missing"), w: &fileWriter{}}
	l.cleanupOldLogs()
}
