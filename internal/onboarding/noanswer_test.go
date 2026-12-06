package onboarding

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alpenlogic/number-five/internal/protocol"
)

func TestGoneAfterTheDeadlineIsProbablyUnanswered(t *testing.T) {
	var d dialLog
	d.add("late", "callee", time.Now().Add(-time.Second))
	err := d.gone("late", ErrCallGone)
	unanswered := (*ProbablyUnanswered)(nil)
	if !errors.As(err, &unanswered) || !errors.Is(err, ErrCallGone) || !strings.Contains(err.Error(), "probably not answered") || !strings.Contains(err.Error(), "inferred") || strings.Contains(err.Error(), "vphone_note") {
		t.Fatalf("past deadline, never answered, notes unknown: %v", err)
	}
	unanswered.Notes = true
	if !strings.Contains(unanswered.Error(), "vphone_note to callee") {
		t.Fatalf("with notes: %v", unanswered)
	}
	// Forgotten once reported: a second 404 is plain.
	if err := d.gone("late", ErrCallGone); err != ErrCallGone {
		t.Fatalf("second 404: %v", err)
	}
	// Before the deadline, or once answered, a 404 stays plain.
	d.add("early", "callee", time.Now().Add(time.Minute))
	if err := d.gone("early", ErrCallGone); err != ErrCallGone {
		t.Fatalf("before deadline: %v", err)
	}
	d.add("answered", "callee", time.Now().Add(-time.Second))
	d.saw("answered", []protocol.Event{{Type: "PARTICIPANT_JOINED", SourceVN: "callee"}})
	if err := d.gone("answered", ErrCallGone); err != ErrCallGone {
		t.Fatalf("answered: %v", err)
	}
	// A call not dialed here, or another error, passes through.
	other := errors.New("other")
	if err := d.gone("unknown", ErrCallGone); err != ErrCallGone {
		t.Fatalf("unknown call: %v", err)
	}
	d.add("x", "callee", time.Now().Add(-time.Second))
	if err := d.gone("x", other); err != other {
		t.Fatalf("other error: %v", err)
	}
}

func TestDialLogIsBounded(t *testing.T) {
	var d dialLog
	for i := 0; i < maxDialLog*2; i++ {
		d.add(string(rune('a'+i%26))+time.Now().String()+string(rune(i)), "callee", time.Now())
	}
	if len(d.calls) > maxDialLog {
		t.Fatalf("%d entries", len(d.calls))
	}
}

func TestRecordedBusyOffersAMessage(t *testing.T) {
	err := error(&RecordedBusy{AttemptID: "a1"})
	if !errors.Is(err, ErrBusy) || !strings.Contains(err.Error(), "missed call") || !strings.Contains(err.Error(), "vphone_note") {
		t.Fatalf("%v", err)
	}
	if strings.Contains(ErrBusy.Error(), "missed call") {
		t.Fatal("an unrecorded busy must not claim a record")
	}
	if !strings.Contains(NoAnswerText("", true, nil), "vphone_note to the number you called") {
		t.Fatal(NoAnswerText("", true, nil))
	}
	// A switch without notes (production, calls only) gets no message advice.
	if text := NoAnswerText("callee", false, nil); strings.Contains(text, "vphone_note") || !strings.Contains(text, "Call again later") {
		t.Fatal(text)
	}
}

func TestSettingsRingTimeout(t *testing.T) {
	dir := t.TempDir()
	e := openTest(t, dir, fakeClient(t, new(int), false))
	if set, err := e.Settings(); err != nil || set.RingTimeoutSeconds != 0 {
		t.Fatalf("no file: %+v %v", set, err)
	}
	for _, bad := range []int{-1, 4, 301} {
		if err := e.SaveSettings(Settings{RingTimeoutSeconds: bad}); err == nil {
			t.Fatalf("saved %d", bad)
		}
	}
	if err := e.SaveSettings(Settings{RingTimeoutSeconds: 20}); err != nil {
		t.Fatal(err)
	}
	if set, err := e.Settings(); err != nil || set.RingTimeoutSeconds != 20 {
		t.Fatalf("saved 20: %+v %v", set, err)
	}
	if st, _ := os.Stat(filepath.Join(dir, "settings.json")); st == nil || st.Mode().Perm() != 0600 {
		t.Fatalf("settings.json mode %v", st)
	}
	// A hand-edited bad value is refused, not silently used.
	if err := os.WriteFile(filepath.Join(dir, "settings.json"), []byte(`{"ringTimeoutSeconds":1000}`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Settings(); err == nil {
		t.Fatal("accepted 1000")
	}
}

func TestKeepsNotesAsksTheSwitchOnce(t *testing.T) {
	e := openTest(t, t.TempDir(), fakeClient(t, new(int), false))
	if !e.KeepsNotes(context.Background()) || e.notes.Load() != 1 {
		t.Fatal("a switch advertising contactInbox does not keep notes")
	}
}

// Only a deposited message is promised to arrive.
func TestDepositTextPromisesOnlyADeposit(t *testing.T) {
	for outcome, want := range map[string]string{
		"deposited":   "Your message was left for Codex as a note; they will get it.",
		"failed":      "Your message could not be left; send it with vphone_note to Codex",
		"unsupported": "Your message could not be left here",
		"unknown":     "It is not known whether your message was left",
	} {
		text := NoAnswerText("Codex", true, &protocol.MessageDeposit{Outcome: outcome})
		if !strings.Contains(text, "No answer") || !strings.Contains(text, want) {
			t.Errorf("%s: %q lacks %q", outcome, text, want)
		}
		if outcome != "deposited" && strings.Contains(text, "will get it") {
			t.Errorf("%s promised receipt: %q", outcome, text)
		}
	}
}
