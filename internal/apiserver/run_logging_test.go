package apiserver

import (
	"bytes"
	"encoding/json"
	stdlog "log"
	"log/slog"
	"strings"
	"testing"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"

	"github.com/vamsiramakrishnan/aiplex/internal/config"
)

// logTo sets the loggers up as Run does, until the test ends.
func logTo(t *testing.T, cfg config.Config, out *bytes.Buffer) {
	t.Helper()
	prev, prevLevel, prevSlog := log.Logger, zerolog.GlobalLevel(), slog.Default()
	prevOut, prevFlags, prevBridge := stdlog.Writer(), stdlog.Flags(), slog.SetLogLoggerLevel(slog.LevelInfo)
	t.Cleanup(func() {
		log.Logger = prev
		zerolog.SetGlobalLevel(prevLevel)
		slog.SetDefault(prevSlog)
		stdlog.SetOutput(prevOut)
		stdlog.SetFlags(prevFlags)
		slog.SetLogLoggerLevel(prevBridge)
	})
	if err := setupLogging(&cfg, out); err != nil {
		t.Fatal(err)
	}
}

// Every accepted level writes its own lines and leaves out those below. A level
// that nothing understands must not end as a server without a log.
func TestEveryLogLevelWritesItsLines(t *testing.T) {
	for name, level := range map[string]zerolog.Level{
		"": zerolog.InfoLevel, "trace": zerolog.TraceLevel, "DEBUG": zerolog.DebugLevel, "info": zerolog.InfoLevel,
		"Warn": zerolog.WarnLevel, "warning": zerolog.WarnLevel, "error": zerolog.ErrorLevel, "fatal": zerolog.FatalLevel, "panic": zerolog.PanicLevel,
	} {
		t.Run("level "+name, func(t *testing.T) {
			var out bytes.Buffer
			logTo(t, config.Config{LogLevel: name, LogFormat: "json"}, &out)
			log.WithLevel(level - 1).Msg("below")
			log.WithLevel(level).Msg("at the level")
			if got := out.String(); strings.Count(got, "\n") != 1 || !strings.Contains(got, "at the level") {
				t.Fatalf("log: %q", got)
			}
		})
	}
	for _, name := range []string{"verbose", "1", " info"} {
		if err := setupLogging(&config.Config{LogLevel: name}, &bytes.Buffer{}); err == nil || !strings.Contains(err.Error(), "LOG_LEVEL") {
			t.Errorf("%q: %v", name, err)
		}
	}
}

func TestLoggingPutsEveryLoggerInOneStream(t *testing.T) {
	var out bytes.Buffer
	logTo(t, config.Config{LogLevel: "warn", LogFormat: "json"}, &out)
	log.Warn().Str("binding", "b1").Msg("from zerolog")
	slog.Error("from slog", "webhook_id", "ops", "status_code", 401)
	slog.Info("below the level")
	stdlog.Print("http: TLS handshake error")

	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	want := []struct{ level, message string }{{"warn", "from zerolog"}, {"error", "from slog"}, {"warn", "http: TLS handshake error"}}
	if len(lines) != len(want) {
		t.Fatalf("got %d lines, want %d:\n%s", len(lines), len(want), out.String())
	}
	for i, line := range lines {
		var got map[string]any
		if err := json.Unmarshal([]byte(line), &got); err != nil {
			t.Fatalf("line %d is not JSON: %q", i, line)
		}
		if got["level"] != want[i].level || got["message"] != want[i].message || got["time"] == nil {
			t.Errorf("line %d = %s, want level %s and message %q", i, line, want[i].level, want[i].message)
		}
	}
	if !strings.Contains(lines[1], `"status_code":401`) {
		t.Errorf("attributes are missing: %s", lines[1])
	}
}
