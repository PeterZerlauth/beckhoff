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

// Logger writes to a daily log file and to stdout. It rotates at midnight and
// keeps the newest keep log files.
type Logger struct {
	dir  string
	keep int

	w    *fileWriter
	log  *slog.Logger
	stop chan struct{}

	closeOnce sync.Once
}

var (
	instance *Logger
	once     sync.Once
)

// GetLogger returns the singleton instance. path is the directory in which
// log files are created ("" means the current directory). keep is the number
// of rotated log files to retain.
func GetLogger(path string, keep int) *Logger {
	once.Do(func() {
		instance = newLogger(path, keep)
	})
	return instance
}

func newLogger(dir string, keep int) *Logger {
	today := time.Now().Format(dateLayout)

	w := &fileWriter{}
	if err := w.open(dir, today); err != nil {
		panic(err)
	}

	multi := io.MultiWriter(os.Stdout, w)
	handler := slog.NewTextHandler(multi, &slog.HandlerOptions{
		Level: slog.LevelDebug,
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
		l.w.close()
	})
}

func (l *Logger) Log() *slog.Logger {
	return l.log
}
