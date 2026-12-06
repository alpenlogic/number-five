// 5xb-admin is the switch administrator's control command. It talks to
// the serving switch over its private admin socket, which only the switch's
// own user can use; no number or account credential is involved.
//
//	5xb-admin maintenance -in 3m [-downtime 5m] [-message TEXT] [-socket PATH]
//	5xb-admin cancel [-socket PATH]
//	5xb-admin status [-socket PATH]
//
// A maintenance announcement warns every active call, refuses new calls and
// bridge invitations at once, and stops the switch at the announced time;
// a supervisor (a container restart policy or service manager) starts it
// again. For the Docker switch, run it in the container:
// docker compose exec 5xb 5xb-admin maintenance -in 3m -downtime 5m -socket /data/admin/5xb-admin.sock
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"time"

	"github.com/alpenlogic/number-five/internal/admin"
	"github.com/alpenlogic/number-five/internal/protocol"
)

func usage() error {
	return errors.New("usage: 5xb-admin maintenance -in DURATION [-downtime DURATION] [-message TEXT] | cancel | status (each takes -socket PATH)")
}

func run(args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		return usage()
	}
	flags := flag.NewFlagSet(args[0], flag.ContinueOnError)
	flags.SetOutput(stderr)
	socket := flags.String("socket", "run/admin/5xb-admin.sock", "the switch's admin socket")
	in := flags.Duration("in", -1, "maintenance: time until the restart, such as 3m")
	downtime := flags.Duration("downtime", 0, "maintenance: estimated downtime, such as 5m")
	message := flags.String("message", "", "maintenance: the warning text; a standard one when empty")
	if err := flags.Parse(args[1:]); err != nil || flags.NArg() != 0 {
		return usage()
	}
	var method string
	var body []byte
	switch args[0] {
	case "maintenance":
		if *in < 0 {
			return usage()
		}
		method = http.MethodPost
		body, _ = json.Marshal(admin.Announcement{RestartInSeconds: int64(in.Round(time.Second) / time.Second), EstimatedDowntimeSeconds: int64(downtime.Round(time.Second) / time.Second), Message: *message})
	case "cancel", "status":
		if *in >= 0 || *downtime != 0 || *message != "" {
			return usage()
		}
		method = map[string]string{"cancel": http.MethodDelete, "status": http.MethodGet}[args[0]]
	default:
		return usage()
	}
	req, err := http.NewRequest(method, "http://5xb-admin/maintenance", bytes.NewReader(body))
	if err != nil {
		return err
	}
	resp, err := admin.Client(*socket).Do(req)
	if err != nil {
		return fmt.Errorf("cannot reach the switch's admin socket %s: %w", *socket, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode != http.StatusOK {
		var e protocol.APIError
		_ = json.Unmarshal(raw, &e)
		return fmt.Errorf("the switch refused: %d %s", resp.StatusCode, e.Code)
	}
	var st admin.State
	if json.Unmarshal(raw, &st) != nil {
		return errors.New("unexpected answer from the switch")
	}
	switch m := st.Maintenance; {
	case m == nil:
		fmt.Fprintf(stdout, "No maintenance announced; %d active calls.\n", st.ActiveCalls)
	case m.Cancelled:
		fmt.Fprintf(stdout, "Maintenance %s cancelled; new calls are admitted again. %d active calls.\n", m.NoticeID, st.ActiveCalls)
	default:
		fmt.Fprintf(stdout, "Restart at %s (in %s); notice %s, hash %s…; %d active calls.\n%s\n",
			m.RestartAt.Format(time.RFC3339), (time.Duration(m.RestartInMs) * time.Millisecond).Round(time.Second), m.NoticeID, m.Hash[:min(12, len(m.Hash))], st.ActiveCalls, m.Message)
	}
	return nil
}

func main() {
	if err := run(os.Args[1:], os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, "5xb-admin:", err)
		os.Exit(1)
	}
}
