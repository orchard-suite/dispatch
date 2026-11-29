package signals

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/orchard-suite/platformkit/v3/change"
)

const (
	shopZone      = "0123456789abcdef0123456789abcdef"
	shopCFAccount = "fedcba9876543210fedcba9876543210"
)

func TestCloudflareQueriesParse(t *testing.T) {
	q, err := ParseCloudflare(`httpRequestsAdaptiveGroups seen where edgeResponseStatus_geq: 500, clientRequestHTTPHost: "{title}"`)
	if err != nil || q.Dataset != "httpRequestsAdaptiveGroups" || !q.Seen || q.Filter != `edgeResponseStatus_geq: 500, clientRequestHTTPHost: "{title}"` {
		t.Errorf("%+v %v", q, err)
	}
	if q, err := ParseCloudflare("dnsAnalyticsAdaptiveGroups"); err != nil || q.Seen || q.Filter != "" {
		t.Errorf("a dataset alone: %+v %v", q, err)
	}
	for _, bad := range []string{
		"",
		"httpRequests",
		"httpRequestsAdaptiveGroups count",
		"httpRequestsAdaptiveGroups where ",
		"httpRequestsAdaptiveGroups where edgeResponseStatus_geq: 500}) { x { y",
		"httpRequestsAdaptiveGroups seen seen",
	} {
		if _, err := ParseCloudflare(bad); err == nil {
			t.Errorf("%q was taken", bad)
		}
	}
}

func TestCloudflareCountsTheZonesEventsInTheWindow(t *testing.T) {
	type asked struct {
		Query     string            `json:"query"`
		Variables map[string]string `json:"variables"`
	}
	var all []asked
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"data":null,"errors":[{"message":"not authorized for that account"}]}`))
			return
		}
		var a asked
		_ = json.NewDecoder(r.Body).Decode(&a)
		all = append(all, a)
		groups := func(counts ...int) {
			var gs []map[string]int
			for _, c := range counts {
				gs = append(gs, map[string]int{"count": c})
			}
			body, _ := json.Marshal(map[string]any{"data": map[string]any{"viewer": map[string]any{"scope": []any{map[string]any{"groups": gs}}}}, "errors": nil})
			_, _ = w.Write(body)
		}
		switch {
		case strings.Contains(a.Query, "accounts(filter: {accountTag: $id})") && a.Variables["id"] == shopCFAccount && strings.Contains(a.Query, "isSuccessfulLogin: 0"):
			groups(2)
		case a.Variables["id"] != shopZone || !strings.Contains(a.Query, "zones(filter: {zoneTag: $id})"):
			_, _ = w.Write([]byte(`{"data":{"viewer":{"scope":[]}},"errors":null}`))
		case strings.Contains(a.Query, "nopeGroups"):
			_, _ = w.Write([]byte(`{"data":null,"errors":[{"message":"unknown field nopeGroups"}]}`))
		case strings.Contains(a.Query, "quietGroups"):
			groups()
		case strings.Contains(a.Query, "edgeResponseStatus_geq: 500"):
			groups()
		case strings.Contains(a.Query, `clientRequestHTTPHost: "o\"shop"`):
			groups(4, 3)
		default:
			groups(120)
		}
	}))
	defer srv.Close()
	c := NewCloudflare(Store{Kind: StoreCloudflare, Zone: shopZone}, "tok")
	c.UseBase(srv.URL)
	ctx := context.Background()
	read := func(text string) (float64, error) {
		return c.Read(ctx, Query{Text: text, Params: map[string]string{"title": `o"shop`}, From: from, To: to})
	}
	if v, err := read(`httpRequestsAdaptiveGroups where clientRequestHTTPHost: "{title}"`); err != nil || v != 7 {
		t.Errorf("a count is the sum of the groups: %v %v", v, err)
	}
	last := all[len(all)-1]
	if last.Variables["from"] != "2026-11-01T12:00:00Z" || last.Variables["to"] != "2026-11-01T12:30:00Z" ||
		!strings.Contains(last.Query, `httpRequestsAdaptiveGroups(limit: 1, filter: {datetime_geq: $from, datetime_lt: $to, clientRequestHTTPHost: "o\"shop"})`) {
		t.Errorf("the request: %+v", last)
	}
	if v, err := read("httpRequestsAdaptiveGroups"); err != nil || v != 120 {
		t.Errorf("a dataset alone counts every event: %v %v", v, err)
	}
	if _, err := read("httpRequestsAdaptiveGroups where edgeResponseStatus_geq: 500"); !errors.Is(err, ErrNoData) {
		t.Errorf("no group is no data: %v", err)
	}
	if v, err := read("httpRequestsAdaptiveGroups seen where edgeResponseStatus_geq: 500"); err != nil || v != 0 {
		t.Errorf("no group while the zone took traffic is 0: %v %v", v, err)
	}
	if _, err := read("quietGroups seen where edgeResponseStatus_geq: 500"); !errors.Is(err, ErrNoData) {
		t.Errorf("no group in a window with no traffic is no data: %v", err)
	}
	if _, err := read("nopeGroups"); err == nil || errors.Is(err, ErrNoData) || !strings.Contains(err.Error(), "unknown field") {
		t.Errorf("a GraphQL error is a failed store: %v", err)
	}
	acct := NewCloudflare(Store{Kind: StoreCloudflare, Account: shopCFAccount}, "tok")
	acct.UseBase(srv.URL)
	if v, err := acct.Read(ctx, Query{Text: "accessLoginRequestsAdaptiveGroups where isSuccessfulLogin: 0", From: from, To: to}); err != nil || v != 2 {
		t.Errorf("an account store reads the account's datasets: %v %v", v, err)
	}
	other := NewCloudflare(Store{Kind: StoreCloudflare, Zone: "ffffffffffffffffffffffffffffffff"}, "tok")
	other.UseBase(srv.URL)
	if _, err := other.Read(ctx, Query{Text: "httpRequestsAdaptiveGroups", From: from, To: to}); err == nil || errors.Is(err, ErrNoData) {
		t.Errorf("a zone the token cannot read is a failed store: %v", err)
	}
	wrong := NewCloudflare(Store{Kind: StoreCloudflare, Zone: shopZone}, "wrong")
	wrong.UseBase(srv.URL)
	if _, err := wrong.Read(ctx, Query{Text: "httpRequestsAdaptiveGroups", From: from, To: to}); err == nil || errors.Is(err, ErrNoData) || !strings.Contains(err.Error(), "not authorized") {
		t.Errorf("a refused token is a failed store: %v", err)
	}
}

func TestCloudflareStoresAreChecked(t *testing.T) {
	kinds := change.Base()
	good := Settings{
		Stores:  map[string]Store{"edge": {Kind: StoreCloudflare, Zone: shopZone}},
		Queries: []Signal{{Blueprint: "it_application", Where: map[string]string{"key": "edge"}, Signal: "edge-errors", Kinds: []string{"cuts"}, Store: "edge", Query: "httpRequestsAdaptiveGroups seen where edgeResponseStatus_geq: 500", Above: num(20)}},
	}
	if err := good.Validate(kinds); err != nil {
		t.Fatal(err)
	}
	account := Settings{Stores: map[string]Store{"edge": {Kind: StoreCloudflare, Account: shopCFAccount}}, Queries: good.Queries}
	if err := account.Validate(kinds); err != nil {
		t.Errorf("an account store: %v", err)
	}
	for name, edit := range map[string]func(*Settings){
		"no zone": func(s *Settings) { s.Stores["edge"] = Store{Kind: StoreCloudflare} },
		"a zone and an account": func(s *Settings) {
			s.Stores["edge"] = Store{Kind: StoreCloudflare, Zone: shopZone, Account: shopCFAccount}
		},
		"a zone that is no id":    func(s *Settings) { s.Stores["edge"] = Store{Kind: StoreCloudflare, Zone: "example.com"} },
		"a url":                   func(s *Settings) { s.Stores["edge"] = Store{Kind: StoreCloudflare, Zone: shopZone, URL: "https://x"} },
		"a zone on another store": func(s *Settings) { s.Stores["edge"] = Store{Kind: StorePrometheus, URL: "http://x", Zone: shopZone} },
		"an account on another":   func(s *Settings) { s.Stores["edge"] = Store{Kind: StoreAzurePlatform, Account: shopCFAccount} },
		"a query it cannot read":  func(s *Settings) { s.Queries[0].Query = "httpRequests where x: 1" },
	} {
		s := Settings{Stores: map[string]Store{"edge": good.Stores["edge"]}, Queries: []Signal{good.Queries[0]}}
		edit(&s)
		if err := s.Validate(kinds); err == nil {
			t.Errorf("%s was taken", name)
		}
	}
	o := NewOpener(nil)
	if _, err := o.Open("edge", good.Stores["edge"]); err == nil {
		t.Error("a cloudflare store opened with no token")
	}
	o.UseCloudflare("tok")
	if r, err := o.Open("edge", good.Stores["edge"]); err != nil || r == nil {
		t.Errorf("a cloudflare store with a token: %v", err)
	}
}
