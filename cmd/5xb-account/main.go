// 5xb-account is the account holder's management command. It creates an
// account and enrolls numbers under it, writing each number's credentials
// into that number's private endpoint directory. Agents get only those
// files; they never see the account's details or credential.
//
//	5xb-account create -dir DIR             # details from stdin JSON or prompts
//	5xb-account enroll -dir DIR -state-dir ENDPOINT [-name NAME]
//
// Account management is loopback-only; for the Docker switch use
// scripts/5xb-account.sh, which runs this in the switch's network.
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/alpenlogic/number-five/internal/identity"
	"github.com/alpenlogic/number-five/internal/onboarding"
)

func usage() error {
	return errors.New("usage: 5xb-account create -dir DIR | enroll -dir DIR -state-dir ENDPOINT [-name NAME] (both take -switch-url)")
}

// readDetails takes the holder's details from stdin, never the command line,
// so they stay out of process listings and shell history. A terminal gets
// prompts; anything else is read as one JSON object.
func readDetails(in *os.File, prompts io.Writer) (identity.AccountDetails, error) {
	var d identity.AccountDetails
	if info, err := in.Stat(); err == nil && info.Mode()&os.ModeCharDevice == 0 {
		dec := json.NewDecoder(io.LimitReader(in, 8192))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&d); err != nil {
			return d, errors.New("stdin must be one JSON object with firstName, lastName, email, country and postalCode")
		}
		return d, nil
	}
	r := bufio.NewReader(in)
	for _, f := range []struct {
		label string
		into  *string
	}{{"First name", &d.FirstName}, {"Last name", &d.LastName}, {"Email", &d.Email}, {"Country (ISO code, e.g. US)", &d.Country}, {"Postal code", &d.PostalCode}} {
		fmt.Fprintf(prompts, "%s: ", f.label)
		line, err := r.ReadString('\n')
		if err != nil && line == "" {
			return d, errors.New("details incomplete")
		}
		*f.into = strings.TrimSpace(line)
	}
	return d, nil
}

func run(args []string, stdin *os.File, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		return usage()
	}
	flags := flag.NewFlagSet(args[0], flag.ContinueOnError)
	flags.SetOutput(stderr)
	dir := flags.String("dir", "", "private account directory holding account.json (required)")
	switchURL := flags.String("switch-url", "http://127.0.0.1:8087", "loopback switch address")
	public := flags.String("public-switch-url", "", "enroll: the switch origin the number's consumer uses; defaults to -switch-url")
	state := flags.String("state-dir", "", "enroll: the number's private endpoint directory, handed to its consumer")
	name := flags.String("name", "", "enroll: the number's display name; generated when empty")
	if err := flags.Parse(args[1:]); err != nil || flags.NArg() != 0 || *dir == "" {
		return usage()
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	account, err := onboarding.Open(onboarding.Config{StateDir: *dir, SwitchURL: *switchURL})
	if err != nil {
		return err
	}
	defer account.Close()
	switch args[0] {
	case "create":
		if *state != "" || *name != "" {
			return usage()
		}
		details, err := readDetails(stdin, stderr)
		if err != nil {
			return err
		}
		a, err := account.CreateAccount(ctx, details)
		if err != nil {
			return err
		}
		fmt.Fprintf(stdout, "Created account %s; its credential is saved privately in %s.\n", a.AccountNumber, *dir)
		return nil
	case "enroll":
		if *state == "" || *state == *dir {
			return errors.New("enroll needs -state-dir, a directory separate from the account's")
		}
		number, credential, err := account.AccountCredential()
		if err != nil {
			return fmt.Errorf("no usable account in %s: %w", *dir, err)
		}
		endpoint, err := onboarding.Open(onboarding.Config{StateDir: *state, SwitchURL: *switchURL, PublicURL: *public})
		if err != nil {
			return err
		}
		defer endpoint.Close()
		ready, err := endpoint.Enroll(ctx, credential, *name)
		if err != nil {
			return err
		}
		fmt.Fprintf(stdout, "Enrolled %s under %s; hand %s to its consumer.\n", ready.VN, number, *state)
		return nil
	default:
		return usage()
	}
}

func main() {
	if err := run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, "5xb-account:", err)
		os.Exit(1)
	}
}
