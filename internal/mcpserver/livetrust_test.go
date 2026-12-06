package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/alpenlogic/number-five/internal/onboarding"
	"github.com/alpenlogic/number-five/internal/protocol"
)

func TestLiveTrustIsReadEachRoundAndFailsClosedOnce(t *testing.T) {
	ctx := context.Background()
	recorder := &ringRecorder{}
	r := NewRinger(nil)
	r.conn = recorder
	close(r.ready)
	const peer = "d7q2m9x4d1f8a:00000000-0000-4000-8000-000000000001"
	var set map[string]bool
	var fail error
	r.Trust = func() (map[string]bool, map[string]string, error) {
		return set, map[string]string{peer: "Reviewer"}, fail
	}
	g := &ringRounds{r: r, trusted: map[string]bool{peer: true}}

	set = map[string]bool{}
	if got, err := g.trustNow(ctx); err != nil || got[peer] {
		t.Fatal("the live list replaces the static one: an empty list trusts no one")
	}
	set = map[string]bool{peer: true}
	if got, _ := g.trustNow(ctx); !got[peer] {
		t.Fatal("an added number is trusted from the next round")
	}
	if r.who(peer) != "Reviewer ("+peer+")" {
		t.Fatalf("a holder-named number shows as Name (VN): %q", r.who(peer))
	}
	meta := map[string]string{"from": peer}
	if r.nameMeta(meta); meta["from_name"] != "Reviewer" || meta["from"] != peer {
		t.Fatalf("metadata keeps the bare VN and adds from_name: %v", meta)
	}
	fail = errors.New("not private")
	for range 3 {
		if got, err := g.trustNow(ctx); err != nil || got[peer] {
			t.Fatal("an unreadable list trusts no one")
		}
	}
	if len(recorder.notifications) != 1 {
		t.Fatalf("an unreadable list rings %d times; want once", len(recorder.notifications))
	}
	var ring struct {
		Meta map[string]string `json:"meta"`
	}
	if json.Unmarshal(recorder.notifications[0], &ring) != nil || ring.Meta["kind"] != "trust" {
		t.Fatalf("the notice is kind=trust: %s", recorder.notifications[0])
	}
	fail = nil
	if got, _ := g.trustNow(ctx); !got[peer] {
		t.Fatal("a repaired list is trusted again")
	}
}

func TestLiveTrustIsReadBeforeEachItemInABatch(t *testing.T) {
	recorder := &ringRecorder{}
	r := NewRinger(nil)
	r.conn = recorder
	close(r.ready)
	const peer = "d7q2m9x4d1f8a:00000000-0000-4000-8000-000000000001"
	reads := 0
	// The holder removes trust after the first note rings.
	trusted := func(vn string) (bool, error) {
		reads++
		return vn == peer && reads == 1, nil
	}
	p := onboarding.Pending{Notes: []protocol.ContactMessage{
		{Sequence: 1, SourceVN: peer, Message: "first"},
		{Sequence: 2, SourceVN: peer, Message: "second-must-withhold"},
	}}
	var lastNote uint64
	if err := ringPending(context.Background(), r, p, map[string]bool{}, &lastNote, trusted); err != nil {
		t.Fatal(err)
	}
	if len(recorder.notifications) != 2 || !strings.Contains(string(recorder.notifications[0]), "first") ||
		strings.Contains(string(recorder.notifications[1]), "second-must-withhold") {
		t.Fatalf("a removal between batch items must withhold the next item: %s", recorder.notifications)
	}
}
