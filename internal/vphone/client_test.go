package vphone

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func response(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}
}
func TestSubscribeRetriesTransportFailureAndKeepsAcknowledgedCursor(t *testing.T) {
	var attempts atomic.Int32
	c := New("http://unused", "secret")
	c.HTTP = &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		if r.Header.Get("Authorization") != "Bearer secret" {
			t.Error("authentication missing")
		}
		if r.URL.Query().Get("after") != "0" {
			t.Error("advanced before delivery")
		}
		if attempts.Add(1) == 1 {
			return nil, errors.New("temporary")
		}
		return response(200, `{"events":[{"callId":"id","sequence":1,"type":"CALL_ENDED"}],"ended":true}`), nil
	})}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	sub := c.Subscribe(ctx, "id", 0, time.Millisecond, 1)
	select {
	case batch := <-sub.Batches:
		if len(batch.Events) != 1 {
			t.Fatal("missing replay")
		}
		if sub.Cursor() != 0 {
			t.Fatal("automatic acknowledgement")
		}
		if err := sub.Ack(1); err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("retry stalled")
	}
	if attempts.Load() != 2 {
		t.Fatal("unexpected retry count")
	}
}
func TestSubscribePermanentErrorAndGapAreReported(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		status     int
	}{{"unauthorized", `{"code":"unauthorized"}`, 401}, {"gap", `{"events":[{"sequence":2}],"ended":false}`, 200}} {
		t.Run(tc.name, func(t *testing.T) {
			c := New("http://unused", "secret")
			c.HTTP = &http.Client{Transport: roundTrip(func(*http.Request) (*http.Response, error) { return response(tc.status, tc.body), nil })}
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			sub := c.Subscribe(ctx, "id", 0, time.Millisecond, 1)
			select {
			case _, ok := <-sub.Batches:
				if ok {
					t.Fatal("invalid stream delivered")
				}
				if sub.Err() == nil {
					t.Fatal("terminal error lost")
				}
			case <-ctx.Done():
				t.Fatal("permanent error retried indefinitely")
			}
		})
	}
}

func TestSubscribeAcceptsHistoryFloorWithoutAcknowledgingIt(t *testing.T) {
	c := New("http://unused", "secret")
	c.HTTP = &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		switch r.URL.Query().Get("after") {
		case "0":
			return response(200, `{"events":[{"sequence":41,"type":"PARTICIPANT_JOINED"}],"historyFloor":40}`), nil
		case "41":
			return response(200, `{"events":[{"sequence":42,"type":"CALL_ENDED"}],"ended":true}`), nil
		default:
			t.Errorf("unexpected cursor %s", r.URL.RawQuery)
			return response(400, `{"code":"invalid_request"}`), nil
		}
	})}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	sub := c.Subscribe(ctx, "id", 0, time.Millisecond, 1)
	var sequences []uint64
	for batch := range sub.Batches {
		for _, ev := range batch.Events {
			sequences = append(sequences, ev.Sequence)
			if sub.Cursor() != 0 {
				t.Fatal("history restriction or delivery acknowledged unread events")
			}
		}
	}
	if sub.Err() != nil || len(sequences) != 2 || sequences[0] != 41 || sequences[1] != 42 {
		t.Fatalf("visible stream %v: %v", sequences, sub.Err())
	}
	if err := sub.Ack(42); err != nil || sub.Cursor() != 42 {
		t.Fatalf("explicit processing acknowledgement failed: %v", err)
	}
}
