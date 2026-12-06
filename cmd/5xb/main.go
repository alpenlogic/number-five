package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/alpenlogic/number-five/internal/admin"
	"github.com/alpenlogic/number-five/internal/adminstore"
	"github.com/alpenlogic/number-five/internal/auditlog"
	"github.com/alpenlogic/number-five/internal/calls"
	"github.com/alpenlogic/number-five/internal/cdr"
	"github.com/alpenlogic/number-five/internal/config"
	"github.com/alpenlogic/number-five/internal/dataroot"
	"github.com/alpenlogic/number-five/internal/events"
	"github.com/alpenlogic/number-five/internal/federation"
	"github.com/alpenlogic/number-five/internal/identity"
	"github.com/alpenlogic/number-five/internal/license"
	"github.com/alpenlogic/number-five/internal/protocol"
	"github.com/alpenlogic/number-five/internal/service"
	"github.com/alpenlogic/number-five/internal/transport/rest"
)

type switchConfig struct {
	Address             string            `json:"address"`
	LogDirectory        string            `json:"logDirectory"`
	BufferBytes         int               `json:"bufferBytes"`
	MaxMessageBytes     int               `json:"maxMessageBytes"`
	MaxWaitMs           int               `json:"maxWaitMs"`
	AllowRegistration   bool              `json:"allowRegistration"`
	AdministrativeStore adminstore.Config `json:"administrativeStore"`
	// Recent retry window; zero uses the engine defaults.
	ReceiptTTLSeconds       int `json:"receiptTtlSeconds,omitempty"`
	MaxRecentReceipts       int `json:"maxRecentReceipts,omitempty"`
	ParticipantLeaseSeconds int `json:"participantLeaseSeconds,omitempty"`
	// CallContextIdleSeconds is how long a call's context lives with no
	// participant request (default the larger of 600 and the lease).
	CallContextIdleSeconds int `json:"callContextIdleSeconds,omitempty"`
	// MaxParticipants bounds a call's connected participants; zero uses 8.
	MaxParticipants int `json:"maxParticipants,omitempty"`
	// CDRWarnRecords is the stored-CDR count at which the switch warns the
	// administrator to export and purge; zero uses 100000.
	CDRWarnRecords int64 `json:"cdrWarnRecords,omitempty"`
	// NetworkType classifies the switch, "public" or "private", for every
	// participant. A developer build defaults to private, since it records
	// transcripts; a production build requires it.
	NetworkType string `json:"networkType,omitempty"`
	// AdminSocket is the administrator's control socket; empty puts it in
	// a private admin directory beside the administrative database.
	AdminSocket string `json:"adminSocket,omitempty"`
	// DrainSeconds is how long a shutdown signal lets calls conclude, with
	// a restart warning and new calls refused; zero stops at once.
	DrainSeconds int `json:"drainSeconds,omitempty"`
	// RestartExitCode is the exit status after an announced maintenance
	// restart, for a supervisor that restarts only on failure (systemd
	// Restart=on-failure, as Homebrew's services use on Linux). Zero, the
	// default, suits restart-always supervisors such as Compose. A stop by
	// signal always exits 0.
	RestartExitCode int `json:"restartExitCode,omitempty"`
	// RequireLicense turns on license enforcement, which only a distributed
	// build can do; off, the default, no license is read.
	RequireLicense bool `json:"requireLicense,omitempty"`
	// LicenseFile is the signed license a switch with RequireLicense checks.
	LicenseFile string `json:"licenseFile,omitempty"`
	// Audit is a private switch's call audit; only the private-audit build
	// implements it.
	Audit auditConfig `json:"audit,omitempty"`
	// Trunk connects this private switch to configured peer switches (§12).
	Trunk *federation.Config `json:"trunk,omitempty"`
}

func run() (result error) {
	path := flag.String("config", "configs/5xb.json", "JSON configuration")
	verbose := flag.Bool("verbose", true, "display call contents in developer builds only; unavailable with the production build tag")
	flag.Parse()
	// A Homebrew switch refuses to start fresh while its vSwitch data has
	// not been moved by 5xb-migrate.
	if abs, err := filepath.Abs(*path); err == nil {
		if prefix, ok := strings.CutSuffix(abs, "/etc/5xb/5xb.json"); ok {
			if err := dataroot.CheckSwitch(prefix); err != nil {
				return err
			}
		}
	}
	var cfg switchConfig
	if err := config.Read(*path, &cfg); err != nil {
		return err
	}
	if cfg.Address == "" || cfg.LogDirectory == "" || cfg.MaxWaitMs < 1 || cfg.MaxWaitMs > 60000 || cfg.DrainSeconds < 0 || cfg.DrainSeconds > 86400 || cfg.RestartExitCode < 0 || cfg.RestartExitCode > 125 {
		return errors.New("invalid switch configuration")
	}
	networkType, err := classify(cfg.NetworkType, calls.DevelopmentTracing)
	if err != nil {
		return err
	}
	granted, err := licensed(os.Stderr, cfg.RequireLicense, cfg.LicenseFile, networkType, time.Now())
	if err != nil {
		return err
	}
	audit, closeAudit, err := openAudit(cfg.Audit, networkType)
	if err != nil {
		return err
	}
	// The store closes first, so the calls it ends reach the audit files.
	defer closeAudit()
	output := traceOutput(*verbose)
	lifecycle, err := auditlog.Open(filepath.Join(cfg.LogDirectory, "call-lifecycle.jsonl"))
	if err != nil {
		return err
	}
	defer func() { result = errors.Join(result, lifecycle.Close()) }()
	// Only the serving process owns the database: holding the lock proves no
	// other cooperating switch here still owns calls recorded in it.
	if cfg.AdministrativeStore.Path == "" {
		cfg.AdministrativeStore.Path = "run/admin.sqlite"
	}
	owner, err := adminstore.AcquireRuntimeOwner(cfg.AdministrativeStore.Path)
	if err != nil {
		return err
	}
	defer owner.Release()
	registry, err := openRegistry(context.Background(), cfg.AdministrativeStore)
	if err != nil {
		return err
	}
	defer registry.Close()
	if granted != nil {
		if err := limitNumbers(registry, granted.MaxNumbers); err != nil {
			return err
		}
	}
	records, ok := registry.(cdr.Store)
	if !ok {
		return errors.New("the administrative store keeps no CDRs")
	}
	instance := calls.ID()
	fmt.Fprintf(os.Stderr, "5xb: instance %s owns %s\n", instance, cfg.AdministrativeStore.Path)
	// CDRs are written in the background; the store closes first, so the
	// calls it ends are summarized before the writer drains.
	accounting := cdr.NewWriter(records, cdr.WriterConfig{Log: os.Stderr})
	defer func() {
		drain, stop := context.WithTimeout(context.Background(), 10*time.Second)
		defer stop()
		if accounting.Close(drain) != nil {
			fmt.Fprintln(os.Stderr, "5xb: CDR writer did not drain before shutdown; queued records were lost")
		}
		st := accounting.Stats()
		fmt.Fprintf(os.Stderr, "5xb: CDRs written %d, retried %d, dropped %d, failed %d; diagnostic lines lost %d\n", st.Written, st.Retried, st.Dropped, st.Failed, st.DiagnosticsLost)
	}()
	// Calls an exited owner left open get owner_lost terminations, in the
	// background: admission never waits on accounting, and an outage only
	// leaves them for a later start.
	go func() {
		ctx, stop := context.WithTimeout(context.Background(), time.Minute)
		defer stop()
		n, err := cdr.Reconcile(ctx, records, instance, time.Now().UTC(), 100)
		if err != nil {
			fmt.Fprintf(os.Stderr, "5xb: CDR reconciliation stopped after %d calls: %v\n", n, err)
		} else if n > 0 {
			fmt.Fprintf(os.Stderr, "5xb: %d calls left open by an earlier process were recorded as owner_lost\n", n)
		}
	}()
	go watchCDRSize(records, cfg.CDRWarnRecords)
	var lifecycleFailure sync.Once
	trunkDepartures := &departures{}
	hints := events.New(8, 10000, 64)
	// The inbox opens after the call store; until then no call can end.
	var missed atomic.Pointer[func(caller, callee, callID, reason string) error]
	var busy atomic.Pointer[func(caller, callee string) string]
	var deposit atomic.Pointer[func(caller, callee string, m protocol.DialMessage) (uint64, error)]
	store, err := calls.New(calls.Config{Hints: hints, MissedCall: func(caller, callee, callID, reason string) error {
		if f := missed.Load(); f != nil {
			return (*f)(caller, callee, callID, reason)
		}
		return nil
	}, BusyCall: func(caller, callee string) string {
		if f := busy.Load(); f != nil {
			return (*f)(caller, callee)
		}
		return ""
	}, DepositDialMessage: func(caller, callee string, m protocol.DialMessage) (uint64, error) {
		if f := deposit.Load(); f != nil {
			return (*f)(caller, callee, m)
		}
		return 0, calls.ErrNoInbox
	}, RemoteDeparture: trunkDepartures.report, EndRemoteRing: trunkDepartures.endRing, Directory: cfg.LogDirectory, BufferBytes: cfg.BufferBytes, MaxMessageBytes: cfg.MaxMessageBytes, ReceiptTTL: time.Duration(cfg.ReceiptTTLSeconds) * time.Second, MaxRecentReceipts: cfg.MaxRecentReceipts, ParticipantLease: time.Duration(cfg.ParticipantLeaseSeconds) * time.Second, CallContextIdle: time.Duration(cfg.CallContextIdleSeconds) * time.Second, MaxParticipants: cfg.MaxParticipants, ActiveCallLimit: registry.ActiveCallLimit, Accounting: accounting, InstanceID: instance, SwitchID: registry.SwitchID(), LicenseExpiresAt: expiry(granted), Audit: audit, Output: output, ObserveLifecycle: func(event calls.LifecycleRecord) {
		if err := lifecycle.Record(event); err != nil {
			lifecycleFailure.Do(func() { fmt.Fprintln(os.Stderr, "5xb: lifecycle metadata logging failed:", err) })
		}
	}})
	if err != nil {
		return err
	}
	defer store.Close()
	contacts, closeContacts, err := openContactInbox(cfg, output)
	if err != nil {
		return err
	}
	defer closeContacts()
	if recorder, ok := contacts.(interface {
		PostMissedCall(caller, callee, callID, reason string) (protocol.ContactMessage, error)
		PostBusyCall(caller, callee string) (protocol.ContactMessage, string, error)
	}); ok {
		f := func(caller, callee, callID, reason string) error {
			m, err := recorder.PostMissedCall(caller, callee, callID, reason)
			if err != nil {
				fmt.Fprintln(os.Stderr, "5xb: a missed call could not be recorded:", err)
				return err
			}
			hints.Publish(callee, events.Hint{Kind: events.Note, Sequence: m.Sequence})
			return nil
		}
		missed.Store(&f)
		b := func(caller, callee string) string {
			m, attempt, err := recorder.PostBusyCall(caller, callee)
			if err != nil {
				fmt.Fprintln(os.Stderr, "5xb: a busy call could not be recorded:", err)
				return ""
			}
			if m.Sequence != 0 {
				hints.Publish(callee, events.Hint{Kind: events.Note, Sequence: m.Sequence})
			}
			return attempt
		}
		busy.Store(&b)
	}
	if contacts != nil {
		// A dial's message becomes the caller's own note (§11 Deterministic
		// delivery item 1), with the note's idempotency and hint.
		d := func(caller, callee string, m protocol.DialMessage) (uint64, error) {
			note, err := contacts.Post(caller, protocol.ContactRequest{DestinationVN: callee, MessageID: m.MessageID, Message: m.Message})
			if err != nil {
				return 0, err
			}
			hints.Publish(callee, events.Hint{Kind: events.Note, Sequence: note.Sequence})
			return note.Sequence, nil
		}
		deposit.Store(&d)
	}
	requests, closeRequests, err := openRequestJournal(cfg.LogDirectory)
	if err != nil {
		return err
	}
	defer func() { result = errors.Join(result, closeRequests()) }()
	server := &rest.Server{Store: store, Inbox: contacts, Registry: registry, AllowRegistration: cfg.AllowRegistration, RequestLog: requests, OnLogError: func(err error) { fmt.Fprintln(os.Stderr, "5xb: request metadata logging failed:", err) }, MaxWait: time.Duration(cfg.MaxWaitMs) * time.Millisecond, MaxBody: int64(cfg.MaxMessageBytes*6 + 4096), NetworkType: networkType, Events: hints}
	listener, err := net.Listen("tcp", cfg.Address)
	if err != nil {
		return err
	}
	if cfg.AdminSocket == "" {
		cfg.AdminSocket = filepath.Join(filepath.Dir(cfg.AdministrativeStore.Path), "admin", "5xb-admin.sock")
	}
	control, err := admin.Listen(cfg.AdminSocket)
	if err != nil {
		listener.Close()
		return err
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	signals := make(chan os.Signal, 2)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(signals)
	stopped := service.Supervise(store, signals, time.Duration(cfg.DrainSeconds)*time.Second, func(format string, args ...any) {
		fmt.Fprintf(os.Stderr, format+"\n", args...)
	})
	go func() {
		if <-stopped {
			exitCode.Store(int32(cfg.RestartExitCode))
		}
		cancel()
	}()
	go func() {
		<-ctx.Done()
		hints.Close() // event streams end before handlers drain
	}()
	if granted != nil {
		go remindLicense(ctx, store)
	}
	if err := startTrunk(ctx, cfg.Trunk, networkType, store, registry, server, server.MaxWait, instance, trunkDepartures); err != nil {
		listener.Close()
		return err
	}
	go func() {
		if err := admin.Serve(ctx, control, store); err != nil {
			fmt.Fprintln(os.Stderr, "5xb: admin socket stopped:", err)
		}
	}()
	fmt.Printf("5XB listening on %s\n", listener.Addr())
	fmt.Fprintf(os.Stderr, "5xb: administration on %s\n", cfg.AdminSocket)
	return service.Serve(ctx, listener, server.Handler(), store)
}

// watchCDRSize warns, at start and hourly, while the stored CDRs reach the
// threshold. Exporting and purging them is the administrator's decision.
func watchCDRSize(records cdr.Store, threshold int64) {
	counter, ok := records.(interface {
		CDRCount(context.Context) (int64, error)
	})
	if !ok {
		return
	}
	if threshold <= 0 {
		threshold = 100000
	}
	for {
		if n, err := counter.CDRCount(context.Background()); err == nil && n >= threshold {
			fmt.Fprintf(os.Stderr, "5xb: %d CDRs are stored (warning threshold %d); export and purge older periods with 5xb-cdr\n", n, threshold)
		}
		time.Sleep(time.Hour)
	}
}

// licensed reads a distributed build's license and checks that it covers
// this switch; a developer build has none. The licensee and license file
// are never logged.
// licensed reads the license only when the administrator requires one.
func licensed(w io.Writer, require bool, path, networkType string, now time.Time) (*license.License, error) {
	if !require {
		if path != "" {
			fmt.Fprintln(w, "5xb: licenseFile is set but requireLicense is off: the license is not checked")
		}
		return nil, nil
	}
	if !distributedBuild {
		return nil, errors.New("requireLicense needs a distributed build; this build cannot check a license")
	}
	l, err := loadLicense(path, now)
	if err != nil {
		return nil, err
	}
	if l.NetworkType != networkType {
		return nil, fmt.Errorf("the license is for a %s switch, but networkType is %s", l.NetworkType, networkType)
	}
	fmt.Fprintf(w, "5xb: licensed until %s for a %s switch with up to %d numbers\n", l.ExpiresAt.UTC().Format(time.RFC3339), l.NetworkType, l.MaxNumbers)
	if left := l.ExpiresAt.Sub(now); left <= license.WarningWindow {
		fmt.Fprintf(w, "5xb: the license expires in %v; install a renewed license before then, since an expired license refuses to start\n", left.Round(time.Minute))
	}
	return l, nil
}

func expiry(l *license.License) time.Time {
	if l == nil {
		return time.Time{}
	}
	return l.ExpiresAt
}

// limitNumbers applies the license's cap on enrolled numbers. Numbers
// already enrolled beyond it keep working; enrollment is refused.
func limitNumbers(registry identity.Store, max int) error {
	limited, ok := registry.(interface {
		SetNumberLimit(int)
		NumberCount(context.Context) (int64, error)
	})
	if !ok {
		return errors.New("the administrative store cannot apply the license's number limit")
	}
	limited.SetNumberLimit(max)
	if n, err := limited.NumberCount(context.Background()); err == nil && n > int64(max) {
		fmt.Fprintf(os.Stderr, "5xb: %d numbers are enrolled, over the license's %d; no more can be enrolled\n", n, max)
	}
	return nil
}

// remindLicense delivers the license warnings: when they first apply, daily,
// and at expiry, with the admission gate itself checked on every dial.
func remindLicense(ctx context.Context, store *calls.Store) {
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		store.RemindLicense()
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// classify validates the switch's public/private classification. A developer
// build, which records transcripts, defaults to private; a production build
// must be told.
func classify(networkType string, development bool) (string, error) {
	switch networkType {
	case "public", "private":
		return networkType, nil
	case "":
		if development {
			return "private", nil
		}
		return "", errors.New("set networkType to public or private: a production switch must classify itself")
	}
	return "", errors.New("networkType must be public or private")
}

// openRegistry opens the SQLite administrative store. Its authority marker,
// beside the database, records the switch ID so a missing or replaced
// database is refused rather than silently started empty.
func openRegistry(ctx context.Context, store adminstore.Config) (identity.Store, error) {
	switch store.Backend {
	case "", "sqlite":
	default:
		return nil, errors.New("unsupported administrative store backend; sqlite is the default")
	}
	if store.Path == "" {
		store.Path = "run/admin.sqlite"
	}
	marker := authorityPath(store.Path)
	authority, err := readAuthority(marker)
	if err != nil {
		return nil, err
	}
	if authority != nil {
		info, err := os.Lstat(store.Path)
		if err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
			return nil, errors.New("established administrative database is missing or invalid; refusing empty state")
		}
	}
	registry, err := adminstore.Open(ctx, store)
	if err != nil {
		return nil, err
	}
	id, err := registry.AuthorityID(ctx)
	if err == nil {
		err = rememberAuthority(marker, id)
	}
	if err != nil {
		return nil, errors.Join(err, registry.Close())
	}
	return registry, nil
}

// exitCode is the status main exits with after run returns cleanly.
var exitCode atomic.Int32

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "5xb:", err)
		os.Exit(1)
	}
	if code := exitCode.Load(); code != 0 {
		fmt.Fprintf(os.Stderr, "5xb: exiting %d for the restart, as restartExitCode asks\n", code)
		os.Exit(int(code))
	}
}
