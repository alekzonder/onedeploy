package cli

import (
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
)

// logSetup says how a long-running command (agent, server) logs.
type logSetup struct {
	level, format string      // as the configuration says: info, text, ...
	dir           string      // "": stderr only
	file          string      // the name of the log file in dir
	dirMode       os.FileMode // the mode of dir when it is created
}

// newLogger logs to stderr and, with a log directory, also to <dir>/<file>
// (appended, created 0640); the directory is created when missing. The
// format is text, or json.
func newLogger(c logSetup, stderr io.Writer) (*slog.Logger, func(), error) {
	var level slog.Level
	if err := level.UnmarshalText([]byte(c.level)); err != nil {
		return nil, nil, err
	}
	w, closeLog := stderr, func() {}
	if c.dir != "" {
		if err := os.MkdirAll(c.dir, c.dirMode); err != nil {
			return nil, nil, fmt.Errorf("the log directory: %w", err)
		}
		f, err := os.OpenFile(filepath.Join(c.dir, c.file), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o640)
		if err != nil {
			return nil, nil, fmt.Errorf("the log file: %w", err)
		}
		w, closeLog = io.MultiWriter(stderr, f), func() { _ = f.Close() }
	}
	opts := &slog.HandlerOptions{Level: level}
	var h slog.Handler = slog.NewTextHandler(w, opts)
	if c.format == "json" {
		h = slog.NewJSONHandler(w, opts)
	}
	return slog.New(h), closeLog, nil
}
