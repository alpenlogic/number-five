package events

import (
	"errors"
	"reflect"
	"testing"
)

func TestCapsRefuseWithoutEvicting(t *testing.T) {
	h := New(2, 3, 4)
	a1, _ := h.Open("a")
	if _, err := h.Open("a"); err != nil {
		t.Fatal(err)
	}
	if _, err := h.Open("a"); !errors.Is(err, ErrLimit) {
		t.Fatalf("third stream for a: %v", err)
	}
	if _, err := h.Open("b"); err != nil {
		t.Fatal(err)
	}
	if _, err := h.Open("c"); !errors.Is(err, ErrLimit) {
		t.Fatalf("stream beyond the total: %v", err)
	}
	h.Publish("a", Hint{Kind: Note, Sequence: 1})
	if got := a1.Take(); len(got) != 1 {
		t.Fatalf("an existing stream was disturbed: %v", got)
	}
	a1.Close()
	a1.Close()
	if _, err := h.Open("c"); err != nil {
		t.Fatalf("closing freed no capacity: %v", err)
	}
	h.Close()
	if _, err := h.Open("d"); !errors.Is(err, ErrClosed) {
		t.Fatalf("open after shutdown: %v", err)
	}
	select {
	case <-h.Done():
	default:
		t.Fatal("Done not closed")
	}
}

func TestHintsCoalesceAndReachOnlyTheirNumber(t *testing.T) {
	h := New(4, 10, 8)
	a, _ := h.Open("a")
	b, _ := h.Open("b")
	h.Publish("a", Hint{Kind: Call, CallID: "x", Sequence: 1})
	h.Publish("a", Hint{Kind: Note, Sequence: 3})
	h.Publish("a", Hint{Kind: Call, CallID: "y", Sequence: 1})
	h.Publish("a", Hint{Kind: Call, CallID: "x", Sequence: 5})
	h.Publish("a", Hint{Kind: Note, Sequence: 4})
	h.Publish("nobody", Hint{Kind: Note, Sequence: 9})
	select {
	case <-a.Ready():
	default:
		t.Fatal("not signalled")
	}
	want := []Hint{{Kind: Call, CallID: "x", Sequence: 5}, {Kind: Note, Sequence: 4}, {Kind: Call, CallID: "y", Sequence: 1}}
	if got := a.Take(); !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	if got := b.Take(); len(got) != 0 {
		t.Fatalf("another number's hints leaked: %v", got)
	}
	h.Broadcast(Hint{Kind: Maintenance})
	h.Broadcast(Hint{Kind: Maintenance})
	if got := b.Take(); !reflect.DeepEqual(got, []Hint{{Kind: Maintenance}}) {
		t.Fatalf("broadcast: %v", got)
	}
	a.Close()
	h.Publish("a", Hint{Kind: Note, Sequence: 5})
	if got := a.Take(); len(got) != 0 {
		t.Fatalf("closed stream kept hints: %v", got)
	}
}

func TestOverflowBecomesOneResync(t *testing.T) {
	h := New(1, 1, 2)
	s, _ := h.Open("a")
	for i := range 5 {
		h.Publish("a", Hint{Kind: Call, CallID: string(rune('p' + i))})
	}
	if got := s.Take(); !reflect.DeepEqual(got, []Hint{{Kind: Resync}}) {
		t.Fatalf("got %v", got)
	}
	h.Publish("a", Hint{Kind: Note, Sequence: 7})
	if got := s.Take(); !reflect.DeepEqual(got, []Hint{{Kind: Note, Sequence: 7}}) {
		t.Fatalf("after resync: %v", got)
	}
}
