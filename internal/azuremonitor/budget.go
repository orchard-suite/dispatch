package azuremonitor

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/orchard-suite/dispatch/internal/alertmanager"
)

// CostAlerts is the monitoring service of a Cost Management alert, such as
// a budget's. Its essentials name no rule, severity, or target: what it
// is about is only in its alert context.
const CostAlerts = "CostAlerts"

// ResourceIDLabel is the label that holds the full Azure resource id an
// alert is about: the resource it fired on, or the scope a budget covers.
// The desk looks it up in the catalog to find the thing and who answers
// for it.
const ResourceIDLabel = "azure_resource_id"

// Budget is a budget alert's context, as Cost Management sends it. Amounts
// are text with their currency sign, such as "$1,200.00".
type Budget struct {
	Scope                       string `json:"Scope"`
	ThresholdType               string `json:"ThresholdType"`
	BudgetName                  string `json:"BudgetName"`
	BudgetID                    string `json:"BudgetId"`
	BudgetThreshold             string `json:"BudgetThreshold"`
	NotificationThresholdAmount string `json:"NotificationThresholdAmount"`
	SpentAmount                 string `json:"SpentAmount"`
	ForecastedTotalForPeriod    string `json:"ForecastedTotalForPeriod"`
	Unit                        string `json:"Unit"`
}

// Forecasted says whether the alert is about what the period will cost,
// not what it has cost so far.
func (b Budget) Forecasted() bool { return strings.EqualFold(b.ThresholdType, "Forecasted") }

// cost says whether the alert is Cost Management's.
func (p Payload) cost() bool {
	return strings.EqualFold(p.Data.Essentials.MonitoringService, CostAlerts)
}

// Budget reads a cost alert's budget.
func (p Payload) Budget() (Budget, error) {
	var ctx struct {
		AlertData Budget `json:"AlertData"`
	}
	if err := json.Unmarshal(p.Data.AlertContext, &ctx); err != nil {
		return Budget{}, fmt.Errorf("the budget alert's context: %w", err)
	}
	b := ctx.AlertData
	b.Scope = strings.TrimRight(strings.TrimSpace(b.Scope), "/")
	return b, nil
}

// checkBudget takes a cost alert that names its budget and the scope it
// covers. Cost Management sends no resolve, and may send no condition.
func (p Payload) checkBudget() error {
	b, err := p.Budget()
	switch {
	case err != nil:
		return err
	case b.BudgetName == "":
		return errors.New("the budget alert names no BudgetName")
	case b.Scope == "":
		return errors.New("the budget alert names no Scope")
	}
	if c := p.Data.Essentials.MonitorCondition; c != "" && c != "Fired" {
		return fmt.Errorf("a budget alert's monitorCondition must be Fired or empty, not %q", c)
	}
	return nil
}

// budgetAlert is a budget alert as the desk's alert. Its thing is the
// scope the budget covers: the subscription, or the resource group when
// the scope names one. Its name holds the budget and the month it fired
// in, so a forecast and a later actual alert for the same budget and
// month fold into one incident, and next month's opens a new one. An
// actual alert is critical and a forecast a warning; both page, since an
// estate points a budget at the desk to be told.
func (p Payload) budgetAlert() alertmanager.Alert {
	e := p.Data.Essentials
	b, _ := p.Budget()
	fired := when(e.FiredDateTime)
	if fired.IsZero() {
		fired = time.Now().UTC()
	}
	name := fmt.Sprintf("Budget %s, %s", b.BudgetName, fired.Format("2006-01"))
	labels := map[string]string{}
	p.customLabels(labels)
	setDefault(labels, "alertname", name)
	severity, threshold := "critical", "actual"
	if b.Forecasted() {
		severity, threshold = "warning", "forecasted"
	}
	setDefault(labels, "severity", severity)
	setDefault(labels, "page", "true")
	setDefault(labels, "budget", b.BudgetName)
	setDefault(labels, "threshold_type", threshold)
	setDefault(labels, "azure_resource", lastSegment(b.Scope))
	setDefault(labels, "service", lastSegment(b.Scope))
	annotations := map[string]string{"summary": b.title()}
	setDefault(annotations, "description", e.Description)
	setDefault(annotations, "budget_id", b.BudgetID)
	setDefault(annotations, "budget", b.BudgetThreshold)
	setDefault(annotations, "alert_threshold", b.NotificationThresholdAmount)
	setDefault(annotations, "spent", b.SpentAmount)
	setDefault(annotations, "forecast", b.ForecastedTotalForPeriod)
	setDefault(annotations, "unit", b.Unit)
	a := alertmanager.Alert{
		Status:      "firing",
		Labels:      labels,
		Annotations: annotations,
		StartsAt:    fired,
		Fingerprint: fingerprint(name, labels),
	}
	labels[ResourceIDLabel] = b.Scope
	return a
}

// title says which budget, whether it is spent or forecast, and the
// amounts: what it has reached, the threshold that alerted, and the
// budget.
func (b Budget) title() string {
	var reached string
	switch {
	case b.Forecasted() && b.ForecastedTotalForPeriod != "":
		reached = "forecast to reach " + b.ForecastedTotalForPeriod + " this period"
	case b.Forecasted():
		reached = "forecast past its threshold"
	case b.SpentAmount != "":
		reached = "actual spend " + b.SpentAmount
	default:
		reached = "actual spend past its threshold"
	}
	t := "Budget " + b.BudgetName + ": " + reached
	if b.NotificationThresholdAmount != "" {
		t += ", past the " + b.NotificationThresholdAmount + " alert threshold"
	}
	if b.BudgetThreshold != "" {
		t += " of a " + b.BudgetThreshold + " budget"
	}
	return t
}
