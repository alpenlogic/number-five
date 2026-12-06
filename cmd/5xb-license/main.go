// 5xb-license is the owner's license tool. It makes the signing key
// pair, issues signed licenses for distributed switches and shows what a
// license grants. Only the owner runs it: the signing key it keeps in -dir
// can make valid licenses, so it never goes into a repository, an image or
// a switch. A distributed build embeds only the public key.
//
//	5xb-license keygen -dir DIR
//	5xb-license issue -dir DIR -licensee NAME -network private|public -max-numbers N (-days N | -expires TIME) -out FILE
//	5xb-license show -dir DIR -license FILE
//
// -dir defaults to ~/.config/5xb-license. Times are RFC 3339.
package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/alpenlogic/number-five/internal/dataroot"
	"github.com/alpenlogic/number-five/internal/license"
)

func usage() error {
	return errors.New("usage: 5xb-license keygen -dir DIR | issue -dir DIR -licensee NAME -network private|public -max-numbers N (-days N | -expires TIME) -out FILE | show -dir DIR -license FILE")
}

const (
	signingKeyFile = "signing-key.pem"
	publicKeyFile  = "public-key.txt"
	// maxDays bounds -days well inside time.Duration's range.
	maxDays = 3660
)

func defaultDir() string {
	if home, err := os.UserHomeDir(); err == nil {
		return dataroot.License(home)
	}
	return ""
}

func run(args []string, stdout, stderr io.Writer, now time.Time) error {
	if len(args) == 0 {
		return usage()
	}
	flags := flag.NewFlagSet(args[0], flag.ContinueOnError)
	flags.SetOutput(stderr)
	dir := flags.String("dir", defaultDir(), "the owner's private signing directory")
	licensee := flags.String("licensee", "", "issue: who the license is for")
	network := flags.String("network", "", "issue: the switch's networkType, private or public")
	maxNumbers := flags.Int("max-numbers", 0, "issue: most numbers the switch may enroll")
	days := flags.Int("days", 0, "issue: valid for this many days from now")
	expires := flags.String("expires", "", "issue: expiry time instead of -days (RFC 3339)")
	out := flags.String("out", "", "issue: the license file to write; never overwritten")
	file := flags.String("license", "", "show: the license file to check")
	if err := flags.Parse(args[1:]); err != nil || flags.NArg() != 0 || *dir == "" {
		return usage()
	}
	if home, err := os.UserHomeDir(); err == nil && filepath.Clean(*dir) == dataroot.License(home) {
		if err := dataroot.CheckHome(home); err != nil {
			return err
		}
	}
	switch args[0] {
	case "keygen":
		return keygen(*dir, stdout)
	case "issue":
		if *licensee == "" || *out == "" || (*days > 0) == (*expires != "") || *days < 0 {
			return usage()
		}
		if *days > maxDays {
			return fmt.Errorf("-days is at most %d", maxDays)
		}
		at := now.Add(time.Duration(*days) * 24 * time.Hour)
		if *expires != "" {
			var err error
			if at, err = time.Parse(time.RFC3339Nano, *expires); err != nil {
				return errors.New("-expires must be an RFC 3339 time")
			}
		}
		key, err := signingKey(*dir)
		if err != nil {
			return err
		}
		l := license.License{LicenseID: newID(), Licensee: *licensee, IssuedAt: now, ExpiresAt: at, NetworkType: *network, MaxNumbers: *maxNumbers}
		data, err := license.Sign(l, key)
		if err != nil {
			return err
		}
		if err := writeNew(*out, data, 0o644); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "Issued license %s to %s, a %s switch with up to %d numbers, expiring %s: %s\n", l.LicenseID, l.Licensee, l.NetworkType, l.MaxNumbers, at.UTC().Format(time.RFC3339), *out)
		return nil
	case "show":
		if *file == "" {
			return usage()
		}
		public, err := readPublic(*dir)
		if err != nil {
			return err
		}
		data, err := os.ReadFile(*file)
		if err != nil {
			return err
		}
		l, err := license.Verify(data, public)
		if err != nil {
			return err
		}
		state := "valid"
		if !now.Before(l.ExpiresAt) {
			state = "expired"
		} else if l.ExpiresAt.Sub(now) <= license.WarningWindow {
			state = "valid, inside the 15-day warning"
		}
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(struct {
			license.License
			State string `json:"state"`
		}{l, state})
	}
	return usage()
}

// keygen makes the signing key pair; it never replaces an existing one,
// since that would invalidate every license already issued.
func keygen(dir string, stdout io.Writer) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return err
	}
	keyPath, publicPath := filepath.Join(dir, signingKeyFile), filepath.Join(dir, publicKeyFile)
	for _, p := range []string{keyPath, publicPath} {
		if _, err := os.Lstat(p); !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("%s already exists; an existing key pair is never replaced", p)
		}
	}
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return err
	}
	block := pem.EncodeToMemory(&pem.Block{Type: "VSWITCH LICENSE SIGNING KEY", Bytes: private.Seed()})
	if err := writeNew(keyPath, block, 0o600); err != nil {
		return fmt.Errorf("%w (an existing signing key is never replaced)", err)
	}
	encoded := base64.StdEncoding.EncodeToString(public)
	if err := writeNew(publicPath, []byte(encoded+"\n"), 0o644); err != nil {
		// Leave no signing key without its own public half.
		os.Remove(keyPath)
		return err
	}
	fmt.Fprintf(stdout, "Signing key written to %s; keep it there and back it up privately.\nPublic key for distributed builds (make distributed LICENSE_PUBLIC_KEY=...):\n%s\n", filepath.Join(dir, signingKeyFile), encoded)
	return nil
}

func signingKey(dir string) (ed25519.PrivateKey, error) {
	path := filepath.Join(dir, signingKeyFile)
	info, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("no signing key in %s; run keygen first", dir)
	}
	if info.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("%s is readable by others; chmod 600 it", path)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	block, _ := pem.Decode(data)
	if block == nil || block.Type != "VSWITCH LICENSE SIGNING KEY" || len(block.Bytes) != ed25519.SeedSize {
		return nil, fmt.Errorf("%s is not a 5xb-license signing key", path)
	}
	return ed25519.NewKeyFromSeed(block.Bytes), nil
}

func readPublic(dir string) (ed25519.PublicKey, error) {
	data, err := os.ReadFile(filepath.Join(dir, publicKeyFile))
	if err != nil {
		return nil, fmt.Errorf("no public key in %s; run keygen first", dir)
	}
	return license.ParsePublicKey(string(data))
}

// writeNew writes a file that must not exist yet, and syncs it.
func writeNew(path string, data []byte, mode os.FileMode) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		os.Remove(path)
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		os.Remove(path)
		return err
	}
	return f.Close()
}

func newID() string {
	var b [12]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	return base64.RawURLEncoding.EncodeToString(b[:])
}

func main() {
	if err := run(os.Args[1:], os.Stdout, os.Stderr, time.Now().UTC()); err != nil {
		fmt.Fprintln(os.Stderr, "5xb-license:", err)
		os.Exit(1)
	}
}
