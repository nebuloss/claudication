// Package messages is the Anthropic Messages answer as a provider reads it
// for the relay: the usage a stream or a body reports, a failure reported
// after the status line, the moment content first went past, and which of a
// stream's events carry content.
//
// More than one upstream answers in Messages — Anthropic itself, and
// DeepSeek's Anthropic-compatible endpoint, measured on its documentation to
// send the same events and the same usage object — and the reading of that
// answer is the wire's, not the upstream's. It was in internal/provider/
// anthropic while one upstream spoke it; a second would have had to copy it,
// and two copies of a stream reader are where one learns a field the other
// never hears of. What differs between the two — the address, the
// credential, the account endpoints, the errors' meaning — stays in each
// one's package.
//
// The shapes it reads are internal/anthropicwire's; this package is what
// to do with them, which that one leaves to the reader.
package messages

import (
	"strings"

	"claudication/internal/anthropicwire"
	"claudication/internal/provider"
)

// Meter is provider.Wire's Meter for a Messages answer. Which reader can
// recover the usage depends on the shape of the answer, not on what the
// caller asked for: a request with "stream": true that fails before the
// stream starts comes back as plain JSON.
func Meter(contentType string, into provider.Reading) provider.Meter {
	if strings.Contains(contentType, "text/event-stream") {
		s := newSSEScanner(into.Usage, into.StreamError)
		s.firstContent = into.FirstContent
		return s
	}
	return newJSONUsage(into.Usage)
}

// Event is provider.Wire's Event for the Messages stream.
func Event(name []byte) provider.EventKind {
	switch {
	case quietEvent(name):
		return provider.EventQuiet
	case string(name) == anthropicwire.EventError:
		return provider.EventError
	case settlingEvent(name):
		return provider.EventSettling
	}
	return provider.EventContent
}

// settlingEvent reports whether an event finishes a block or the answer: a
// stream that has got this far is not stalled at its start.
func settlingEvent(name []byte) bool {
	switch string(name) {
	case anthropicwire.EventContentBlockStop, anthropicwire.EventMessageDelta, anthropicwire.EventMessageStop:
		return true
	}
	return false
}

// quietEvent reports whether an SSE event name carries no content: the ones
// the upstream sends before it has produced anything.
func quietEvent(name []byte) bool {
	switch string(name) {
	case anthropicwire.EventMessageStart, anthropicwire.EventContentBlockStart, anthropicwire.EventPing:
		return true
	}
	return false
}
