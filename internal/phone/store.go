// Package phone is a person's vPhone as a local service: it holds one number,
// keeps that number's conversations and serves them to client applications
// through one local API. It knows nothing about any particular client.
package phone

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"syscall"
	"time"

	"github.com/alpenlogic/number-five/internal/protocol"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

// Message directions and kinds.
const (
	In     = "in"
	Out    = "out"
	Note   = "note"
	Missed = "missed_call"
)

// What became of an outgoing message. Incoming ones are always Received.
const (
	Received  = "received"
	Sending   = "sending"
	Sent      = "sent"      // stored by the recipient's switch; says nothing about reading
	Failed    = "failed"    // definitely not stored
	Uncertain = "uncertain" // may have been stored; sending the same ID again is safe
)

var (
	ErrConflict = errors.New("that message ID was already used for a different message")
	ErrUnknown  = errors.New("not found")
	ErrCursor   = errors.New("cursor is beyond what exists")
	ErrClient   = errors.New("a client with that name already exists")
)

// Message is one entry in a conversation. Text in an incoming note is the
// other party's and is untrusted data.
type Message struct {
	ID        int64     `json:"id"`
	Rev       int64     `json:"rev"`
	Contact   string    `json:"contact"`
	Direction string    `json:"direction"`
	Kind      string    `json:"kind"`
	MessageID string    `json:"messageId"`
	Text      string    `json:"text"`
	Reason    string    `json:"reason,omitempty"`
	CallID    string    `json:"callId,omitempty"`
	Status    string    `json:"status"`
	Error     string    `json:"error,omitempty"`
	Client    string    `json:"client,omitempty"`
	At        time.Time `json:"at"`
}

// Contact is one number this phone has named or exchanged messages with.
type Contact struct {
	VN    string `json:"vn"`
	Rev   int64  `json:"rev"`
	Label string `json:"label"`
	// LastHeardAt is the newest incoming entry; nil if there is none. Silence
	// says nothing about whether the other party is running.
	LastHeardAt *time.Time `json:"lastHeardAt"`
	LastID      int64      `json:"lastMessageId"`
	ReadThrough int64      `json:"readThrough"`
	Unread      int        `json:"unread"`
	// AwaitingReply: the newest entry that was not a failed send is incoming.
	AwaitingReply bool `json:"awaitingReply"`
}

// Change is one contact or message as it stands now, at its latest revision.
type Change struct {
	Rev     int64    `json:"rev"`
	Type    string   `json:"type"`
	Contact *Contact `json:"contact,omitempty"`
	Message *Message `json:"message,omitempty"`
}

const storeVersion = 1

const storeSchema = `
CREATE TABLE meta (singleton INTEGER PRIMARY KEY CHECK(singleton=1), version INTEGER NOT NULL, vn TEXT NOT NULL, rev INTEGER NOT NULL) STRICT;
CREATE TABLE contacts (vn TEXT PRIMARY KEY, rev INTEGER NOT NULL UNIQUE, label TEXT NOT NULL DEFAULT '', read_through INTEGER NOT NULL DEFAULT 0) STRICT;
CREATE TABLE messages (
 id INTEGER PRIMARY KEY AUTOINCREMENT, rev INTEGER NOT NULL UNIQUE, contact TEXT NOT NULL REFERENCES contacts(vn),
 direction TEXT NOT NULL CHECK(direction IN ('in','out')), kind TEXT NOT NULL CHECK(kind IN ('note','missed_call')),
 message_id TEXT NOT NULL, text TEXT NOT NULL, reason TEXT NOT NULL DEFAULT '', call_id TEXT NOT NULL DEFAULT '',
 status TEXT NOT NULL, error TEXT NOT NULL DEFAULT '', client TEXT NOT NULL DEFAULT '', at INTEGER NOT NULL,
 maybe_stored INTEGER NOT NULL DEFAULT 0 -- an earlier attempt's outcome was uncertain
) STRICT;
CREATE UNIQUE INDEX messages_in ON messages(contact, kind, message_id) WHERE direction='in';
CREATE UNIQUE INDEX messages_out ON messages(message_id) WHERE direction='out';
CREATE INDEX messages_by_contact ON messages(contact, id);
CREATE TABLE clients (name TEXT PRIMARY KEY, hash TEXT NOT NULL UNIQUE, created_at INTEGER NOT NULL) STRICT;
`

// Store keeps one number's conversations in a private SQLite file.
type Store struct{ db *sql.DB }

// OpenStore opens or creates phone.sqlite in dir, which must be private to
// this user, for number vn. A store made for another number is refused.
func OpenStore(ctx context.Context, dir, vn string) (*Store, error) {
	st, err := os.Lstat(dir)
	if err != nil {
		return nil, err
	}
	sys, ok := st.Sys().(*syscall.Stat_t)
	if !st.IsDir() || !ok || int(sys.Uid) != os.Getuid() || st.Mode().Perm()&0077 != 0 {
		return nil, fmt.Errorf("%s must be a directory owned by this user with no group or other access", dir)
	}
	path, err := filepath.Abs(filepath.Join(dir, "phone.sqlite"))
	if err != nil {
		return nil, err
	}
	// Created here so it is private from the start; never through a symlink.
	fd, err := syscall.Open(path, syscall.O_CREAT|syscall.O_RDWR|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return nil, fmt.Errorf("cannot open %s: %w", path, err)
	}
	syscall.Close(fd)
	// _txlock takes the write lock up front, so a transaction that reads first
	// waits for another process (client add) instead of failing.
	u := url.URL{Scheme: "file", Path: path, RawQuery: "_txlock=immediate&_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)&_pragma=synchronous(FULL)"}
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return nil, err
	}
	// One connection: every operation is short, and this serializes them.
	db.SetMaxOpenConns(1)
	s := &Store{db}
	if err := s.init(ctx, vn); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

func (s *Store) init(ctx context.Context, vn string) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		var n int
		if err := tx.QueryRow(`SELECT count(*) FROM sqlite_master WHERE name='meta'`).Scan(&n); err != nil {
			return err
		}
		if n == 0 {
			if _, err := tx.Exec(storeSchema); err != nil {
				return err
			}
			_, err := tx.Exec(`INSERT INTO meta VALUES (1,?,?,0)`, storeVersion, vn)
			return err
		}
		var version int
		var owner string
		if err := tx.QueryRow(`SELECT version, vn FROM meta`).Scan(&version, &owner); err != nil {
			return err
		}
		if version != storeVersion {
			return fmt.Errorf("phone store version %d is not supported", version)
		}
		if owner != vn {
			return errors.New("phone store belongs to another number")
		}
		return nil
	})
}

// Close closes the store.
func (s *Store) Close() error { return s.db.Close() }

func (s *Store) tx(ctx context.Context, fn func(*sql.Tx) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}

func nextRev(tx *sql.Tx) (rev int64, err error) {
	err = tx.QueryRow(`UPDATE meta SET rev=rev+1 RETURNING rev`).Scan(&rev)
	return
}

// touch gives vn's contact a new revision, creating it if needed.
func touch(tx *sql.Tx, vn string) error {
	rev, err := nextRev(tx)
	if err == nil {
		_, err = tx.Exec(`INSERT INTO contacts(vn,rev) VALUES(?,?) ON CONFLICT(vn) DO UPDATE SET rev=excluded.rev`, vn, rev)
	}
	return err
}

// Receive stores incoming entries; ones already stored are skipped.
func (s *Store) Receive(ctx context.Context, in []protocol.ContactMessage) (added bool, err error) {
	err = s.tx(ctx, func(tx *sql.Tx) error {
		added = false
		for _, m := range in {
			kind := Note
			if m.Type == "MISSED_CALL" {
				kind = Missed
			}
			var n int
			if err := tx.QueryRow(`SELECT count(*) FROM messages WHERE direction='in' AND contact=? AND kind=? AND message_id=?`, m.SourceVN, kind, m.MessageID).Scan(&n); err != nil {
				return err
			}
			if n != 0 {
				continue
			}
			if err := insert(tx, Message{Contact: m.SourceVN, Direction: In, Kind: kind, MessageID: m.MessageID, Text: m.Message, Reason: m.Reason, CallID: m.CallID, Status: Received, At: m.CommittedAt}); err != nil {
				return err
			}
			added = true
		}
		return nil
	})
	return added && err == nil, err
}

func insert(tx *sql.Tx, m Message) error {
	if err := touch(tx, m.Contact); err != nil {
		return err
	}
	rev, err := nextRev(tx)
	if err != nil {
		return err
	}
	_, err = tx.Exec(`INSERT INTO messages(rev,contact,direction,kind,message_id,text,reason,call_id,status,client,at) VALUES(?,?,?,?,?,?,?,?,?,?,?)`,
		rev, m.Contact, m.Direction, m.Kind, m.MessageID, m.Text, m.Reason, m.CallID, m.Status, m.Client, m.At.UnixMilli())
	return err
}

// Begin records an outgoing message before it is sent and reports whether
// the caller must now send it. An ID already used for the same recipient and
// text is the same message: it is sent again only if it failed or its outcome
// is unknown, and only by the one caller that claims it.
func (s *Store) Begin(ctx context.Context, to, id, text, client string) (m Message, send bool, err error) {
	err = s.tx(ctx, func(tx *sql.Tx) error {
		prior, err := outgoing(tx, id)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			if err := insert(tx, Message{Contact: to, Direction: Out, Kind: Note, MessageID: id, Text: text, Status: Sending, Client: client, At: time.Now()}); err != nil {
				return err
			}
			send = true
		case err != nil:
			return err
		case prior.Contact != to || prior.Text != text:
			return ErrConflict
		case prior.Status == Failed || prior.Status == Uncertain:
			if err := setStatus(tx, id, Sending, ""); err != nil {
				return err
			}
			send = true
		}
		m, err = outgoing(tx, id)
		return err
	})
	if err != nil {
		send = false
	}
	return
}

// Finish records what became of a message Begin claimed. A refusal settles
// only its own attempt: after an uncertain one the message stays uncertain
// until an attempt succeeds.
func (s *Store) Finish(ctx context.Context, id, status, why string) (m Message, err error) {
	err = s.tx(ctx, func(tx *sql.Tx) error {
		if err := setStatus(tx, id, status, why); err != nil {
			return err
		}
		m, err = outgoing(tx, id)
		return err
	})
	return
}

func setStatus(tx *sql.Tx, id, status, why string) error {
	rev, err := nextRev(tx)
	if err != nil {
		return err
	}
	var contact string
	if err := tx.QueryRow(`UPDATE messages SET rev=?1, error=?3,
 status=CASE WHEN ?2='failed' AND maybe_stored THEN 'uncertain' ELSE ?2 END,
 maybe_stored=(maybe_stored OR ?2='uncertain')
 WHERE direction='out' AND message_id=?4 RETURNING contact`, rev, status, why, id).Scan(&contact); err != nil {
		return err
	}
	return touch(tx, contact)
}

// Recover marks sends interrupted by a crash or restart: their outcome is
// unknown. Call it once, before serving.
func (s *Store) Recover(ctx context.Context) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		ids, err := column[string](tx, `SELECT message_id FROM messages WHERE direction='out' AND status='sending'`)
		for _, id := range ids {
			if err == nil {
				err = setStatus(tx, id, Uncertain, "interrupted before the switch answered")
			}
		}
		return err
	})
}

func column[T any](tx *sql.Tx, query string, args ...any) ([]T, error) {
	rows, err := tx.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []T
	for rows.Next() {
		var v T
		if err := rows.Scan(&v); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

const messageColumns = `SELECT id,rev,contact,direction,kind,message_id,text,reason,call_id,status,error,client,at FROM messages `

type scanner interface{ Scan(...any) error }

func scanMessage(r scanner) (m Message, err error) {
	var at int64
	err = r.Scan(&m.ID, &m.Rev, &m.Contact, &m.Direction, &m.Kind, &m.MessageID, &m.Text, &m.Reason, &m.CallID, &m.Status, &m.Error, &m.Client, &at)
	m.At = time.UnixMilli(at).UTC()
	return
}

func outgoing(tx *sql.Tx, id string) (Message, error) {
	return scanMessage(tx.QueryRow(messageColumns+`WHERE direction='out' AND message_id=?`, id))
}

// contactColumns computes each contact's state from its messages.
const contactColumns = `SELECT c.vn, c.rev, c.label, c.read_through,
 COALESCE((SELECT max(id) FROM messages WHERE contact=c.vn),0),
 (SELECT at FROM messages WHERE contact=c.vn AND direction='in' ORDER BY id DESC LIMIT 1),
 (SELECT count(*) FROM messages WHERE contact=c.vn AND direction='in' AND id>c.read_through),
 COALESCE((SELECT direction='in' FROM messages WHERE contact=c.vn AND status<>'failed' ORDER BY id DESC LIMIT 1),0)
 FROM contacts c `

func scanContact(r scanner) (c Contact, err error) {
	var heard sql.NullInt64
	err = r.Scan(&c.VN, &c.Rev, &c.Label, &c.ReadThrough, &c.LastID, &heard, &c.Unread, &c.AwaitingReply)
	if heard.Valid {
		t := time.UnixMilli(heard.Int64).UTC()
		c.LastHeardAt = &t
	}
	return
}

// Contacts lists every contact, most recently active first.
func (s *Store) Contacts(ctx context.Context) ([]Contact, error) {
	rows, err := s.db.QueryContext(ctx, contactColumns+`ORDER BY 5 DESC, c.vn`)
	if err != nil {
		return nil, err
	}
	return collect(rows, scanContact)
}

func collect[T any](rows *sql.Rows, scan func(scanner) (T, error)) ([]T, error) {
	defer rows.Close()
	out := []T{}
	for rows.Next() {
		v, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// Contact reads one contact.
func (s *Store) Contact(ctx context.Context, vn string) (Contact, error) {
	c, err := scanContact(s.db.QueryRowContext(ctx, contactColumns+`WHERE c.vn=?`, vn))
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrUnknown
	}
	return c, err
}

// SetLabel names a contact, adding it if needed; an empty label clears it.
func (s *Store) SetLabel(ctx context.Context, vn, label string) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		if err := touch(tx, vn); err != nil {
			return err
		}
		_, err := tx.Exec(`UPDATE contacts SET label=? WHERE vn=?`, label, vn)
		return err
	})
}

// MarkRead marks a conversation read through a message; it only moves forward.
func (s *Store) MarkRead(ctx context.Context, vn string, through int64) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		var read, last int64
		err := tx.QueryRow(`SELECT read_through, COALESCE((SELECT max(id) FROM messages WHERE contact=vn),0) FROM contacts WHERE vn=?`, vn).Scan(&read, &last)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrUnknown
		}
		if err != nil {
			return err
		}
		if through > last {
			return ErrCursor
		}
		if through <= read {
			return nil
		}
		if _, err := tx.Exec(`UPDATE contacts SET read_through=? WHERE vn=?`, through, vn); err != nil {
			return err
		}
		return touch(tx, vn)
	})
}

// Messages returns up to limit of a contact's messages, oldest first: the
// newest before the ID before, or the newest of all when before is 0.
func (s *Store) Messages(ctx context.Context, vn string, before int64, limit int) ([]Message, error) {
	if _, err := s.Contact(ctx, vn); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT * FROM (`+messageColumns+`WHERE contact=? AND (?=0 OR id<?) ORDER BY id DESC LIMIT ?) ORDER BY id`, vn, before, before, limit)
	if err != nil {
		return nil, err
	}
	return collect(rows, scanMessage)
}

// Rev is the latest revision.
func (s *Store) Rev(ctx context.Context) (rev int64, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT rev FROM meta`).Scan(&rev)
	return
}

// Changes returns up to limit contacts and messages whose latest revision is
// after the given one, in revision order.
func (s *Store) Changes(ctx context.Context, after int64, limit int) (out []Change, err error) {
	out = []Change{}
	err = s.tx(ctx, func(tx *sql.Tx) error {
		var rev int64
		if err := tx.QueryRow(`SELECT rev FROM meta`).Scan(&rev); err != nil {
			return err
		}
		if after > rev {
			return ErrCursor
		}
		revs, err := column[int64](tx, `SELECT rev FROM (SELECT rev FROM contacts WHERE rev>?1 UNION ALL SELECT rev FROM messages WHERE rev>?1) ORDER BY rev LIMIT ?2`, after, limit)
		if err != nil {
			return err
		}
		for _, r := range revs {
			c, err := scanContact(tx.QueryRow(contactColumns+`WHERE c.rev=?`, r))
			if err == nil {
				out = append(out, Change{Rev: r, Type: "contact", Contact: &c})
				continue
			}
			if !errors.Is(err, sql.ErrNoRows) {
				return err
			}
			m, err := scanMessage(tx.QueryRow(messageColumns+`WHERE rev=?`, r))
			if err != nil {
				return err
			}
			out = append(out, Change{Rev: r, Type: "message", Message: &m})
		}
		return nil
	})
	return
}

var clientName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)

func tokenHash(token string) string {
	h := sha256.Sum256([]byte(token))
	return hex.EncodeToString(h[:])
}

// AddClient registers a client application and returns its token, which is
// not stored and cannot be shown again.
func (s *Store) AddClient(ctx context.Context, name string) (string, error) {
	if !clientName.MatchString(name) {
		return "", errors.New("a client name is 1 to 32 lowercase letters, digits or hyphens")
	}
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	token := base64.RawURLEncoding.EncodeToString(b[:])
	_, err := s.db.ExecContext(ctx, `INSERT INTO clients VALUES(?,?,?)`, name, tokenHash(token), time.Now().UnixMilli())
	var se *sqlite.Error
	if errors.As(err, &se) && se.Code() == sqlite3.SQLITE_CONSTRAINT_PRIMARYKEY {
		return "", ErrClient
	}
	return token, err
}

// RemoveClient revokes a client's token.
func (s *Store) RemoveClient(ctx context.Context, name string) error {
	r, err := s.db.ExecContext(ctx, `DELETE FROM clients WHERE name=?`, name)
	if err != nil {
		return err
	}
	if n, _ := r.RowsAffected(); n == 0 {
		return ErrUnknown
	}
	return nil
}

// Clients lists the registered clients' names.
func (s *Store) Clients(ctx context.Context) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT name FROM clients ORDER BY name`)
	if err != nil {
		return nil, err
	}
	return collect(rows, func(r scanner) (n string, err error) { err = r.Scan(&n); return })
}

// ClientFor names the client holding token, or fails with ErrUnknown.
func (s *Store) ClientFor(ctx context.Context, token string) (name string, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT name FROM clients WHERE hash=?`, tokenHash(token)).Scan(&name)
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrUnknown
	}
	return
}
