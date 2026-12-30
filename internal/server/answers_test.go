package server

import (
	"context"
	"crypto/ed25519"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/orchard-suite/dispatch/internal/answers"
	"github.com/orchard-suite/dispatch/internal/answers/answerstest"
	"github.com/orchard-suite/dispatch/internal/discord"
	"github.com/orchard-suite/dispatch/internal/mail"
	"github.com/orchard-suite/dispatch/internal/mail/mailtest"
	"github.com/orchard-suite/dispatch/internal/notice"
	"github.com/orchard-suite/dispatch/internal/outbox"
	"github.com/orchard-suite/dispatch/internal/seal"
	"github.com/orchard-suite/dispatch/internal/teams/teamstest"
)

// answering has the desk carry answers to beacon, reading mail when told to.
func answering(t *testing.T, h *harness, reads bool) (*answerstest.Product, *answers.Carrier, *mailtest.Inbox) {
	t.Helper()
	product, box := answerstest.New(t), mailtest.New(t)
	sealer, _ := seal.New("test key")
	cfg := answers.Config{Store: h.desk.Store, Seal: sealer, Doors: []answers.Door{product.Door("beacon")}, App: product.App, From: "desk@example.com", Log: slog.New(slog.DiscardHandler)}
	if reads {
		in, err := mail.NewIMAP(box.URL, "mx.example.com")
		if err != nil {
			t.Fatal(err)
		}
		in.TLS = box.TLS
		cfg.Inbox = in
	}
	c, err := answers.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	h.srv.UseAnswers(c)
	h.desk.Notices().UseAnswers(outbox.Answering{Takes: c.Takes})
	return product, c, box
}

func putAddresses(h *harness, token, body string) *httptest.ResponseRecorder {
	return h.do(h.api, bearer(httptest.NewRequest(http.MethodPut, "/v1/addresses", strings.NewReader(body)), token))
}

func TestAProductRegistersItsAddressesAndReadsItsFiles(t *testing.T) {
	h := newHarness(t)
	beacon, lantern := producerToken(t, h, "beacon"), producerToken(t, h, "lantern")
	one := `{"addresses":["Help@example.com","help@example.com"]}`
	if rec := putAddresses(h, beacon, one); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "reads no mail") {
		t.Errorf("a desk that reads no mail: %d %s", rec.Code, rec.Body)
	}
	product, c, box := answering(t, h, true)
	for name, x := range map[string]struct {
		token, body string
		want        int
	}{
		"no token":            {"nope", one, 401},
		"the shared secret":   {shared, one, 403},
		"no door":             {lantern, one, 409},
		"the desk's own":      {beacon, `{"addresses":["desk@example.com"]}`, 400},
		"no address":          {beacon, `{"addresses":["help"]}`, 400},
		"no list":             {beacon, `{}`, 400},
		"its own, said twice": {beacon, one, 200},
	} {
		if rec := putAddresses(h, x.token, x.body); rec.Code != x.want {
			t.Errorf("%s: %d %s, want %d", name, rec.Code, rec.Body, x.want)
		}
	}
	if err := h.desk.Store.RegisterAddresses(t.Context(), "lantern", []string{"lantern@example.com"}, c.Now()); err != nil {
		t.Fatal(err)
	}
	if rec := putAddresses(h, beacon, `{"addresses":["help@example.com","lantern@example.com"]}`); rec.Code != http.StatusConflict {
		t.Errorf("another product's address: %d %s", rec.Code, rec.Body)
	}

	c.ReadMail(t.Context())
	box.Deliver("From: ada@example.com", "To: help@example.com", "Subject: x", "MIME-Version: 1.0", `Content-Type: multipart/mixed; boundary="m"`, "",
		"--m", "Content-Type: text/plain", "", "See this.",
		"--m", "Content-Type: text/html", `Content-Disposition: attachment; filename="page.html"`, "", "<script>1</script>", "--m--", "")
	c.ReadMail(t.Context())
	c.HandDue(t.Context())
	got, _ := product.Got()
	if len(got) != 1 || len(got[0].Data.Files) != 1 {
		t.Fatalf("%+v", got)
	}
	path := got[0].Data.Files[0].Path
	read := func(path, token string) *httptest.ResponseRecorder {
		return h.do(h.api, bearer(httptest.NewRequest(http.MethodGet, path, nil), token))
	}
	rec := read(path, beacon)
	if rec.Code != 200 || !strings.HasPrefix(rec.Body.String(), "<script>") || rec.Header().Get("Content-Type") != "application/octet-stream" || !strings.HasPrefix(rec.Header().Get("Content-Disposition"), "attachment") || rec.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Errorf("its file: %d %v", rec.Code, rec.Header())
	}
	for name, x := range map[string][2]string{"another product": {path, lantern}, "the shared secret": {path, shared}, "no such file": {strings.TrimSuffix(path, "0") + "1", beacon}, "no number": {strings.TrimSuffix(path, "0") + "x", beacon}} {
		if rec := read(x[0], x[1]); rec.Code != 404 {
			t.Errorf("%s: %d", name, rec.Code)
		}
	}
	if rec := read(path, "nope"); rec.Code != 401 {
		t.Errorf("no token: %d", rec.Code)
	}
}

const asked = `{"kind":"request.answered","key":"request-7","title":"Which day?","reply":{"token":"secret-word"}}`

func TestTeamsTakesATypedAnswerAsThePersonWhoTypedIt(t *testing.T) {
	h := newHarness(t)
	product, _, _ := answering(t, h, false)
	svc := teamstest.New(t)
	h.srv.UseBot(BotConfig{Bot: svc.Bot(t)})
	if err := h.desk.Store.SavePerson(t.Context(), notice.Person{Email: member}); err != nil {
		t.Fatal(err)
	}
	if err := h.desk.Store.SetTeamsID(t.Context(), member, "29:ada"); err != nil {
		t.Fatal(err)
	}
	rec := h.do(h.api, bearer(httptest.NewRequest(http.MethodPost, "/v1/events", strings.NewReader(asked)), producerToken(t, h, "beacon")))
	if rec.Code != http.StatusAccepted || strings.Contains(rec.Body.String(), "secret-word") {
		t.Fatalf("event: %d %s", rec.Code, rec.Body)
	}
	answer := func(id, from string, data map[string]any) string {
		raw, _ := json.Marshal(map[string]any{"type": "invoke", "name": "adaptiveCard/action", "id": id, "serviceUrl": svc.URL, "channelId": "msteams",
			"recipient": map[string]string{"id": "28:" + teamstest.AppID}, "from": map[string]string{"id": from, "name": "Ada"}, "conversation": map[string]string{"id": "conv-1"},
			"channelData": map[string]any{"tenant": map[string]string{"id": teamstest.TenantID}},
			"value":       map[string]any{"action": map[string]any{"type": "Action.Execute", "verb": "reply", "data": data}}})
		req := bearer(httptest.NewRequest(http.MethodPost, "/api/messages", strings.NewReader(string(raw))), svc.Sign(svc.Claims()))
		rec := h.do(h.api, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("invoke: %d %s", rec.Code, rec.Body)
		}
		return rec.Body.String()
	}
	if got := answer("i1", "29:ada", map[string]any{"event": 1, "reply": " "}); !strings.Contains(got, "Write your answer") {
		t.Errorf("no words: %s", got)
	}
	if got := answer("i2", "29:stranger", map[string]any{"event": 1, "reply": "Tuesday."}); !strings.Contains(got, "don't know your address") {
		t.Errorf("a stranger: %s", got)
	}
	if got := answer("i3", "29:ada", map[string]any{"event": 99, "reply": "Tuesday."}); !strings.Contains(got, "takes no answers") {
		t.Errorf("no such event: %s", got)
	}
	if took, _ := product.Got(); len(took) != 0 {
		t.Fatalf("handed on: %+v", took)
	}
	if got := answer("i4", "29:ada", map[string]any{"event": 1, "reply": "Tuesday."}); !strings.Contains(got, "Sent to Beacon.") || !strings.Contains(got, "Input.Text") {
		t.Errorf("answered: %s", got)
	}
	took, _ := product.Got()
	if len(took) != 1 || took[0].Data.Token != "secret-word" || took[0].Data.From != member || took[0].Data.Text != "Tuesday." || took[0].Data.Medium != "teams" {
		t.Errorf("%+v", took)
	}
}

func TestDiscordTakesATypedAnswerAsItsPerson(t *testing.T) {
	h := newHarness(t)
	product, _, _ := answering(t, h, false)
	pub, priv, _ := ed25519.GenerateKey(nil)
	bot, err := discord.New("bot-token", hex.EncodeToString(pub))
	if err != nil {
		t.Fatal(err)
	}
	h.srv.UseDiscord(bot)
	h.desk.Store.SavePerson(t.Context(), notice.Person{Email: member, DiscordID: "123456789012345678"})
	if _, err := h.desk.Notices().Accept(context.Background(), notice.Event{Producer: "beacon", Kind: "request.answered", Key: "request-7", Title: "Which day?", Reply: &notice.Reply{Token: "secret-word"}}); err != nil {
		t.Fatal(err)
	}
	press := func(body string) string {
		req := httptest.NewRequest(http.MethodPost, "/api/discord", strings.NewReader(body))
		req.Header.Set(discord.SignatureHeader, hex.EncodeToString(ed25519.Sign(priv, append([]byte("1700000000"), body...))))
		req.Header.Set(discord.TimestampHeader, "1700000000")
		return h.do(h.api, req).Body.String()
	}
	const me, stranger = `"user":{"id":"123456789012345678"}`, `"user":{"id":"555555555555555555"}`
	typed := `"data":{"custom_id":"ans:1","components":[{"type":1,"components":[{"type":4,"custom_id":"reply","value":"Tuesday."}]}]}`
	if got := press(`{"id":"1","type":3,"data":{"custom_id":"ans:1"},` + me + `}`); !strings.Contains(got, `"type":9`) || !strings.Contains(got, `"custom_id":"ans:1"`) {
		t.Errorf("no box opened: %s", got)
	}
	if got := press(`{"id":"2","type":5,` + typed + `,` + stranger + `}`); !strings.Contains(got, "nobody's Me page") {
		t.Errorf("a stranger: %s", got)
	}
	if got := press(`{"id":"3","type":5,` + typed + `,` + me + `}`); !strings.Contains(got, "Sent to Beacon.") {
		t.Errorf("answered: %s", got)
	}
	took, _ := product.Got()
	if len(took) != 1 || took[0].Data.Token != "secret-word" || took[0].Data.From != member || took[0].Data.Text != "Tuesday." || took[0].Data.Medium != "discord" {
		t.Errorf("%+v", took)
	}
}
