// 5xb-cdr is the switch administrator's CDR command. It exports a
// period's finished calls to flat files and, when asked, purges exactly what
// it exported, so a busy switch's database stays small. Reports are built
// from the files, outside the switch. It runs beside a serving switch.
//
//	5xb-cdr export -db PATH -from TIME [-to TIME] -out DIR [-purge]
//	5xb-cdr purge  -db PATH -manifest FILE
//	5xb-cdr count  -db PATH
//
// Times are RFC 3339. For the Docker switch, run it in the container:
// docker exec 5xb-dev-5xb-1 5xb-cdr export -db /data/admin.sqlite ...
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/alpenlogic/number-five/internal/adminstore"
	"github.com/alpenlogic/number-five/internal/cdr"
)

func usage() error {
	return errors.New("usage: 5xb-cdr export -db PATH -from TIME [-to TIME] -out DIR [-purge] | purge -db PATH -manifest FILE | count -db PATH")
}

// settle keeps the default end of a period behind records still being
// written by the serving switch's queue.
const settle = time.Minute

func run(args []string, stdout, stderr io.Writer, now time.Time) error {
	if len(args) == 0 {
		return usage()
	}
	flags := flag.NewFlagSet(args[0], flag.ContinueOnError)
	flags.SetOutput(stderr)
	db := flags.String("db", "run/admin.sqlite", "the switch's administrative database")
	from := flags.String("from", "", "export: period start, inclusive (RFC 3339)")
	to := flags.String("to", "", "export: period end, exclusive (RFC 3339); default one minute ago")
	out := flags.String("out", "", "export: directory for the data file and manifest")
	purge := flags.Bool("purge", false, "export: then delete the exported calls from the database")
	manifest := flags.String("manifest", "", "purge: a completed export's manifest")
	if err := flags.Parse(args[1:]); err != nil || flags.NArg() != 0 {
		return usage()
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	switch args[0] {
	case "export":
		if *from == "" || *out == "" || *manifest != "" {
			return usage()
		}
		start, err := time.Parse(time.RFC3339Nano, *from)
		if err != nil {
			return errors.New("-from must be an RFC 3339 time")
		}
		end := now.Add(-settle)
		if *to != "" {
			if end, err = time.Parse(time.RFC3339Nano, *to); err != nil {
				return errors.New("-to must be an RFC 3339 time")
			}
		}
		if info, err := os.Stat(*out); err != nil || !info.IsDir() {
			return errors.New("-out must be an existing directory")
		}
		r, err := adminstore.OpenCurrent(ctx, *db)
		if err != nil {
			return err
		}
		defer r.Close()
		m, err := cdr.Export(ctx, r, r.SwitchID(), start, end, *out, now)
		if err != nil {
			return err
		}
		fmt.Fprintf(stdout, "Exported %d calls (%d records) recorded from %s to %s into %s.\n", m.Calls, m.Records,
			m.From.Format(time.RFC3339Nano), m.To.Format(time.RFC3339Nano), m.DataFile)
		if !*purge {
			return nil
		}
		return purgeExport(ctx, r, filepath.Join(*out, cdr.ExportName(r.SwitchID(), start, end)+".manifest.json"), stdout)
	case "purge":
		if *manifest == "" || *from != "" || *to != "" || *out != "" || *purge {
			return usage()
		}
		r, err := adminstore.OpenCurrent(ctx, *db)
		if err != nil {
			return err
		}
		defer r.Close()
		return purgeExport(ctx, r, *manifest, stdout)
	case "count":
		if *from != "" || *to != "" || *out != "" || *purge || *manifest != "" {
			return usage()
		}
		r, err := adminstore.OpenCurrent(ctx, *db)
		if err != nil {
			return err
		}
		defer r.Close()
		n, err := r.CDRCount(ctx)
		if err != nil {
			return err
		}
		return json.NewEncoder(stdout).Encode(struct {
			Records int64 `json:"records"`
		}{n})
	default:
		return usage()
	}
}

func purgeExport(ctx context.Context, r *adminstore.Registry, manifest string, stdout io.Writer) error {
	res, err := cdr.Purge(ctx, r, manifest)
	if err != nil {
		return fmt.Errorf("purge stopped after %d calls: %w", res.Purged, err)
	}
	fmt.Fprintf(stdout, "Purged %d exported calls; %d changed since export and were kept for a later export.\n", res.Purged, res.Skipped)
	return nil
}

func main() {
	if err := run(os.Args[1:], os.Stdout, os.Stderr, time.Now().UTC()); err != nil {
		fmt.Fprintln(os.Stderr, "5xb-cdr:", err)
		os.Exit(1)
	}
}
