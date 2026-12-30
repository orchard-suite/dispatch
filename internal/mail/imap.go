package mail

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/mail"
	"slices"
	"time"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"
)

// IMAP is an account's inbox, opened to read only.
type IMAP struct {
	host, port, user, pass string
	// voucher is the name the account's mail service signs its
	// Authentication-Results with; with none, nobody is vouched for.
	voucher string
	// TLS is the client's TLS settings; tests trust their own server.
	TLS *tls.Config
	// Now is replaced in tests.
	Now func() time.Time
}

func newIMAP(host, port, user, pass, voucher string) *IMAP {
	return &IMAP{host: host, port: port, user: user, pass: pass, voucher: voucher,
		TLS: &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12}, Now: time.Now}
}

func (m *IMAP) Kind() string { return "imap" }

// imapCursor is how far an inbox was read: the numbering its ids belong to,
// the last id, and when. A server that numbers its mail again is read from
// the day before that, and what was already taken is known by its ID.
type imapCursor struct {
	Validity uint32    `json:"validity"`
	Last     uint32    `json:"last"`
	At       time.Time `json:"at"`
}

// imapFor is how long one reading may take.
const imapFor = 3 * time.Minute

// imapBatch is how many messages' headers are asked for at a time.
const imapBatch = 50

func (m *IMAP) Read(ctx context.Context, cursor string, take func(Item) error) (string, error) {
	var at imapCursor
	if cursor != "" {
		if err := json.Unmarshal([]byte(cursor), &at); err != nil {
			return cursor, errors.New("the inbox's cursor is damaged")
		}
	}
	keep := func() string { raw, _ := json.Marshal(at); return string(raw) }

	dialer := &tls.Dialer{NetDialer: &net.Dialer{Timeout: 20 * time.Second}, Config: m.TLS}
	conn, err := dialer.DialContext(ctx, "tcp", net.JoinHostPort(m.host, m.port))
	if err != nil {
		return cursor, fmt.Errorf("the inbox: %w", err)
	}
	_ = conn.SetDeadline(time.Now().Add(imapFor))
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	c := imapclient.New(conn, nil)
	defer c.Close()
	if err := c.Login(m.user, m.pass).Wait(); err != nil {
		return cursor, fmt.Errorf("the inbox's sign-in: %w", err)
	}
	box, err := c.Select("INBOX", &imap.SelectOptions{ReadOnly: true}).Wait()
	if err != nil {
		return cursor, fmt.Errorf("the inbox: %w", err)
	}
	now := m.Now()
	if cursor == "" {
		at = imapCursor{Validity: box.UIDValidity, Last: uint32(box.UIDNext) - 1, At: now}
		return keep(), nil
	}
	want := &imap.SearchCriteria{UID: []imap.UIDSet{{imap.UIDRange{Start: imap.UID(at.Last + 1), Stop: 0}}}}
	if at.Validity != box.UIDValidity {
		want = &imap.SearchCriteria{Since: at.At.Add(-24 * time.Hour)}
		at.Validity, at.Last = box.UIDValidity, 0
	}
	found, err := c.UIDSearch(want, nil).Wait()
	if err != nil {
		return cursor, fmt.Errorf("the inbox's new mail: %w", err)
	}
	// A range up to the newest always holds the newest, read or not.
	uids := slices.DeleteFunc(found.AllUIDs(), func(u imap.UID) bool { return uint32(u) <= at.Last })
	slices.Sort(uids)
	for batch := range slices.Chunk(uids, imapBatch) {
		head := &imap.FetchItemBodySection{Specifier: imap.PartSpecifierHeader, Peek: true}
		got, err := c.Fetch(imap.UIDSetNum(batch...), &imap.FetchOptions{UID: true, RFC822Size: true, BodySection: []*imap.FetchItemBodySection{head}}).Collect()
		if err != nil {
			return keep(), fmt.Errorf("the inbox's mail: %w", err)
		}
		slices.SortFunc(got, func(a, b *imapclient.FetchMessageBuffer) int { return int(a.UID) - int(b.UID) })
		for _, g := range got {
			raw := g.FindBodySection(head)
			msg, err := mail.ReadMessage(bytes.NewReader(append(bytes.TrimRight(raw, "\r\n"), "\r\n\r\n"...)))
			if err == nil {
				sum := sha256.Sum256(raw)
				err = take(Item{ID: "imap:" + hex.EncodeToString(sum[:]), Header: msg.Header, Raw: m.whole(c, g.UID, g.RFC822Size)})
			} else {
				// A message whose headers cannot be read is for nobody.
				err = nil
			}
			if err != nil {
				return keep(), err
			}
			at.Last = uint32(g.UID)
		}
	}
	at.At = now
	_ = c.Logout().Wait()
	return keep(), nil
}

// whole reads all of one message, without marking it read.
func (m *IMAP) whole(c *imapclient.Client, uid imap.UID, size int64) func(context.Context) ([]byte, error) {
	return func(context.Context) ([]byte, error) {
		if size > MaxMessage {
			return nil, ErrTooLarge
		}
		all := &imap.FetchItemBodySection{Peek: true}
		got, err := c.Fetch(imap.UIDSetNum(uid), &imap.FetchOptions{UID: true, BodySection: []*imap.FetchItemBodySection{all}}).Collect()
		if err != nil {
			return nil, fmt.Errorf("the inbox's message: %w", err)
		}
		if len(got) != 1 {
			return nil, errors.New("the inbox no longer has the message")
		}
		return got[0].FindBodySection(all), nil
	}
}
