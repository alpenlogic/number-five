// 5xb-audit is a private switch administrator's offline reader for
// encrypted audit segments (§9). It decrypts with the administrator's RSA
// private key, which never goes into a switch, and writes each segment's
// events as JSON lines. A segment is checked whole before any of it is
// written, so a damaged, reordered, truncated or wrongly keyed segment
// prints nothing and fails.
//
//	5xb-audit decrypt -key KEY.pem SEGMENT.vsa...
//
// Segments are written in the order given; pass a call's segments in
// segment order. The switch's AUDIT_GAP records show what a call's segments
// do not hold.
package main

import (
	"crypto/rsa"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/alpenlogic/number-five/internal/auditenvelope"
)

func usage() error {
	return errors.New("usage: 5xb-audit decrypt -key KEY.pem SEGMENT.vsa...")
}

func run(args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 || args[0] != "decrypt" {
		return usage()
	}
	flags := flag.NewFlagSet("decrypt", flag.ContinueOnError)
	flags.SetOutput(stderr)
	keyPath := flags.String("key", "", "the administrator's PEM RSA private key")
	if err := flags.Parse(args[1:]); err != nil || *keyPath == "" || flags.NArg() == 0 {
		return usage()
	}
	key, err := privateKey(*keyPath)
	if err != nil {
		return err
	}
	failed := 0
	for _, path := range flags.Args() {
		seg, err := decrypt(path, key, stdout)
		if err != nil {
			failed++
			fmt.Fprintf(stderr, "5xb-audit: %s: %v\n", path, err)
			continue
		}
		fmt.Fprintf(stderr, "5xb-audit: %s: call %s segment %d, %d records, complete (%s)\n", path, seg.CallID, seg.Segment, seg.Records, seg.Reason)
	}
	if failed > 0 {
		return fmt.Errorf("%d of %d segments could not be read; nothing was printed for them", failed, flags.NArg())
	}
	return nil
}

func privateKey(path string) (*rsa.PrivateKey, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if info.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("%s is readable by others; chmod 600 it", path)
	}
	if info.Size() > auditenvelope.MaxKeyFileBytes {
		return nil, errors.New("the private key file is too large")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return auditenvelope.ParsePrivateKey(data)
}

func decrypt(path string, key *rsa.PrivateKey, stdout io.Writer) (auditenvelope.Segment, error) {
	f, err := os.Open(path)
	if err != nil {
		return auditenvelope.Segment{}, err
	}
	defer f.Close()
	return auditenvelope.Read(f, key, func(record []byte) error {
		_, err := stdout.Write(record)
		return err
	})
}

func main() {
	if err := run(os.Args[1:], os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, "5xb-audit:", err)
		os.Exit(1)
	}
}
