// Package answers carries what people say back to the product that asked.
// A reply to a notice, by mail or in a chat, goes to its producer with the
// reply token the notice came with; mail to an address a product registered
// goes to that product. An answer is a row before it is handed on, and is
// tried again until the product takes it or three days have passed. What an
// answer means is the product's to decide: this package reads no meaning in
// it and gives it no authority.
package answers

import (
	"context"
	"crypto/sha256"
	"encoding/base32"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	netmail "net/mail"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/orchard-suite/dispatch/internal/annals"
	"github.com/orchard-suite/dispatch/internal/incident"
	"github.com/orchard-suite/dispatch/internal/mail"
	"github.com/orchard-suite/dispatch/internal/notice"
	"github.com/orchard-suite/dispatch/internal/seal"
	"github.com/orchard-suite/dispatch/internal/store"
)

// Machine is the actor name for what dispatch decides itself.
const Machine = "dispatch"

const (
	readEvery = 30 * time.Second
	handEvery = 5 * time.Second
	batch     = 25
	// keepFor is how long an answer that waits for nothing is kept, which is
	// how long its product can read its files.
	keepFor = 30 * 24 * time.Hour
)

// Config is what the carrier is made of.
type Config struct {
	Store *store.Store
	Seal  *seal.Sealer
	// Doors are the products that take answers, called as App.
	Doors []Door
	App   App
	// Inbox is read for mail that answers; nil reads none. From is the
	// address notices are sent from, which a reply address is made of.
	Inbox mail.Inbox
	From  string
	Log   *slog.Logger
	// Annals is told each decision, and Count each outcome by medium.
	Annals *annals.Poster
	Count  func(ctx context.Context, source, outcome string)
	// Tell sends dispatch's own notice to a person whose answer did not
	// arrive.
	Tell func(ctx context.Context, e notice.Event) error
}

// Carrier carries answers back.
type Carrier struct {
	Config
	doors *doors
	wake  chan struct{}
	// Now is replaced in tests.
	Now func() time.Time
}

// New makes a carrier.
func New(cfg Config) (*Carrier, error) {
	d, err := newDoors(cfg.App, cfg.Doors)
	if err != nil {
		return nil, err
	}
	if cfg.Inbox != nil && !cfg.Seal.Keeps() {
		return nil, errors.New("reading mail needs SECRET_KEY, which signs the addresses people reply to")
	}
	return &Carrier{Config: cfg, doors: d, wake: make(chan struct{}, 1), Now: time.Now}, nil
}

// UseClient calls doors with c, for a test against its own server.
func (c *Carrier) UseClient(client *http.Client) {
	c.doors.client = client
	for _, d := range c.doors.by {
		d.sign.UseClient(client)
	}
}

// Takes says whether a producer has a door for answers.
func (c *Carrier) Takes(producer string) bool {
	_, ok := c.doors.by[producer]
	return ok
}

// ReadsMail says whether mail comes back.
func (c *Carrier) ReadsMail() bool { return c.Inbox != nil }

// code is the part of a reply address that names one message, signed with
// the desk's key so that no other address is taken for one.
var code = regexp.MustCompile(`\br([0-9a-z]{1,13})-([a-z2-7]{20})\b`)

func (c *Carrier) codeOf(messageID int64) (string, error) {
	id := strconv.FormatInt(messageID, 36)
	sum, err := c.Seal.Sign("reply address\x00" + id)
	if err != nil {
		return "", err
	}
	return "r" + id + "-" + strings.ToLower(base32.StdEncoding.EncodeToString(sum[:13]))[:20], nil
}

// ReplyTo is the address a reply to one message goes to, and that message's
// Message-ID. The address is to, one its producer registered, or the desk's
// own when to is empty, with the message's code after a plus: the code is
// what finds the message again, whatever Message-ID the letter went out with.
func (c *Carrier) ReplyTo(messageID int64, to string) (address, id string) {
	key, err := c.codeOf(messageID)
	own := strings.LastIndex(c.From, "@")
	if err != nil || own < 0 {
		return "", ""
	}
	at := strings.LastIndex(to, "@")
	if at < 0 {
		to, at = c.From, own
	}
	return to[:at] + "+" + key + to[at:], key + c.From[own:]
}

// answers finds the message that mail answers, by the code in the address
// it was sent to or in the Message-ID it replies to. Never by its subject,
// which anyone can write.
func (c *Carrier) answers(h netmail.Header, to []string) (int64, bool) {
	places := append(append([]string{}, to...), h["In-Reply-To"]...)
	places = append(places, h["References"]...)
	for _, place := range places {
		for _, m := range code.FindAllStringSubmatch(strings.ToLower(place), -1) {
			id, err := strconv.ParseInt(m[1], 36, 64)
			if err != nil {
				continue
			}
			if key, err := c.codeOf(id); err == nil && key == m[0] {
				return id, true
			}
		}
	}
	return 0, false
}

// Run reads the inbox and hands answers on until ctx ends.
func (c *Carrier) Run(ctx context.Context) {
	if c.Inbox != nil {
		go c.every(ctx, readEvery, nil, c.ReadMail)
	}
	go c.every(ctx, time.Hour, nil, c.forget)
	c.every(ctx, handEvery, c.wake, c.HandDue)
}

func (c *Carrier) every(ctx context.Context, wait time.Duration, wake <-chan struct{}, do func(context.Context)) {
	t := time.NewTicker(wait)
	defer t.Stop()
	for {
		do(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-wake:
		}
	}
}

func (c *Carrier) forget(ctx context.Context) {
	n, err := c.Store.ForgetAnswers(ctx, c.Now().Add(-keepFor))
	if err != nil {
		c.Log.ErrorContext(ctx, "old answers not forgotten", "error", err)
	} else if n > 0 {
		c.Log.InfoContext(ctx, "old answers forgotten", "answers", n)
	}
}

// ReadMail takes in what came to the inbox since it was last read.
func (c *Carrier) ReadMail(ctx context.Context) {
	name := c.Inbox.Kind() + ":" + c.From
	cursor, err := c.Store.InboxCursor(ctx, name)
	if err != nil {
		c.Log.ErrorContext(ctx, "inbox cursor not read", "error", err)
		return
	}
	next, err := c.Inbox.Read(ctx, cursor, func(it mail.Item) error { return c.take(ctx, it) })
	if err != nil && ctx.Err() == nil {
		c.Log.ErrorContext(ctx, "inbox not read", "inbox", c.Inbox.Kind(), "error", err)
	}
	if next != cursor {
		if err := c.Store.SaveInboxCursor(ctx, name, next); err != nil {
			c.Log.ErrorContext(ctx, "inbox cursor not saved", "error", err)
		}
	}
}

// take reads one message, when it is dispatch's to read: a reply to a
// notice, or mail to a registered address. Any other mail is left alone,
// and only its headers were seen. An error means it is read again.
func (c *Carrier) take(ctx context.Context, it mail.Item) error {
	to := mail.Recipients(it.Header)
	var found []notice.Answer
	if id, ok := c.answers(it.Header, to); ok {
		a := notice.Answer{Kind: notice.ReplyAnswer}
		m, err := c.Store.Message(ctx, id)
		switch {
		case errors.Is(err, store.ErrNotFound):
		case err != nil:
			return err
		default:
			e, err := c.Store.Event(ctx, m.EventID)
			if err != nil {
				return err
			}
			a.Producer, a.EventID, a.Person = e.Producer, m.EventID, m.Person
		}
		found = append(found, a)
	} else {
		seen := map[string]bool{}
		for _, address := range to {
			producer, err := c.Store.AddressProducer(ctx, address)
			if errors.Is(err, store.ErrNotFound) || producer != "" && seen[producer] {
				continue
			}
			if err != nil {
				return err
			}
			seen[producer] = true
			found = append(found, notice.Answer{Kind: notice.MailAnswer, Producer: producer, Address: address})
		}
	}
	if len(found) == 0 {
		return nil
	}
	ref := short(it.ID)
	if why := mail.Machine(it.Header); why != "" {
		c.drop(ctx, ref, why, found)
		return nil
	}
	from, err := mail.From(it.Header)
	if err != nil {
		c.drop(ctx, ref, "no one sender", found)
		return nil
	}
	vouched := c.Inbox.Vouched(it.Header, from)
	raw, err := it.Raw(ctx)
	if err != nil && !errors.Is(err, mail.ErrTooLarge) {
		return err
	}
	var words mail.Words
	if err == nil {
		words, err = mail.Read(raw, found[0].Kind == notice.ReplyAnswer)
	}
	thread, files := mail.ThreadOf(it.Header), words.Files
	if err == nil && len(thread.Answers) > 0 {
		var said mail.Words
		if said, err = mail.Read(raw, true); err == nil {
			thread.Text, files = said.Text, mail.MarkQuoted(words, said)
		}
	}
	for _, a := range found {
		a.ID, a.Medium, a.Sender, a.Vouched, a.At = idOf(it.ID, a.Producer), notice.Email, from, vouched, c.Now()
		a.Text, a.Files = words.Text, words.Files
		if a.Kind == notice.MailAnswer {
			a.Subject, a.Thread, a.Files = words.Subject, thread, files
		}
		why, reason := "", ""
		switch {
		case errors.Is(err, mail.ErrTooLarge):
			why, reason = "too large", "It is larger than Dispatch can pass on."
		case err != nil:
			why, reason = "unreadable", "Dispatch could not read it."
		case a.Producer == "":
			why, reason = "notice forgotten", "The message it answers is too old to answer."
		case !c.Takes(a.Producer):
			why, reason = "no door", notice.Called(a.Producer)+" does not take answers here any more."
		case strings.TrimSpace(a.Text) == "" && len(a.Files) == 0 && a.Subject == "":
			why, reason = "no words", "Dispatch found no new words in it."
		}
		if why != "" {
			c.drop(ctx, ref, why, []notice.Answer{a})
			c.sorry(ctx, a, reason)
			continue
		}
		if _, err := c.keep(ctx, a); err != nil {
			return err
		}
	}
	return nil
}

// Chat hands on what someone typed under a notice in a chat, and says what
// came of it. The chat's own service vouched for who they are. origin names
// this one sending of it, so the same one sent twice is handed on once.
func (c *Carrier) Chat(ctx context.Context, medium notice.Medium, e notice.Event, person, origin, text string) (string, error) {
	who := notice.Called(e.Producer)
	text = strings.TrimSpace(strings.ToValidUTF8(text, ""))
	switch {
	case !e.Answers || !c.Takes(e.Producer):
		return "This message takes no answers.", nil
	case text == "":
		return "There were no words to send.", nil
	}
	a := notice.Answer{ID: idOf(string(medium)+":"+origin, e.Producer), Kind: notice.ReplyAnswer, Producer: e.Producer, Medium: medium, EventID: e.ID,
		Sender: person, Vouched: true, Text: text, At: c.Now()}
	// This attempt is made here, while they wait: the hander takes it up
	// only if this one ends without an outcome.
	a.NextAt = a.At.Add(time.Minute)
	fresh, err := c.keep(ctx, a)
	if err != nil {
		return "", err
	}
	if fresh {
		if a, err = c.hand(ctx, a); err != nil {
			return "", err
		}
	} else if a, err = c.Store.Answer(ctx, a.ID); err != nil {
		return "", err
	}
	switch a.State {
	case notice.Sent:
		return "Sent to " + who + ".", nil
	case notice.Failed:
		return who + " did not take your answer.", nil
	}
	return "I have your answer, but " + who + " is not taking it right now. I will keep trying.", nil
}

// keep stores an answer, once, and says it was heard.
func (c *Carrier) keep(ctx context.Context, a notice.Answer) (bool, error) {
	if a.NextAt.IsZero() {
		a.NextAt = a.At
	}
	fresh, err := c.Store.AddAnswer(ctx, a)
	if err != nil || !fresh {
		return false, err
	}
	c.Log.InfoContext(ctx, "answer taken", "answer", a.ID, "kind", a.Kind, "medium", a.Medium, "producer", a.Producer, "event", a.EventID, "vouched", a.Vouched, "files", len(a.Files))
	by := incident.System(string(a.Medium))
	if a.Vouched {
		by = incident.Person(a.Sender)
	}
	c.Annals.Decide(ctx, annals.Decision{Verb: "answer.take", Kind: "answer", ID: a.ID, By: by, Key: "answer:" + a.ID + ":take", At: a.At,
		Labels: map[string]string{"producer": a.Producer, "kind": string(a.Kind), "medium": string(a.Medium), "vouched": strconv.FormatBool(a.Vouched), "files": strconv.Itoa(len(a.Files))}})
	select {
	case c.wake <- struct{}{}:
	default:
	}
	return true, nil
}

// drop says mail that was dispatch's to read goes to nobody, and why.
func (c *Carrier) drop(ctx context.Context, ref, why string, found []notice.Answer) {
	for _, a := range found {
		c.count(ctx, notice.Email, "dropped")
		c.Log.InfoContext(ctx, "mail dropped", "mail", ref, "kind", a.Kind, "producer", a.Producer, "reason", why)
		c.Annals.Decide(ctx, annals.Decision{Verb: "answer.drop", Kind: "answer", ID: ref, By: incident.System(Machine), Key: "answer:" + ref + ":" + a.Producer + ":drop", At: c.Now(),
			Labels: map[string]string{"producer": a.Producer, "kind": string(a.Kind), "medium": string(notice.Email), "reason": why}})
	}
}

// sorry tells a person their answer did not arrive. A sender nobody vouched
// for is told nothing: the address may be someone else's.
func (c *Carrier) sorry(ctx context.Context, a notice.Answer, reason string) {
	if !a.Vouched {
		c.Log.InfoContext(ctx, "sender not told their answer did not arrive", "answer", a.ID, "reason", "nobody vouched for the sender")
		return
	}
	if c.Tell == nil {
		return
	}
	title := "Your answer did not arrive"
	if a.Producer != "" {
		title = "Your answer did not reach " + notice.Called(a.Producer)
	}
	if err := c.Tell(ctx, notice.Event{Producer: Machine, Kind: "answer.undelivered", Key: "answer:" + a.ID, Title: title, Text: reason,
		To: []notice.Target{{Person: a.Sender}}, Weight: notice.WeightNotify, At: c.Now()}); err != nil {
		c.Log.ErrorContext(ctx, "sender not told their answer did not arrive", "answer", a.ID, "error", err)
	}
}

// HandDue makes one attempt at every answer whose time has come.
func (c *Carrier) HandDue(ctx context.Context) {
	for {
		due, err := c.Store.DueAnswers(ctx, c.Now(), batch)
		if err != nil {
			c.Log.ErrorContext(ctx, "due answers not read", "error", err)
			return
		}
		for _, a := range due {
			a, err := c.hand(ctx, a)
			if err != nil {
				c.Log.ErrorContext(ctx, "answer outcome not saved", "answer", a.ID, "error", err)
				return
			}
			if a.State == notice.Failed {
				c.sorry(ctx, a, notice.Called(a.Producer)+" did not take it. Write to them another way.")
			}
		}
		if len(due) < batch || ctx.Err() != nil {
			return
		}
	}
}

// hand makes one attempt at handing an answer to its product, and writes
// what came of it.
func (c *Carrier) hand(ctx context.Context, a notice.Answer) (notice.Answer, error) {
	status, err := c.attempt(ctx, a)
	now := c.Now()
	a.Attempts++
	a.Status = status
	outcome := "handed"
	if err == nil {
		a.State, a.SentAt, a.LastError = notice.Sent, &now, ""
		c.Log.InfoContext(ctx, "answer handed on", "answer", a.ID, "producer", a.Producer, "status", status, "attempt", a.Attempts)
	} else {
		a.LastError = err.Error()
		next, again := notice.AnswerWait(a.Attempts, a.At, now)
		if again && !refused(status) {
			outcome, a.State, a.NextAt = "retry", notice.Pending, next
			c.Log.WarnContext(ctx, "answer not handed on, trying again", "answer", a.ID, "producer", a.Producer, "status", status, "attempt", a.Attempts, "next", next, "error", err)
		} else {
			outcome, a.State = "failed", notice.Failed
			c.Log.ErrorContext(ctx, "answer given up", "answer", a.ID, "producer", a.Producer, "status", status, "attempt", a.Attempts, "error", err)
			c.Annals.Decide(ctx, annals.Decision{Verb: "answer.give_up", Kind: "answer", ID: a.ID, By: incident.System(Machine), Key: "answer:" + a.ID + ":give_up", At: now,
				Labels: map[string]string{"producer": a.Producer, "medium": string(a.Medium), "status": strconv.Itoa(status)}, Outcome: "failed", Reason: a.LastError})
		}
	}
	c.count(ctx, a.Medium, outcome)
	return a, c.Store.SaveAnswer(ctx, a)
}

func (c *Carrier) attempt(ctx context.Context, a notice.Answer) (int, error) {
	to, ok := c.doors.by[a.Producer]
	if !ok {
		return 0, fmt.Errorf("%s has no door for answers here", a.Producer)
	}
	var e notice.Event
	token := ""
	if a.Kind == notice.ReplyAnswer {
		var err error
		if e, err = c.Store.Event(ctx, a.EventID); err != nil {
			return 0, fmt.Errorf("the notice it answers: %w", err)
		}
		sealed, err := c.Store.ReplyToken(ctx, a.EventID)
		if err != nil {
			return 0, fmt.Errorf("the notice's reply token: %w", err)
		}
		if token, err = c.Seal.Open(sealed); err != nil {
			return 0, fmt.Errorf("the notice's reply token: %w", err)
		}
	}
	ev, err := c.doors.event(a, e, token)
	if err != nil {
		return 0, err
	}
	return c.doors.hand(ctx, to, ev)
}

func (c *Carrier) count(ctx context.Context, medium notice.Medium, outcome string) {
	if c.Count != nil {
		c.Count(ctx, string(medium), outcome)
	}
}

// idOf names an answer by where it came from and whose it is.
func idOf(origin, producer string) string {
	sum := sha256.Sum256([]byte(origin + "\x00" + producer))
	return hex.EncodeToString(sum[:16])
}

// short names one message in the logs without its mail service's own id.
func short(id string) string { return idOf(id, "") }
