package main

import (
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/internal/testutil/guides"
)

var shellBlock = regexp.MustCompile("(?ms)^[ \t]*```(?:ba)?sh\\b[^\n]*\n(.*?)^[ \t]*```")

// A reader copies the commands of a shell block as they stand. Commands inside a sentence
// are often shortened, so they are not checked.
func TestGuideCommandsParse(t *testing.T) {
	checked := 0
	for page, text := range guides.Pages(t) {
		for _, block := range shellBlock.FindAllStringSubmatchIndex(text, -1) {
			at := page + ":" + strconv.Itoa(1+strings.Count(text[:block[2]], "\n"))
			for _, words := range aiplexCommands(text[block[2]:block[3]]) {
				checkInvocation(t, at, words)
				checked++
			}
		}
	}
	if checked < 500 {
		t.Fatalf("only %d commands found", checked)
	}
}
