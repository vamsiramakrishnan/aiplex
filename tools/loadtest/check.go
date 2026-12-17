package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"time"
)

// Thresholds is tools/loadtest/thresholds.json.
type Thresholds struct {
	// Note says where the numbers came from; JSON has no comments.
	Note    string            `json:"note"`
	Attacks map[string]Attack `json:"attacks"`
	Faults  FaultPlan         `json:"faults"`
}

// Attack is one open-loop vegeta run and its limits.
type Attack struct {
	RatePerSecond int     `json:"rate_per_second"`
	Duration      string  `json:"duration"`
	MaxErrorRate  float64 `json:"max_error_rate"`
	MaxP99Millis  float64 `json:"max_p99_ms"`
}

func loadThresholds(path string) (Thresholds, error) {
	var t Thresholds
	b, err := os.ReadFile(path)
	if err != nil {
		return t, err
	}
	dec := json.NewDecoder(strings.NewReader(string(b)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&t); err != nil {
		return t, fmt.Errorf("%s: %w", path, err)
	}
	if len(t.Attacks) == 0 {
		return t, fmt.Errorf("%s: no attacks", path)
	}
	for name, a := range t.Attacks {
		if _, err := time.ParseDuration(a.Duration); err != nil || a.RatePerSecond <= 0 || a.MaxP99Millis <= 0 || a.MaxErrorRate < 0 {
			return t, fmt.Errorf("%s: attack %s needs a rate, a duration, max_p99_ms and max_error_rate", path, name)
		}
	}
	return t, nil
}

// vegetaReport is the part of `vegeta report -type=json` that is checked.
type vegetaReport struct {
	Requests  int     `json:"requests"`
	Rate      float64 `json:"rate"`
	Success   float64 `json:"success"`
	Latencies struct {
		P50  time.Duration `json:"50th"`
		P95  time.Duration `json:"95th"`
		P99  time.Duration `json:"99th"`
		Max  time.Duration `json:"max"`
		Mean time.Duration `json:"mean"`
	} `json:"latencies"`
	StatusCodes map[string]int `json:"status_codes"`
	Errors      []string       `json:"errors"`
}

func ms(d time.Duration) float64 { return float64(d) / float64(time.Millisecond) }

// check compares each NAME=REPORT with its attack's thresholds and prints a
// Markdown table (the job summary). A missing report or an empty run fails:
// a run that measured nothing has not met any threshold.
func check(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("check", flag.ContinueOnError)
	path := fs.String("thresholds", "tools/loadtest/thresholds.json", "thresholds file")
	if err := fs.Parse(args); err != nil {
		return err
	}
	t, err := loadThresholds(*path)
	if err != nil {
		return err
	}
	if fs.NArg() == 0 {
		return errors.New("no NAME=REPORT arguments")
	}
	var failures []string
	rw := &reportWriter{w: out}
	rw.println("| Attack | Rate | Requests | Error rate (max) | p50 ms | p99 ms (max) | Status codes |")
	rw.println("| --- | --- | --- | --- | --- | --- | --- |")
	for _, arg := range fs.Args() {
		name, file, ok := strings.Cut(arg, "=")
		attack, known := t.Attacks[name]
		if !ok || !known {
			return fmt.Errorf("argument %q: want NAME=REPORT with NAME in the thresholds file", arg)
		}
		b, err := os.ReadFile(file)
		if err != nil {
			return err
		}
		var r vegetaReport
		if err := json.Unmarshal(b, &r); err != nil {
			return fmt.Errorf("%s: %w", file, err)
		}
		errorRate := 1 - r.Success
		var codes []string
		for code, n := range r.StatusCodes {
			codes = append(codes, fmt.Sprintf("%s: %d", code, n))
		}
		sort.Strings(codes)
		rw.printf("| %s | %d/s | %d | %.4f (%.4f) | %.1f | %.1f (%.0f) | %s |\n", name, attack.RatePerSecond, r.Requests,
			errorRate, attack.MaxErrorRate, ms(r.Latencies.P50), ms(r.Latencies.P99), attack.MaxP99Millis, strings.Join(codes, ", "))
		switch {
		case r.Requests == 0:
			failures = append(failures, name+": no requests were measured")
		case errorRate > attack.MaxErrorRate:
			failures = append(failures, fmt.Sprintf("%s: error rate %.4f above %.4f (%v)", name, errorRate, attack.MaxErrorRate, firstErrors(r.Errors)))
		}
		if ms(r.Latencies.P99) > attack.MaxP99Millis {
			failures = append(failures, fmt.Sprintf("%s: p99 %.1f ms above %.0f ms", name, ms(r.Latencies.P99), attack.MaxP99Millis))
		}
	}
	if len(failures) > 0 {
		rw.println()
		for _, f := range failures {
			rw.println("- FAILED:", f)
		}
		return errors.Join(errors.New(strings.Join(failures, "; ")), rw.err)
	}
	return rw.err
}

func firstErrors(errs []string) []string {
	if len(errs) > 3 {
		return errs[:3]
	}
	return errs
}

// reportWriter writes a report and keeps the first write error, so a report
// that could not be written fails the run instead of passing silently.
type reportWriter struct {
	w   io.Writer
	err error
}

func (r *reportWriter) printf(format string, a ...any) {
	if r.err == nil {
		_, r.err = fmt.Fprintf(r.w, format, a...)
	}
}

func (r *reportWriter) println(a ...any) {
	if r.err == nil {
		_, r.err = fmt.Fprintln(r.w, a...)
	}
}
