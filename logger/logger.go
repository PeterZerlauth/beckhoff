package logger

import (
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

const dateLayout = "2006-01-02"

// fileWriter routes writes to the current log file. Loggers reference a
// fileWriter instead of a specific file, so they stay valid across rotations.
type fileWriter struct {
	mu     sync.Mutex
	path   string
	file   *os.File
	closed bool
}

// currentPath reports the path of the currently open file.
func (w *fileWriter) currentPath() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.path
}

// open switches to the file for the given date. The previous file is closed
// only after the new one opens successfully, so a failed rotation does not
// interrupt logging.
func (w *fileWriter) open(dir, date string) error {
	f, err := os.OpenFile(filepath.Join(dir, date+".log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0666)
	if err != nil {
		return err
	}

	w.mu.Lock()
	if w.closed {
		w.mu.Unlock()
		_ = f.Close()
		return io.ErrClosedPipe
	}
	old := w.file
	w.path = filepath.Join(dir, date+".log")
	w.file = f
	w.mu.Unlock()

	if old != nil {
		_ = old.Close()
	}
	return nil
}

func (w *fileWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.file == nil {
		return 0, io.ErrClosedPipe
	}
	return w.file.Write(p)
}

func (w *fileWriter) close() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.closed = true
	if w.file != nil {
		_ = w.file.Close()
		w.file = nil
	}
}

// Logger writes log records to its sink: either a daily log file plus
// stdout (rotating at midnight, keeping the newest keep files) or — for the
// quiet default created by GetLogger("") — stderr only, with nothing on
// disk and no rotation.
type Logger struct {
	dir  string
	keep int

	w    *fileWriter // nil for the quiet default logger
	log  *slog.Logger
	stop chan struct{}

	closeOnce sync.Once
}

var (
	instance *Logger
	once     sync.Once
)

const (
	// envLogDir and envLogLevel configure the default logger created by
	// GetLogger(""): a directory restores daily file logging, the level
	// selects the minimum severity for any sink.
	envLogDir   = "BECKHOFF_ADS_LOG_DIR"
	envLogLevel = "BECKHOFF_ADS_LOG_LEVEL"
)

// defaultSink is where the quiet default logger writes; tests replace it.
var defaultSink io.Writer = os.Stderr

// GetLogger returns the singleton instance. path is the directory in which
// log files are created; keep is the number of rotated log files to retain.
//
// A non-empty path selects explicit file logging: daily files in path plus
// stdout, every level from DEBUG up, rotated and cleaned up as before.
//
// The empty path selects the default logger, which is quiet by design:
// WARN and above go to stderr and nothing is written to disk, so library
// users that never configured logging get no CWD log files and no
// per-operation log overhead on the hot path. Two environment variables
// configure it: BECKHOFF_ADS_LOG_DIR restores daily file logging (INFO and
// above by default), and BECKHOFF_ADS_LOG_LEVEL (debug, info, warn, error)
// overrides the level in both modes.
func GetLogger(path string, keep int) *Logger {
	once.Do(func() {
		if path == "" {
			instance = defaultLogger(keep)
			return
		}
		instance = newLogger(path, keep)
	})
	return instance
}

// defaultLogger builds the logger for GetLogger(""): the quiet stderr
// default unless BECKHOFF_ADS_LOG_DIR restores file logging.
func defaultLogger(keep int) *Logger {
	dir := strings.TrimSpace(os.Getenv(envLogDir))
	levelName := strings.ToLower(strings.TrimSpace(os.Getenv(envLogLevel)))

	if dir != "" {
		return newLoggerAtLevel(dir, keep, parseLevel(levelName, slog.LevelInfo))
	}
	return newQuietLogger(parseLevel(levelName, slog.LevelWarn), keep)
}

// parseLevel maps a level name to a slog level; unrecognized values fall
// back to the given default.
func parseLevel(name string, fallback slog.Level) slog.Level {
	switch name {
	case "debug":
		return slog.LevelDebug
	case "info":
		return slog.LevelInfo
	case "warn", "warning":
		return slog.LevelWarn
	case "error":
		return slog.LevelError
	default:
		return fallback
	}
}

func newLogger(dir string, keep int) *Logger {
	return newLoggerAtLevel(dir, keep, slog.LevelDebug)
}

func newLoggerAtLevel(dir string, keep int, level slog.Level) *Logger {
	today := time.Now().Format(dateLayout)

	w := &fileWriter{}
	if err := w.open(dir, today); err != nil {
		panic(err)
	}

	multi := io.MultiWriter(os.Stdout, w)
	handler := slog.NewTextHandler(multi, &slog.HandlerOptions{
		Level: level,
	})

	l := &Logger{
		dir:  dir,
		keep: keep,
		w:    w,
		log:  slog.New(handler),
		stop: make(chan struct{}),
	}

	l.startRotation()

	return l
}

// newQuietLogger builds the diskless default logger: the given level on
// defaultSink (stderr by default), no file, no rotation.
func newQuietLogger(level slog.Level, keep int) *Logger {
	handler := slog.NewTextHandler(defaultSink, &slog.HandlerOptions{
		Level: level,
	})

	return &Logger{
		keep: keep,
		log:  slog.New(handler),
		stop: make(chan struct{}),
	}
}

func (l *Logger) startRotation() {
	go func() {
		ticker := time.NewTicker(time.Minute)
		defer ticker.Stop()

		for {
			select {
			case <-l.stop:
				return
			case <-ticker.C:
				l.rotateDaily()
			}
		}
	}()
}

func (l *Logger) rotateDaily() {
	today := time.Now().Format(dateLayout)
	path := filepath.Join(l.dir, today+".log")

	if l.w.currentPath() == path {
		return
	}

	if err := l.w.open(l.dir, today); err != nil {
		return
	}

	l.cleanupOldLogs()
}

func (l *Logger) cleanupOldLogs() {
	files, err := os.ReadDir(l.dir)
	if err != nil {
		return
	}

	var logs []string
	for _, f := range files {
		name := f.Name()
		if strings.HasSuffix(name, ".log") && len(name) == len(dateLayout)+len(".log") {
			if _, err := time.Parse(dateLayout, name[:len(dateLayout)]); err != nil {
				continue
			}
			logs = append(logs, name)
		}
	}

	sort.Strings(logs)

	if len(logs) <= l.keep {
		return
	}

	for _, name := range logs[:len(logs)-l.keep] {
		_ = os.Remove(filepath.Join(l.dir, name))
	}
}

func (l *Logger) Close() {
	l.closeOnce.Do(func() {
		close(l.stop)
		if l.w != nil {
			l.w.close()
		}
	})
}

func (l *Logger) Log() *slog.Logger {
	return l.log
}
