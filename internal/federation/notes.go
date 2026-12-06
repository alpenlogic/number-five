package federation

import (
	"context"
	"errors"
	"net/http"

	"github.com/alpenlogic/number-five/internal/calls"
	"github.com/alpenlogic/number-five/internal/protocol"
)

// Notes over a trunk (§11, "Notes over trunks and optional licensing"): a
// note lives on its recipient's home switch. The sender's switch forwards it
// at once and keeps nothing, so every failure tells the sender whether the
// note could have been stored.

// serveNote stores a note a peer's subscriber sent to a local VN.
func (t *Trunk) serveNote(w http.ResponseWriter, r *http.Request) {
	var n Note
	if !t.decode(w, r, &n) {
		return
	}
	if prefix(n.SourceVN) != t.from(r) {
		t.hidden(w)
		return
	}
	refuse := func(status int, body protocol.APIError) {
		t.reply(w, status, Result{Error: &body, Delivery: protocol.DeliveryRefused})
	}
	// A pin authenticates the peer's key, not its profile or capabilities:
	// check its current hello too, as for an offer, before storing anything.
	if _, _, ok := t.ready(t.from(r)); !ok {
		refuse(http.StatusServiceUnavailable, protocol.APIError{Code: CodeUnavailable})
		return
	}
	if prefix(n.DestinationVN) != t.opt.SwitchID {
		refuse(http.StatusNotFound, protocol.APIError{Code: "not_in_service", Message: t.opt.Intercept})
		return
	}
	known, err := t.opt.Known(r.Context(), n.DestinationVN)
	switch {
	case err != nil:
		refuse(http.StatusServiceUnavailable, protocol.APIError{Code: calls.ErrUnavailable.Error()})
		return
	case !known:
		refuse(http.StatusNotFound, protocol.APIError{Code: "not_in_service", Message: t.opt.Intercept})
		return
	case t.opt.Note == nil:
		refuse(http.StatusServiceUnavailable, protocol.APIError{Code: "inbox_unavailable"})
		return
	}
	m, err := t.opt.Note(n.SourceVN, protocol.ContactRequest{DestinationVN: n.DestinationVN, MessageID: n.MessageID, Message: n.Message})
	if err != nil {
		status, body := t.opt.ErrorFor(err)
		delivery := protocol.DeliveryRefused
		if errors.Is(err, calls.ErrWriteUncertain) {
			delivery = protocol.DeliveryUnknown
		}
		t.reply(w, status, Result{Error: &body, Delivery: delivery})
		return
	}
	t.logf("note from peer %s stored", t.from(r))
	t.reply(w, http.StatusOK, Result{Note: &m})
}

// SendNote forwards source's note to its recipient's home switch. It returns
// the stored note, or the status and body to give the sender, whose
// Delivery says whether the note could have been stored.
func (t *Trunk) SendNote(ctx context.Context, source string, req protocol.ContactRequest) (protocol.ContactMessage, int, *protocol.APIError) {
	fail := func(status int, code, delivery, text string) (protocol.ContactMessage, int, *protocol.APIError) {
		return protocol.ContactMessage{}, status, &protocol.APIError{Code: code, Delivery: delivery, MessageID: req.MessageID, Message: text}
	}
	notSent := func(code, why string) (protocol.ContactMessage, int, *protocol.APIError) {
		return fail(http.StatusServiceUnavailable, code, protocol.DeliveryNotSent,
			"Not sent: "+why+". Nothing was queued. Send it again later with the same messageId.")
	}
	unknown := func() (protocol.ContactMessage, int, *protocol.APIError) {
		return fail(http.StatusGatewayTimeout, CodeDeliveryUnknown, protocol.DeliveryUnknown,
			"Delivery unknown. Send it again with the same messageId to find out; it cannot be stored twice.")
	}
	p, _, ok := t.ready(prefix(req.DestinationVN))
	if !ok {
		return notSent(CodeUnavailable, "the switch for "+req.DestinationVN+" can't be reached")
	}
	var r Result
	status, err := t.call(ctx, p, http.MethodPost, "/trunk/v1/messages", Note{SourceVN: source, DestinationVN: req.DestinationVN, MessageID: req.MessageID, Message: req.Message}, &r, controlDeadline)
	switch {
	case errors.Is(err, errCongested):
		return notSent(CodeCongestion, "the trunk to the switch for "+req.DestinationVN+" is busy")
	case errors.Is(err, errNotSent):
		return notSent(CodeUnavailable, "the switch for "+req.DestinationVN+" can't be reached")
	case err != nil:
		return unknown()
	case status == http.StatusOK && r.Note != nil:
		t.logf("note to peer %s stored", p.cfg.SwitchID)
		return *r.Note, 0, nil
	case r.Error != nil && r.Delivery == protocol.DeliveryRefused:
		// Nothing was written there: the home's own refusal, passed through.
		e := *r.Error
		e.Delivery, e.MessageID = protocol.DeliveryRefused, req.MessageID
		return protocol.ContactMessage{}, status, &e
	default:
		// The home may have stored it, or replied in a way this switch
		// cannot read as a refusal.
		return unknown()
	}
}
