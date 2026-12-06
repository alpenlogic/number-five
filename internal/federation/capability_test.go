package federation

import "testing"

func TestBothSwitchesMustSpeakMessages(t *testing.T) {
	for _, c := range []struct {
		caps []string
		ok   bool
	}{
		{nil, false},                            // an older switch's hello: []
		{[]string{}, false},                     // likewise
		{[]string{CapMessages}, true},           // this version
		{[]string{CapMessages, "later"}, false}, // a newer, unknown capability
		{[]string{"later"}, false},              // unknown, without messages
		{[]string{CapMessages, CapMessages}, false},
	} {
		if capable(c.caps) != c.ok {
			t.Fatalf("%v: got %v", c.caps, !c.ok)
		}
	}
}
