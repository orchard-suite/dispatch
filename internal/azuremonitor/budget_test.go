package azuremonitor_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/orchard-suite/dispatch/internal/azuremonitor"
)

const shopSubscription = "/subscriptions/aaaa0a0a-bb1b-cc2c-dd3d-eeeeee4e4e4e"

// budgetAlert is Cost Management's budget alert, as an action group posts
// it, for a threshold type, a scope, a fired time, and a condition (JSON:
// "Fired" or null).
func budgetAlert(t *testing.T, threshold, scope, fired, condition string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "budget.json"))
	if err != nil {
		t.Fatal(err)
	}
	return strings.NewReplacer("THRESHOLD", threshold, "SCOPE", scope, "FIRED", fired, "CONDITION", condition).Replace(string(raw))
}

func TestABudgetAlertIsAboutItsScope(t *testing.T) {
	actual := parse(t, budgetAlert(t, "Actual", shopSubscription+"/", "2026-12-04T09:00:00Z", `"Fired"`)).Alert()
	want := map[string]string{
		"alertname": "Budget shop-monthly, 2026-12", "severity": "critical", "page": "true", "budget": "shop-monthly",
		"threshold_type": "actual", azuremonitor.ResourceIDLabel: shopSubscription,
		"service": "aaaa0a0a-bb1b-cc2c-dd3d-eeeeee4e4e4e", "azure_resource": "aaaa0a0a-bb1b-cc2c-dd3d-eeeeee4e4e4e",
	}
	for k, v := range want {
		if actual.Labels[k] != v {
			t.Errorf("%s = %q, want %q", k, actual.Labels[k], v)
		}
	}
	if got := actual.Annotations["summary"]; got != "Budget shop-monthly: actual spend $412.50, past the $400.00 alert threshold of a $500.00 budget" {
		t.Errorf("actual title %q", got)
	}
	if !actual.Firing() || actual.StartsAt != time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC) {
		t.Errorf("firing %+v", actual)
	}

	forecast := parse(t, budgetAlert(t, "Forecasted", shopSubscription+"/", "2026-12-02T09:00:00Z", `null`)).Alert()
	if forecast.Labels["severity"] != "warning" || forecast.Labels["page"] != "true" || forecast.Labels["threshold_type"] != "forecasted" {
		t.Errorf("a forecast is lower than an actual and still pages: %v", forecast.Labels)
	}
	if got := forecast.Annotations["summary"]; got != "Budget shop-monthly: forecast to reach $620.00 this period, past the $400.00 alert threshold of a $500.00 budget" {
		t.Errorf("forecast title %q", got)
	}
	if forecast.Name() != actual.Name() || forecast.Fingerprint == actual.Fingerprint {
		t.Errorf("one budget's month shares a name, and its forecast and actual are two alerts: %q %q", forecast.Fingerprint, actual.Fingerprint)
	}
	next := parse(t, budgetAlert(t, "Actual", shopSubscription+"/", "2027-01-03T09:00:00Z", `"Fired"`)).Alert()
	if next.Name() != "Budget shop-monthly, 2027-01" {
		t.Errorf("next month is another name: %q", next.Name())
	}

	group := parse(t, budgetAlert(t, "Actual", shopSubscription+"/resourceGroups/shop-prod/", "2026-12-04T09:00:00Z", `"Fired"`)).Alert()
	if group.Labels[azuremonitor.ResourceIDLabel] != shopSubscription+"/resourceGroups/shop-prod" || group.Labels["service"] != "shop-prod" {
		t.Errorf("a resource group's budget is about the group: %v", group.Labels)
	}
}

func TestABudgetAlertMustNameItsBudgetAndScope(t *testing.T) {
	good := budgetAlert(t, "Actual", shopSubscription+"/", "2026-12-04T09:00:00Z", `"Fired"`)
	for name, body := range map[string]string{
		"no scope":  strings.Replace(good, `"Scope": "`+shopSubscription+`/"`, `"Scope": ""`, 1),
		"no budget": strings.Replace(good, `"BudgetName": "shop-monthly"`, `"BudgetName": null`, 1),
		"resolved":  strings.Replace(good, `"monitorCondition": "Fired"`, `"monitorCondition": "Resolved"`, 1),
	} {
		if body == good {
			t.Fatalf("%s: the fixture did not change", name)
		}
		if _, err := azuremonitor.Parse(strings.NewReader(body)); err == nil {
			t.Errorf("%s was taken", name)
		}
	}
}
