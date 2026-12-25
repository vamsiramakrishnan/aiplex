package main

import (
	"errors"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

// walkCommands visits every non-hidden command below root.
func walkCommands(c *cobra.Command, visit func(*cobra.Command)) {
	for _, sub := range c.Commands() {
		if sub.Hidden || sub.Name() == "help" {
			continue
		}
		visit(sub)
		walkCommands(sub, visit)
	}
}

// proseCommands returns the commands of a longer description. They stand on
// indented lines, up to an aligned remark after three spaces.
func proseCommands(text string) [][]string {
	var lines []string
	for line := range strings.Lines(strings.ReplaceAll(text, "\\\n", " ")) {
		if strings.HasPrefix(line, " ") {
			command, _, _ := strings.Cut(strings.TrimSpace(line), "   ")
			lines = append(lines, command)
		}
	}
	return aiplexCommands(strings.Join(lines, "\n"))
}

// checkInvocation parses one example against a fresh command tree: the
// command exists, its flags exist and parse, required flags and positional
// arguments are present.
func checkInvocation(t *testing.T, owner string, words []string) {
	t.Helper()
	line := strings.Join(words, " ")
	root := newTestRootCmd(t)
	cmd, rest, err := root.Find(words[1:])
	if err != nil {
		t.Errorf("%s: example %q: %v", owner, line, err)
		return
	}
	if cmd.Runnable() && cmd.HasSubCommands() && len(rest) > 0 && !strings.HasPrefix(rest[0], "-") {
		// A group command given an unknown subcommand.
		for _, a := range rest {
			if !strings.HasPrefix(a, "-") {
				if c, _, _ := cmd.Find([]string{a}); c == cmd {
					t.Errorf("%s: example %q: unknown subcommand %q of %q", owner, line, a, cmd.CommandPath())
				}
				break
			}
		}
	}
	if err := cmd.ParseFlags(rest); errors.Is(err, pflag.ErrHelp) {
		return
	} else if err != nil {
		t.Errorf("%s: example %q: %v", owner, line, err)
		return
	}
	if err := cmd.ValidateRequiredFlags(); err != nil {
		t.Errorf("%s: example %q: %v", owner, line, err)
	}
	if err := cmd.ValidateFlagGroups(); err != nil {
		t.Errorf("%s: example %q: %v", owner, line, err)
	}
	if cmd.Args != nil {
		if err := cmd.Args(cmd, cmd.Flags().Args()); err != nil {
			t.Errorf("%s: example %q: %v", owner, line, err)
		}
	}
}

// Every command has at least one example, and every `aiplex ...` line in any
// command's help (Example and Long) parses against the real command tree.
func TestEveryHelpExampleParses(t *testing.T) {
	root := newTestRootCmd(t)
	checked := 0
	walkCommands(root, func(c *cobra.Command) {
		if strings.TrimSpace(c.Example) == "" {
			t.Errorf("%s has no example in --help", c.CommandPath())
		}
		for _, inv := range append(aiplexCommands(c.Example), proseCommands(c.Long)...) {
			checkInvocation(t, c.CommandPath(), inv)
			checked++
		}
	})
	for _, inv := range proseCommands(root.Long) {
		checkInvocation(t, "aiplex", inv)
		checked++
	}
	if checked < 150 {
		t.Fatalf("only %d example invocations checked", checked)
	}
}

// Whoever is paged runs the command that the alert names.
func TestAlertRulesNameCommandsThatParse(t *testing.T) {
	raw, err := os.ReadFile("../../deploy/observability/prometheus-rules.yaml")
	if err != nil {
		t.Fatal(err)
	}
	quoted := regexp.MustCompile("`(aiplex [^`]+)`").FindAllStringSubmatch(string(raw), -1)
	if len(quoted) == 0 {
		t.Fatal("no command found")
	}
	for _, m := range quoted {
		checkInvocation(t, "prometheus-rules.yaml", strings.Fields(m[1]))
	}
}

// jargonInDescriptions are words from the code's internals that a user reading
// --help should not meet: docs/naming.md says "module" for what the code
// sometimes calls a plane, and the run backend's own names stay out of Short.
var jargonInDescriptions = []string{"plane", "tape", "dimension", " rpc", "kick the", "projected", "run backend", "bulky"}

// Every command, at any depth, has a one-line description of what it does
// for the user, in the vocabulary of docs/naming.md.
func TestEveryCommandHasAShortDescription(t *testing.T) {
	root := newTestRootCmd(t)
	if strings.TrimSpace(root.Short) == "" {
		t.Error("aiplex has no description")
	}
	walkCommands(root, func(c *cobra.Command) {
		short := strings.TrimSpace(c.Short)
		if short == "" {
			t.Errorf("%s has no description (Short)", c.CommandPath())
			return
		}
		if strings.Contains(short, "\n") {
			t.Errorf("%s: description is not one line: %q", c.CommandPath(), short)
		}
		for _, word := range jargonInDescriptions {
			if strings.Contains(strings.ToLower(short), word) {
				t.Errorf("%s: description uses internal jargon %q: %q", c.CommandPath(), strings.TrimSpace(word), short)
			}
		}
	})
}
