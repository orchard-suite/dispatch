// Package azuremonitor reads the webhook an Azure Monitor action group
// posts in the common alert schema, and checks the Entra token a secure
// webhook carries. Every alert type reads; a Prometheus rule group's alert
// keeps its own labels and annotations, so it folds like Alertmanager's,
// and a Cost Management budget alert is about the scope its budget covers.
package azuremonitor

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/orchard-suite/dispatch/internal/alertmanager"
	"github.com/orchard-suite/dispatch/internal/signed"
)

// SchemaID is the common alert schema's id. An action group sends it when
// the receiver has the common alert schema turned on.
const SchemaID = "azureMonitorCommonAlertSchema"

// MaxBody is the largest webhook body read. One alert is a few kilobytes.
const MaxBody = 1 << 20

// maxLabels bounds the labels an alert carries onto the desk.
const maxLabels = 40

// ErrSchema is a body that is not the common alert schema.
var ErrSchema = errors.New("the body is not an Azure Monitor alert in the common alert schema")

// Payload is one alert, as the action group sends it.
type Payload struct {
	SchemaID string `json:"schemaId"`
	Data     struct {
		Essentials       Essentials        `json:"essentials"`
		AlertContext     json.RawMessage   `json:"alertContext"`
		CustomProperties map[string]string `json:"customProperties"`
	} `json:"data"`
}

// Essentials are the fields every alert type shares.
type Essentials struct {
	AlertID           string   `json:"alertId"`
	AlertRule         string   `json:"alertRule"`
	Severity          string   `json:"severity"`
	SignalType        string   `json:"signalType"`
	MonitorCondition  string   `json:"monitorCondition"`
	MonitoringService string   `json:"monitoringService"`
	AlertTargetIDs    []string `json:"alertTargetIDs"`
	FiredDateTime     string   `json:"firedDateTime"`
	ResolvedDateTime  string   `json:"resolvedDateTime"`
	Description       string   `json:"description"`
	InvestigationLink string   `json:"investigationLink"`
}

// prometheus is the alert context of a Prometheus rule group's alert.
type prometheus struct {
	Labels      map[string]string `json:"labels"`
	Annotations map[string]string `json:"annotations"`
	Expression  string            `json:"expression"`
	Value       string            `json:"expressionValue"`
}

// Parse reads and checks a webhook body.
func Parse(r io.Reader) (Payload, error) {
	var p Payload
	if err := json.NewDecoder(io.LimitReader(r, MaxBody)).Decode(&p); err != nil {
		return p, fmt.Errorf("%w: %v", ErrSchema, err)
	}
	e := p.Data.Essentials
	if p.SchemaID != SchemaID {
		return p, fmt.Errorf("%w: schemaId is %q", ErrSchema, p.SchemaID)
	}
	if p.cost() {
		return p, p.checkBudget()
	}
	switch {
	case e.AlertRule == "":
		return p, errors.New("the alert names no alertRule")
	case e.MonitorCondition != "Fired" && e.MonitorCondition != "Resolved":
		return p, fmt.Errorf("monitorCondition must be Fired or Resolved, not %q", e.MonitorCondition)
	}
	return p, nil
}

// Severity is the desk's severity for an Azure severity: Sev0 and Sev1 are
// critical, Sev2 a warning, and the rest info.
func Severity(sev string) string {
	switch sev {
	case "Sev0", "Sev1":
		return "critical"
	case "Sev2":
		return "warning"
	}
	return "info"
}

// Alert is the desk's alert. A Prometheus alert keeps its labels and
// annotations; any other alert is named by its rule, and its service is
// the customProperties' service, else the name of the resource it fired
// on. Custom properties become labels, so an action rule can add
// notify=sms or a severity; they never rename the alert. The fingerprint is the rule and its labels, so a firing and
// its resolve thread together, as Alertmanager's do.
func (p Payload) Alert() alertmanager.Alert {
	if p.cost() {
		return p.budgetAlert()
	}
	e := p.Data.Essentials
	labels := map[string]string{}
	annotations := map[string]string{}
	if strings.EqualFold(e.MonitoringService, "Prometheus") {
		var ctx prometheus
		if json.Unmarshal(p.Data.AlertContext, &ctx) == nil {
			for k, v := range ctx.Labels {
				labels[k] = v
			}
			for k, v := range ctx.Annotations {
				annotations[k] = v
			}
			if ctx.Value != "" {
				annotations["value"] = ctx.Value
			}
		}
	}
	p.customLabels(labels)
	setDefault(labels, "alertname", e.AlertRule)
	setDefault(labels, "severity", Severity(e.Severity))
	if target := firstTarget(e.AlertTargetIDs); target != "" {
		setDefault(labels, "azure_resource", target)
		if labels["namespace"] == "" && labels["app"] == "" && labels["job"] == "" {
			setDefault(labels, "service", target)
		}
	}
	setDefault(annotations, "summary", firstOf(e.Description, e.AlertRule))
	a := alertmanager.Alert{
		Status:      "firing",
		Labels:      labels,
		Annotations: annotations,
		StartsAt:    when(e.FiredDateTime),
		Fingerprint: fingerprint(e.AlertRule, labels),
	}
	// The resource's full id names what the alert is about in the catalog.
	// It joins the labels after the fingerprint, which azure_resource
	// already ties to the resource, so a firing and its resolve thread
	// together across releases. A Prometheus alert is about its own
	// labels, never the workspace that evaluated it.
	if id := firstID(e.AlertTargetIDs); id != "" && !strings.EqualFold(e.MonitoringService, "Prometheus") {
		setDefault(labels, ResourceIDLabel, id)
	}
	if strings.HasPrefix(e.InvestigationLink, "https://") {
		a.GeneratorURL = e.InvestigationLink
	}
	if e.MonitorCondition == "Resolved" {
		a.Status = "resolved"
		a.EndsAt = when(e.ResolvedDateTime)
		if a.EndsAt.IsZero() {
			a.EndsAt = time.Now().UTC()
		}
	}
	return a
}

// customLabels copies the custom properties an action rule added onto
// the labels, so one can add notify=sms or a severity; they never set the
// alert's name.
func (p Payload) customLabels(labels map[string]string) {
	keys := make([]string, 0, len(p.Data.CustomProperties))
	for k := range p.Data.CustomProperties {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if _, set := labels[k]; !set && k != "alertname" && len(labels) < maxLabels && len(p.Data.CustomProperties[k]) <= 200 {
			labels[k] = p.Data.CustomProperties[k]
		}
	}
}

func setDefault(m map[string]string, k, v string) {
	if m[k] == "" && v != "" {
		m[k] = v
	}
}

func firstOf(vs ...string) string {
	for _, v := range vs {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

// firstID is the first resource id the alert fired on, without a
// trailing slash.
func firstID(ids []string) string {
	for _, id := range ids {
		if id = strings.TrimRight(strings.TrimSpace(id), "/"); id != "" {
			return id
		}
	}
	return ""
}

// firstTarget is the last segment of the first resource the alert fired
// on, such as a cluster's or a database's name.
func firstTarget(ids []string) string {
	return lastSegment(firstID(ids))
}

func lastSegment(id string) string {
	return strings.ToLower(id[strings.LastIndex(id, "/")+1:])
}

func when(s string) time.Time {
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return time.Time{}
	}
	return t.UTC()
}

func fingerprint(rule string, labels map[string]string) string {
	keys := make([]string, 0, len(labels))
	for k := range labels {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	h := sha256.New()
	h.Write([]byte(rule))
	for _, k := range keys {
		h.Write([]byte{0})
		h.Write([]byte(k + "=" + labels[k]))
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}

// Azure Monitor's own app, "AzNS AAD Webhook", which asks Entra for a
// secure webhook's token. Every action group in every tenant signs in as
// it, so the token's audience and role are what tie it to this desk.
const (
	ActionGroupsAppID = "461e8683-5575-4561-ac7f-899cc907d62a"
	// Role is the app role the desk's app gives Azure Monitor's app. Only
	// an owner of the desk's app may point an action group at it.
	Role = "ActionGroupsSecureWebhook"
)

// ErrRefused is a token that Azure Monitor did not get for this desk.
var ErrRefused = errors.New("not an Azure Monitor token for this desk")

// Door checks a secure webhook's token: signed by Entra for one of the
// listed tenants, issued to Azure Monitor's app, for that tenant's desk
// app, holding its role. Azure Monitor lets an action group point only
// at an app in its own tenant that its creator owns, so each tenant may
// name its own app; one multi-tenant app may also serve several. Each
// tenant's tokens are checked against that tenant's own keys and app.
type Door struct {
	tenants map[string]tenantDoor
}

// tenantDoor is one listed tenant: the app its tokens must be for, and
// its keys.
type tenantDoor struct {
	app  string
	keys *signed.Keys
}

// DoorConfig is the tenants whose action groups may call the desk, each
// with the desk app its tokens must be for. LoginURL is Microsoft's
// public cloud when empty; tests point it at their own server.
type DoorConfig struct {
	Apps     map[string]string
	LoginURL string
	Client   *http.Client
	Now      func() time.Time
}

// Tenants reads a comma-separated list of tenants, such as
// AZURE_MONITOR_TENANT_ID, into each tenant's app. An entry is a tenant
// id, which takes app, or `<tenant id>=<app id>`, which names its own.
// Blanks and repeats are dropped. A tenant with no app, or named twice
// with two apps, is an error.
func Tenants(list, app string) (map[string]string, error) {
	apps := map[string]string{}
	for _, entry := range strings.Split(list, ",") {
		tenant, own, pairs := strings.Cut(entry, "=")
		tenant, own = strings.TrimSpace(tenant), strings.TrimSpace(own)
		if tenant == "" && !pairs {
			continue
		}
		want := app
		if pairs {
			want = own
		}
		switch {
		case tenant == "":
			return nil, fmt.Errorf("the tenant entry %q names no tenant", strings.TrimSpace(entry))
		case want == "" && pairs:
			return nil, fmt.Errorf("tenant %q names an empty app", tenant)
		case want == "":
			return nil, fmt.Errorf("tenant %q names no app and no default app is set", tenant)
		case apps[tenant] != "" && apps[tenant] != want:
			return nil, fmt.Errorf("tenant %q is listed with two apps", tenant)
		}
		apps[tenant] = want
	}
	return apps, nil
}

// NewDoor makes the door. It reads nothing until a token comes.
func NewDoor(cfg DoorConfig) (*Door, error) {
	if len(cfg.Apps) == 0 {
		return nil, errors.New("the Azure Monitor door needs at least one tenant and its app")
	}
	if cfg.LoginURL == "" {
		cfg.LoginURL = "https://login.microsoftonline.com"
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Client == nil {
		cfg.Client = &http.Client{Timeout: 20 * time.Second}
	}
	d := &Door{tenants: map[string]tenantDoor{}}
	for tenant, app := range cfg.Apps {
		switch {
		case tenant == "":
			return nil, errors.New("the Azure Monitor door was given an empty tenant")
		case app == "":
			return nil, fmt.Errorf("the Azure Monitor door was given no app for tenant %q", tenant)
		}
		openID := strings.TrimRight(cfg.LoginURL, "/") + "/" + tenant + "/v2.0/.well-known/openid-configuration"
		d.tenants[tenant] = tenantDoor{app: app, keys: signed.NewKeys(openID, cfg.Client, cfg.Now)}
	}
	return d, nil
}

// maxTenantShown bounds the unchecked tenant a refusal repeats.
const maxTenantShown = 64

// Check admits an Authorization header whose token Entra signed for one
// of the listed tenants, issued by that same tenant, for Azure Monitor's
// app, to that tenant's desk app, with the role. A refusal wraps ErrRefused and
// names the token's tenant; a failure to read Entra's keys does not wrap
// it.
func (d *Door) Check(ctx context.Context, authorization string) error {
	peeked, err := signed.Peek(authorization)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrRefused, err)
	}
	tenant := peeked.Text("tid")
	td, listed := d.tenants[tenant]
	if !listed {
		if len(tenant) > maxTenantShown {
			tenant = tenant[:maxTenantShown]
		}
		return fmt.Errorf("%w: tenant %q is not listed", ErrRefused, tenant)
	}
	claims, err := td.keys.Check(ctx, authorization)
	switch {
	case errors.Is(err, signed.ErrRefused):
		return fmt.Errorf("%w: tenant %q: %w", ErrRefused, tenant, err)
	case err != nil:
		return fmt.Errorf("Entra's keys for tenant %q: %w", tenant, err)
	case claims.Text("tid") != tenant:
		return fmt.Errorf("%w: tenant %q: another tenant", ErrRefused, tenant)
	case claims.Text("iss") != "https://sts.windows.net/"+tenant+"/" && claims.Text("iss") != "https://login.microsoftonline.com/"+tenant+"/v2.0":
		return fmt.Errorf("%w: tenant %q: issued by %q", ErrRefused, tenant, claims.Text("iss"))
	case !claims.For(td.app) && !claims.For("api://"+td.app):
		return fmt.Errorf("%w: tenant %q: for another app", ErrRefused, tenant)
	case firstOf(claims.Text("appid"), claims.Text("azp")) != ActionGroupsAppID:
		return fmt.Errorf("%w: tenant %q: not Azure Monitor's app", ErrRefused, tenant)
	case !claims.Has("roles", Role):
		return fmt.Errorf("%w: tenant %q: without the %s role", ErrRefused, tenant, Role)
	}
	return nil
}

// UseClient reads Entra's keys through c, for a test against its own TLS server.
func (d *Door) UseClient(c *http.Client) {
	for _, td := range d.tenants {
		td.keys.UseClient(c)
	}
}

// LooksSigned says whether an Authorization header carries a JWT, which an
// issued token or the shared secret never is.
func LooksSigned(authorization string) bool {
	raw, ok := strings.CutPrefix(authorization, "Bearer ")
	return ok && strings.Count(strings.TrimSpace(raw), ".") == 2
}
