package outbox

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/orchard-suite/dispatch/internal/notice"
)

func TestAReplyTokenIsKeptSealedAndShownToNobody(t *testing.T) {
	o, m, _, _, _ := peopleSetup(t)
	ctx := t.Context()
	var posted strings.Builder
	hook := httptest.NewTLSServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { _, _ = io.Copy(&posted, r.Body) }))
	defer hook.Close()
	o.client = hook.Client()
	ch, _, err := o.AddChannel(ctx, "Plain", notice.Webhook, hook.URL, "ann@example.com")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := o.AddSubscription(ctx, notice.Subscription{ChannelID: ch.ID, Topics: []string{"vantage.mention"}}); err != nil {
		t.Fatal(err)
	}
	o.UseAnswers(Answering{Takes: func(p string) bool { return p == "vantage" }, ReplyTo: func(int64, string) (string, string) { return "desk+r1-code@example.com", "r1-code@example.com" }})
	ask := func(producer, key string) Accepted {
		t.Helper()
		e := event(key, notice.Target{Person: "bo@example.com"})
		e.Producer, e.Reply = producer, &notice.Reply{Token: "secret-word"}
		got, err := o.Accept(ctx, e)
		if err != nil {
			t.Fatal(err)
		}
		o.SendDue(ctx)
		return got
	}

	got := ask("vantage", "k1")
	said, _ := json.Marshal(got)
	stored, err := o.store.Event(ctx, got.Event.ID)
	if err != nil {
		t.Fatal(err)
	}
	kept, _ := json.Marshal(stored)
	sealed, err := o.store.ReplyToken(ctx, got.Event.ID)
	if err != nil {
		t.Fatal(err)
	}
	if posted.Len() == 0 {
		t.Fatal("the channel was told nothing")
	}
	for name, text := range map[string]string{"the answer": string(said), "the stored event": string(kept), "the channel": posted.String(), "the sealed token": sealed, "the letter": m.letters[0].HTML + m.letters[0].Text} {
		if strings.Contains(text, "secret-word") {
			t.Errorf("%s shows the token: %s", name, text)
		}
	}
	if open, err := o.seal.Open(sealed); err != nil || open != "secret-word" {
		t.Errorf("the token kept: %q, %v", open, err)
	}
	if !stored.Answers || m.letters[0].ReplyTo != "desk+r1-code@example.com" || m.letters[0].ID != "r1-code@example.com" {
		t.Errorf("no way to answer: %+v", m.letters[0])
	}

	// A producer with no door is sent all the same, and offers no answer.
	if got = ask("lantern", "k2"); got.Event.Answers || len(m.letters) != 2 || m.letters[1].ReplyTo != "" || strings.Contains(m.letters[1].Text, "Reply to this mail") {
		t.Errorf("a producer with no door: %+v", got)
	}
	// So is any event on a desk that reads no mail.
	o.answering.ReplyTo = nil
	if ask("vantage", "k3"); m.letters[2].ReplyTo != "" || strings.Contains(m.letters[2].Text, "Reply to this mail") {
		t.Error("a desk that reads no mail asks for a reply by mail")
	}
}
