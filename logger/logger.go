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

// fileWriter routes writes to the current log file, so loggers stay valid
// across rotations.
type fileWriter struct {
	mu     sync.Mutex
	path   string
	file   *os.File
	closed bool
}

func (w *fileWriter) currentPath() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.path
}

// open switches to the given date's file. The old file closes only after the
// new one opened, so a failed rotation does not interrupt logging.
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

// Logger writes log records to its sink: a daily file plus stdout, or — for
// the quiet default — stderr only.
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
	// Environment configuration for the default logger: a log directory
	// restores file logging, the level sets the minimum severity.
	envLogDir   = "BECKHOFF_ADS_LOG_DIR"
	envLogLevel = "BECKHOFF_ADS_LOG_LEVEL"
)

// defaultSink is where the quiet default logger writes; tests replace it.
var defaultSink io.Writer = os.Stderr

// GetLogger returns the singleton logger. A non-empty path selects file
// logging: daily files in path plus stdout, all levels from DEBUG up. The
// empty path selects the quiet default: WARN and above to stderr, nothing on
// disk. BECKHOFF_ADS_LOG_DIR and BECKHOFF_ADS_LOG_LEVEL override the
// default's directory and level.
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

func defaultLogger(keep int) *Logger {
	dir := strings.TrimSpace(os.Getenv(envLogDir))
	levelName := strings.ToLower(strings.TrimSpace(os.Getenv(envLogLevel)))

	if dir != "" {
		return newLoggerAtLevel(dir, keep, parseLevel(levelName, slog.LevelInfo))
	}
	return newQuietLogger(parseLevel(levelName, slog.LevelWarn), keep)
}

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

// rotationInterval is how often the rotation goroutine checks for a new
// day; tests shorten it.
var rotationInterval = time.Minute

func (l *Logger) startRotation() {
	// Read the interval in the caller: the goroutine may start late, and
	// tests restore the variable when they finish.
	interval := rotationInterval
	go func() {
		ticker := time.NewTicker(interval)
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
