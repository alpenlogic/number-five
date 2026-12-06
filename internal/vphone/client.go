// Package vphone is independent of any reasoning backend.
package vphone

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/alpenlogic/number-five/internal/protocol"
)

type Client struct {
	BaseURL, Credential string
	// ExperimentID is optional, nonsecret development measurement metadata.
	ExperimentID string
	HTTP         *http.Client
}
type Error struct {
	Status int
	Code   string
	// ResumeAfter is set with cursor_expired: the earliest valid cursor.
	ResumeAfter uint64
	// Scope, Size and Limit are set with too_large (see protocol.APIError).
	Scope       string
	Size, Limit int
}

func (e *Error) Error() string { return fmt.Sprintf("vphone HTTP %d: %s", e.Status, e.Code) }
func New(base, credential string) *Client {
	return &Client{BaseURL: strings.TrimRight(base, "/"), Credential: credential, HTTP: &http.Client{Timeout: 65 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
}
func (c *Client) request(ctx context.Context, method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	r, err := http.NewRequestWithContext(ctx, method, c.BaseURL+path, body)
	if err != nil {
		return err
	}
	r.Header.Set("Authorization", "Bearer "+c.Credential)
	r.Header.Set("Content-Type", "application/json")
	if c.ExperimentID != "" {
		r.Header.Set("X-VPhone-Experiment-ID", c.ExperimentID)
	}
	resp, err := c.HTTP.Do(r)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		var api protocol.APIError
		_ = json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&api)
		return &Error{Status: resp.StatusCode, Code: api.Code, ResumeAfter: api.ResumeAfter, Scope: api.Scope, Size: api.Size, Limit: api.Limit}
	}
	if out == nil {
		_, err = io.Copy(io.Discard, resp.Body)
		return err
	}
	if w, ok := out.(io.Writer); ok {
		_, err = io.Copy(w, resp.Body)
		return err
	}
	return json.NewDecoder(resp.Body).Decode(out)
}
func path(id string) string { return "/calls/" + url.PathEscape(id) }
func (c *Client) Dial(ctx context.Context, to, run string) (out protocol.Status, err error) {
	err = c.request(ctx, "POST", "/calls", protocol.Dial{DestinationVN: to, RunID: run}, &out)
	return
}
func (c *Client) Invitations(ctx context.Context, wait time.Duration) (out []protocol.Status, err error) {
	err = c.request(ctx, "GET", fmt.Sprintf("/invitations?waitMs=%d", wait.Milliseconds()), nil, &out)
	return
}
func (c *Client) Answer(ctx context.Context, id string) (out protocol.Status, err error) {
	err = c.request(ctx, "POST", path(id)+"/answer", nil, &out)
	return
}
func (c *Client) Speak(ctx context.Context, id string, m protocol.Message) (out protocol.Event, err error) {
	err = c.request(ctx, "POST", path(id)+"/messages", m, &out)
	return
}
func (c *Client) Status(ctx context.Context, id string) (out protocol.Status, err error) {
	err = c.request(ctx, "GET", path(id), nil, &out)
	return
}
func (c *Client) Disconnect(ctx context.Context, id string) error {
	return c.request(ctx, "DELETE", path(id)+"/participants/me", nil, nil)
}
func (c *Client) Transcript(ctx context.Context, id string, w io.Writer) error {
	return c.request(ctx, "GET", path(id)+"/transcript", nil, w)
}
func (c *Client) Listen(ctx context.Context, id string, after uint64, wait time.Duration) (out protocol.Events, err error) {
	err = c.request(ctx, "GET", fmt.Sprintf("%s/events?after=%d&waitMs=%d", path(id), after, wait.Milliseconds()), nil, &out)
	return
}

// Subscription queues immutable batches in the background while outbound requests
// and reasoning proceed. Delivery does not advance the processing cursor: Ack does.
// The fetch cursor and bounded queue may run ahead; cancellation replays from Ack.
type Subscription struct {
	Batches   <-chan protocol.Events
	Errors    <-chan error
	mu        sync.Mutex
	cursor    uint64
	delivered uint64
	terminal  error
}

func (s *Subscription) Err() error     { s.mu.Lock(); defer s.mu.Unlock(); return s.terminal }
func (s *Subscription) fail(err error) { s.mu.Lock(); s.terminal = err; s.mu.Unlock() }

func (s *Subscription) Cursor() uint64 { s.mu.Lock(); defer s.mu.Unlock(); return s.cursor }
func (s *Subscription) Ack(sequence uint64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if sequence < s.cursor || sequence > s.delivered {
		return fmt.Errorf("invalid acknowledgement")
	}
	s.cursor = sequence
	return nil
}
func (c *Client) Subscribe(ctx context.Context, id string, after uint64, wait time.Duration, depth int) *Subscription {
	if depth < 1 {
		depth = 1
	}
	batches := make(chan protocol.Events, depth)
	errs := make(chan error, 1)
	s := &Subscription{Batches: batches, Errors: errs, cursor: after, delivered: after}
	go func() {
		defer close(batches)
		defer close(errs)
		fetch := after
		backoff := 100 * time.Millisecond
		for {
			out, err := c.Listen(ctx, id, fetch, wait)
			if err != nil {
				if ctx.Err() != nil {
					return
				}
				var api *Error
				if errors.As(err, &api) && api.Status >= 400 && api.Status < 500 && api.Status != 408 && api.Status != 429 {
					s.fail(err)
					select {
					case errs <- err:
					default:
					}
					return
				}
				select {
				case errs <- err:
				default:
				}
				t := time.NewTimer(backoff)
				select {
				case <-ctx.Done():
					t.Stop()
					return
				case <-t.C:
				}
				if backoff < 2*time.Second {
					backoff *= 2
				}
				continue
			}
			backoff = 100 * time.Millisecond
			if len(out.Events) == 0 && !out.Ended {
				continue
			}
			// A bridge grant can clamp a requested cursor forward. That is
			// an access boundary, not a missing-event error. Processing is
			// still acknowledged only through Ack after delivery.
			next := max(fetch, out.HistoryFloor)
			for _, e := range out.Events {
				if e.Sequence != next+1 {
					s.fail(fmt.Errorf("event sequence gap"))
					select {
					case errs <- fmt.Errorf("event sequence gap"):
					default:
					}
					return
				}
				next = e.Sequence
			}
			s.mu.Lock()
			s.delivered = next
			s.mu.Unlock()
			select {
			case batches <- out:
				fetch = next
			case <-ctx.Done():
				return
			}
			if out.Ended && (len(out.Events) == 0 || out.Events[len(out.Events)-1].Type == "CALL_ENDED") {
				return
			}
		}
	}()
	return s
}
