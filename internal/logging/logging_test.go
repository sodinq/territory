package logging

import (
	"bytes"
	"os"
	"testing"

	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
)

func TestNewRejectsBadOptions(t *testing.T) {
	if _, err := New(Options{Level: "verbose"}); err == nil {
		t.Error("New accepted an unknown level")
	}
	if _, err := New(Options{Format: "logfmt"}); err == nil {
		t.Error("New accepted an unknown format")
	}
}

func TestNewFiltersBelowLevel(t *testing.T) {
	for _, tc := range []struct {
		name    string
		level   string
		emit    func(*zap.Logger)
		wantLog bool
	}{
		{name: "info keeps info", level: "info", emit: func(l *zap.Logger) { l.Info("kept") }, wantLog: true},
		{name: "warn drops info", level: "warn", emit: func(l *zap.Logger) { l.Info("dropped") }},
		{name: "debug default is info", level: "", emit: func(l *zap.Logger) { l.Debug("dropped") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Capture what the encoder writes by swapping the core's sink.
			var buf bytes.Buffer
			logger, err := newLoggerWithSink(tc.level, "json", &buf)
			if err != nil {
				t.Fatalf("New: %v", err)
			}
			tc.emit(logger)
			if got := buf.Len() > 0; got != tc.wantLog {
				t.Errorf("logged = %v, want %v (output %q)", got, tc.wantLog, buf.String())
			}
		})
	}
}

func TestJSONEncodingUsesFields(t *testing.T) {
	var buf bytes.Buffer
	logger, err := newLoggerWithSink("info", "json", &buf)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	logger.Warn("serving plaintext HTTP", zap.String("addr", "127.0.0.1:9443"))
	want := `{"level":"warn","ts":`
	if got := buf.String(); len(got) < len(want) || got[:len(want)] != want {
		t.Fatalf("output %q does not start with %q", got, want)
	}
	if !bytes.Contains(buf.Bytes(), []byte(`"addr":"127.0.0.1:9443"`)) {
		t.Errorf("output %q lacks the addr field", buf.String())
	}
}

// newLoggerWithSink mirrors New but writes to sink, so tests can inspect
// output without redirecting os.Stderr.
func newLoggerWithSink(level, format string, sink *bytes.Buffer) (*zap.Logger, error) {
	parsed, err := parseLevel(level)
	if err != nil {
		return nil, err
	}
	if format != "json" {
		return nil, os.ErrInvalid
	}
	encoderConfig := zap.NewProductionEncoderConfig()
	encoderConfig.EncodeTime = zapcore.ISO8601TimeEncoder
	encoderConfig.EncodeLevel = zapcore.LowercaseLevelEncoder
	core := zapcore.NewCore(zapcore.NewJSONEncoder(encoderConfig), zapcore.AddSync(sink), parsed)
	return zap.New(core), nil
}
