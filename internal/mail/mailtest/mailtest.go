// Package mailtest is a stand-in for a mail account's IMAP server, for
// tests.
package mailtest

import (
	"bytes"
	"crypto/tls"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapserver"
	"github.com/emersion/go-imap/v2/imapserver/imapmemserver"
)

// Inbox is one account's inbox, which user "desk" signs in to with "app-pass".
type Inbox struct {
	t    *testing.T
	user *imapmemserver.User
	// URL is what MAIL_INBOX holds for it, and TLS trusts its certificate.
	URL string
	TLS *tls.Config
	// got counts the mail, so no two messages are the same.
	got int
}

// New starts the stand-in.
func New(t *testing.T) *Inbox {
	t.Helper()
	certs := httptest.NewTLSServer(http.NotFoundHandler())
	t.Cleanup(certs.Close)
	user := imapmemserver.NewUser("desk", "app-pass")
	if err := user.Create("INBOX", nil); err != nil {
		t.Fatal(err)
	}
	mem := imapmemserver.New()
	mem.AddUser(user)
	srv := imapserver.New(&imapserver.Options{
		NewSession: func(*imapserver.Conn) (imapserver.Session, *imapserver.GreetingData, error) {
			return mem.NewSession(), nil, nil
		},
		Caps: imap.CapSet{imap.CapIMAP4rev1: {}}, Logger: log.New(io.Discard, "", 0),
	})
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = srv.Serve(tls.NewListener(ln, &tls.Config{Certificates: certs.TLS.Certificates})) }()
	t.Cleanup(func() { srv.Close() })
	client := certs.Client().Transport.(*http.Transport).TLSClientConfig.Clone()
	client.ServerName = "example.com"
	return &Inbox{t: t, user: user, URL: "imaps://desk:app-pass@" + ln.Addr().String(), TLS: client}
}

// Deliver puts one message in the inbox, given line by line, under the line
// a mail server writes on each message it takes.
func (i *Inbox) Deliver(lines ...string) {
	i.t.Helper()
	i.got++
	raw := []byte(fmt.Sprintf("Received: by mx.example.com with ESMTPS id %d\r\n", i.got) + strings.Join(lines, "\r\n"))
	if _, err := i.user.Append("INBOX", literal{bytes.NewReader(raw)}, &imap.AppendOptions{Time: time.Now()}); err != nil {
		i.t.Fatal(err)
	}
}

// Renumber makes the inbox again, empty, with new numbers for its mail, as a
// server that lost them does.
func (i *Inbox) Renumber() {
	i.t.Helper()
	if err := i.user.Delete("INBOX"); err != nil {
		i.t.Fatal(err)
	}
	if err := i.user.Create("INBOX", nil); err != nil {
		i.t.Fatal(err)
	}
}

// Unread counts the messages nobody has marked read.
func (i *Inbox) Unread() int {
	i.t.Helper()
	got, err := i.user.Status("INBOX", &imap.StatusOptions{NumUnseen: true})
	if err != nil {
		i.t.Fatal(err)
	}
	return int(*got.NumUnseen)
}

type literal struct{ *bytes.Reader }

func (l literal) Size() int64 { return l.Reader.Size() }
