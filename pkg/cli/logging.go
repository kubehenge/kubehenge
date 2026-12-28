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

	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

// logLevels are the levels --log-level takes, as zap and slog both name them.
var logLevels = []string{"debug", "info", "warn", "error"}

// logLevelFlag marks a command that sets controller-runtime's logger itself.
const logLevelFlag = "log-level"

// logOptions are the logging flags of the commands that run as services.
type logOptions struct {
	level       string
	development bool
}

// addFlags adds the flags, whose defaults the environment gives, so that the appliance's own
// appliance.env sets them for its unit.
func (l *logOptions) addFlags(f *pflag.FlagSet, development string) {
	level := os.Getenv("KUBEHENGE_LOG_LEVEL")
	if level == "" {
		level = "info"
	}
	dev, _ := strconv.ParseBool(os.Getenv("KUBEHENGE_LOG_DEVELOPMENT"))
	f.StringVar(&l.level, logLevelFlag, level, "the least severe lines logged: debug, info, warn or error (env KUBEHENGE_LOG_LEVEL)")
	f.BoolVar(&l.development, "log-development", dev, development+" (env KUBEHENGE_LOG_DEVELOPMENT)")
}

func (l *logOptions) check() error {
	if !slices.Contains(logLevels, l.level) {
		return fmt.Errorf("--log-level: %q is none of debug, info, warn and error", l.level)
	}
	return nil
}

// zapLogger is the controller's logger. It stays in JSON in development too, so that nothing a user
// sends can forge a line: development only adds stack traces from warnings on, and panics on the
// lines zap calls DPanic.
func (l *logOptions) zapLogger() (logr.Logger, error) {
	if err := l.check(); err != nil {
		return logr.Logger{}, err
	}
	level, err := zapcore.ParseLevel(l.level)
	if err != nil {
		return logr.Logger{}, fmt.Errorf("--log-level: %w", err)
	}
	return quiet(zap.New(zap.Level(level), zap.JSONEncoder(), func(o *zap.Options) { o.Development = l.development })), nil
}

// quiet logs an error that passes by itself at info level, whoever logs it.
func quiet(logger logr.Logger) logr.Logger {
	sink := logger.GetSink()
	if deeper, ok := sink.(logr.CallDepthLogSink); ok {
		sink = deeper.WithCallDepth(1)
	}
	return logr.New(quietSink{sink})
}

type quietSink struct{ next logr.LogSink }

// Init does nothing: the wrapped sink is set up already.
func (quietSink) Init(logr.RuntimeInfo) {}

func (s quietSink) Enabled(level int) bool { return s.next.Enabled(level) }

func (s quietSink) Info(level int, msg string, keysAndValues ...any) {
	s.next.Info(level, msg, keysAndValues...)
}

func (s quietSink) Error(err error, msg string, keysAndValues ...any) {
	if !provisioner.Passing(err) {
		s.next.Error(err, msg, keysAndValues...)
		return
	}
	if s.next.Enabled(0) {
		s.next.Info(0, msg, append(keysAndValues, "reason", err.Error())...)
	}
}

func (s quietSink) WithValues(keysAndValues ...any) logr.LogSink { //nolint:ireturn // logr.LogSink demands it
	return quietSink{s.next.WithValues(keysAndValues...)}
}

func (s quietSink) WithName(name string) logr.LogSink { //nolint:ireturn // logr.LogSink demands it
	return quietSink{s.next.WithName(name)}
}

// controllerLogMu serialises setControllerLogger. controller-runtime's logger is one per process,
// and two commands run in the same process, as tests run them in parallel, race inside SetLogger.
var controllerLogMu sync.Mutex

// setControllerLogger makes logger the one controller-runtime logs to.
func setControllerLogger(logger logr.Logger) {
	controllerLogMu.Lock()
	defer controllerLogMu.Unlock()
	ctrl.SetLogger(logger)
}

// slogLogger is the interface's logger, in JSON. Development adds where in the code each line was
// logged.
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
