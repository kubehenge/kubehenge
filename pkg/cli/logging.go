package cli

import (
	"fmt"
	"io"
	"log/slog"
	"os"
	"slices"
	"strconv"
	"sync"

	"github.com/go-logr/logr"
	"github.com/spf13/pflag"
	"go.uber.org/zap/zapcore"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
)

var logLevels = []string{"debug", "info", "warn", "error"}

type logOptions struct {
	level       string
	development bool
}

func (l *logOptions) addFlags(f *pflag.FlagSet, development string) {
	level := os.Getenv("KUBEHENGE_LOG_LEVEL")
	if level == "" {
		level = "info"
	}
	dev, _ := strconv.ParseBool(os.Getenv("KUBEHENGE_LOG_DEVELOPMENT"))
	f.StringVar(&l.level, "log-level", level, "the least severe lines logged: debug, info, warn or error (env KUBEHENGE_LOG_LEVEL)")
	f.BoolVar(&l.development, "log-development", dev, development+" (env KUBEHENGE_LOG_DEVELOPMENT)")
}

func (l *logOptions) check() error {
	if !slices.Contains(logLevels, l.level) {
		return fmt.Errorf("--log-level: %q is none of debug, info, warn and error", l.level)
	}
	return nil
}

func (l *logOptions) zapLogger() (logr.Logger, error) {
	if err := l.check(); err != nil {
		return logr.Logger{}, err
	}
	level, err := zapcore.ParseLevel(l.level)
	if err != nil {
		return logr.Logger{}, fmt.Errorf("--log-level: %w", err)
	}
	return zap.New(zap.Level(level), zap.JSONEncoder(), func(o *zap.Options) { o.Development = l.development }), nil
}

var controllerLogMu sync.Mutex

func setControllerLogger(logger logr.Logger) {
	controllerLogMu.Lock()
	defer controllerLogMu.Unlock()
	ctrl.SetLogger(logger)
}

func (l *logOptions) slogLogger(w io.Writer) (*slog.Logger, error) {
	if err := l.check(); err != nil {
		return nil, err
	}
	var level slog.Level
	if err := level.UnmarshalText([]byte(l.level)); err != nil {
		return nil, fmt.Errorf("--log-level: %w", err)
	}
	return slog.New(slog.NewJSONHandler(w, &slog.HandlerOptions{Level: level, AddSource: l.development})), nil
}
