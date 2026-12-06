package calls

import (
	"errors"
	"testing"

	"github.com/alpenlogic/number-five/internal/protocol"
)

// A deposit whose write may have reached the inbox is unknown, never
// failed; failed means nothing was written.
func TestAnUncertainDepositIsUnknown(t *testing.T) {
	for err, want := range map[error]string{ErrWriteUncertain: protocol.DepositUnknown, errors.New("refused"): "failed"} {
		s := &Store{cfg: Config{DepositDialMessage: func(_, _ string, _ protocol.DialMessage) (uint64, error) { return 0, err }}}
		got := s.DepositRing("caller", "callee", &protocol.DialMessage{MessageID: "m", Message: "hi"})
		if got == nil || got.Outcome != want {
			t.Errorf("%v: %+v, want %s", err, got, want)
		}
	}
}
