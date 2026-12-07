package orrery

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

func TestAnAzureIDFindsItsEntityWhateverItsCase(t *testing.T) {
	var asked atomic.Int32
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked.Add(1)
		var filter struct {
			Search string `json:"search"`
		}
		_ = json.Unmarshal([]byte(r.URL.Query().Get("filter")), &filter)
		if r.URL.Path != "/v1/entities" || filter.Search == "" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Query().Get("blueprint") {
		case "azure_subscription":
			io.WriteString(w, `{"entities":[{"blueprint":"azure_subscription","key":"sub-1","title":"Shop","fields":{"resource_id":"/subscriptions/sub-1"}}]}`)
		case "azure_resource_group":
			// The search is a substring: a longer name must not match.
			io.WriteString(w, `{"entities":[
			 {"blueprint":"azure_resource_group","key":"sub-1/shop-prod-2","fields":{"resource_id":"/subscriptions/sub-1/resourceGroups/shop-prod-2"}},
			 {"blueprint":"azure_resource_group","key":"sub-1/shop-prod","fields":{"resource_id":"/subscriptions/sub-1/resourceGroups/shop-prod"},"relations":{"workload":[{"blueprint":"sw_workload","key":"shop"}]}}]}`)
		default:
			io.WriteString(w, `{"entities":[]}`)
		}
	}))
	defer hub.Close()
	c := New(Config{URL: hub.URL, Token: "read"}, slog.New(slog.DiscardHandler), func(context.Context, string) {})
	ctx := context.Background()
	sub, ok := c.AzureThing(ctx, "/subscriptions/SUB-1/")
	if !ok || sub.Ref.ID() != "azure_subscription:sub-1" || sub.Workload != "" {
		t.Fatalf("subscription %+v %v", sub, ok)
	}
	group, ok := c.AzureThing(ctx, "/subscriptions/sub-1/resourcegroups/SHOP-PROD")
	if !ok || group.Ref.ID() != "azure_resource_group:sub-1/shop-prod" || group.Workload != "shop" {
		t.Fatalf("resource group %+v %v", group, ok)
	}
	if _, ok := c.AzureThing(ctx, "/subscriptions/sub-1/resourceGroups/shop-prod/providers/Microsoft.Sql/servers/db"); ok {
		t.Error("a resource the catalog does not hold was found")
	}
	before := asked.Load()
	if _, ok := c.AzureThing(ctx, "/subscriptions/sub-1"); !ok || asked.Load() != before {
		t.Error("a second lookup is cached")
	}
	for _, id := range []string{"", "/providers/Microsoft.Billing/billingAccounts/1", "shop-db"} {
		if _, ok := c.AzureThing(ctx, id); ok {
			t.Errorf("%q names no catalog entity", id)
		}
	}
	if asked.Load() != before {
		t.Error("an id that names no entity is never asked about")
	}
	if azureBlueprint("/subscriptions/x/resourceGroups/y/providers/a/b/c") != "azure_resource" {
		t.Error("a resource's id names an azure_resource")
	}
}
