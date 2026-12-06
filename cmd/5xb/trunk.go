package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"sync/atomic"
	"time"

	"github.com/alpenlogic/number-five/internal/calls"
	"github.com/alpenlogic/number-five/internal/federation"
	"github.com/alpenlogic/number-five/internal/identity"
	"github.com/alpenlogic/number-five/internal/protocol"
	"github.com/alpenlogic/number-five/internal/transport/rest"
)

// departures forwards the store's remote-callee departures to the trunk,
// which starts after the store.
type departures struct {
	trunk atomic.Pointer[federation.Trunk]
}

func (d *departures) report(r calls.RemoteDeparture) {
	if t := d.trunk.Load(); t != nil {
		t.Departed(r.CallID, r.VN, r.Reason, r.Generation)
	}
}

// endRing asks a remote callee's home what became of an unanswered ring.
func (d *departures) endRing(r calls.RemoteDeparture) (*protocol.MessageDeposit, bool) {
	if t := d.trunk.Load(); t != nil {
		return t.EndRing(r.CallID, r.VN, r.Reason, r.Generation)
	}
	return nil, false
}

// startTrunk validates the trunk block, then serves peers on its own
// listener until ctx ends. Without a trunk block it does nothing.
func startTrunk(ctx context.Context, cfg *federation.Config, networkType string, store *calls.Store, registry identity.Store, server *rest.Server, maxWait time.Duration, instance string, d *departures) error {
	if cfg == nil {
		return nil
	}
	if !trunkBuild {
		return errors.New("trunk: this build contains private audit, which the first trunk increment does not support")
	}
	if err := cfg.Validate(registry.SwitchID(), networkType); err != nil {
		return err
	}
	profile := federation.Profile{NetworkType: networkType, DevelopmentTracing: calls.DevelopmentTracing, ParticipantLeaseMs: store.ParticipantLease().Milliseconds(), MaxWaitMs: maxWait.Milliseconds(), MaxMessageBytes: store.MaxMessageBytes(), ReplayWindowBytes: store.ReplayWindowBytes(), RetryWindowMs: store.RetryWindow().Milliseconds()}
	t, err := federation.New(*cfg, federation.Options{SwitchID: registry.SwitchID(), InstanceID: instance, Profile: profile, Engine: store, Known: registry.KnownNumber, ErrorFor: rest.ErrorFor, Intercept: rest.Intercept, Note: server.NoteStore(), Log: os.Stderr})
	if err != nil {
		return err
	}
	listener, err := net.Listen("tcp", cfg.Address)
	if err != nil {
		return err
	}
	d.trunk.Store(t)
	server.Trunk = t
	srv := &http.Server{Handler: t.Handler(), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second, WriteTimeout: maxWait + 15*time.Second, IdleTimeout: 75 * time.Second}
	go t.Run()
	go func() {
		if err := srv.Serve(t.Listener(listener)); err != nil && !errors.Is(err, http.ErrServerClosed) {
			fmt.Fprintln(os.Stderr, "5xb: trunk listener stopped:", err)
		}
	}()
	go func() {
		<-ctx.Done()
		t.Close()
		_ = srv.Close()
	}()
	fmt.Fprintf(os.Stderr, "5xb: trunk listening on %s for %d peer(s)\n", listener.Addr(), len(cfg.Peers))
	return nil
}
