package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/orchard-suite/platformkit/v3/guard/guardtest"

	"github.com/orchard-suite/dispatch/internal/desk"
	"github.com/orchard-suite/dispatch/internal/incident"
	"github.com/orchard-suite/dispatch/internal/store"
)

// routing is a token made for the routing file.
func (h *harness) routing() string {
	h.t.Helper()
	_, secret, err := h.desk.Store.MintTokenFor(context.Background(), "routing", admin, store.ForRouting)
	if err != nil {
		h.t.Fatal(err)
	}
	return secret
}

func TestEveryPortIsShut(t *testing.T) {
	h := newHarness(t)
	guardtest.Shut(t, h.srv.Session())
	guardtest.Shut(t, h.srv.API())
	guardtest.Shut(t, h.srv.Status())
}

func TestATokenOpensOnlyTheDoorItWasMadeFor(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	_, product, _ := h.desk.Store.MintToken(ctx, "shop", admin)
	_, personal, _ := h.desk.Store.MintPersonToken(ctx, "agent", member)
	_, texts, _ := h.desk.Store.MintTokenFor(ctx, "event-grid", admin, store.ForTexts)
	routing := h.routing()
	ask := func(method, path, body, token string) int {
		return h.do(h.api, bearer(httptest.NewRequest(method, path, strings.NewReader(body)), token)).Code
	}
	for _, d := range []struct {
		method, path, body, opens string
	}{
		{"GET", "/v1/config", "", routing},
		{"PUT", "/v1/config", "heartbeats: []\n", routing},
		{"POST", "/v1/sms", "[]", texts},
	} {
		for name, token := range map[string]string{"a product's": product, "a person's": personal, "the shared": shared, "the routing": routing, "the texts": texts} {
			got := ask(d.method, d.path, d.body, token)
			if token == d.opens && got != http.StatusOK || token != d.opens && got != http.StatusForbidden {
				t.Errorf("%s token at %s %s: %d", name, d.method, d.path, got)
			}
		}
	}
	for name, token := range map[string]string{"routing": routing, "texts": texts} {
		if got := ask("GET", "/v1/incidents", "", token); got != http.StatusForbidden {
			t.Errorf("a %s token read the incidents: %d", name, got)
		}
		if got := ask("POST", "/v2/enqueue", `{"routing_key":"`+token+`","event_action":"trigger","payload":{"summary":"x","source":"y","severity":"info"}}`, ""); got != http.StatusBadRequest {
			t.Errorf("a %s token opened an incident: %d", name, got)
		}
	}
}

func TestAnAdminChangesWhatATokenOpens(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	tok, secret, _ := h.desk.Store.MintToken(ctx, "deploys", admin)
	own, _, _ := h.desk.Store.MintPersonToken(ctx, "agent", member)
	set := func(id, purpose, who, role string) int {
		return h.do(h.session, asPerson(form("/tokens/"+id+"/purpose", url.Values{"purpose": {purpose}}), who, role)).Code
	}
	if got := set(tok.ID, "routing", member, "User"); got != http.StatusForbidden {
		t.Errorf("somebody not an admin: %d", got)
	}
	if got := set(tok.ID, "everything", admin, "Admin"); got != http.StatusBadRequest {
		t.Errorf("a purpose nobody knows: %d", got)
	}
	if got := set(own.ID, "routing", admin, "Admin"); got != http.StatusNotFound {
		t.Errorf("a person's token: %d", got)
	}
	if got := set(tok.ID, "routing", admin, "Admin"); got != http.StatusSeeOther {
		t.Errorf("change %d", got)
	}
	if v, err := h.desk.Store.VerifyToken(ctx, secret); err != nil || v.Purpose != store.ForRouting {
		t.Errorf("token %+v %v", v, err)
	}
	page := h.do(h.session, asPerson(httptest.NewRequest(http.MethodGet, "/settings/machines", nil), admin, "Admin")).Body.String()
	if !strings.Contains(page, `<option value="routing" selected>`) {
		t.Error("the page says what the token opens")
	}
}

func TestAPersonsTokenLivesOnlyAsLongAsTheyDo(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	st := h.desk.Store
	_, secret, _ := st.MintPersonToken(ctx, "agent", member)
	ask := func() int {
		return h.do(h.api, bearer(httptest.NewRequest(http.MethodGet, "/v1/incidents", nil), secret)).Code
	}
	visit := func(role string) {
		h.do(h.session, asPerson(httptest.NewRequest(http.MethodGet, "/me", nil), member, role))
	}
	if ask() != http.StatusOK {
		t.Fatal("a new token opens nothing")
	}
	if err := st.LearnPerson(ctx, member, time.Now().Add(-store.PersonTokenLife-time.Hour)); err != nil {
		t.Fatal(err)
	}
	if got := ask(); got != http.StatusUnauthorized {
		t.Errorf("a person long gone from the desk: %d", got)
	}
	visit("User")
	if got := ask(); got != http.StatusOK {
		t.Errorf("back on the desk: %d", got)
	}
	visit("Guest")
	if got := ask(); got != http.StatusUnauthorized {
		t.Errorf("their role was taken away: %d", got)
	}
	visit("User")
	if got := ask(); got != http.StatusOK {
		t.Errorf("their role came back: %d", got)
	}
	if got := h.do(h.session, asPerson(form("/people/"+member+"/delete", nil), admin, "Admin")).Code; got != http.StatusSeeOther {
		t.Fatalf("remove the person: %d", got)
	}
	if got := ask(); got != http.StatusUnauthorized {
		t.Errorf("a removed person's token: %d", got)
	}
	visit("User")
	if got := ask(); got != http.StatusUnauthorized {
		t.Errorf("the token came back with the person: %d", got)
	}
	if p, err := st.Person(ctx, member); err != nil || p.Email != member {
		t.Errorf("someone removed who signs in again is a person again: %v", err)
	}
}

func TestAPersonsTokenTellsOnlyPeopleTheDeskKnows(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	_, personal, _ := h.desk.Store.MintPersonToken(ctx, "agent", member)
	_, product, _ := h.desk.Store.MintToken(ctx, "shop", admin)
	send := func(token, body string) int {
		return h.do(h.api, bearer(httptest.NewRequest(http.MethodPost, "/v1/events", strings.NewReader(body)), token)).Code
	}
	const stranger = `{"kind":"a.b","key":"1","title":"Hi","to":[{"person":"stranger@example.org"}]}`
	const known = `{"kind":"a.b","key":"2","title":"Hi","to":[{"person":"` + member + `"}]}`
	const page = `{"kind":"a.b","key":"3","title":"Hi","page":"<p>Hi</p>","to":[{"person":"` + member + `"}]}`
	for _, c := range []struct {
		name, token, body string
		want              int
	}{
		{"a person's agent to a stranger", personal, stranger, http.StatusForbidden},
		{"a person's agent to a colleague", personal, known, http.StatusAccepted},
		{"a person's agent with its own page", personal, page, http.StatusForbidden},
		{"a product to somebody it knows", product, stranger, http.StatusAccepted},
	} {
		if got := send(c.token, c.body); got != c.want {
			t.Errorf("%s: %d", c.name, got)
		}
	}
}

func TestAPersonsTokenWritesOnlyInTheirName(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	_, personal, _ := h.desk.Store.MintPersonToken(ctx, "agent", member)
	inc, _ := h.desk.Open(ctx, desk.OpenRequest{Title: "Slow", Service: "shop"}, incident.SourceDesk, incident.Person(admin))
	into, _ := h.desk.Open(ctx, desk.OpenRequest{Title: "Other", Service: "shop-2"}, incident.SourceDesk, incident.Person(admin))
	for path, body := range map[string]string{
		"notes": `{"text":"All clear","actor":"` + admin + `"}`,
		"roles": `{"role":"scribe","person":"` + member + `"}`,
		"merge": `{"into":` + itoa(into.ID) + `,"actor":"` + admin + `"}`,
	} {
		if rec := h.do(h.api, bearer(httptest.NewRequest(http.MethodPost, "/v1/incidents/"+itoa(inc.ID)+"/"+path, strings.NewReader(body)), personal)); rec.Code != http.StatusOK {
			t.Fatalf("%s %d %s", path, rec.Code, rec.Body.String())
		}
	}
	events, _ := h.desk.Store.Events(ctx, inc.ID)
	wrote := 0
	for _, e := range events[1:] {
		wrote++
		if e.Actor != member {
			t.Errorf("%s is under the name of %q", e.Kind, e.Actor)
		}
	}
	if wrote < 3 {
		t.Errorf("only %d lines on the timeline", wrote)
	}
}

func TestTheStatusPageMailsOnlySoMuch(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	st, now := h.desk.Store, time.Now()
	ask := func(email string, at time.Time) bool {
		_, send, err := st.Subscribe(ctx, email, at)
		return send && err == nil
	}
	if !ask("fan@example.org", now) || ask("fan@example.org", now.Add(23*time.Hour)) || !ask("fan@example.org", now.Add(25*time.Hour)) {
		t.Error("an address is mailed once a day")
	}
	later := now.Add(48 * time.Hour)
	sent := 0
	for i := range store.FollowsAnHour + 20 {
		if ask("fan-"+itoa(int64(i))+"@example.org", later) {
			sent++
		}
	}
	if sent != store.FollowsAnHour {
		t.Errorf("mailed %d in an hour", sent)
	}
	if !ask("late@example.org", later.Add(2*time.Hour)) {
		t.Error("the next hour takes more")
	}
	// A link nobody used is forgotten, so asking for many keeps nobody out.
	token, _, _ := st.Subscribe(ctx, "new@example.org", later.Add(9*24*time.Hour))
	if ok, _ := st.Following(ctx, token); !ok {
		t.Error("a new follower")
	}
	if f, _ := st.Followers(ctx); len(f) != 0 {
		t.Errorf("nobody confirmed: %d", len(f))
	}
}
