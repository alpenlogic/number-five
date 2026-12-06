package vnbind

import (
	"github.com/alpenlogic/number-five/internal/agentsession"
	"testing"
)

func TestCodexMissingChatCopyDoesNotEraseIssuedAttachment(t *testing.T) {
	for _, h := range []agentsession.Handle{{SessionID: "chat", Generation: 1, Attachment: 2}, {SessionID: "chat", Generation: 2, Attachment: 1}} {
		// Attach issued an earlier handle, but its hook crashed before b.Save.
		// The new Attach already proves this is not the chat's first start.
		r := Registration{Handle: h}
		r.CountStart(Registration{}, "same-host")
		if r.CountEnd("same-host") {
			t.Fatalf("missing chat copy erased prior issuance evidence: %+v", h)
		}
	}
}
