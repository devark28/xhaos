package retry

import (
	"net/http"
	"sync"
)

// Transport sends requests over a pool of connections, except for an attempt
// that follows a connection-level failure: that one gets a connection of its
// own, and the old, broken one is dropped from the pool first.
//
// It is what makes one broken connection cost one failed call instead of
// taking every agent down at once: agents share a pool (and, over HTTP/2, a
// single connection), so when that connection resets they all fail together;
// each then comes back on a connection of its own rather than piling onto the
// next shared one.
type Transport struct {
	base *http.Transport
}

// NewTransport wraps base (a clone of http.DefaultTransport when nil).
func NewTransport(base *http.Transport) *Transport {
	if base == nil {
		base = http.DefaultTransport.(*http.Transport).Clone()
	}
	return &Transport{base: base}
}

func (t *Transport) RoundTrip(req *http.Request) (*http.Response, error) {
	if !FreshConn(req.Context()) {
		return t.base.RoundTrip(req)
	}
	// The connection that broke under an earlier attempt must not be handed
	// out to this one (or to another agent waiting on the pool), so idle
	// connections go, and this attempt keeps none of its own.
	t.base.CloseIdleConnections()
	fresh := t.base.Clone()
	fresh.DisableKeepAlives = true
	defer fresh.CloseIdleConnections()
	return fresh.RoundTrip(req)
}

var (
	clientOnce sync.Once
	client     *http.Client
)

// Client is the HTTP client the HTTP adapters send through: one pool per
// process, honouring FreshConn. Returning one client is deliberate; a client
// per call would open a connection per call and lose the prompt-cache warmth
// of a keep-alive connection.
func Client() *http.Client {
	clientOnce.Do(func() { client = &http.Client{Transport: NewTransport(nil)} })
	return client
}
