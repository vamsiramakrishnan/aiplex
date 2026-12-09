package telemetry

import (
	"net/http"
	"testing"
)

type spyIdleRT struct {
	closed bool
}

func (s *spyIdleRT) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, nil
}

func (s *spyIdleRT) CloseIdleConnections() {
	s.closed = true
}

func TestInjectingTransportForwardsCloseIdleConnections(t *testing.T) {
	spy := &spyIdleRT{}
	client := Client(&http.Client{Transport: spy})
	client.CloseIdleConnections()
	if !spy.closed {
		t.Fatal("telemetry injectingTransport did not forward CloseIdleConnections")
	}
}
