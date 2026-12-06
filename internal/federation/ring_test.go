package federation_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alpenlogic/number-five/internal/calls"
	"github.com/alpenlogic/number-five/internal/federation"
	"github.com/alpenlogic/number-five/internal/inbox"
	"github.com/alpenlogic/number-five/internal/protocol"
)

// clocked connects alpha (the caller's switch) and gamma (the callee's)
// with one shared test clock.
func clocked(t *testing.T) (alpha, gamma *side, clock *testClock) {
	alpha, gamma, clock = newSide(t, "alpha", 1), newSide(t, "gamma", 1), &testClock{}
	alpha.clock, gamma.clock = clock, clock
	return alpha, gamma, clock
}

func withMessage(to string, ring int, id string) protocol.Dial {
	return protocol.Dial{DestinationVN: to, RingTimeoutSeconds: ring, Message: &protocol.DialMessage{MessageID: id, Message: "call me back"}}
}

// try is do for another goroutine: a failure is status 0, not t.Fatal.
func (s *side) try(vn, method, path string, body, out any) int {
	b, _ := json.Marshal(body)
	req, _ := http.NewRequest(method, s.api.URL+path, strings.NewReader(string(b)))
	req.Header.Set("Authorization", "Bearer "+s.tokens[vn])
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0
	}
	defer resp.Body.Close()
	if out != nil {
		json.NewDecoder(resp.Body).Decode(out)
	}
	return resp.StatusCode
}

// ended waits for the caller's view of CALL_ENDED.
func ended(t *testing.T, s *side, vn, callID string) protocol.Event {
	t.Helper()
	var end protocol.Event
	eventually(t, "CALL_ENDED at the caller's switch", func() bool {
		var evs protocol.Events
		if s.do(t, vn, "GET", "/calls/"+callID+"/events?after=0", nil, &evs) != 200 {
			return false
		}
		for _, e := range evs.Events {
			if e.Type == "CALL_ENDED" {
				end = e
				return true
			}
		}
		return false
	})
	return end
}

// stored lists what gamma's inbox holds for vn from caller: the dial's
// message (by its messageId) and missed-call records.
func stored(t *testing.T, notes *inbox.Store, vn, caller, messageID string) (note *protocol.ContactMessage, missed int) {
	t.Helper()
	got, err := notes.List(vn, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range got.Messages {
		switch {
		case m.SourceVN != caller:
		case m.MessageID == messageID:
			note = &m
		case strings.HasPrefix(m.MessageID, "missed-call:"):
			missed++
		}
	}
	return note, missed
}

// deposited checks a CALL_ENDED's deposit against the note the home holds.
func deposited(t *testing.T, end protocol.Event, note *protocol.ContactMessage) {
	t.Helper()
	if note == nil || end.MessageDeposit == nil || end.MessageDeposit.Outcome != "deposited" || end.MessageDeposit.Sequence != note.Sequence {
		t.Fatalf("CALL_ENDED %s reports %+v; the home holds %+v", end.Reason, end.MessageDeposit, note)
	}
}

func TestTheCalleesHomeTimesTheRing(t *testing.T) {
	requireNotes(t)
	alpha, gamma, clock := clocked(t)
	connect(t, alpha, gamma, nil)
	a, c := alpha.vns[0], gamma.vns[0]
	var st protocol.Status
	if status := alpha.do(t, a, "POST", "/calls", withMessage(c, 30, "m1"), &st); status != 200 {
		t.Fatalf("dial: %d", status)
	}
	// Past admission + 10 s and within the ring (the clock also runs in
	// real time): still ringing.
	clock.advance(27 * time.Second)
	time.Sleep(1200 * time.Millisecond)
	if !gamma.trunk.Forwards(st.CallID, c) {
		t.Fatal("the ring settled before its deadline")
	}
	if note, missed := stored(t, gamma.notes, c, a, "m1"); note != nil || missed != 0 {
		t.Fatal("deposited before the deadline")
	}
	// Past ringMs - 500 ms: the home settles, deposits, and reports.
	clock.advance(2 * time.Second)
	end := ended(t, alpha, a, st.CallID)
	note, missed := stored(t, gamma.notes, c, a, "m1")
	if end.Reason != "no_answer" || missed != 1 {
		t.Fatalf("CALL_ENDED %q with %d missed-call records", end.Reason, missed)
	}
	deposited(t, end, note)
	if mine, _ := alpha.notes.List(c, 0); len(mine.Messages) != 0 {
		t.Fatal("the caller's switch kept a note")
	}
	if status, _ := code(t, gamma, c, "POST", "/calls/"+st.CallID+"/answer", nil); status == 200 {
		t.Fatal("answered a ring that had settled")
	}
}

func TestAnAnswerAfterTheHomesDeadlineIsRefused(t *testing.T) {
	requireNotes(t)
	alpha, gamma, clock := clocked(t)
	connect(t, alpha, gamma, nil)
	a, c := alpha.vns[0], gamma.vns[0]
	var st protocol.Status
	alpha.do(t, a, "POST", "/calls", withMessage(c, 30, "m1"), &st)
	// Past the deadline, the answer itself settles the ring, before the
	// next maintenance tick can.
	clock.advance(30 * time.Second)
	status, e := code(t, gamma, c, "POST", "/calls/"+st.CallID+"/answer", nil)
	if status != http.StatusGone && status != http.StatusNotFound {
		t.Fatalf("a late answer: %d %s", status, e)
	}
	end := ended(t, alpha, a, st.CallID)
	note, _ := stored(t, gamma.notes, c, a, "m1")
	deposited(t, end, note)
}

func TestACallerHangingUpMidRingLeavesTheMessage(t *testing.T) {
	requireNotes(t)
	alpha, gamma := newSide(t, "alpha", 1), newSide(t, "gamma", 1)
	connect(t, alpha, gamma, nil)
	a, c := alpha.vns[0], gamma.vns[0]
	var st protocol.Status
	alpha.do(t, a, "POST", "/calls", withMessage(c, 30, "m1"), &st)
	alpha.do(t, a, "DELETE", "/calls/"+st.CallID+"/participants/me", nil, nil)
	end := ended(t, alpha, a, st.CallID)
	note, missed := stored(t, gamma.notes, c, a, "m1")
	if end.Reason != "hangup" || missed != 1 {
		t.Fatalf("CALL_ENDED %q with %d missed-call records", end.Reason, missed)
	}
	deposited(t, end, note)
	eventually(t, "home settled", func() bool { return !gamma.trunk.Forwards(st.CallID, c) })
}

func TestADeclinedTrunkRingLeavesTheMessage(t *testing.T) {
	requireNotes(t)
	alpha, gamma := newSide(t, "alpha", 1), newSide(t, "gamma", 1)
	connect(t, alpha, gamma, nil)
	a, c := alpha.vns[0], gamma.vns[0]
	var st protocol.Status
	alpha.do(t, a, "POST", "/calls", withMessage(c, 30, "m1"), &st)
	gamma.do(t, c, "DELETE", "/calls/"+st.CallID+"/participants/me", nil, nil)
	end := ended(t, alpha, a, st.CallID)
	if end.Reason != "declined" {
		t.Fatalf("CALL_ENDED %q", end.Reason)
	}
	note, _ := stored(t, gamma.notes, c, a, "m1")
	deposited(t, end, note)
}

func TestABusyTrunkCalleeGetsTheMessage(t *testing.T) {
	requireNotes(t)
	alpha, gamma := newSide(t, "alpha", 1), newSide(t, "gamma", 0)
	connect(t, alpha, gamma, nil)
	a, c := alpha.vns[0], gamma.vns[0]
	var e protocol.APIError
	if status := alpha.do(t, a, "POST", "/calls", withMessage(c, 30, "m1"), &e); status != 409 || e.Code != "busy" {
		t.Fatalf("dial to a busy callee: %d %+v", status, e)
	}
	note, missed := stored(t, gamma.notes, c, a, "m1")
	if note == nil || e.MessageDeposit == nil || e.MessageDeposit.Sequence != note.Sequence || missed != 1 {
		t.Fatalf("busy: deposit %+v, note %+v, %d missed-call records", e.MessageDeposit, note, missed)
	}
}

// backup captures alpha's ring timers, so a test fires the backup itself.
func backup(s *side) func() {
	var mu sync.Mutex
	var fire []func()
	s.after = func(_ time.Duration, f func()) *time.Timer {
		mu.Lock()
		defer mu.Unlock()
		fire = append(fire, f)
		return time.AfterFunc(time.Hour, func() {})
	}
	return func() {
		mu.Lock()
		defer mu.Unlock()
		for _, f := range fire {
			go f()
		}
	}
}

func TestARingWhoseHomeIsGoneEndsUnknown(t *testing.T) {
	requireNotes(t)
	alpha, gamma := newSide(t, "alpha", 1), newSide(t, "gamma", 1)
	fire := backup(alpha)
	connect(t, alpha, gamma, nil)
	a, c := alpha.vns[0], gamma.vns[0]
	var st protocol.Status
	alpha.do(t, a, "POST", "/calls", withMessage(c, 30, "m1"), &st)
	gamma.srv.Close() // stopped: nothing it holds is reported
	fire()
	end := ended(t, alpha, a, st.CallID)
	if end.Reason != "no_answer" || end.MessageDeposit == nil || end.MessageDeposit.Outcome != protocol.DepositUnknown {
		t.Fatalf("CALL_ENDED %q %+v", end.Reason, end.MessageDeposit)
	}
}

// stall holds every request to s's trunk whose path contains part until
// released, after the handler ran but before its reply is sent.
func stall(t *testing.T, s *side, part string) (arrived *atomic.Int32, release func()) {
	arrived = new(atomic.Int32)
	gate := make(chan struct{})
	var once sync.Once
	release = func() { once.Do(func() { close(gate) }) }
	t.Cleanup(release)
	s.wrap = func(h http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			h.ServeHTTP(w, r)
			if strings.Contains(r.URL.Path, part) {
				arrived.Add(1)
				<-gate
			}
		})
	}
	return arrived, release
}

func TestAStalledHomeNeverHoldsTheCall(t *testing.T) {
	requireNotes(t)
	if testing.Short() {
		t.Skip("waits out the 5 s control deadline")
	}
	alpha, gamma := newSide(t, "alpha", 1), newSide(t, "gamma", 1)
	fire := backup(alpha)
	arrived, release := stall(t, gamma, "/departures")
	connect(t, alpha, gamma, nil)
	a, c := alpha.vns[0], gamma.vns[0]
	var st protocol.Status
	alpha.do(t, a, "POST", "/calls", withMessage(c, 30, "m1"), &st)
	fire()
	eventually(t, "the departure at the home", func() bool { return arrived.Load() == 1 })
	// The call is ending: reads return at once, and an answer is refused.
	began := time.Now()
	var now protocol.Status
	if status := alpha.do(t, a, "GET", "/calls/"+st.CallID, nil, &now); status != 200 || now.Ended || time.Since(began) > time.Second {
		t.Fatalf("a status read while ending: %d %+v after %v", status, now, time.Since(began))
	}
	if _, err := alpha.store.AnswerRemote(st.CallID, c, 1); err != calls.ErrCallEnding {
		t.Fatalf("an answer while ending: %v", err)
	}
	// The home did settle it, but its reply never came: unknown.
	end := ended(t, alpha, a, st.CallID)
	release()
	if end.MessageDeposit == nil || end.MessageDeposit.Outcome != protocol.DepositUnknown {
		t.Fatalf("CALL_ENDED without the home's reply: %+v", end.MessageDeposit)
	}
	if note, _ := stored(t, gamma.notes, c, a, "m1"); note == nil {
		t.Fatal("the home settled the ring without depositing")
	}
}

// statusOf records a response's status.
type statusOf struct {
	http.ResponseWriter
	status int
}

func (w *statusOf) WriteHeader(code int) {
	w.status = code
	w.ResponseWriter.WriteHeader(code)
}

func TestAShortRingReportWaitsForTheOffersReply(t *testing.T) {
	requireNotes(t)
	alpha, gamma, clock := clocked(t)
	arrived, release := stall(t, gamma, "/offers")
	var pending atomic.Int32
	alpha.wrap = func(h http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			rec := &statusOf{ResponseWriter: w}
			h.ServeHTTP(rec, r)
			if strings.HasSuffix(r.URL.Path, "/unanswered") && rec.status == http.StatusConflict {
				pending.Add(1)
			}
		})
	}
	connect(t, alpha, gamma, nil)
	a, c := alpha.vns[0], gamma.vns[0]
	dialed := make(chan protocol.Status, 1)
	go func() {
		var st protocol.Status
		alpha.try(a, "POST", "/calls", withMessage(c, 5, "m1"), &st)
		dialed <- st
	}()
	eventually(t, "the offer at the home", func() bool { return arrived.Load() == 1 })
	// The home's 4.5 s deadline passes while the offer's reply is held:
	// it settles, and the owner refuses its report as offer_pending.
	clock.advance(5 * time.Second)
	eventually(t, "the home's deposit", func() bool { note, _ := stored(t, gamma.notes, c, a, "m1"); return note != nil })
	eventually(t, "the report refused as offer_pending", func() bool { return pending.Load() > 0 })
	release()
	st := <-dialed
	if st.CallID == "" {
		t.Fatal("the dial failed")
	}
	end := ended(t, alpha, a, st.CallID)
	note, _ := stored(t, gamma.notes, c, a, "m1")
	if end.Reason != "no_answer" {
		t.Fatalf("CALL_ENDED %q", end.Reason)
	}
	deposited(t, end, note)
}

func TestALostOfferReplyAfterTheHomesDepositIsUnknown(t *testing.T) {
	requireNotes(t)
	if testing.Short() {
		t.Skip("waits out the 5 s control deadline")
	}
	alpha, gamma, clock := clocked(t)
	arrived, release := stall(t, gamma, "/offers")
	connect(t, alpha, gamma, nil)
	a, c := alpha.vns[0], gamma.vns[0]
	dialed := make(chan protocol.APIError, 1)
	status := make(chan int, 1)
	go func() {
		var e protocol.APIError
		status <- alpha.try(a, "POST", "/calls", withMessage(c, 5, "m1"), &e)
		dialed <- e
	}()
	eventually(t, "the offer at the home", func() bool { return arrived.Load() == 1 })
	clock.advance(5 * time.Second)
	eventually(t, "the home's deposit", func() bool { note, _ := stored(t, gamma.notes, c, a, "m1"); return note != nil })
	// The owner gives up on the offer at its 5 s deadline.
	if got := <-status; got != 503 {
		t.Fatalf("dial: %d", got)
	}
	release()
	e := <-dialed
	if e.Code != federation.CodeUnavailable || e.MessageDeposit == nil || e.MessageDeposit.Outcome != protocol.DepositUnknown || e.MessageID != "m1" {
		t.Fatalf("dial error: %+v %+v", e, e.MessageDeposit)
	}
	// The dial_failed cancel finds the ring settled and stores nothing more.
	time.Sleep(1500 * time.Millisecond)
	if got, _ := gamma.notes.List(c, 0); len(got.Messages) != 2 {
		t.Fatalf("the home holds %d records, want the note and one missed call", len(got.Messages))
	}
}

// rawOffer posts an offer to gamma as alpha's trunk would.
func rawOffer(t *testing.T, cl *http.Client, alpha, gamma *side, o federation.Offer) int {
	t.Helper()
	b, _ := json.Marshal(o)
	resp, err := cl.Post("https://"+gamma.ln.Addr().String()+"/trunk/v1/offers", "application/json", strings.NewReader(string(b)))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

func TestAnIdenticalOfferRetryKeepsTheRingDeadline(t *testing.T) {
	alpha, gamma, clock := clocked(t)
	connect(t, alpha, gamma, nil)
	cl := rawPeer(t, alpha, gamma)
	o := federation.Offer{CallID: calls.ID(), OwnerInstanceID: "instance-" + alpha.id, CallerVN: alpha.vns[0], CalleeVN: gamma.vns[0], NotAfter: clock.now().Add(10 * time.Second), RingMs: 10000}
	if status := rawOffer(t, cl, alpha, gamma, o); status != 201 {
		t.Fatalf("offer: %d", status)
	}
	clock.advance(5 * time.Second)
	if status := rawOffer(t, cl, alpha, gamma, o); status != 201 {
		t.Fatalf("identical retry: %d", status)
	}
	// The original deadline (9.5 s), not the retry's (14.5 s).
	clock.advance(5 * time.Second)
	eventually(t, "settled at the original deadline", func() bool { return !gamma.trunk.Forwards(o.CallID, gamma.vns[0]) })
}

func TestALostAnswerReplyThenHangupDepositsNothing(t *testing.T) {
	requireNotes(t)
	alpha, gamma := newSide(t, "alpha", 1), newSide(t, "gamma", 1)
	// Every answer reaches the owner, which connects the callee, but its
	// reply is lost.
	alpha.wrap = func(h http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			h.ServeHTTP(w, r)
			if strings.HasSuffix(r.URL.Path, "/answer") {
				panic(http.ErrAbortHandler)
			}
		})
	}
	connect(t, alpha, gamma, nil)
	a, c := alpha.vns[0], gamma.vns[0]
	var st protocol.Status
	alpha.do(t, a, "POST", "/calls", withMessage(c, 30, "m1"), &st)
	go gamma.try(c, "POST", "/calls/"+st.CallID+"/answer", nil, nil)
	eventually(t, "connected at the owner", func() bool {
		var now protocol.Status
		return alpha.do(t, a, "GET", "/calls/"+st.CallID, nil, &now) == 200 && now.Connected[c]
	})
	alpha.do(t, a, "DELETE", "/calls/"+st.CallID+"/participants/me", nil, nil)
	eventually(t, "home settled", func() bool { return !gamma.trunk.Forwards(st.CallID, c) })
	if note, missed := stored(t, gamma.notes, c, a, "m1"); note != nil || missed != 0 {
		t.Fatal(fmt.Sprintf("an answered call deposited: %+v, %d missed", note, missed))
	}
}

func TestRingMsIsCheckedBeforeItIsConverted(t *testing.T) {
	alpha, gamma := newSide(t, "alpha", 1), newSide(t, "gamma", 1)
	connect(t, alpha, gamma, nil)
	cl := rawPeer(t, alpha, gamma)
	offer := func(ms int64) int {
		return rawOffer(t, cl, alpha, gamma, federation.Offer{CallID: calls.ID(), OwnerInstanceID: "instance-" + alpha.id, CallerVN: alpha.vns[0], CalleeVN: gamma.vns[0], NotAfter: time.Now().Add(10 * time.Second), RingMs: ms})
	}
	for _, ms := range []int64{0, -1, 4999, 300001, 30000 + 1<<58, -(1 << 62)} {
		if status := offer(ms); status != 400 {
			t.Errorf("ringMs %d: HTTP %d", ms, status)
		}
	}
	for _, ms := range []int64{5000, 300000} {
		if status := offer(ms); status != 201 {
			t.Errorf("ringMs %d: HTTP %d", ms, status)
		}
	}
}

func TestABusyOfferRetryReplaysItsRefusal(t *testing.T) {
	requireNotes(t)
	alpha, gamma := newSide(t, "alpha", 1), newSide(t, "gamma", 0)
	connect(t, alpha, gamma, nil)
	cl := rawPeer(t, alpha, gamma)
	o := federation.Offer{CallID: calls.ID(), OwnerInstanceID: "instance-" + alpha.id, CallerVN: alpha.vns[0], CalleeVN: gamma.vns[0], NotAfter: time.Now().Add(10 * time.Second), RingMs: 30000, Message: &protocol.DialMessage{MessageID: "m1", Message: "hello"}}
	if status := rawOffer(t, cl, alpha, gamma, o); status != 409 {
		t.Fatalf("busy: HTTP %d", status)
	}
	gamma.limit = 1 // free now, but the Call ID was refused
	if status := rawOffer(t, cl, alpha, gamma, o); status != 409 {
		t.Fatalf("identical retry: HTTP %d", status)
	}
	changed := o
	changed.Message = &protocol.DialMessage{MessageID: "m1", Message: "other text"}
	if status := rawOffer(t, cl, alpha, gamma, changed); status != 409 {
		t.Fatalf("conflicting retry: HTTP %d", status)
	}
	if gamma.trunk.Forwards(o.CallID, gamma.vns[0]) {
		t.Fatal("a refused Call ID rang")
	}
	if note, missed := stored(t, gamma.notes, gamma.vns[0], alpha.vns[0], "m1"); note == nil || missed != 1 {
		t.Fatalf("retries wrote again: note %+v, %d busy records", note, missed)
	}
}

func TestAFailedMissedCallWriteIsRetriedOnce(t *testing.T) {
	requireNotes(t)
	alpha, gamma := newSide(t, "alpha", 1), newSide(t, "gamma", 1)
	var failures atomic.Int32
	gamma.beforeMissed = func() error {
		if failures.Add(1) == 1 {
			return errors.New("disk full")
		}
		return nil
	}
	connect(t, alpha, gamma, nil)
	a, c := alpha.vns[0], gamma.vns[0]
	var st protocol.Status
	alpha.do(t, a, "POST", "/calls", withMessage(c, 30, "m1"), &st)
	alpha.do(t, a, "DELETE", "/calls/"+st.CallID+"/participants/me", nil, nil)
	end := ended(t, alpha, a, st.CallID)
	note, _ := stored(t, gamma.notes, c, a, "m1")
	deposited(t, end, note)
	eventually(t, "the missed call retried", func() bool { _, missed := stored(t, gamma.notes, c, a, "m1"); return missed == 1 })
	time.Sleep(1500 * time.Millisecond)
	if got, _ := gamma.notes.List(c, 0); len(got.Messages) != 2 || failures.Load() != 2 {
		t.Fatalf("after the retry: %d records, %d attempts", len(got.Messages), failures.Load())
	}
}

func TestARestartedHomeSaysItHasNoEvidence(t *testing.T) {
	requireNotes(t)
	alpha, gamma := newSide(t, "alpha", 1), newSide(t, "gamma", 1)
	connect(t, alpha, gamma, nil)
	a, c := alpha.vns[0], gamma.vns[0]
	var st protocol.Status
	alpha.do(t, a, "POST", "/calls", withMessage(c, 30, "m1"), &st)
	// The same switch, keys and address, started afresh as a new instance:
	// no entries, no tombstones, an empty inbox.
	addr := gamma.ln.Addr().String()
	gamma.stop()
	gamma.instance = "restarted-" + gamma.id
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	gamma.ln = ln
	start(t, gamma, alpha, nil)
	alpha.do(t, a, "DELETE", "/calls/"+st.CallID+"/participants/me", nil, nil)
	end := ended(t, alpha, a, st.CallID)
	if end.MessageDeposit == nil || end.MessageDeposit.Outcome != protocol.DepositUnknown {
		t.Fatalf("CALL_ENDED after the home restarted: %+v", end.MessageDeposit)
	}
	if got, _ := gamma.notes.List(c, 0); len(got.Messages) != 0 {
		t.Fatalf("the restarted home stored %d records", len(got.Messages))
	}
}

func TestAnOfferToAStoppedHomeIsNotSent(t *testing.T) {
	requireNotes(t)
	alpha, gamma := newSide(t, "alpha", 1), newSide(t, "gamma", 1)
	connect(t, alpha, gamma, nil)
	a, c := alpha.vns[0], gamma.vns[0]
	if status, _, e := alpha.note(t, a, c, "n1", "hello"); status != 200 {
		t.Fatalf("note before the stop: %d %+v", status, e)
	}
	// Stopped since that hello, so alpha still counts it usable: the
	// offer's connection is refused before its headers are written.
	gamma.stop()
	var e protocol.APIError
	if got := alpha.do(t, a, "POST", "/calls", withMessage(c, 30, "m1"), &e); got != 503 {
		t.Fatalf("dial: %d %+v", got, e)
	}
	if e.Code != federation.CodeUnavailable || e.MessageDeposit != nil {
		t.Fatalf("an offer that never reached the home: %+v %+v", e, e.MessageDeposit)
	}
}

func TestAnOfferResetAfterItsHeadersIsUnknown(t *testing.T) {
	requireNotes(t)
	alpha, gamma := newSide(t, "alpha", 1), newSide(t, "gamma", 1)
	gamma.wrap = func(h http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.Contains(r.URL.Path, "/offers") && r.Method == http.MethodPost {
				panic(http.ErrAbortHandler) // the connection drops with no reply
			}
			h.ServeHTTP(w, r)
		})
	}
	connect(t, alpha, gamma, nil)
	a, c := alpha.vns[0], gamma.vns[0]
	var e protocol.APIError
	if got := alpha.do(t, a, "POST", "/calls", withMessage(c, 30, "m1"), &e); got != 503 {
		t.Fatalf("dial: %d %+v", got, e)
	}
	if e.Code != federation.CodeUnavailable || e.MessageDeposit == nil || e.MessageDeposit.Outcome != protocol.DepositUnknown || e.MessageID != "m1" {
		t.Fatalf("an offer the home may have read: %+v %+v", e, e.MessageDeposit)
	}
}
