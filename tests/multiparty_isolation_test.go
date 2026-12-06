package tests

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alpenlogic/number-five/internal/calls"
	"github.com/alpenlogic/number-five/internal/protocol"
	"github.com/alpenlogic/number-five/internal/transport/rest"
	"github.com/alpenlogic/number-five/internal/vphone"
)

// Five synthetic VNs exercise the actual HTTP/client/engine path over net.Pipe.
// This is automated validation, with no live switch or model participants.
func TestMultipartyAndIndependentCallShareNoDeliveryOrLifecycle(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	store, err := calls.New(calls.Config{
		Directory: t.TempDir(), MaxMessageBytes: 4096,
		ActiveCallLimit: func(context.Context, string) (int, error) { return 1, nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	credentials := map[string]string{}
	var vns []string
	for i := range 5 {
		vn := fmt.Sprintf("d7q2m9x4d1f8a:00000000-0000-4000-8000-%012x", i+1)
		vns = append(vns, vn)
		credentials[vn] = fmt.Sprintf("isolated-test-credential-%d", i)
	}
	server := startHTTP(t, (&rest.Server{Store: store, Credentials: credentials, MaxBody: 16384, MaxWait: time.Second}).Handler())
	t.Cleanup(func() { server.Close(); store.Close() })
	var phones []*vphone.Client
	for _, vn := range vns {
		phones = append(phones, server.phone(credentials[vn]))
	}
	connect := func(caller, callee int) string {
		t.Helper()
		st, err := phones[caller].Dial(ctx, vns[callee], "mixed-call-isolation")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := phones[callee].Answer(ctx, st.CallID); err != nil {
			t.Fatal(err)
		}
		return st.CallID
	}
	conference, pair := connect(0, 1), connect(3, 4)
	if _, err := phones[0].Invite(ctx, conference, vns[2], "join-C", "none"); err != nil {
		t.Fatal(err)
	}
	if _, err := phones[2].AnswerInvitation(ctx, conference, "join-C"); err != nil {
		t.Fatal(err)
	}
	wantError := func(err error, status int, code string) {
		t.Helper()
		var api *vphone.Error
		if !errors.As(err, &api) || api.Status != status || api.Code != code {
			t.Fatalf("got %v; want HTTP %d %s", err, status, code)
		}
	}
	// Refusals on either call must neither admit another connection nor
	// append an event to the other call's stream.
	_, err = phones[3].Dial(ctx, vns[0], "busy-conference")
	wantError(err, 409, "busy")
	_, err = phones[2].Listen(ctx, pair, 0, 0)
	wantError(err, 403, "forbidden")
	_, err = phones[2].Speak(ctx, pair, protocol.Message{MessageID: "shared-00", Message: "foreign"})
	wantError(err, 403, "forbidden")
	_, err = phones[3].Invite(ctx, conference, vns[4], "foreign-invite", "retained")
	wantError(err, 403, "forbidden")

	const rounds = 12
	phases := make([]chan struct{}, rounds)
	for i := range phases {
		phases[i] = make(chan struct{})
	}
	var workers, round sync.WaitGroup
	failures := make(chan error, len(phones)*rounds)
	for index, phone := range phones {
		workers.Add(1)
		go func() {
			defer workers.Done()
			id, tag := conference, "MP"
			if index >= 3 {
				id, tag = pair, "PAIR"
			}
			for i := range rounds {
				<-phases[i]
				_, err := phone.Speak(ctx, id, protocol.Message{
					MessageID: fmt.Sprintf("shared-%02d", i),
					Message:   fmt.Sprintf("%s:%s:%02d", tag, vns[index], i),
				})
				if err != nil {
					failures <- fmt.Errorf("participant %d round %d: %w", index, i, err)
				}
				round.Done()
			}
		}()
	}
	for i := range rounds {
		round.Add(len(phones))
		close(phases[i])
		round.Wait()
	}
	workers.Wait()
	close(failures)
	for err := range failures {
		t.Error(err)
	}
	if t.Failed() {
		return
	}
	readMessages := func(index int, id, tag string, participants int) []protocol.Event {
		t.Helper()
		page, err := phones[index].Listen(ctx, id, 0, 0)
		if err != nil {
			t.Fatal(err)
		}
		messages := []protocol.Event{}
		counts := map[string]int{}
		var previous uint64
		for _, event := range page.Events {
			if event.CallID != id || event.Sequence <= previous {
				t.Fatalf("invalid per-call order or routing: %+v", event)
			}
			previous = event.Sequence
			if event.Type != "MESSAGE" {
				continue
			}
			position := counts[event.SourceVN]
			if event.MessageID != fmt.Sprintf("shared-%02d", position) || event.Message != fmt.Sprintf("%s:%s:%02d", tag, event.SourceVN, position) {
				t.Fatalf("foreign or out-of-order payload: %+v", event)
			}
			counts[event.SourceVN]++
			messages = append(messages, event)
		}
		if len(messages) != participants*rounds || len(counts) != participants {
			t.Fatalf("participant %d saw %d messages from %d senders", index, len(messages), len(counts))
		}
		return messages
	}
	shared := readMessages(0, conference, "MP", 3)
	for _, index := range []int{1, 2} {
		if !slices.Equal(shared, readMessages(index, conference, "MP", 3)) {
			t.Fatalf("conference participant %d saw a different ordered stream", index)
		}
	}
	separate := readMessages(3, pair, "PAIR", 2)
	if !slices.Equal(separate, readMessages(4, pair, "PAIR", 2)) {
		t.Fatal("the independent pair disagreed on its stream")
	}
	// A retry is local to its authenticated sender and call, even though
	// all five senders deliberately used the same IDs.
	retry, err := phones[2].Speak(ctx, conference, protocol.Message{MessageID: "shared-00", Message: "MP:" + vns[2] + ":00"})
	if err != nil || !retry.Duplicate || retry.Message != "" {
		t.Fatalf("conference retry did not return a compact receipt: %+v (%v)", retry, err)
	}
	if err := phones[0].Disconnect(ctx, conference); err != nil {
		t.Fatal(err)
	}
	if st, err := phones[2].Status(ctx, conference); err != nil || st.Ended || !st.Connected[vns[2]] {
		t.Fatalf("conference ended while two members remained: %+v (%v)", st, err)
	}
	if err := phones[1].Disconnect(ctx, conference); err != nil {
		t.Fatal(err)
	}
	// Ended: kept for its parties in a development build, gone in production.
	if st, err := phones[2].Status(ctx, conference); err == nil && !st.Ended {
		t.Fatalf("conference after the last two left: %+v; want ended", st)
	} else if err != nil {
		wantError(err, 404, "not_found")
	}
	// Ending the conference must leave the other call's slots, sequence
	// allocator, receipt identity and delivery working normally.
	after, err := phones[3].Speak(ctx, pair, protocol.Message{MessageID: "still-alive", Message: "PAIR:still-alive"})
	if err != nil || after.Sequence != separate[len(separate)-1].Sequence+1 || !strings.HasPrefix(after.Message, "PAIR:") {
		t.Fatalf("conference shutdown damaged independent call: %+v (%v)", after, err)
	}
	if err := phones[3].Disconnect(ctx, pair); err != nil {
		t.Fatal(err)
	}
}
