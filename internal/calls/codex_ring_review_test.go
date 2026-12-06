package calls

import (
	"errors"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alpenlogic/number-five/internal/protocol"
)

func TestReviewRejectRingSecondsBeforeDurationOverflow(t *testing.T) {
	if strconv.IntSize < 64 {
		t.Skip("64-bit wire integer")
	}
	s, err := New(Config{Directory: t.TempDir(), MaxMessageBytes: 4096})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	seconds := int64(18446744100)
	if _, err := s.Create("A", protocol.Dial{DestinationVN: "B", RingTimeoutSeconds: int(seconds)}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("out-of-range seconds overflowed into a valid duration: %v", err)
	}
}

func TestReviewDeadlineRejectsAnswerBeforeDelayedTimerRuns(t *testing.T) {
	base := time.Now()
	var offset atomic.Int64
	r := &rings{}
	s, err := New(Config{Directory: t.TempDir(), MaxMessageBytes: 4096, AfterFunc: r.AfterFunc, now: func() time.Time { return base.Add(time.Duration(offset.Load())) }})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	st, err := s.Create("A", protocol.Dial{DestinationVN: "B", RingTimeoutSeconds: 5})
	if err != nil {
		t.Fatal(err)
	}
	offset.Store(int64(6 * time.Second))
	// The timer callback has deliberately not run yet (e.g. a suspended or
	// stalled process). Admission must still enforce the server's deadline.
	if st, err := s.Answer(st.CallID, "B"); err == nil {
		t.Fatalf("accepted an answer after the deadline: %+v", st)
	}
}

func TestReviewAnsweredAndEndedCallsCancelTheirRingTimers(t *testing.T) {
	var timer *time.Timer
	s, err := New(Config{Directory: t.TempDir(), MaxMessageBytes: 4096, AfterFunc: func(d time.Duration, f func()) *time.Timer { timer = time.AfterFunc(d, f); return timer }})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	st, err := s.Create("A", protocol.Dial{DestinationVN: "B"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Answer(st.CallID, "B"); err != nil {
		t.Fatal(err)
	}
	if timer.Stop() {
		t.Error("establishment left its ring timer and call closure live")
	}
	if _, err := s.Leave(st.CallID, "A"); err != nil {
		t.Fatal(err)
	}
	st, err = s.Create("A", protocol.Dial{DestinationVN: "B"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Leave(st.CallID, "A"); err != nil {
		t.Fatal(err)
	}
	if timer.Stop() {
		t.Error("end left its ring timer and call closure live")
	}
}
