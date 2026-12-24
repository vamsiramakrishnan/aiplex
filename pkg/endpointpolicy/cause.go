package endpointpolicy

import (
	"regexp"
	"strings"
)

const maxCauseBytes = 200

var quotedText = regexp.MustCompile(`"(?:[^"\\]|\\.)*"`)

// Cause returns the text of a failed request for a log, with "..." in place of
// quoted text. The errors of net/http quote the URL, whose path or query can be a
// credential, and what they could not parse of the answer, which can repeat one.
func Cause(err error) string {
	text := quotedText.ReplaceAllString(err.Error(), `"..."`)
	return strings.ToValidUTF8(text[:min(len(text), maxCauseBytes)], "")
}
