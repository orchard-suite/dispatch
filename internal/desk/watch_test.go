package desk

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/orchard-suite/platformkit/v3/change"

	"github.com/orchard-suite/dispatch/internal/annals"
	"github.com/orchard-suite/dispatch/internal/changetest"
	"github.com/orchard-suite/dispatch/internal/incident"
	"github.com/orchard-suite/dispatch/internal/metrics"
	"github.com/orchard-suite/dispatch/internal/notify"
	"github.com/orchard-suite/dispatch/internal/orrery"
	"github.com/orchard-suite/dispatch/internal/outbox"
	"github.com/orchard-suite/dispatch/internal/seal"
	"github.com/orchard-suite/dispatch/internal/signals"
	"github.com/orchard-suite/dispatch/internal/store"
)

var shopPods = change.Ref{Blueprint: "k8s_workload", Key: "home/shop/shop"}

// restarts is the query the tests watch stops with, and what it renders
// to for the shop's pods over a 30 minute window.
const (
	restarts         = `increase(restarts{namespace="{namespace.title}", pod=~"{name}-.*"}[{window}])`
	shopRestarts     = `increase(restarts{namespace="shop", pod=~"shop-.*"}[1800s])`
	shopWorkloadDown = `down{workload="{key}"}`
)

// hubFor answers the catalog for the watch: relations from edges, and the
// shop's pods with their fields.
func hubFor(t *testing.T, edges ...[3]string) *httptest.Server {
	t.Helper()
	rel := catalog(t, edges...)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/related"):
			res, err := http.Get(rel.URL + r.URL.Path)
			if err != nil {
				http.Error(w, err.Error(), 502)
				return
			}
			defer res.Body.Close()
			_, _ = io.Copy(w, res.Body)
		case r.URL.Path == "/v1/entities/k8s_workload/home/shop/shop":
			_, _ = w.Write([]byte(`{"title":"shop","fields":{"name":"shop","labels":{"app":"shop"}},"relations":{"namespace":[{"blueprint":"k8s_namespace","key":"home/shop","title":"shop"}]},"incomingRefs":{}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// watchDesk is a desk on a store at path, with the outbox, a memory store
// named prom, and the catalog at hub.
func watchDesk(t *testing.T, path, hub string, mem *signals.Memory, poster *annals.Poster) *Desk {
	t.Helper()
	st, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	quiet := func(context.Context, string) {}
	sealer, _ := seal.New("k")
	box := outbox.New(st, sealer, nil, log, quiet)
	var d *Desk
	mt, err := metrics.New(func() metrics.Stats { return d.Stats() })
	if err != nil {
		t.Fatal(err)
	}
	if poster == nil {
		poster = annals.New("", "", log, quiet)
	}
	cat := orrery.New(orrery.Config{URL: hub, Token: "read", PushToken: "push"}, log, quiet)
	d = New(st, mt, notify.New("", log, quiet), cat, poster, box, log, "https://dispatch.test")
	shareClock(d, box, time.Date(2026, 10, 31, 12, 0, 0, 0, time.UTC))
	o := signals.NewOpener(nil)
	o.Use("prom", mem)
	d.UseSignals(o)
	d.UseVersion("1.2.0")
	return d
}

func watchSettings(t *testing.T, d *Desk, queries ...signals.Signal) {
	t.Helper()
	ctx := context.Background()
	st, _ := d.Store.Settings(ctx)
	st.Leaning = incident.Leaning{Relations: []string{"<-k8s_workload:workload"}, Depth: 1}
	st.Watch = signals.Settings{Stores: map[string]signals.Store{"prom": {Kind: signals.StorePrometheus, URL: "http://prometheus.test"}}, Queries: queries}
	if err := d.Store.SaveSettings(ctx, st); err != nil {
		t.Fatal(err)
	}
}

// alertsRaised waits for want alert notices, which the outbox takes on
// its own goroutine, and answers every one taken by then.
func alertsRaised(t *testing.T, d *Desk, want int) []string {
	t.Helper()
	var got []string
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if got = alertNotices(t, d); len(got) >= want {
			break
		}
	}
	time.Sleep(50 * time.Millisecond)
	return alertNotices(t, d)
}

func alertNotices(t *testing.T, d *Desk) []string {
	t.Helper()
	rows, err := d.Store.DB().Query(`SELECT json_extract(body, '$.labels.alertname') FROM notice_events WHERE kind = 'alert.firing' ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		_ = rows.Scan(&s)
		out = append(out, s)
	}
	return out
}

func watchOf(t *testing.T, d *Desk, key string) incident.Change {
	t.Helper()
	c, err := d.Store.ChangeByRecord(context.Background(), d.Store.DB(), change.EventRef{Sender: "orrery", Key: key + ".stated"})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestTheWatchSeesHarmOnWhatAChangeStopsAndWhatLeansOnIt(t *testing.T) {
	ctx := context.Background()
	hub := hubFor(t, [3]string{"k8s_workload:home/shop/shop", "workload", "sw_workload:shop"})
	mem := signals.NewMemory()
	mem.Set(shopRestarts, 2)
	d := watchDesk(t, filepath.Join(t.TempDir(), "d.db"), hub.URL, mem, nil)
	watchSettings(t, d,
		signals.Signal{Blueprint: "k8s_workload", Signal: "restarts", Kinds: []string{"stops"}, Store: "prom", Query: restarts},
	)
	c := changetest.New("orrery", "run-1", []change.Ref{shopPods}, changetest.Stops(shopPods), changetest.Grants(shopPods))
	at := d.Now()
	if _, err := d.TakeChangeEvents(ctx, "orrery", changetest.Raws(c.Stated(at), c.Routed(change.RouteNoOne, at), c.Ended(change.OutcomeOK, at))); err != nil {
		t.Fatal(err)
	}
	got := watchOf(t, d, "run-1")
	if got.Watch == nil || got.Watch.State != incident.WatchWatching || !got.Watch.Due.Equal(at.Add(30*time.Minute)) {
		t.Fatalf("a watch for the stops window: %+v", got.Watch)
	}
	advance(d, 29*time.Minute)
	d.WatchChanges(ctx)
	if got := watchOf(t, d, "run-1"); got.Watch.State != incident.WatchWatching {
		t.Fatal("closed before its window")
	}
	advance(d, time.Minute)
	d.WatchChanges(ctx)
	got = watchOf(t, d, "run-1")
	w := got.Watch
	if w.State != incident.WatchDone || w.Verdict != change.VerdictHarm || len(w.Sights) != 2 {
		t.Fatalf("closed with harm on the pods and a blind workload: %+v", w)
	}
	byKey := map[string]change.Sight{}
	for _, s := range w.Sights {
		byKey[s.Subject.Key] = s
	}
	if s := byKey["home/shop/shop"]; s.Verdict != change.VerdictHarm || s.Path != change.PathInPlace || len(s.Signals) != 1 || s.Signals[0] != "restarts" {
		t.Errorf("the subject: %+v", s)
	}
	if s := byKey["shop"]; s.Verdict != change.VerdictBlind || s.Kind != "stops" {
		t.Errorf("what leans on it, with no query for its blueprint, is blind: %+v", s)
	}
	if alerts := alertsRaised(t, d, 1); len(alerts) != 1 || alerts[0] != ChangeMissedAlert {
		t.Errorf("a change routed to no one that did harm is a miss: %v", alerts)
	}
	var observed int
	for _, e := range got.Events {
		if e.Event == change.EventObserved && e.Sender == Machine {
			observed++
		}
	}
	if observed != 1 {
		t.Errorf("the observation is kept with the change: %+v", got.Events)
	}
}

func TestBlindIsNeverClean(t *testing.T) {
	ctx := context.Background()
	hub := hubFor(t)
	mem := signals.NewMemory()
	mem.Fail(`down{workload="home/shop/shop"}`, errors.New("connection refused"))
	d := watchDesk(t, filepath.Join(t.TempDir(), "d.db"), hub.URL, mem, nil)
	watchSettings(t, d,
		signals.Signal{Blueprint: "k8s_workload", Signal: "restarts", Kinds: []string{"stops"}, Store: "prom", Query: restarts},
		signals.Signal{Blueprint: "k8s_workload", Signal: "down", Kinds: []string{"stops"}, Store: "prom", Query: shopWorkloadDown},
		signals.Signal{Blueprint: "k8s_workload", Signal: "refused", Kinds: []string{"cuts"}, Store: "nowhere", Query: "x"},
	)
	c := changetest.New("orrery", "run-2", []change.Ref{shopPods}, changetest.Stops(shopPods), changetest.Cuts(shopPods))
	at := d.Now()
	if _, err := d.TakeChangeEvents(ctx, "orrery", changetest.Raws(c.Stated(at), c.Routed(change.RoutePeople, at), c.Ended(change.OutcomeOK, at))); err != nil {
		t.Fatal(err)
	}
	advance(d, 2*time.Hour)
	d.WatchChanges(ctx)
	w := watchOf(t, d, "run-2").Watch
	if w.State != incident.WatchDone || w.Verdict != change.VerdictBlind || len(w.Sights) != 2 {
		t.Fatalf("no data, a failed store, and no adapter are all blind: %+v", w)
	}
	for _, s := range w.Sights {
		if s.Verdict != change.VerdictBlind {
			t.Errorf("%s: %s", s.Kind, s.Verdict)
		}
	}
	if alerts := alertsRaised(t, d, 1); len(alerts) != 1 || alerts[0] != ChangeUnwatchedAlert {
		t.Errorf("a change nothing could watch: %v", alerts)
	}
}

func TestAnIncidentOnWhatAChangeTouchedJoinsItAndIsAMiss(t *testing.T) {
	ctx := context.Background()
	hub := hubFor(t, [3]string{"k8s_workload:home/shop/shop", "workload", "sw_workload:shop"})
	mem := signals.NewMemory()
	mem.Set(shopRestarts, 0)
	d := watchDesk(t, filepath.Join(t.TempDir(), "d.db"), hub.URL, mem, nil)
	watchSettings(t, d, signals.Signal{Blueprint: "k8s_workload", Signal: "restarts", Kinds: []string{"stops"}, Store: "prom", Query: restarts})
	c := changetest.New("orrery", "run-3", []change.Ref{shopPods}, changetest.Stops(shopPods))
	at := d.Now()
	if _, err := d.TakeChangeEvents(ctx, "orrery", changetest.Raws(c.Stated(at), c.Routed(change.RoutePeople, at), c.Ended(change.OutcomeOK, at))); err != nil {
		t.Fatal(err)
	}
	advance(d, 10*time.Minute)
	on, err := d.Open(ctx, OpenRequest{Title: "shop is slow", Service: "shop", Severity: incident.Critical}, incident.SourceAPI, incident.System("ci"))
	if err != nil {
		t.Fatal(err)
	}
	on.Workload = "shop"
	if err := d.Store.Update(ctx, d.Store.DB(), on); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Open(ctx, OpenRequest{Title: "blog is down", Service: "blog", Severity: incident.Critical}, incident.SourceAPI, incident.System("ci")); err != nil {
		t.Fatal(err)
	}
	advance(d, 20*time.Minute)
	d.WatchChanges(ctx)
	w := watchOf(t, d, "run-3").Watch
	if len(w.Incidents) != 1 || w.Incidents[0].ID != "1" || w.Verdict != change.VerdictBlind {
		t.Errorf("the incident on the workload that leans on the pods joins: %+v", w)
	}
	if alerts := alertsRaised(t, d, 1); len(alerts) != 1 || alerts[0] != ChangeMissedAlert {
		t.Errorf("a change an incident joined is a miss: %v", alerts)
	}
}

func TestAWatchSurvivesARestart(t *testing.T) {
	ctx := context.Background()
	hub := hubFor(t)
	mem := signals.NewMemory()
	mem.Set(shopRestarts, 0)
	path := filepath.Join(t.TempDir(), "d.db")
	first := watchDesk(t, path, hub.URL, mem, nil)
	watchSettings(t, first, signals.Signal{Blueprint: "k8s_workload", Signal: "restarts", Kinds: []string{"stops"}, Store: "prom", Query: restarts})
	c := changetest.New("orrery", "run-4", []change.Ref{shopPods}, changetest.Stops(shopPods))
	at := first.Now()
	if _, err := first.TakeChangeEvents(ctx, "orrery", changetest.Raws(c.Stated(at), c.Ended(change.OutcomeOK, at))); err != nil {
		t.Fatal(err)
	}
	first.Store.Close()
	second := watchDesk(t, path, hub.URL, mem, nil)
	advance(second, time.Hour)
	second.WatchChanges(ctx)
	w := watchOf(t, second, "run-4").Watch
	if w.State != incident.WatchDone || w.Verdict != change.VerdictClean {
		t.Errorf("the pending watch is a row a new desk closes: %+v", w)
	}
	if alerts := alertsRaised(t, second, 0); len(alerts) != 0 {
		t.Errorf("a clean change routed to nobody known raises nothing: %v", alerts)
	}
}

func TestOnlyAChangeThatRanWithAWatchedKindIsWatched(t *testing.T) {
	ctx := context.Background()
	d := watchDesk(t, filepath.Join(t.TempDir(), "d.db"), hubFor(t).URL, signals.NewMemory(), nil)
	at := d.Now()
	refused := changetest.New("orrery", "run-5", []change.Ref{shopPods}, changetest.Stops(shopPods))
	grants := changetest.New("orrery", "run-6", []change.Ref{shopPods}, changetest.Grants(shopPods))
	if _, err := d.TakeChangeEvents(ctx, "orrery", changetest.Raws(refused.Stated(at), refused.Ended(change.OutcomeRefused, at), grants.Stated(at), grants.Ended(change.OutcomeOK, at))); err != nil {
		t.Fatal(err)
	}
	if w := watchOf(t, d, "run-5").Watch; w != nil {
		t.Errorf("a change that never ran: %+v", w)
	}
	if w := watchOf(t, d, "run-6").Watch; w != nil {
		t.Errorf("a change with only an exposure effect: %+v", w)
	}
}

func TestAnEndWithNoStatementIsAChangeWithNoWatch(t *testing.T) {
	ctx := context.Background()
	d := watchDesk(t, filepath.Join(t.TempDir(), "d.db"), hubFor(t).URL, signals.NewMemory(), nil)
	c := changetest.New("orrery", "run-7", []change.Ref{shopPods}, changetest.Stops(shopPods))
	if _, err := d.TakeChangeEvents(ctx, "orrery", changetest.Raws(c.Ended(change.OutcomeOK, d.Now()))); err != nil {
		t.Fatal(err)
	}
	d.WatchChanges(ctx)
	if alerts := alertsRaised(t, d, 0); len(alerts) != 0 {
		t.Fatalf("its statement may still come: %v", alerts)
	}
	advance(d, 11*time.Minute)
	d.WatchChanges(ctx)
	d.WatchChanges(ctx)
	if alerts := alertsRaised(t, d, 1); len(alerts) != 1 || alerts[0] != ChangeUnwatchedAlert {
		t.Errorf("told once: %v", alerts)
	}
}

// takers counts posts and refuses the first refuse of them.
type takers struct {
	mu     sync.Mutex
	refuse int
	posts  map[string]int
	bodies map[string][]byte
}

func (k *takers) handler(w http.ResponseWriter, r *http.Request) {
	k.mu.Lock()
	defer k.mu.Unlock()
	body, _ := io.ReadAll(r.Body)
	k.posts[r.URL.Path]++
	k.bodies[r.URL.Path] = body
	if k.posts[r.URL.Path] <= k.refuse {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":"no such route"}`))
		return
	}
	_, _ = w.Write([]byte(`{"status":"stored","id":"01J0000000000000000000000"}`))
}

func TestTheObservationIsHandedOnUntilTaken(t *testing.T) {
	ctx := context.Background()
	k := &takers{refuse: 2, posts: map[string]int{}, bodies: map[string][]byte{}}
	srv := httptest.NewServer(http.HandlerFunc(k.handler))
	defer srv.Close()
	hub := hubFor(t)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	poster := annals.New(srv.URL, "annals-token", log, func(context.Context, string) {})
	mem := signals.NewMemory()
	mem.Set(shopRestarts, 0)
	d := watchDesk(t, filepath.Join(t.TempDir(), "d.db"), hub.URL, mem, poster)
	d.orrery = orrery.New(orrery.Config{URL: srv.URL, Token: "read", PushToken: "push"}, log, func(context.Context, string) {})
	watchSettings(t, d, signals.Signal{Blueprint: "k8s_workload", Signal: "restarts", Kinds: []string{"stops"}, Store: "prom", Query: restarts})
	c := changetest.New("orrery", "run-8", []change.Ref{shopPods}, changetest.Stops(shopPods))
	at := d.Now()
	if _, err := d.TakeChangeEvents(ctx, "orrery", changetest.Raws(c.Stated(at), c.Ended(change.OutcomeOK, at))); err != nil {
		t.Fatal(err)
	}
	advance(d, time.Hour)
	d.WatchChanges(ctx)
	sends := watchOf(t, d, "run-8").Watch.Sends
	if len(sends) != 2 || sends[0].State != "pending" || sends[0].LastError == "" {
		t.Fatalf("a refusal is kept and tried again: %+v", sends)
	}
	for range 3 {
		advance(d, time.Hour)
		d.WatchChanges(ctx)
	}
	sends = watchOf(t, d, "run-8").Watch.Sends
	for _, s := range sends {
		if s.State != "sent" {
			t.Errorf("taken in the end: %+v", s)
		}
	}
	var body struct {
		Events []map[string]any `json:"events"`
	}
	if err := json.Unmarshal(k.bodies["/v1/ingest/change-events"], &body); err != nil || len(body.Events) != 1 || body.Events[0]["event"] != change.EventObserved {
		t.Errorf("the catalog is sent the event: %s %v", k.bodies["/v1/ingest/change-events"], err)
	}
	var ann map[string]any
	if err := json.Unmarshal(k.bodies["/v1/events"], &ann); err != nil {
		t.Fatal(err)
	}
	action, _ := ann["action"].(map[string]any)
	effects, _ := ann["effects"].([]any)
	if action["verb"] != change.EventObserved || ann["cause"] != "run-8.stated" || ann["cause_source"] != "orrery" || len(effects) != 1 {
		t.Errorf("annals is sent the record with its effects: %s", k.bodies["/v1/events"])
	}
}

// changeNotices waits for want change notices and answers each one's kind
// and time.
func changeNotices(t *testing.T, d *Desk, want int) []string {
	t.Helper()
	read := func() []string {
		rows, err := d.Store.DB().Query(`SELECT kind, json_extract(body, '$.at') FROM notice_events WHERE kind LIKE 'change.%' ORDER BY id`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var out []string
		for rows.Next() {
			var k, at string
			_ = rows.Scan(&k, &at)
			out = append(out, k+"@"+at)
		}
		return out
	}
	var got []string
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if got = read(); len(got) >= want {
			break
		}
	}
	time.Sleep(50 * time.Millisecond)
	return read()
}

func TestAChangeIsAnnouncedWhenItEndedHavingRun(t *testing.T) {
	ctx := context.Background()
	d := watchDesk(t, filepath.Join(t.TempDir(), "d.db"), hubFor(t).URL, signals.NewMemory(), nil)
	t0 := d.Now()
	ran := changetest.New("orrery", "run-ran", []change.Ref{shopPods}, changetest.Grants(shopPods))
	refusedRun := changetest.New("orrery", "run-refused", []change.Ref{shopPods}, changetest.Grants(shopPods))
	if _, err := d.TakeChangeEvents(ctx, "orrery", changetest.Raws(ran.Stated(t0), refusedRun.Stated(t0))); err != nil {
		t.Fatal(err)
	}
	if got := changeNotices(t, d, 0); len(got) != 0 {
		t.Fatalf("a change only stated is not announced: %v", got)
	}
	end := t0.Add(3 * time.Hour)
	if _, err := d.TakeChangeEvents(ctx, "orrery", changetest.Raws(ran.Ended(change.OutcomeOK, end), refusedRun.Ended(change.OutcomeRefused, end))); err != nil {
		t.Fatal(err)
	}
	want := "change.terraform_plan@" + end.UTC().Format(time.RFC3339)
	if got := changeNotices(t, d, 1); len(got) != 1 || got[0] != want {
		t.Errorf("the change that ran is announced at its end, the refused one never: %v", got)
	}
	if _, err := d.TakeChangeEvents(ctx, "orrery", changetest.Raws(ran.Ended(change.OutcomeOK, end))); err != nil {
		t.Fatal(err)
	}
	// Its end before its statement still announces it once the statement comes.
	late := changetest.New("orrery", "run-late", []change.Ref{shopPods}, changetest.Grants(shopPods))
	if _, err := d.TakeChangeEvents(ctx, "orrery", changetest.Raws(late.Ended(change.OutcomeFailed, end))); err != nil {
		t.Fatal(err)
	}
	if _, err := d.TakeChangeEvents(ctx, "orrery", changetest.Raws(late.Stated(t0))); err != nil {
		t.Fatal(err)
	}
	if got := changeNotices(t, d, 2); len(got) != 2 {
		t.Errorf("once each, the late one too: %v", got)
	}
	// An incident joins it from its end, not from when it was stated.
	inc := incident.Incident{ID: 9, Service: "elsewhere", Workload: "", OpenedAt: end.Add(10 * time.Minute)}
	d.Now = func() time.Time { return end.Add(20 * time.Minute) }
	near, err := d.Store.Changes(ctx, store.ChangeFilter{Entities: []change.Ref{shopPods}, Since: inc.OpenedAt.Add(-ChangesBefore), Until: d.Now()})
	if err != nil || len(near) != 3 {
		t.Errorf("the ended changes are near an incident after their end: %d %v", len(near), err)
	}
	// A change posted to the desk is announced as it is kept.
	if _, _, err := d.AddChange(ctx, incident.Change{Producer: "ci", Service: "shop", Title: "shop 2.0"}); err != nil {
		t.Fatal(err)
	}
	if got := changeNotices(t, d, 3); len(got) != 3 || !strings.HasPrefix(got[2], "change.deploy@") {
		t.Errorf("a posted change: %v", got)
	}
}

func TestARefusalForItsContentIsFinal(t *testing.T) {
	cases := []struct {
		name       string
		annals     func(http.ResponseWriter)
		orrery     func(http.ResponseWriter)
		annalsWant string
		orreryWant string
	}{
		{"annals and the hub refuse what the event says",
			func(w http.ResponseWriter) {
				w.WriteHeader(http.StatusUnprocessableEntity)
				_, _ = w.Write([]byte(`{"index":0,"status":"refused","reason":"bad_label","error":"label is bad"}`))
			},
			func(w http.ResponseWriter) {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":"events[0]: of.key names no change this hub stated","index":0}`))
			}, "refused", "refused"},
		{"a refusal of the body, not an event, and a route not there yet",
			func(w http.ResponseWriter) {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":"bad json","reason":"bad_json"}`))
			},
			func(w http.ResponseWriter) {
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"error":"Not found"}`))
			}, "pending", "pending"},
		{"a 400 that names no event, and a server failing",
			func(w http.ResponseWriter) { w.WriteHeader(http.StatusInternalServerError) },
			func(w http.ResponseWriter) {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":"The body is {\"events\": [...]}"}`))
			}, "pending", "pending"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			var mu sync.Mutex
			posts := map[string]int{}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				posts[r.URL.Path]++
				mu.Unlock()
				if r.URL.Path == "/v1/events" {
					tc.annals(w)
					return
				}
				tc.orrery(w)
			}))
			defer srv.Close()
			log := slog.New(slog.NewTextHandler(io.Discard, nil))
			poster := annals.New(srv.URL, "annals-token", log, func(context.Context, string) {})
			mem := signals.NewMemory()
			mem.Set(shopRestarts, 0)
			d := watchDesk(t, filepath.Join(t.TempDir(), "d.db"), hubFor(t).URL, mem, poster)
			d.orrery = orrery.New(orrery.Config{URL: srv.URL, Token: "read", PushToken: "push"}, log, func(context.Context, string) {})
			watchSettings(t, d, signals.Signal{Blueprint: "k8s_workload", Signal: "restarts", Kinds: []string{"stops"}, Store: "prom", Query: restarts})
			c := changetest.New("orrery", "run-9", []change.Ref{shopPods}, changetest.Stops(shopPods))
			at := d.Now()
			if _, err := d.TakeChangeEvents(ctx, "orrery", changetest.Raws(c.Stated(at), c.Ended(change.OutcomeOK, at))); err != nil {
				t.Fatal(err)
			}
			advance(d, time.Hour)
			d.WatchChanges(ctx)
			advance(d, 2*time.Hour)
			d.WatchChanges(ctx)
			got := map[string]incident.WatchSend{}
			for _, s := range watchOf(t, d, "run-9").Watch.Sends {
				got[s.Target] = s
			}
			if s := got[SendAnnals]; s.State != tc.annalsWant || s.LastError == "" {
				t.Errorf("annals: %+v", s)
			}
			if s := got[SendOrrery]; s.State != tc.orreryWant || s.LastError == "" {
				t.Errorf("orrery: %+v", s)
			}
			mu.Lock()
			defer mu.Unlock()
			if tc.annalsWant == "refused" && posts["/v1/events"] != 1 {
				t.Errorf("a final refusal is never tried again: annals had %d posts", posts["/v1/events"])
			}
			if tc.orreryWant == "refused" && posts["/v1/ingest/change-events"] != 1 {
				t.Errorf("a final refusal is never tried again: the hub had %d posts", posts["/v1/ingest/change-events"])
			}
		})
	}
}

func TestTheWatchReadsOnlyTheQueriesWhoseWhereTheSubjectMatches(t *testing.T) {
	ctx := context.Background()
	hub := hubFor(t)
	mem := signals.NewMemory()
	mem.Set(`availability{app="shop"}`, 99.5)
	mem.Set(`errors{app="shop"}`, 7)
	d := watchDesk(t, filepath.Join(t.TempDir(), "d.db"), hub.URL, mem, nil)
	full := 100.0
	watchSettings(t, d,
		signals.Signal{Blueprint: "k8s_workload", Where: map[string]string{"labels.app": "shop"}, Signal: "availability", Kinds: []string{"stops"}, Store: "prom", Query: `availability{app="{labels.app}"}`, Below: &full},
		signals.Signal{Blueprint: "k8s_workload", Where: map[string]string{"labels.app": "till"}, Signal: "errors", Kinds: []string{"stops"}, Store: "prom", Query: `errors{app="{labels.app}"}`},
	)
	c := changetest.New("orrery", "run-where", []change.Ref{shopPods}, changetest.Stops(shopPods))
	at := d.Now()
	if _, err := d.TakeChangeEvents(ctx, "orrery", changetest.Raws(c.Stated(at), c.Routed(change.RoutePeople, at), c.Ended(change.OutcomeOK, at))); err != nil {
		t.Fatal(err)
	}
	advance(d, 30*time.Minute)
	d.WatchChanges(ctx)
	w := watchOf(t, d, "run-where").Watch
	if w.State != incident.WatchDone || len(w.Sights) != 1 {
		t.Fatalf("%+v", w)
	}
	if s := w.Sights[0]; s.Verdict != change.VerdictHarm || len(s.Signals) != 1 || s.Signals[0] != "availability" {
		t.Errorf("only the shop's query is read, and under 100 is harm: %+v", s)
	}
	for _, q := range mem.Asked {
		if strings.HasPrefix(q, "errors") {
			t.Errorf("a query whose where the subject does not match was read: %s", q)
		}
	}
}

// A write nobody stated is a change of its own, watched at once for every
// disruption kind over the longest window, joined to incidents as any
// change is, never a miss, and its verdict names the write and goes to
// Annals alone, since it earns no proof.
func TestAnUnstatedChangeIsWatchedForEveryKind(t *testing.T) {
	ctx := context.Background()
	hub := hubFor(t, [3]string{"k8s_workload:home/shop/shop", "workload", "sw_workload:shop"})
	mem := signals.NewMemory()
	mem.Set(shopRestarts, 0)
	d := watchDesk(t, filepath.Join(t.TempDir(), "d.db"), hub.URL, mem, nil)
	watchSettings(t, d, signals.Signal{Blueprint: "k8s_workload", Signal: "restarts", Kinds: []string{"stops"}, Store: "prom", Query: restarts})
	at := d.Now()
	if _, err := d.TakeChangeEvents(ctx, "orrery", changetest.Raws(changetest.Written("orrery", "write:cloud:w1", shopPods, at, nil))); err != nil {
		t.Fatal(err)
	}
	c, err := d.Store.ChangeByRecord(ctx, d.Store.DB(), change.EventRef{Sender: "orrery", Key: "write:cloud:w1"})
	if err != nil {
		t.Fatal(err)
	}
	if c.Kind != incident.ChangeKindUnstated || c.By != "user@example.com" || c.Digest != "" || !c.Touches([]change.Ref{shopPods}) {
		t.Fatalf("the unstated change: %+v", c)
	}
	if c.Watch == nil || !c.Watch.From.Equal(at) || !c.Watch.Due.Equal(at.Add(2*time.Hour)) {
		t.Fatalf("watched from the write over the longest window: %+v", c.Watch)
	}

	advance(d, 10*time.Minute)
	on, err := d.Open(ctx, OpenRequest{Title: "shop is slow", Service: "shop", Severity: incident.Critical}, incident.SourceAPI, incident.System("ci"))
	if err != nil {
		t.Fatal(err)
	}
	on.Workload = "shop"
	if err := d.Store.Update(ctx, d.Store.DB(), on); err != nil {
		t.Fatal(err)
	}
	near, err := d.ChangesNear(ctx, on)
	if err != nil || len(near) != 1 || near[0].Kind != incident.ChangeKindUnstated {
		t.Errorf("the incident shows the unstated change: %+v %v", near, err)
	}
	advance(d, 2*time.Hour)
	d.WatchChanges(ctx)
	c, _ = d.Store.ChangeByRecord(ctx, d.Store.DB(), change.EventRef{Sender: "orrery", Key: "write:cloud:w1"})
	w := c.Watch
	kinds := map[string]string{}
	for _, s := range w.Sights {
		if s.Subject == shopPods {
			kinds[s.Kind] = s.Verdict
		}
	}
	if w.State != incident.WatchDone || kinds["stops"] != change.VerdictClean || kinds["cuts"] != change.VerdictBlind || len(w.Incidents) != 1 {
		t.Errorf("every disruption kind seen, blind where it could not look, the incident joined: %+v", w)
	}
	for _, s := range w.Sends {
		if s.Target == SendOrrery {
			t.Errorf("an unstated change's verdict is never laid on safe paths: %+v", w.Sends)
		}
	}
	var body []byte
	if err := d.Store.DB().QueryRow(`SELECT body FROM change_events WHERE event = ?`, change.EventObserved).Scan(&body); err != nil {
		t.Fatal(err)
	}
	ev, err := change.Decode(body)
	if err != nil {
		t.Fatal(err)
	}
	obs := ev.(*change.Observed)
	if obs.Of.Event != change.EventWritten || obs.Of.Key != "write:cloud:w1" || obs.Digest != "" || obs.Validate(nil) != nil {
		t.Errorf("the verdict names the write: %+v", obs.Header)
	}
	if alerts := alertsRaised(t, d, 0); len(alerts) != 0 {
		t.Errorf("an unstated change is never a miss: %v", alerts)
	}
}

// A write nobody stated that the watch could see none of raises no
// warning: nothing was stated ahead to act on. Annals counts it with the
// unstated changes each week instead.
func TestAnUnstatedChangeNothingCouldWatchRaisesNoWarning(t *testing.T) {
	ctx := context.Background()
	hub := hubFor(t)
	mem := signals.NewMemory()
	mem.Fail(`restarts{workload="home/shop/shop"}`, errors.New("connection refused"))
	d := watchDesk(t, filepath.Join(t.TempDir(), "d.db"), hub.URL, mem, nil)
	watchSettings(t, d, signals.Signal{Blueprint: "k8s_workload", Signal: "restarts", Kinds: []string{"stops"}, Store: "nowhere", Query: restarts})
	at := d.Now()
	if _, err := d.TakeChangeEvents(ctx, "orrery", changetest.Raws(changetest.Written("orrery", "write:cloud:w2", shopPods, at, nil))); err != nil {
		t.Fatal(err)
	}
	advance(d, 3*time.Hour)
	d.WatchChanges(ctx)
	c, err := d.Store.ChangeByRecord(ctx, d.Store.DB(), change.EventRef{Sender: "orrery", Key: "write:cloud:w2"})
	if err != nil {
		t.Fatal(err)
	}
	if c.Watch == nil || c.Watch.State != incident.WatchDone || c.Watch.Verdict != change.VerdictBlind {
		t.Fatalf("the watch closed blind: %+v", c.Watch)
	}
	if alerts := alertsRaised(t, d, 1); len(alerts) != 0 {
		t.Errorf("an unstated change nothing could watch warns no one: %v", alerts)
	}
}

// A write a gated run made is kept with that run's change, and starts no
// change of its own.
func TestAMatchedWriteIsItsRunsChange(t *testing.T) {
	ctx := context.Background()
	d := watchDesk(t, filepath.Join(t.TempDir(), "d.db"), hubFor(t).URL, signals.NewMemory(), nil)
	c := changetest.New("orrery", "run-9", []change.Ref{shopPods}, changetest.Stops(shopPods))
	at := d.Now()
	if _, err := d.TakeChangeEvents(ctx, "orrery", changetest.Raws(c.Stated(at), changetest.Written("orrery", "write:cloud:w2", shopPods, at, &c))); err != nil {
		t.Fatal(err)
	}
	got := watchOf(t, d, "run-9")
	if len(got.Events) != 2 || got.Events[1].Event != change.EventWritten {
		t.Errorf("the write is the run's: %+v", got.Events)
	}
	if _, err := d.Store.ChangeByRecord(ctx, d.Store.DB(), change.EventRef{Sender: "orrery", Key: "write:cloud:w2"}); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("a matched write makes no change of its own: %v", err)
	}
}
