package modelapi

import (
	"net/http"
	"strings"
)

type codeAssistHeaderConfig struct {
	ClientUserAgent            string
	UserAgentPolicy            string
	RequiredUserAgentSubstring string
}

func applyCodeAssistHeaders(cfg codeAssistHeaderConfig, out, in http.Header) error {
	for _, key := range []string{"X-Aicode-Trajectory-Id", "X-Aicode-Request-Id"} {
		vals := in.Values(key)
		if len(vals) == 0 {
			continue
		}
		if len(vals) > 1 || !aicodeHeaderIDPattern.MatchString(vals[0]) {
			return badRequest("invalid %s header", key)
		}
		out.Set(key, vals[0])
	}
	uaVals := in.Values("User-Agent")
	if len(uaVals) > 1 {
		return badRequest("multiple User-Agent headers are not allowed")
	}
	if len(uaVals) == 1 && !validHeaderToken(uaVals[0]) {
		return badRequest("invalid User-Agent header")
	}
	ua := ""
	if len(uaVals) == 1 {
		ua = strings.TrimSpace(uaVals[0])
	}
	clientUA := strings.TrimSpace(cfg.ClientUserAgent)
	if clientUA != "" && cfg.UserAgentPolicy != UserAgentPolicyPassthrough {
		switch cfg.UserAgentPolicy {
		case UserAgentPolicyOverride:
			out.Set("User-Agent", clientUA)
			return nil
		case UserAgentPolicyRequireSubstring, UserAgentPolicyDefault, "":
			if ua == "" || (cfg.RequiredUserAgentSubstring != "" && !strings.Contains(ua, cfg.RequiredUserAgentSubstring)) {
				out.Set("User-Agent", clientUA)
				return nil
			}
		}
	}
	if ua != "" {
		out.Set("User-Agent", ua)
	} else {
		out["User-Agent"] = []string{""}
	}
	return nil
}
