package onboarding

import (
	"context"
	"errors"
	"io"
	"net/http"
)

// EventsCapability is a switch's event stream advertisement (§11).
type EventsCapability struct {
	DialToneMs               int64 `json:"dialToneMs"`
	MaxEventStreamsPerNumber int   `json:"maxEventStreamsPerNumber"`
	// Complete reports that every notification is hinted. False (or absent)
	// means some are not, such as trunk-owned calls: stream-only mode must
	// refuse such a switch rather than miss them.
	Complete bool `json:"complete"`
}

var (
	// ErrEventsUnsupported: the switch has no GET /events.
	ErrEventsUnsupported = errors.New("event stream unavailable on this switch")
	// ErrStreamLimit: this number already holds the most streams allowed.
	ErrStreamLimit = errors.New("event stream limit reached for this number")
	// ErrStreamRefused: the credential was refused; do not reconnect.
	ErrStreamRefused = errors.New("event stream refused: this number's credential is not accepted")
)

// OpenEvents opens this number's event stream and returns its body. The
// stream has no overall timeout; the caller bounds it by its context and by
// the dial tone. The credential never leaves this package.
func (e *Endpoint) OpenEvents(ctx context.Context) (io.ReadCloser, error) {
	token, err := e.credential()
	if err != nil {
		return nil, err
	}
	r, err := http.NewRequestWithContext(ctx, "GET", e.cfg.SwitchURL+"/events", nil)
	if err != nil {
		return nil, errors.New("cannot construct service request")
	}
	r.Header.Set("Authorization", "Bearer "+token)
	r.Header.Set("Accept", "text/event-stream")
	client := *e.cfg.Client
	client.Timeout = 0
	res, err := client.Do(r)
	if err != nil {
		return nil, errors.New("event stream connection failed")
	}
	switch {
	case res.StatusCode == http.StatusOK && res.Header.Get("Content-Type") == "text/event-stream":
		return res.Body, nil
	case res.StatusCode == http.StatusNotFound:
		err = ErrEventsUnsupported
	case res.StatusCode == http.StatusTooManyRequests:
		err = ErrStreamLimit
	case res.StatusCode == http.StatusUnauthorized || res.StatusCode == http.StatusForbidden:
		err = ErrStreamRefused
	default:
		err = errors.New("event stream returned an unexpected response")
	}
	res.Body.Close()
	return nil, err
}
