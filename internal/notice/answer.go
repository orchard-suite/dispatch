package notice

import (
	"fmt"
	"strings"
	"time"
)

// MaxReplyToken is the most characters an event's reply token holds.
const MaxReplyToken = 2000

// MaxAddresses is the most addresses one producer registers.
const MaxAddresses = 100

// Reply is what a producer gives an event so the answers to it come back:
// its own word for what is answered, handed back with each answer and never
// read here.
type Reply struct {
	Token string `json:"token"`
	// Address is where its mail is answered: one of the addresses the
	// producer registered. "" is the desk's own.
	Address string `json:"address,omitempty"`
}

// AnswerKind says what an answer is.
type AnswerKind string

const (
	// ReplyAnswer answers a notice, by mail or in a chat.
	ReplyAnswer AnswerKind = "reply"
	// MailAnswer is mail to an address a product registered.
	MailAnswer AnswerKind = "mail"
)

// Answer is words a person sent back, on their way to one product. Sender
// is the address they came from, and Vouched whether the service that
// carried them vouched for it: an answer nobody vouched for is from anyone.
type Answer struct {
	// ID is the same for the same words to the same product, however often
	// they are read.
	ID       string
	Kind     AnswerKind
	Producer string
	// Medium is what it came by: email, teams, or discord.
	Medium Medium
	// EventID is the notice a reply answers, and Person who was told it: ""
	// for a notice in a channel.
	EventID int64
	Person  string
	// Address is the registered address mail came to, and Subject its line.
	Address string
	Subject string
	Sender  string
	Vouched bool
	Text    string
	Files   []File
	// Thread is where mail stands in its conversation; nil for any other
	// answer.
	Thread   *Conversation
	At       time.Time
	State    DeliveryState
	Attempts int
	NextAt   time.Time
	Status   int
	// LastError is why the last attempt failed.
	LastError string
	SentAt    *time.Time
}

// Conversation names one mail and the earlier ones it answers, as its headers do,
// so a product can put an answer to a mail it holds beside that mail.
type Conversation struct {
	// ID is the mail's own Message-ID, "" when it has none.
	ID string `json:"id,omitempty"`
	// Answers are the Message-IDs it answers, the nearest first.
	Answers []string `json:"answers"`
	// Text is the mail's new words alone, with what it quotes taken out: for
	// a mail that answers another.
	Text string `json:"text,omitempty"`
}

// File is one file sent with an answer.
type File struct {
	Name   string `json:"name"`
	Type   string `json:"type"`
	Size   int    `json:"size"`
	SHA256 string `json:"sha256"`
	// Quoted is a picture that sat in the words a mail quotes, and is not
	// new.
	Quoted bool   `json:"quoted,omitempty"`
	Data   []byte `json:"-"`
}

// AnswerWait is how long an answer waits after its attempt-th try failed: a
// delivery's waits, then every hour. A person's words are worth more tries
// than a notice, so they run for three days from when they came.
func AnswerWait(attempt int, came, now time.Time) (time.Time, bool) {
	wait := time.Hour
	if attempt >= 1 && attempt <= len(Waits) {
		wait = Waits[attempt-1]
	}
	next := now.Add(wait)
	return next, next.Before(came.Add(72 * time.Hour))
}

// NormalAddresses checks the addresses a producer registers, each once and
// in lower case.
func NormalAddresses(addresses []string) ([]string, error) {
	if len(addresses) > MaxAddresses {
		return nil, fmt.Errorf("%w: at most %d addresses", ErrInvalid, MaxAddresses)
	}
	seen := map[string]bool{}
	out := make([]string, 0, len(addresses))
	for _, a := range addresses {
		n, err := NormalEmail(a)
		if err != nil {
			return nil, err
		}
		if !seen[n] {
			seen[n] = true
			out = append(out, n)
		}
	}
	return out, nil
}

// Called is a producer's name as a sentence says it.
func Called(producer string) string {
	if producer == "" {
		return producer
	}
	return strings.ToUpper(producer[:1]) + producer[1:]
}
