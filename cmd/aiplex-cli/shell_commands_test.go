package main

import (
	"path"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// shellReader splits shell text into its simple commands, as far as help texts
// and guides need it: quotes, backslashes, comments, lists, pipelines,
// redirections, here-documents and command substitutions. It expands nothing.
type shellReader struct {
	src      []rune
	pos      int
	commands [][]string
}

// shellCommands returns the commands of a text, each as its words.
func shellCommands(text string) [][]string {
	r := shellReader{src: []rune(text)}
	r.read(false)
	return r.commands
}

func (r *shellReader) peek() rune {
	if r.pos+1 < len(r.src) {
		return r.src[r.pos+1]
	}
	return 0
}

// read takes commands up to the end of the text, or of a substitution.
func (r *shellReader) read(nested bool) {
	var (
		words   []string
		word    strings.Builder
		inWord  bool
		quote   rune
		target  bool   // the next word belongs to a redirection
		hereDoc string // ends the text that follows this line
	)
	endWord := func() {
		if inWord && !target {
			words = append(words, word.String())
		}
		target = target && !inWord
		inWord = false
		word.Reset()
	}
	endCommand := func() {
		endWord()
		if len(words) > 0 {
			r.commands = append(r.commands, words)
		}
		words = nil
	}
	for ; r.pos < len(r.src); r.pos++ {
		c := r.src[r.pos]
		switch {
		case quote == '\'' && c != quote:
			word.WriteRune(c)
		case c == '\\' && r.peek() != 0:
			r.pos++
			if r.src[r.pos] != '\n' {
				word.WriteRune(r.src[r.pos])
				inWord = true
			}
		case c == '$' && r.peek() == '(':
			r.pos += 2
			r.read(true)
			word.WriteString("output")
			inWord = true
		case c == quote:
			quote = 0
		case quote != 0:
			word.WriteRune(c)
		case c == '\'' || c == '"':
			quote, inWord = c, true
		case c == '#' && !inWord:
			for r.peek() != '\n' && r.peek() != 0 {
				r.pos++
			}
		case c == ')' && nested:
			endCommand()
			return
		case c == '<' && r.peek() == '<':
			endWord()
			if after := strings.Fields(r.line(r.pos + 2)); len(after) > 0 {
				hereDoc = strings.Trim(after[0], `-'"`)
			}
			r.pos++
			target = true
		case c == '<' || c == '>':
			if _, err := strconv.Atoi(word.String()); err == nil {
				word.Reset() // the number of the stream
				inWord = false
			}
			endWord()
			target = true
		case c == '\n' && hereDoc != "":
			endCommand()
			for last := false; !last && r.pos+1 < len(r.src); {
				line := r.line(r.pos + 1)
				last = strings.TrimSpace(line) == hereDoc
				r.pos += len([]rune(line)) + 1
			}
			hereDoc = ""
		case strings.ContainsRune(";&|()\n", c):
			endCommand()
		case c == ' ' || c == '\t':
			endWord()
		default:
			word.WriteRune(c)
			inWord = true
		}
	}
	endCommand()
}

// line returns the text from pos to the end of its line.
func (r *shellReader) line(pos int) string {
	line, _, _ := strings.Cut(string(r.src[min(pos, len(r.src)):]), "\n")
	return line
}

// beforeCommand matches words that a command can follow.
var beforeCommand = regexp.MustCompile(`^(\w+=.*|!|if|then|else|do|while|until|time|exec|sudo)$`)

// placeholder matches what a reader replaces, such as <user-id>.
var placeholder = regexp.MustCompile(`<\w([^<>\n]*[^<>\s])?>`)

// aiplexCommands returns the `aiplex ...` commands of shell text.
func aiplexCommands(text string) [][]string {
	var out [][]string
	for _, words := range shellCommands(placeholder.ReplaceAllString(text, "1")) {
		for len(words) > 0 && beforeCommand.MatchString(words[0]) {
			words = words[1:]
		}
		if len(words) > 0 && path.Base(words[0]) == "aiplex" {
			out = append(out, words)
		}
	}
	return out
}

func TestAiplexCommands(t *testing.T) {
	got := aiplexCommands(`
  eval "$(aiplex dev env)"    # in another terminal; aiplex is not started here
  aiplex a --b c \
      --d 'e f' "s\"t" | jq . 2>/dev/null
  aiplex x <id of x> && URL=http://127.0.0.1 bin/aiplex y -f - <<EOF >> out
aiplex says: it's a text
EOF
  if ! TOKEN="$(aiplex token --user "$USER")" aiplex z; then echo aiplex; fi`)
	want := [][]string{
		{"aiplex", "dev", "env"},
		{"aiplex", "a", "--b", "c", "--d", "e f", `s"t`},
		{"aiplex", "x", "1"},
		{"bin/aiplex", "y", "-f", "-"},
		{"aiplex", "token", "--user", "$USER"},
		{"aiplex", "z"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %q", got)
	}
}
