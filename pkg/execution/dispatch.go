package execution

// The never-started rule shared by every transport (model HTTP exchanges,
// WebSocket session dials and managed tool calls):
//
//   - A dispatch that failed before a connection to the upstream was obtained
//     wrote no request byte (TraceDispatch): Result.NotSent (settles at zero).
//   - A complete response whose status RejectedBeforeProcessing reports is a
//     documented refusal before any work: Result.Rejected (settles the request
//     and nothing else).
//   - Anything else (a connection was obtained and the exchange failed, or
//     another status) is uncertain and keeps its hold.

// RejectedBeforeProcessing reports the HTTP statuses every supported upstream
// documents as a refusal before processing: request validation (400),
// authentication (401), permission (403), not found (404) and rate limiting
// (429). Transports may add provider-documented statuses (modelapi
// rejections.go); 5xx, 408 and anything else stay uncertain.
func RejectedBeforeProcessing(status int) bool {
	switch status {
	case 400, 401, 403, 404, 429:
		return true
	}
	return false
}
