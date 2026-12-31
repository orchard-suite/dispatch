package mail

import (
	"context"
	"errors"
	"fmt"
	"net/mail"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"

	"github.com/orchard-suite/dispatch/internal/notice"
)

// Inbox is the mailbox that answers come back to. It is only ever read:
// nothing in it is marked, moved, or deleted, since people may read it too.
type Inbox interface {
	// Read calls take for each message that came after the cursor, and
	// answers the cursor after the last one taken, also beside an error. An
	// empty cursor starts at now: mail already there is not read.
	Read(ctx context.Context, cursor string, take func(Item) error) (string, error)
	// Vouched says whether the mail service vouched for the From address of
	// a message in this inbox.
	Vouched(h mail.Header, from string) bool
	// Kind names the transport for the logs: imap or graph.
	Kind() string
}

// Item is one message in an inbox: its headers, and the whole of it when
// asked. Whoever reads it asks only for mail that is dispatch's to read.
type Item struct {
	// ID is the same each time this message is read.
	ID     string
	Header mail.Header
	Raw    func(ctx context.Context) ([]byte, error)
}

// MaxMessage is the most bytes of one message that is read.
const MaxMessage = 40 << 20

// ErrTooLarge is a message past MaxMessage.
var ErrTooLarge = errors.New("the message is larger than dispatch reads")

// NewInbox makes the inbox MAIL_INBOX names, or nil when it is empty:
// "graph" reads MAIL_FROM through Microsoft Graph as the app that sends,
// and imaps://user:pass@host:993 reads the inbox of an IMAP account.
// MAIL_INBOX_VOUCHER is the name an IMAP account's mail service signs its
// Authentication-Results with; Gmail's is known.
func NewInbox(cfg Config) (Inbox, error) {
	raw := os.Getenv("MAIL_INBOX")
	if raw == "" {
		return nil, nil
	}
	if cfg.From == "" {
		return nil, errors.New("mail: MAIL_INBOX needs MAIL_FROM, the address people answer")
	}
	if raw == "graph" {
		if cfg.GraphAppID == "" {
			return nil, errors.New("mail: MAIL_INBOX=graph reads as the app in MAIL_GRAPH_APP_ID, which is not set")
		}
		return NewGraph(GraphConfig{AppID: cfg.GraphAppID, TenantID: cfg.GraphTenantID, TokenFile: cfg.TokenFile, From: cfg.From})
	}
	return NewIMAP(raw, os.Getenv("MAIL_INBOX_VOUCHER"))
}

// NewIMAP reads the inbox of the account an imaps:// URL signs in to.
func NewIMAP(raw, voucher string) (*IMAP, error) {
	u, err := url.Parse(raw)
	if err != nil {
		// The URL holds the password; the parse error would repeat it.
		return nil, errors.New("mail: MAIL_INBOX is not a URL")
	}
	pass, _ := u.User.Password()
	if u.Scheme != "imaps" || u.Hostname() == "" || u.User.Username() == "" || pass == "" {
		return nil, errors.New("mail: MAIL_INBOX is graph or imaps://user:pass@host:993")
	}
	port := u.Port()
	if port == "" {
		port = "993"
	}
	if voucher == "" && strings.EqualFold(u.Hostname(), "imap.gmail.com") {
		voucher = "mx.google.com"
	}
	return newIMAP(u.Hostname(), port, u.User.Username(), pass, voucher), nil
}

// Recipients are the addresses a message says it came to, in lower case. A
// mailbox that redirects its mail here names itself in Resent-From, so mail
// sent to any address that mailbox answers to came to the mailbox's own.
func Recipients(h mail.Header) []string {
	var out []string
	for _, name := range []string{"Resent-From", "Delivered-To", "X-Original-To", "To", "Cc"} {
		for _, line := range h[name] {
			list, err := mail.ParseAddressList(line)
			if err != nil {
				continue
			}
			for _, a := range list {
				out = append(out, strings.ToLower(a.Address))
			}
		}
	}
	return out
}

// From is the one address a message is from, in lower case. A message from
// nobody, or from several, is from no one who can be answered.
func From(h mail.Header) (string, error) {
	if len(h["From"]) != 1 {
		return "", fmt.Errorf("the message has %d From lines", len(h["From"]))
	}
	list, err := mail.ParseAddressList(h["From"][0])
	if err != nil || len(list) != 1 {
		return "", errors.New("the message is not from one address")
	}
	return strings.ToLower(list[0].Address), nil
}

// maxAnswers is the most earlier mail one message is said to answer.
const maxAnswers = 50

var messageID = regexp.MustCompile(`<[^<>\s]{1,995}>`)

// ThreadOf is a message's own Message-ID and those it answers, the nearest
// first: what it replies to, then its References from the last back.
func ThreadOf(h mail.Header) *notice.Conversation {
	t := &notice.Conversation{ID: messageID.FindString(h.Get("Message-Id")), Answers: []string{}}
	ids := messageID.FindAllString(strings.Join(h["In-Reply-To"], " "), -1)
	refs := messageID.FindAllString(strings.Join(h["References"], " "), -1)
	slices.Reverse(refs)
	for _, id := range append(ids, refs...) {
		if len(t.Answers) < maxAnswers && !slices.Contains(t.Answers, id) {
			t.Answers = append(t.Answers, id)
		}
	}
	return t
}

// redirected says whether a rule in an Exchange mailbox sent a message on.
// The message is still its writer's: the rule changed only where it went.
func redirected(h mail.Header) bool {
	return h.Get("Resent-From") != "" && strings.EqualFold(strings.TrimSpace(h.Get("X-Ms-Exchange-Generated-Message-Source")), "Mailbox Rules Agent")
}

// autoSubmitted says whether a message's sender marked it as a machine's.
// Exchange adds one line of its own, auto-generated, to mail a rule sent on.
func autoSubmitted(h mail.Header) bool {
	own := redirected(h)
	for _, line := range h["Auto-Submitted"] {
		switch v := strings.ToLower(strings.TrimSpace(line)); {
		case v == "" || v == "no":
		case own && v == "auto-generated":
			own = false
		default:
			return true
		}
	}
	return false
}

// Machine says why a message was sent by a machine and not by a person, or
// "" when nothing says so. A person who writes through a group's address
// (a list that takes posts) is still a person.
func Machine(h mail.Header) string {
	if h.Get(OwnHeader) != "" {
		return "dispatch sent it"
	}
	if autoSubmitted(h) {
		return "auto-submitted"
	}
	for _, name := range []string{"X-Autoreply", "X-Autorespond", "X-Autogenerated"} {
		if v := strings.ToLower(strings.TrimSpace(h.Get(name))); v != "" && v != "no" {
			return "auto-reply"
		}
	}
	if strings.HasPrefix(strings.ToLower(strings.TrimSpace(h.Get("Content-Type"))), "multipart/report") {
		return "delivery report"
	}
	for _, v := range h["Return-Path"] {
		if strings.TrimSpace(v) == "<>" {
			return "no return path"
		}
	}
	if from, err := From(h); err == nil {
		switch local, _, _ := strings.Cut(from, "@"); local {
		case "mailer-daemon", "postmaster":
			return "mail system"
		}
	}
	group := strings.Contains(strings.ToLower(h.Get("List-Post")), "mailto:")
	switch strings.ToLower(strings.TrimSpace(h.Get("Precedence"))) {
	case "bulk", "junk", "auto_reply":
		if !group {
			return "bulk mail"
		}
	case "list":
		if !group {
			return "list mail"
		}
	}
	if !group && (h.Get("List-Unsubscribe") != "" || h.Get("List-Id") != "") {
		return "list mail"
	}
	return ""
}
