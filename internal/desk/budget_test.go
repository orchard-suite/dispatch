package desk

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/orchard-suite/dispatch/internal/alertmanager"
	"github.com/orchard-suite/dispatch/internal/annals"
	"github.com/orchard-suite/dispatch/internal/azuremonitor"
	"github.com/orchard-suite/dispatch/internal/incident"
	"github.com/orchard-suite/dispatch/internal/metrics"
	"github.com/orchard-suite/dispatch/internal/notice"
	"github.com/orchard-suite/dispatch/internal/notify"
	"github.com/orchard-suite/dispatch/internal/orrery"
	"github.com/orchard-suite/dispatch/internal/outbox"
	"github.com/orchard-suite/dispatch/internal/seal"
	"github.com/orchard-suite/dispatch/internal/store"
)

const shopSubscription = "/subscriptions/aaaa0a0a-bb1b-cc2c-dd3d-eeeeee4e4e4e"

// budget reads Cost Management's budget alert for a threshold type, a
// scope, and when it fired, as the desk's alert.
func budget(t *testing.T, threshold, scope string, fired time.Time) alertmanager.Alert {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "azuremonitor", "testdata", "budget.json"))
	if err != nil {
		t.Fatal(err)
	}
	body := strings.NewReplacer("THRESHOLD", threshold, "SCOPE", scope+"/", "FIRED", fired.Format(time.RFC3339), "CONDITION", `"Fired"`).Replace(string(raw))
	p, err := azuremonitor.Parse(strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	return p.Alert()
}

// azureCatalog holds the shop's subscription, its production resource
// group on the shop workload, and the workload in the shop program.
func azureCatalog(t *testing.T) string {
	t.Helper()
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/v1/entities" {
			var filter struct {
				Search string `json:"search"`
			}
			_ = json.Unmarshal([]byte(r.URL.Query().Get("filter")), &filter)
			switch {
			case r.URL.Query().Get("blueprint") == "azure_subscription" && strings.EqualFold(filter.Search, shopSubscription):
				io.WriteString(w, `{"entities":[{"blueprint":"azure_subscription","key":"aaaa0a0a-bb1b-cc2c-dd3d-eeeeee4e4e4e","title":"Shop","fields":{"resource_id":"`+shopSubscription+`"}}]}`)
			case r.URL.Query().Get("blueprint") == "azure_resource_group":
				io.WriteString(w, `{"entities":[{"blueprint":"azure_resource_group","key":"aaaa0a0a-bb1b-cc2c-dd3d-eeeeee4e4e4e/shop-prod","fields":{"resource_id":"`+shopSubscription+`/resourceGroups/shop-prod"},"relations":{"workload":[{"blueprint":"sw_workload","key":"shop"}]}}]}`)
			default:
				io.WriteString(w, `{"entities":[]}`)
			}
			return
		}
		body := map[string]string{
			"/v1/entities/azure_resource_group/aaaa0a0a-bb1b-cc2c-dd3d-eeeeee4e4e4e/shop-prod": `{"relations":{"subscription":[{"blueprint":"azure_subscription","key":"aaaa0a0a-bb1b-cc2c-dd3d-eeeeee4e4e4e"}],"workload":[{"blueprint":"sw_workload","key":"shop"}]}}`,
			"/v1/entities/sw_workload/shop": `{"relations":{"program":[{"blueprint":"program","key":"shop"}]}}`,
		}[r.URL.Path]
		if body == "" {
			http.NotFound(w, r)
			return
		}
		io.WriteString(w, body)
	}))
	t.Cleanup(hub.Close)
	return hub.URL
}

// budgetDesk is a desk whose catalog and outbox read the Azure catalog.
func budgetDesk(t *testing.T) *Desk {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "dispatch.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	log := slog.New(slog.DiscardHandler)
	quiet := func(context.Context, string) {}
	cat := orrery.New(orrery.Config{URL: azureCatalog(t), Token: "read"}, log, quiet)
	sealer, _ := seal.New("k")
	box := outbox.New(st, sealer, cat.Reach, log, quiet)
	var d *Desk
	mt, err := metrics.New(func() metrics.Stats { return d.Stats() })
	if err != nil {
		t.Fatal(err)
	}
	d = New(st, mt, notify.New("", log, quiet), cat, annals.New("", "", log, quiet), box, log, "https://dispatch.test")
	shareClock(d, box, time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC))
	return d
}

// pagedBy makes a chain of one person and pages it with every incident
// about the anchor.
func pagedBy(t *testing.T, d *Desk, person, anchor string) {
	t.Helper()
	ctx := context.Background()
	slug := strings.Split(person, "@")[0]
	if err := d.Store.SaveChain(ctx, notice.Chain{Slug: slug, Name: slug, Steps: []notice.Step{{Targets: []notice.Target{{Person: person}}, Wait: 5}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.outbox.AddSubscription(ctx, notice.Subscription{Target: &notice.Target{Chain: slug}, Topics: []string{"incident.opened"}, Anchor: anchor}); err != nil {
		t.Fatal(err)
	}
}

func TestABudgetAlertPagesWhoeverAnswersForItsSubscription(t *testing.T) {
	d := budgetDesk(t)
	pagedBy(t, d, "billing@example.com", "azure_subscription:aaaa0a0a-bb1b-cc2c-dd3d-eeeeee4e4e4e")
	pagedBy(t, d, "elsewhere@example.com", "azure_subscription:another")
	ctx := context.Background()
	start := time.Date(2026, 12, 2, 9, 0, 0, 0, time.UTC)

	res, err := d.IngestAlerts(ctx, []alertmanager.Alert{budget(t, "Forecasted", shopSubscription, start)}, "azure-monitor")
	if err != nil || len(res.Opened) != 1 {
		t.Fatalf("a forecast opens an incident: %+v %v", res, err)
	}
	inc, _ := d.Store.Get(ctx, d.Store.DB(), res.Opened[0])
	if inc.Entity != "azure_subscription:aaaa0a0a-bb1b-cc2c-dd3d-eeeeee4e4e4e" || inc.Severity != incident.Warning ||
		inc.Title != "Budget shop-monthly: forecast to reach $620.00 this period, past the $400.00 alert threshold of a $500.00 budget" {
		t.Fatalf("the incident is about the subscription: %+v", inc)
	}
	if list := settle(t, d.Store, "billing@example.com", 1); len(list) != 1 || list[0].Weight != notice.WeightPage {
		t.Fatalf("the subscription's chain is paged: %+v", list)
	}

	advance(d, 48*time.Hour)
	res, err = d.IngestAlerts(ctx, []alertmanager.Alert{budget(t, "Actual", shopSubscription, start.Add(48*time.Hour))}, "azure-monitor")
	if err != nil || len(res.Opened) != 0 || len(res.Updated) != 1 || res.Updated[0] != inc.ID {
		t.Fatalf("the month's actual alert folds into the forecast's incident: %+v %v", res, err)
	}
	if got, _ := d.Store.Get(ctx, d.Store.DB(), inc.ID); got.Alerts != 2 || got.FiringAlerts != 2 {
		t.Errorf("both alerts are on the incident: %+v", got)
	}

	res, _ = d.IngestAlerts(ctx, []alertmanager.Alert{budget(t, "Actual", shopSubscription, start.AddDate(0, 1, 0))}, "azure-monitor")
	if len(res.Opened) != 1 || res.Opened[0] == inc.ID {
		t.Fatalf("next month's alert opens its own incident: %+v", res)
	}
	time.Sleep(50 * time.Millisecond)
	if list, _ := d.Store.Inbox(ctx, "elsewhere@example.com", 50); len(list) != 0 {
		t.Errorf("another subscription's chain is not paged: %+v", list)
	}
}

func TestAResourceGroupsBudgetReachesItsWorkloadsProgram(t *testing.T) {
	d := budgetDesk(t)
	pagedBy(t, d, "shop@example.com", "program:shop")
	ctx := context.Background()
	res, err := d.IngestAlerts(ctx, []alertmanager.Alert{budget(t, "Actual", shopSubscription+"/resourcegroups/SHOP-PROD", d.Now())}, "azure-monitor")
	if err != nil || len(res.Opened) != 1 {
		t.Fatalf("opens: %+v %v", res, err)
	}
	inc, _ := d.Store.Get(ctx, d.Store.DB(), res.Opened[0])
	if inc.Entity != "azure_resource_group:aaaa0a0a-bb1b-cc2c-dd3d-eeeeee4e4e4e/shop-prod" || inc.Workload != "shop" || inc.Severity != incident.Critical {
		t.Fatalf("the incident is about the group and its workload: %+v", inc)
	}
	if list := settle(t, d.Store, "shop@example.com", 1); len(list) != 1 {
		t.Fatalf("the program's chain is paged: %+v", list)
	}
}

// kinds lists the kinds of the events a person's list holds.
func kinds(list []store.InboxLine) map[string]int {
	out := map[string]int{}
	for _, l := range list {
		out[l.Event.Kind]++
	}
	return out
}

func TestASubscriptionTakesActualBudgetOverrunsAlone(t *testing.T) {
	d := budgetDesk(t)
	ctx := context.Background()
	follow := func(person string, match map[string]string) {
		t.Helper()
		if _, err := d.outbox.AddSubscription(ctx, notice.Subscription{Target: &notice.Target{Person: person},
			Topics: []string{"incident.opened", "incident.escalated"}, Match: match}); err != nil {
			t.Fatal(err)
		}
	}
	follow("overruns@example.com", map[string]string{"threshold_type": "actual"})
	follow("forecasts@example.com", map[string]string{"threshold_type": "forecasted"})
	follow("budgets@example.com", map[string]string{"budget": "?*"})
	start := time.Date(2026, 12, 2, 9, 0, 0, 0, time.UTC)

	res, err := d.IngestAlerts(ctx, []alertmanager.Alert{budget(t, "Forecasted", shopSubscription, start)}, "azure-monitor")
	if err != nil || len(res.Opened) != 1 {
		t.Fatalf("a forecast opens an incident: %+v %v", res, err)
	}
	forecast := res.Opened[0]
	if list := settle(t, d.Store, "forecasts@example.com", 1); len(list) != 1 || list[0].Event.Kind != "incident.opened" ||
		list[0].Event.Labels["budget"] != "shop-monthly" || list[0].Event.Labels["threshold_type"] != "forecasted" {
		t.Fatalf("the forecast's opened event carries its budget labels: %+v", list)
	}

	advance(d, 48*time.Hour)
	res, err = d.IngestAlerts(ctx, []alertmanager.Alert{budget(t, "Actual", shopSubscription, start.Add(48*time.Hour))}, "azure-monitor")
	if err != nil || len(res.Updated) != 1 || res.Updated[0] != forecast {
		t.Fatalf("the month's actual alert folds into the forecast's incident: %+v %v", res, err)
	}
	if inc, _ := d.Store.Get(ctx, d.Store.DB(), forecast); inc.Severity != incident.Critical {
		t.Fatalf("the actual alert raises the incident to critical: %+v", inc)
	}
	list := settle(t, d.Store, "overruns@example.com", 1)
	if len(list) != 1 || list[0].Event.Kind != "incident.escalated" || list[0].Event.Severity != "critical" ||
		list[0].Event.Labels["threshold_type"] != "actual" || list[0].Event.Labels["severity"] != "critical" {
		t.Fatalf("the overrun reaches its subscription when it joins the forecast's incident: %+v", list)
	}

	res, _ = d.IngestAlerts(ctx, []alertmanager.Alert{budget(t, "Actual", shopSubscription, start.AddDate(0, 1, 0))}, "azure-monitor")
	if len(res.Opened) != 1 {
		t.Fatalf("next month's actual alert opens its own incident: %+v", res)
	}
	list = settle(t, d.Store, "overruns@example.com", 2)
	if got := kinds(list); len(list) != 2 || got["incident.opened"] != 1 || got["incident.escalated"] != 1 {
		t.Fatalf("an actual alert's own incident reaches the subscription as it opens: %+v", got)
	}

	other := only(payload(t, "alertmanager_firing.json"), "CometSilent")
	if res, _ := d.IngestAlertmanager(ctx, other, "alertmanager"); len(res.Opened) != 1 {
		t.Fatalf("a plain alert opens: %+v", res)
	}
	time.Sleep(100 * time.Millisecond)
	if list, _ := d.Store.Inbox(ctx, "overruns@example.com", 50); len(list) != 2 {
		t.Errorf("neither the forecast nor a plain alert reaches the overrun subscription: %+v", kinds(list))
	}
	if list, _ := d.Store.Inbox(ctx, "forecasts@example.com", 50); len(list) != 1 {
		t.Errorf("only the forecast reaches the forecast subscription: %+v", kinds(list))
	}
	if list, _ := d.Store.Inbox(ctx, "budgets@example.com", 50); len(list) != 3 {
		t.Errorf("every budget event and no plain one reaches budget=?*: %+v", kinds(list))
	}
}
