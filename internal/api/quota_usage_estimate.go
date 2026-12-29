package api

import (
	"bytes"
	"encoding/json"
	"maps"
	"strings"
)

// A call that ends without a final usage report keeps its full hold until someone
// reconciles it or a configured time passes. If the time decides, the call is
// booked with what the provider reported before it ended and, where that is less
// than what must have been consumed, with an estimate: the text of the request as
// input and the text that arrived as output.

// quotaTextTokens is the common rule of thumb for text: four bytes make a token.
func quotaTextTokens(size int64) int64 { return (size + 3) / 4 }

// quotaImageTokens is what an inline image counts in an estimate. Google documents
// it for an image at the default resolution of Gemini 3 and 4
// (https://ai.google.dev/gemini-api/docs/media-resolution).
const quotaImageTokens = 1120

// quotaRequestTokens estimates the input of a request. The data of an inline image is
// no text, so its size says nothing. A PDF does count by its size, although that is
// more than its pages use: the request does not say how many it has.
func quotaRequestTokens(profile string, body []byte) int64 {
	size := quotaRequestText(body)
	if profile != quotaProfileGeminiAgentic {
		return quotaTextTokens(size)
	}
	images, data := quotaInlineImages(body)
	return quotaTextTokens(size-data) + images*quotaImageTokens
}

// quotaDataSize is the size of a JSON string, without keeping the string.
type quotaDataSize int64

func (s *quotaDataSize) UnmarshalJSON(raw []byte) error {
	*s = quotaDataSize(quotaRequestText(raw))
	return nil
}

// quotaInlineTurn holds the inline media of a Gemini content or function response.
type quotaInlineTurn struct {
	Parts []struct {
		Inline        quotaInlineData `json:"inlineData"`
		InlineSnake   quotaInlineData `json:"inline_data"`
		Response      quotaInlineTurn `json:"functionResponse"`
		ResponseSnake quotaInlineTurn `json:"function_response"`
	} `json:"parts"`
}

type quotaInlineData struct {
	Type      string        `json:"mimeType"`
	TypeSnake string        `json:"mime_type"`
	Data      quotaDataSize `json:"data"`
}

// quotaInlineImages counts the inline images of a Gemini request that the profile has
// admitted, and the size of their data. Only its place makes a string an image: text
// that looks like one, also in a tool result, counts as text.
func quotaInlineImages(body []byte) (images, size int64) {
	var request struct {
		Contents []quotaInlineTurn `json:"contents"`
		Wrapped  struct {          // by Cloud Code
			Contents []quotaInlineTurn `json:"contents"`
		} `json:"request"`
	}
	if !bytes.Contains(body, []byte(`"inline`)) || json.Unmarshal(body, &request) != nil {
		return 0, 0
	}
	var count func([]quotaInlineTurn)
	count = func(turns []quotaInlineTurn) {
		for _, turn := range turns {
			for _, part := range turn.Parts {
				for _, inline := range []quotaInlineData{part.Inline, part.InlineSnake} {
					if strings.HasPrefix(inline.Type+inline.TypeSnake, "image/") {
						images, size = images+1, size+int64(inline.Data)
					}
				}
				count([]quotaInlineTurn{part.Response, part.ResponseSnake})
			}
		}
	}
	count(request.Contents)
	count(request.Wrapped.Contents)
	return images, size
}

// quotaRequestText returns the size of what a model reads of a JSON request: every
// string, name and number. What a string looks like does not matter: whoever writes a
// prompt could make it look like something that is not counted. The profiles with an
// estimate refuse media, except the images and PDFs that quotaRequestTokens knows.
func quotaRequestText(body []byte) (size int64) {
	text := false // inside a string
	for i := 0; i < len(body); i++ {
		switch c := body[i]; {
		case c == '"':
			text = !text
		case text && c == '\\':
			size++
			i++
			if i < len(body) && body[i] == 'u' {
				// Most escaped characters take two or three bytes. The second half of a
				// surrogate pair is counted like a character of its own.
				size++
				i += 4
			}
		case text || strings.IndexByte("{}[],: \t\r\n", c) < 0:
			size++
		}
	}
	return size
}

// quotaTextProfile reports whether requests and answers of a profile are text, so
// that their size says something about the tokens.
func quotaTextProfile(profile string) bool {
	return quotaStrictProfile(profile) && profile != quotaProfileRealtime && profile != quotaProfileLiveAllowance
}

// quotaPartialUsage is the accounting.UsagePolicy.Partial of a text profile.
func quotaPartialUsage(binding QuotaBinding, request []byte) func(map[string]int64, int64) (observed, estimated map[string]int64) {
	inputs := quotaProfileInputCounters(binding)
	requestTokens := quotaRequestTokens(binding.Profile, request)
	return func(interim map[string]int64, text int64) (observed, estimated map[string]int64) {
		observed, estimated = quotaInterimUsage(binding, interim), map[string]int64{}
		var others int64
		for _, counter := range inputs[1:] {
			estimated[counter] = observed[counter]
			others += observed[counter]
		}
		// Input counts as uncached unless the provider said otherwise: how much of it
		// the cache served or stored cannot be told from the request.
		if input, known := observed[inputs[0]]; known {
			estimated[inputs[0]] = input
		} else if input, known = interim["input_tokens"]; known {
			estimated[inputs[0]] = max(0, input-others)
		} else {
			estimated[inputs[0]] = requestTokens
		}
		// An embedding call has no output to count, whatever its upstream sent.
		if outputs := quotaProfileOutputCounters(binding.Profile); text > 0 && len(outputs) > 0 {
			estimated[outputs[0]] = quotaTextTokens(text)
		}
		return observed, estimated
	}
}

// quotaInterimUsage brings the counters of an interim report into those of the
// profile, by the rules for a final report (modelapi/token_profiles.go). What the
// report leaves open stays out.
func quotaInterimUsage(binding QuotaBinding, interim map[string]int64) map[string]int64 {
	usage := maps.Clone(interim)
	input, reported := usage["input_tokens"]
	if _, split := usage["uncached_input_tokens"]; split || !reported {
		return usage
	}
	cached, known := usage["cached_tokens"]
	written := usage["cache_write_tokens"]
	switch binding.Profile {
	case quotaProfileOpenAI, quotaProfileOpenAIAgentic:
		// Only a reported zero says that the cache served nothing.
	default:
		known = true
	}
	if !quotaExclusiveInputProfile(binding.Profile) {
		input -= cached + written
	}
	if !known || input < 0 {
		return usage
	}
	usage["uncached_input_tokens"], usage["cached_tokens"] = input, cached
	if written == 0 {
		writes, _ := quotaBindingCacheWrites(binding)
		for _, counter := range writes {
			usage[counter] = 0
		}
	}
	return usage
}
