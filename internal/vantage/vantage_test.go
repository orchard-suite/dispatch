package vantage

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

func hubWith(t *testing.T, text string) *Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("address") != "scopes/program:shop" {
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "no scope " + r.URL.Query().Get("address")})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"text": text})
	}))
	t.Cleanup(srv.Close)
	c := New(srv.URL, "t")
	c.UseHTTP(srv.Client())
	return c
}

func TestPlacePrefersTheProgramsOwnWorkspace(t *testing.T) {
	c := hubWith(t, "---\nscope: program:shop\nworkspaces:\n  - shop\nserved_by:\n  - ops\nwork:\n  ops: OPS\n  shop: SHOP\n---\n")
	p, err := c.Place(context.Background(), "program:shop")
	if err != nil || p.Workspace != "shop" || p.Kind != "SHOP" {
		t.Errorf("place %+v, %v", p, err)
	}
}

func TestPlaceFallsBackToAServingWorkspace(t *testing.T) {
	c := hubWith(t, "---\nscope: program:shop\nworkspaces:\n  - shop\nserved_by:\n  - ops\nwork:\n  ops: OPS\n---\n")
	if p, err := c.Place(context.Background(), "program:shop"); err != nil || p.Workspace != "ops" || p.Kind != "OPS" {
		t.Errorf("place %+v, %v", p, err)
	}
}

func TestPlaceWithNoWorkKindSaysSo(t *testing.T) {
	c := hubWith(t, "---\nscope: program:shop\nworkspaces:\n  - shop\n---\n")
	var none NoWorkError
	if _, err := c.Place(context.Background(), "program:shop"); !errors.As(err, &none) || none.Program != "program:shop" {
		t.Errorf("want NoWorkError, got %v", err)
	}
	var api *APIError
	if _, err := c.Place(context.Background(), "program:gone"); !errors.As(err, &api) || api.Status != 404 || api.Message != "no scope scopes/program:gone" {
		t.Errorf("the hub's refusal in its words: %v", err)
	}
}

func TestNewIsOffWithoutURLOrToken(t *testing.T) {
	if New("", "t") != nil || New("https://hub", " ") != nil {
		t.Error("either missing: off")
	}
}
