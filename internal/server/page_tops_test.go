package server

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/orchard-suite/platformkit/v3/pagetops"
)

// What each page is for starts at its top, and stays there (ORC-4030).
// PAGE_TOPS=write saves page-tops.json, and PAGE_TOPS_SHOTS=<folder> keeps a
// picture of each page.
func TestPageTops(t *testing.T) {
	h := newHarness(t)
	h.desk.Notices().UseMail(&inbox{})
	h.do(h.session, asPerson(httptest.NewRequest(http.MethodGet, "/", nil), member, "User"))
	h.do(h.api, bearer(httptest.NewRequest(http.MethodPost, "/v1/alertmanager", fixture(t, "alertmanager_firing.json")), shared))
	first := h.openByHand(t, "Checkout is failing", "critical", "Payments time out after the deploy.")
	h.openByHand(t, "Search is slow", "warning", "")
	id := itoa(first.ID)
	post := func(path string, v url.Values) {
		t.Helper()
		if rec := h.do(h.session, asPerson(form(path, v), admin, "Admin")); rec.Code >= http.StatusBadRequest {
			t.Fatalf("%s: %d %s", path, rec.Code, rec.Body.String())
		}
	}
	post("/incidents/"+id+"/state", url.Values{"to": {"acknowledged"}})
	post("/incidents/"+id+"/note", url.Values{"text": {"Rolling back"}, "public": {"on"}})
	post("/incidents/"+id+"/public", url.Values{"public": {"1"}})
	post("/incidents/"+id+"/actions", url.Values{"text": {"Add a canary"}})
	post("/incidents/"+id+"/postmortem", url.Values{"body": {"## What happened\n\nIt broke."}})
	post("/people", url.Values{"email": {"lead@example.com"}, "name": {"Lead"}, "via": {"email"}})
	post("/groups", url.Values{"slug": {"platform"}, "name": {"Platform"}, "members": {member + ", lead@example.com"}})
	post("/chains", url.Values{"slug": {"oncall"}, "name": {"On call"}, "steps": {"5 group:platform"}})
	if rec := h.do(h.api, bearer(httptest.NewRequest(http.MethodPost, "/v1/events", strings.NewReader(`{"kind":"vantage.drift","key":"d1","title":"Drift in Shop","to":[{"chain":"oncall"}]}`)), shared)); rec.Code >= http.StatusBadRequest {
		t.Fatalf("event: %d %s", rec.Code, rec.Body.String())
	}
	desk, status := httptest.NewServer(h.session), httptest.NewServer(h.status)
	defer desk.Close()
	defer status.Close()
	pagetops.Check(t, pagetops.Config{
		Base:    desk.URL,
		Bases:   map[string]string{"status": status.URL},
		File:    "page-tops.json",
		Headers: map[string]string{"X-Forwarded-Email": admin, "X-Forwarded-Groups": "Admin"},
		Vars:    map[string]string{"incident": id},
		Routes:  append(pagetops.MustNames(t, "session.go", `(?:page|mine)\("(GET /[^"]*)", s\.(?:page|admin|learn)`), "GET /{$}"),
		Write:   os.Getenv("PAGE_TOPS") == "write",
		Shots:   os.Getenv("PAGE_TOPS_SHOTS"),
		Chrome:  os.Getenv("CHROME_PATH"),
	})
}
