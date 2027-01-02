package answers_test

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/orchard-suite/dispatch/internal/answers"
	"github.com/orchard-suite/dispatch/internal/answers/answerstest"
	"github.com/orchard-suite/dispatch/internal/mail"
	"github.com/orchard-suite/dispatch/internal/mail/mailtest"
	"github.com/orchard-suite/dispatch/internal/notice"
	"github.com/orchard-suite/dispatch/internal/outbox"
	"github.com/orchard-suite/dispatch/internal/seal"
	"github.com/orchard-suite/dispatch/internal/store"
)

const (
	desk  = "desk@example.com"
	ada   = "ada@example.com"
	pass  = "Authentication-Results: mx.example.com; dmarc=pass header.from=example.com"
	token = "request-7:secret-word"
)

// letters keeps every letter sent, and to whom.
type letters struct {
	mu   sync.Mutex
	to   []string
	sent []notice.Letter
}

func (l *letters) Kind() string { return "fake" }

func (l *letters) Send(_ context.Context, to string, x notice.Letter) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.to, l.sent = append(l.to, to), append(l.sent, x)
	return 202, nil
}

type world struct {
	t       *testing.T
	st      *store.Store
	box     *mailtest.Inbox
	product *answerstest.Product
	out     *outbox.Outbox
	letters *letters
	c       *answers.Carrier
	now     time.Time
	counts  map[string]int
	log     *strings.Builder
}

func start(t *testing.T) *world {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "d.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	sealer, err := seal.New("test key")
	if err != nil {
		t.Fatal(err)
	}
	w := &world{t: t, st: st, box: mailtest.New(t), product: answerstest.New(t), letters: &letters{}, now: time.Now(), counts: map[string]int{}, log: &strings.Builder{}}
	inbox, err := mail.NewIMAP(w.box.URL, "mx.example.com")
	if err != nil {
		t.Fatal(err)
	}
	inbox.TLS = w.box.TLS
	log := slog.New(slog.NewTextHandler(w.log, nil))
	w.out = outbox.New(st, sealer, nil, log, func(context.Context, string) {})
	w.out.UseMail(w.letters)
	w.c, err = answers.New(answers.Config{Store: st, Seal: sealer, Doors: []answers.Door{w.product.Door("beacon")}, App: w.product.App, Inbox: inbox, From: desk, Log: log,
		Count: func(_ context.Context, source, outcome string) { w.counts[source+" "+outcome]++ },
		Tell: func(ctx context.Context, e notice.Event) error {
			_, err := w.out.Accept(ctx, e)
			return err
		}})
	if err != nil {
		t.Fatal(err)
	}
	w.c.Now = func() time.Time { return w.now }
	w.out.UseAnswers(outbox.Answering{Takes: w.c.Takes, ReplyTo: w.c.ReplyTo})
	w.c.ReadMail(t.Context())
	return w
}

// tell sends ada a notice that can be answered, and is its letter.
func (w *world) tell(key string) notice.Letter {
	w.t.Helper()
	got, err := w.out.Accept(w.t.Context(), notice.Event{Producer: "beacon", Kind: "request.answered", Key: key, Title: "Your request has an answer", To: []notice.Target{{Person: ada}}, Reply: &notice.Reply{Token: token}})
	if err != nil || got.Event.Reply != nil {
		w.t.Fatalf("%+v, %v", got, err)
	}
	w.out.SendDue(w.t.Context())
	return w.last()
}

func (w *world) last() notice.Letter {
	w.t.Helper()
	if len(w.letters.sent) == 0 {
		w.t.Fatal("no letter was sent")
	}
	return w.letters.sent[len(w.letters.sent)-1]
}

// come delivers one mail and has it read and handed on.
func (w *world) come(lines ...string) {
	w.t.Helper()
	w.box.Deliver(lines...)
	w.c.ReadMail(w.t.Context())
	w.c.HandDue(w.t.Context())
}

func (w *world) got() []answerstest.Answer {
	got, _ := w.product.Got()
	return got
}

func TestAReplyByMailComesBackWithItsToken(t *testing.T) {
	w := start(t)
	l := w.tell("request-7")
	if !strings.HasPrefix(l.ReplyTo, "desk+r") || !strings.HasSuffix(l.ReplyTo, "@example.com") || !strings.Contains(l.Text, "Reply to this mail") {
		t.Fatalf("the letter says nothing of replying: %q %s", l.ReplyTo, l.Text)
	}
	if strings.Contains(l.HTML+l.Text+l.ReplyTo+l.ID, "secret-word") {
		t.Fatal("the letter shows the product's token")
	}
	w.come(pass, "From: Ada <"+ada+">", "To: "+l.ReplyTo, "Subject: a line of my own", "", "Yes, Tuesday.", "", "On Tue, Dec 1, 2026, Dispatch wrote:", "> Which day?")
	got := w.got()
	if len(got) != 1 {
		t.Fatalf("the product got %d answers; log: %s", len(got), w.log)
	}
	a := got[0]
	if a.Type != answers.ReplyReceived || a.Source != "app:dispatch-app" || a.Data.Token != token || a.Data.Text != "Yes, Tuesday." || a.Data.From != ada || !a.Data.Vouched || a.Data.Medium != "email" ||
		a.Data.Notice == nil || a.Data.Notice.Key != "request-7" || a.Data.Notice.Person != ada {
		t.Errorf("%+v", a)
	}

	// A mail client that drops the address still names the message.
	w.come(pass, "From: "+ada, "To: "+desk, "In-Reply-To: <"+l.ID+">", "", "And Wednesday.")
	if got = w.got(); len(got) != 2 || got[1].Data.Token != token {
		t.Errorf("by its Message-ID: %+v", got)
	}
	// Someone the notice was passed on to is said as themselves, unvouched.
	w.come("From: eve@example.com", "To: "+l.ReplyTo, "", "Do it.")
	if got = w.got(); len(got) != 3 || got[2].Data.Vouched || got[2].Data.From != "eve@example.com" || got[2].Data.Notice.Person != ada {
		t.Errorf("a stranger: %+v", got)
	}
	if strings.Contains(w.log.String(), "secret-word") || strings.Contains(w.log.String(), "Tuesday") {
		t.Error("the log holds the token or the words")
	}
}

func TestAReplyGoesToTheAddressItsProductNamedAndStillFindsItsNotice(t *testing.T) {
	w := start(t)
	ask := func(key, address string) notice.Letter {
		t.Helper()
		if _, err := w.out.Accept(t.Context(), notice.Event{Producer: "beacon", Kind: "request.answered", Key: key, Title: "Your request has an answer", To: []notice.Target{{Person: ada}}, Reply: &notice.Reply{Token: token, Address: address}}); err != nil {
			t.Fatal(err)
		}
		w.out.SendDue(t.Context())
		return w.last()
	}
	// An address nobody registered would lose the answer, so the desk's own takes it.
	if l := ask("k1", "help@example.com"); !strings.HasPrefix(l.ReplyTo, "desk+r") {
		t.Errorf("answered at %q", l.ReplyTo)
	}
	if err := w.st.RegisterAddresses(t.Context(), "beacon", []string{"help@example.com"}, w.now); err != nil {
		t.Fatal(err)
	}
	l := ask("k2", "Help@example.com")
	if !strings.HasPrefix(l.ReplyTo, "help+r") || !strings.HasSuffix(l.ReplyTo, "@example.com") {
		t.Fatalf("answered at %q", l.ReplyTo)
	}
	w.come(pass, "From: "+ada, "To: "+l.ReplyTo, "", "Yes.")
	if got := w.got(); len(got) != 1 || got[0].Type != answers.ReplyReceived || got[0].Data.Token != token || got[0].Data.Notice.Key != "k2" {
		t.Errorf("%+v", got)
	}
}

func TestAReplyIsNeverMatchedByItsSubjectOrAMadeUpCode(t *testing.T) {
	w := start(t)
	l := w.tell("request-7")
	forged := strings.Replace(l.ReplyTo, "desk+r1-", "desk+r2-", 1)
	if forged == l.ReplyTo {
		t.Fatalf("the address is not as this test reads it: %s", l.ReplyTo)
	}
	for _, to := range []string{desk, forged, "desk+r1-" + strings.Repeat("a", 20) + "@example.com"} {
		w.come(pass, "From: "+ada, "To: "+to, "Subject: Re: "+l.Subject, "", "Yes.")
	}
	if got := w.got(); len(got) != 0 {
		t.Errorf("handed on: %+v", got)
	}
}

func TestMailToARegisteredAddressReachesItsProductWithItsFiles(t *testing.T) {
	w := start(t)
	if err := w.st.RegisterAddresses(t.Context(), "beacon", []string{"help@example.com"}, w.now); err != nil {
		t.Fatal(err)
	}
	w.come(pass, "From: "+ada, "To: Help <Help@example.com>", "Subject: The printer is jammed", "MIME-Version: 1.0", `Content-Type: multipart/mixed; boundary="m"`, "",
		"--m", "Content-Type: text/plain", "", "It is on floor two.",
		"--m", "Content-Type: text/plain", `Content-Disposition: attachment; filename="log.txt"`, "", "paper out", "--m--", "")
	got := w.got()
	if len(got) != 1 {
		t.Fatalf("%d answers; log: %s", len(got), w.log)
	}
	d := got[0].Data
	if got[0].Type != answers.MailReceived || d.Token != "" || d.Notice != nil || d.Address != "help@example.com" || d.Subject != "The printer is jammed" || d.Text != "It is on floor two." || !d.Vouched || len(d.Files) != 1 {
		t.Fatalf("%+v", got[0])
	}
	if want := "/v1/answers/" + got[0].ID + "/files/0"; d.Files[0].Path != want || d.Files[0].Name != "log.txt" {
		t.Errorf("file %+v, want %s", d.Files[0], want)
	}
	f, err := w.st.AnswerFile(t.Context(), "beacon", got[0].ID, 0)
	if err != nil || !strings.HasPrefix(string(f.Data), "paper out") {
		t.Errorf("%q, %v", f.Data, err)
	}
	// Mail to nobody's address is a person's own, and leaves no trace.
	w.log.Reset()
	w.come(pass, "From: "+ada, "To: "+desk, "Subject: lunch", "", "Noon?")
	if len(w.got()) != 1 || w.log.Len() != 0 {
		t.Errorf("other mail was taken up: %s", w.log)
	}
}

func TestMailThatAnswersMailSaysWhichAndItsNewWordsAlone(t *testing.T) {
	w := start(t)
	if err := w.st.RegisterAddresses(t.Context(), "beacon", []string{"help@example.com"}, w.now); err != nil {
		t.Fatal(err)
	}
	w.come(pass, "From: "+ada, "To: help@example.com", "Message-ID: <first@example.com>", "Subject: The printer is jammed", "", "It is on floor two.")
	w.come(pass, "From: "+ada, "To: help@example.com", "Message-ID: <third@example.com>", "In-Reply-To: <second@example.com>", "References: <first@example.com>", " <second@example.com>", "Subject: Re: The printer is jammed",
		"MIME-Version: 1.0", `Content-Type: multipart/related; boundary="m"`, "",
		"--m", "Content-Type: text/html", "", `<p>It works now. <img src="cid:new"></p><blockquote type="cite"><p>It is on floor two.</p><img src="cid:old"></blockquote>`,
		"--m", "Content-Type: image/png", "Content-Id: <new>", `Content-Disposition: inline; filename="new.png"`, "", "new",
		"--m", "Content-Type: image/png", "Content-Id: <old>", `Content-Disposition: inline; filename="old.png"`, "", "old", "--m--", "")
	got := w.got()
	if len(got) != 2 {
		t.Fatalf("%d answers; log: %s", len(got), w.log)
	}
	if first := got[0].Data.Thread; first == nil || first.ID != "<first@example.com>" || len(first.Answers) != 0 || first.Text != "" {
		t.Errorf("mail that answers none: %+v", first)
	}
	d := got[1].Data
	if d.Thread == nil || d.Thread.ID != "<third@example.com>" || fmt.Sprint(d.Thread.Answers) != "[<second@example.com> <first@example.com>]" || d.Thread.Text != "It works now." || !strings.Contains(d.Text, "floor two") {
		t.Errorf("%+v, %+v", d.Thread, d)
	}
	if len(d.Files) != 2 || d.Files[0].Quoted || !d.Files[1].Quoted {
		t.Errorf("files %+v", d.Files)
	}
}

func TestMachineMailIsDroppedAndNobodyIsTold(t *testing.T) {
	w := start(t)
	l := w.tell("request-7")
	before := len(w.letters.sent)
	for _, mark := range []string{"Auto-Submitted: auto-replied", mail.OwnHeader + ": notice", "Precedence: bulk", "Return-Path: <>"} {
		w.come(pass, mark, "From: "+ada, "To: "+l.ReplyTo, "", "I am away.")
	}
	w.out.SendDue(t.Context())
	if _, tries := w.product.Got(); tries != 0 || len(w.letters.sent) != before || w.counts["email dropped"] != 4 {
		t.Errorf("%d tries, %d letters, %v", tries, len(w.letters.sent)-before, w.counts)
	}
}

func TestOnlyAVouchedSenderHearsTheirAnswerFailed(t *testing.T) {
	w := start(t)
	l := w.tell("request-7")
	w.product.Answers(http.StatusUnprocessableEntity)
	before := len(w.letters.sent)
	w.come("From: "+ada, "To: "+l.ReplyTo, "", "Yes.")
	w.come("From: "+ada, "To: "+l.ReplyTo, "", "> only quoted")
	w.come(strings.Replace(pass, "pass", "fail", 1), "From: "+ada, "To: "+l.ReplyTo, "", "Yes.")
	w.out.SendDue(t.Context())
	if len(w.letters.sent) != before {
		t.Fatalf("a sender nobody vouched for was answered: %+v", w.last())
	}
	w.come(pass, "From: "+ada, "To: "+l.ReplyTo, "", "Yes.")
	w.out.SendDue(t.Context())
	if len(w.letters.sent) != before+1 || !strings.Contains(w.last().Subject, "did not reach Beacon") || w.last().ReplyTo != "" {
		t.Errorf("a vouched sender: %d letters; log: %s", len(w.letters.sent)-before, w.log)
	}
	if w.counts["email failed"] != 3 {
		t.Errorf("%v", w.counts)
	}
}

func TestAnAnswerIsTriedUntilItsProductTakesItAndNeverTwice(t *testing.T) {
	w := start(t)
	l := w.tell("request-7")
	w.product.Answers(http.StatusServiceUnavailable)
	w.come(pass, "From: "+ada, "To: "+l.ReplyTo, "", "Yes.")
	if len(w.got()) != 0 || w.counts["email retry"] != 1 {
		t.Fatalf("%v", w.counts)
	}
	w.product.Answers(http.StatusAccepted)
	w.now = w.now.Add(2 * time.Hour)
	w.c.HandDue(t.Context())
	w.now = w.now.Add(2 * time.Hour)
	w.c.HandDue(t.Context())
	// The inbox is read again from the start, as after a lost cursor.
	cursor, err := w.st.InboxCursor(t.Context(), "imap:"+desk)
	if err != nil || cursor == "" {
		t.Fatalf("cursor %q, %v", cursor, err)
	}
	if err := w.st.SaveInboxCursor(t.Context(), "imap:"+desk, strings.Replace(cursor, `"last":1`, `"last":0`, 1)); err != nil {
		t.Fatal(err)
	}
	w.c.ReadMail(t.Context())
	w.c.HandDue(t.Context())
	if got, tries := w.product.Got(); len(got) != 1 || tries != 2 {
		t.Errorf("taken %d times in %d tries", len(got), tries)
	}

	// Three days of refusals end it, and the sender hears.
	w.product.Answers(http.StatusServiceUnavailable)
	w.come(pass, "From: "+ada, "To: "+l.ReplyTo, "", "Still yes.")
	for range 100 {
		w.now = w.now.Add(time.Hour)
		w.c.HandDue(t.Context())
	}
	w.out.SendDue(t.Context())
	if w.counts["email failed"] != 1 || !strings.Contains(w.last().Subject, "did not reach Beacon") {
		t.Errorf("%v, %s\n%s", w.counts, w.last().Subject, w.log)
	}
}

func TestAChatAnswerIsHandedOnWhileThePersonWaits(t *testing.T) {
	w := start(t)
	w.tell("request-7")
	e, err := w.st.Event(t.Context(), 1)
	if err != nil {
		t.Fatal(err)
	}
	for i, want := range []string{"Sent to Beacon.", "Sent to Beacon."} {
		if said, err := w.c.Chat(t.Context(), notice.TeamsChat, e, ada, "press-1", " Yes. "); err != nil || said != want {
			t.Errorf("press %d: %q, %v", i, said, err)
		}
	}
	got := w.got()
	if len(got) != 1 || got[0].Data.Token != token || got[0].Data.Text != "Yes." || got[0].Data.Medium != "teams" || !got[0].Data.Vouched {
		t.Fatalf("%+v", got)
	}
	w.product.Answers(http.StatusForbidden)
	if said, _ := w.c.Chat(t.Context(), notice.Discord, e, ada, "press-2", "No."); !strings.Contains(said, "keep trying") {
		t.Errorf("a product away: %q", said)
	}
	w.product.Answers(http.StatusGone)
	if said, _ := w.c.Chat(t.Context(), notice.Discord, e, ada, "press-3", "No."); !strings.Contains(said, "did not take") {
		t.Errorf("a refusal: %q", said)
	}
}

func TestDoorsAreReadFromOneLine(t *testing.T) {
	got, err := answers.ParseDoors(" beacon=https://beacon.example.com/api/v1/events|api://beacon/.default, lantern=http://lantern/events|api://lantern/.default ")
	if err != nil || fmt.Sprint(got) != "[{beacon https://beacon.example.com/api/v1/events api://beacon/.default} {lantern http://lantern/events api://lantern/.default}]" {
		t.Errorf("%v, %v", got, err)
	}
	for _, bad := range []string{"beacon", "beacon=https://b.example.com", "=https://b.example.com|s", "beacon=ftp://b|s", "beacon=/events|s", "a=https://b|s,a=https://c|s"} {
		if _, err := answers.ParseDoors(bad); err == nil {
			t.Errorf("%q was taken", bad)
		}
	}
}
