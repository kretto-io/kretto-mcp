package log

import (
	"context"
	"io"
	"os"
	"strings"

	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
)

// Logger is the logging interface used by every component
type Logger interface {
	// Structured logging (key=value pairs)
	Debugw(msg string, keysAndValues ...any)
	Infow(msg string, keysAndValues ...any)
	Warnw(msg string, keysAndValues ...any)
	Errorw(msg string, keysAndValues ...any)

	// Context-aware structured logging. The component is attached as the "component" field;
	// ctx is reserved for request-scoped fields
	DebugwCtx(ctx context.Context, component, msg string, keysAndValues ...any)
	InfowCtx(ctx context.Context, component, msg string, keysAndValues ...any)
	WarnwCtx(ctx context.Context, component, msg string, keysAndValues ...any)
	ErrorwCtx(ctx context.Context, component, msg string, keysAndValues ...any)

	// With returns a logger with the given key/value pairs added to every record
	With(keysAndValues ...any) Logger

	// WithComponent returns a logger bound to a fixed component
	WithComponent(component string) Logger

	// ZapLogger exposes the underlying logger for libraries that accept *zap.Logger
	ZapLogger() *zap.Logger
}

// Options configures the logger
type Options struct {
	// Level is debug, info, warn or error; an unknown value falls back to warn
	Level string
	// Encoding is "json" (default) or "console"
	Encoding string
	// Writer is the output destination; nil means os.Stderr
	Writer io.Writer
}

// LoggerWrapper is the zap-backed implementation of Logger
type LoggerWrapper struct {
	*zap.SugaredLogger
	component string
}

// NewFromEnv builds a bootstrap logger from the environment before the configuration is loaded
func NewFromEnv() Logger {
	return New(Options{
		Level:    getEnv("LOG_LEVEL", "info"),
		Encoding: getEnv("LOG_ENCODING", "json"),
	})
}

// Nop returns a logger that discards everything (for tests)
func Nop() Logger {
	return &LoggerWrapper{
		SugaredLogger: zap.NewNop().Sugar(),
	}
}

// New builds a logger according to opts and writes to opts.Writer (os.Stderr by default)
func New(opts Options) Logger {
	encoderCfg := zapcore.EncoderConfig{
		MessageKey:  "msg",
		TimeKey:     "timestamp",
		EncodeTime:  zapcore.ISO8601TimeEncoder,
		LevelKey:    "level",
		EncodeLevel: zapcore.LowercaseLevelEncoder,
	}

	var encoder zapcore.Encoder
	if strings.EqualFold(opts.Encoding, "console") {
		encoder = zapcore.NewConsoleEncoder(encoderCfg)
	} else {
		encoder = zapcore.NewJSONEncoder(encoderCfg)
	}

	w := opts.Writer
	if w == nil {
		w = os.Stderr
	}

	core := zapcore.NewCore(encoder, zapcore.AddSync(w), parseLevel(opts.Level))

	return &LoggerWrapper{
		SugaredLogger: zap.New(core).Sugar(),
	}
}

func (l *LoggerWrapper) DebugwCtx(_ context.Context, component, msg string, keysAndValues ...any) {
	l.Debugw(msg, l.withComponentField(component, keysAndValues)...)
}

func (l *LoggerWrapper) InfowCtx(_ context.Context, component, msg string, keysAndValues ...any) {
	l.Infow(msg, l.withComponentField(component, keysAndValues)...)
}

func (l *LoggerWrapper) WarnwCtx(_ context.Context, component, msg string, keysAndValues ...any) {
	l.Warnw(msg, l.withComponentField(component, keysAndValues)...)
}

func (l *LoggerWrapper) ErrorwCtx(_ context.Context, component, msg string, keysAndValues ...any) {
	l.Errorw(msg, l.withComponentField(component, keysAndValues)...)
}

// With returns a logger with the given key/value pairs added to every record
func (l *LoggerWrapper) With(keysAndValues ...any) Logger {
	return &LoggerWrapper{
		SugaredLogger: l.SugaredLogger.With(keysAndValues...),
		component:     l.component,
	}
}

// WithComponent returns a logger copy bound to a fixed component
func (l *LoggerWrapper) WithComponent(component string) Logger {
	return &LoggerWrapper{
		SugaredLogger: l.SugaredLogger,
		component:     component,
	}
}

// ZapLogger exposes the underlying logger
func (l *LoggerWrapper) ZapLogger() *zap.Logger {
	return l.Desugar()
}

func (l *LoggerWrapper) withComponentField(component string, keysAndValues []any) []any {
	switch {
	case l.component != "":
		return append([]any{"component", l.component}, keysAndValues...)

	case component != "":
		return append([]any{"component", component}, keysAndValues...)

	default:
		return keysAndValues
	}
}

// parseLevel maps a level name to a zap level
func parseLevel(level string) zapcore.Level {
	switch strings.ToLower(level) {
	case "debug":
		return zapcore.DebugLevel

	case "info":
		return zapcore.InfoLevel

	case "warn", "warning":
		return zapcore.WarnLevel

	case "error":
		return zapcore.ErrorLevel

	default:
		return zapcore.WarnLevel
	}
}

func getEnv(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}

	return def
}
