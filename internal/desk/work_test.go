package desk

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/orchard-suite/dispatch/internal/incident"
	"github.com/orchard-suite/dispatch/internal/orrery"
	"github.com/orchard-suite/dispatch/internal/vantage"
)

// workHub stands in for the catalog and a Vantage hub: workloads and their
// programs, each program's scope text, and the items opened.
type workHub struct {
	mu       sync.Mutex
	programs map[string]string // workload key to program key
	work     map[string]string // program key to the work kind of the workspace serving it
	opened   []map[string]any
	done     map[string]bool
}

func (h *workHub) catalog(w http.ResponseWriter, r *http.Request) {
	h.mu.Lock()
	defer h.mu.Unlock()
	key, ok := strings.CutPrefix(r.URL.Path, "/v1/entities/sw_workload/")
	program, known := h.programs[key]
	if !ok || !known {
		http.NotFound(w, r)
		return
	}
	rel := map[string]any{}
	if program != "" {
		rel["program"] = []map[string]string{{"blueprint": "program", "key": program}}
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"title": key, "fields": map[string]any{}, "relations": rel})
}

func (h *workHub) vantage(w http.ResponseWriter, r *http.Request) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if r.Header.Get("Authorization") != "Bearer desk-token" {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/api/v1/text/read":
		program := strings.TrimPrefix(r.URL.Query().Get("address"), "scopes/program:")
		text := "---\nscope: program:" + program + "\nkind: program\nworkspaces:\n  - " + program + "-docs\nserved_by:\n  - " + program + "-ops\n"
		if kind := h.work[program]; kind != "" {
			text += "work:\n  " + program + "-ops: " + kind + "\n"
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"address": "scopes/program:" + program, "text": text + "---\n\n## Description\n"})
	case r.Method == http.MethodPut && r.URL.Path == "/api/v1/items":
		var in map[string]any
		_ = json.NewDecoder(r.Body).Decode(&in)
		// The hub refuses an item write without a key that makes a second
		// send land once.
		if r.Header.Get("Idempotency-Key") != in["ref"] {
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "every write to an item carries an Idempotency-Key header"})
			return
		}
		for i, o := range h.opened {
			if o["ref"] == in["ref"] {
				_ = json.NewEncoder(w).Encode(map[string]any{"status": "repeat", "key": keyOf(in["kind"], i)})
				return
			}
		}
		h.opened = append(h.opened, in)
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{"status": "done", "key": keyOf(in["kind"], len(h.opened)-1)})
	case r.Method == http.MethodGet && r.URL.Path == "/api/v1/items":
		var items []map[string]any
		for _, k := range strings.Split(r.URL.Query().Get("keys"), ",") {
			class := "not-started"
			if h.done[k] {
				class = "done"
			}
			items = append(items, map[string]any{"card": map[string]string{"key": k, "class": class}})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"items": items})
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func keyOf(kind any, i int) string {
	k, _ := kind.(string)
	return k + "-" + string(rune('1'+i))
}

func useWorkHub(t *testing.T, d *Desk, h *workHub) {
	t.Helper()
	cat := httptest.NewServer(http.HandlerFunc(h.catalog))
	hub := httptest.NewServer(http.HandlerFunc(h.vantage))
	t.Cleanup(cat.Close)
	t.Cleanup(hub.Close)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	d.orrery = orrery.New(orrery.Config{URL: cat.URL, Token: "read"}, log, func(context.Context, string) {})
	c := vantage.New(hub.URL, "desk-token")
	c.UseHTTP(hub.Client())
	d.UseWork(c, d.orrery)
}

// item waits for an incident's one action item to satisfy ok.
func item(t *testing.T, d *Desk, id int64, ok func(incident.ActionItem) bool) incident.ActionItem {
	t.Helper()
	var items []incident.ActionItem
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if items, _ = d.Store.ActionItems(context.Background(), id); len(items) == 1 && ok(items[0]) {
			return items[0]
		}
	}
	t.Fatalf("action items %+v", items)
	return incident.ActionItem{}
}

// timeline waits for a note on an incident that holds want.
func timeline(t *testing.T, d *Desk, id int64, want string) {
	t.Helper()
	var events []incident.Event
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		events, _ = d.Store.Events(context.Background(), id)
		for _, e := range events {
			if e.Kind == incident.EventNote && e.Actor == Machine && strings.Contains(e.Text, want) {
				return
			}
		}
	}
	t.Fatalf("no note with %q in %+v", want, events)
}

func TestAnActionItemOpensInItsProgramsWorkKindAndClosesWithIt(t *testing.T) {
	d := newDesk(t)
	ctx := context.Background()
	h := &workHub{programs: map[string]string{"shop": "shop"}, work: map[string]string{"shop": "OPS"}, done: map[string]bool{}}
	useWorkHub(t, d, h)
	inc, _ := d.Open(ctx, OpenRequest{Title: "Checkout slow", Service: "shop"}, incident.SourceDesk, incident.Person("a@example.com"))
	if inc.Workload != "shop" {
		t.Fatalf("a service the catalog holds as a workload is that workload: %q", inc.Workload)
	}
	if err := d.AddAction(ctx, inc.ID, "Add a cache alert", "a@example.com", "a@example.com"); err != nil {
		t.Fatal(err)
	}
	got := item(t, d, inc.ID, func(a incident.ActionItem) bool { return a.WorkItem != "" })
	if got.WorkItem != "OPS-1" || !strings.HasSuffix(got.WorkURL, "/w/shop-ops/work/OPS-1") {
		t.Errorf("tracked as %q at %q", got.WorkItem, got.WorkURL)
	}
	timeline(t, d, inc.ID, "tracked as OPS-1 in shop-ops")
	h.mu.Lock()
	opened := h.opened[0]
	h.mu.Unlock()
	if opened["kind"] != "OPS" || opened["scope"] != "program:shop" || opened["title"] != "Add a cache alert" ||
		opened["ref"] != "dispatch/incidents/1/actions/1" || !strings.Contains(opened["body"].(string), "https://dispatch.test/incidents/1") {
		t.Errorf("opened %+v", opened)
	}

	d.SyncWork(ctx)
	if got = item(t, d, inc.ID, func(incident.ActionItem) bool { return true }); got.Done {
		t.Fatal("done while its item is not")
	}
	h.mu.Lock()
	h.done["OPS-1"] = true
	h.mu.Unlock()
	d.SyncWork(ctx)
	if got = item(t, d, inc.ID, func(incident.ActionItem) bool { return true }); !got.Done {
		t.Error("the item's done ticks it off")
	}
	timeline(t, d, inc.ID, "OPS-1 is done")
}

func TestAProgramWithNoWorkKindSaysSoAndOpensOnceItHasOne(t *testing.T) {
	d := newDesk(t)
	ctx := context.Background()
	h := &workHub{programs: map[string]string{"lab": "lab"}, work: map[string]string{}, done: map[string]bool{}}
	useWorkHub(t, d, h)
	inc, _ := d.Open(ctx, OpenRequest{Title: "Lab down", Service: "lab"}, incident.SourceDesk, incident.Person("a@example.com"))
	if err := d.AddAction(ctx, inc.ID, "Watch the lab", "", "a@example.com"); err != nil {
		t.Fatal(err)
	}
	timeline(t, d, inc.ID, "program:lab has no workspace that names a work kind")
	h.mu.Lock()
	if len(h.opened) != 0 {
		t.Errorf("opened %+v", h.opened)
	}
	h.work["lab"] = "LAB"
	h.mu.Unlock()
	d.SyncWork(ctx)
	if got := item(t, d, inc.ID, func(incident.ActionItem) bool { return true }); got.WorkItem != "LAB-1" {
		t.Errorf("once the program names a work kind it opens: %+v", got)
	}
	timeline(t, d, inc.ID, "tracked as LAB-1")
}

func TestAServiceOffTheCatalogHasNoProgram(t *testing.T) {
	d := newDesk(t)
	ctx := context.Background()
	h := &workHub{programs: map[string]string{}, work: map[string]string{}, done: map[string]bool{}}
	useWorkHub(t, d, h)
	inc, _ := d.Open(ctx, OpenRequest{Title: "Odd", Service: "garage"}, incident.SourceDesk, incident.Person("a@example.com"))
	if inc.Workload != "" {
		t.Errorf("no workload by that key: %q", inc.Workload)
	}
	if err := d.AddAction(ctx, inc.ID, "Look", "", "a@example.com"); err != nil {
		t.Fatal(err)
	}
	timeline(t, d, inc.ID, "on no catalog workload")
}
