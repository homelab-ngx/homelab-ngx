package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"homelab-ngx.com/core/internal/marketplace"
)

func TestMarketplaceListHumanAndJSON(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/marketplaces", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `[
			{"id":1,"source":"github:homelab-ngx/marketplace","name":"homelab-ngx/marketplace","stacks":23,"skipped":0,"fetched_at":"2026-12-08T10:00:00Z","state":"fetched"},
			{"id":2,"source":"github:kim/market","name":"kim/market","stacks":0,"skipped":0,"state":"failed","error":"fetch_failed"}
		]`)
	})
	serve(t, mux)

	out, err := captureStdout(t, func() error { return runApp(t, "marketplace", "list") })
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"homelab-ngx/marketplace", "fetched", "23", "github:homelab-ngx/marketplace", "failed (fetch_failed)"} {
		if !strings.Contains(out, want) {
			t.Errorf("list output missing %q:\n%s", want, out)
		}
	}

	jsonOut, err := captureStdout(t, func() error { return runApp(t, "--json", "marketplace", "list") })
	if err != nil {
		t.Fatal(err)
	}
	var got []marketplace.Marketplace
	if err := json.Unmarshal([]byte(jsonOut), &got); err != nil {
		t.Fatalf("unmarshal json: %v\n%s", err, jsonOut)
	}
	if len(got) != 2 || got[0].Name != "homelab-ngx/marketplace" || got[0].Stacks != 23 {
		t.Fatalf("got = %+v", got)
	}
}

func TestMarketplaceSearchHumanAndJSON(t *testing.T) {
	var seenQuery string
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/marketplaces-search", func(w http.ResponseWriter, r *http.Request) {
		seenQuery = r.URL.Query().Get("q")
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `[
			{
				"unit": "sonarr.service",
				"label": "Sonarr",
				"description": "Smart PVR.",
				"upstream": "https://sonarr.tv",
				"icon": "sonarr",
				"source": "github:homelab-ngx/stack-arr",
				"source_parts": {"name": "homelab-ngx/stack-arr", "owner": "homelab-ngx", "local": false},
				"stack": "arr",
				"stack_apps": 8,
				"version": "1.1",
				"readable": true,
				"installed": 2
			},
			{
				"unit": "actual.service",
				"label": "Actual Budget",
				"description": "Local-first personal finance app.",
				"upstream": "https://actualbudget.org",
				"icon": "actual-budget",
				"source": "github:homelab-ngx/stack-actual",
				"source_parts": {"name": "homelab-ngx/stack-actual", "owner": "homelab-ngx", "local": false},
				"stack": "actual",
				"stack_apps": 1,
				"version": "1.1",
				"readable": true
			}
		]`)
	})
	serve(t, mux)

	out, err := captureStdout(t, func() error { return runApp(t, "marketplace", "search", "sonarr") })
	if err != nil {
		t.Fatal(err)
	}
	if seenQuery != "sonarr" {
		t.Errorf("query = %q, want sonarr", seenQuery)
	}
	for _, want := range []string{"Sonarr", "(part of arr)", "github:homelab-ngx/stack-arr  [installed (2)]", "Smart PVR.", "Actual Budget  github:homelab-ngx/stack-actual"} {
		if !strings.Contains(out, want) {
			t.Errorf("search output missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "stack-actual  [") {
		t.Errorf("an app not installed showed a note:\n%s", out)
	}
	if strings.Contains(out, "part of actual") {
		t.Errorf("single-app stack showed part of:\n%s", out)
	}

	// Multi-word query is joined and --json prints the raw app results.
	jsonOut, err := captureStdout(t, func() error { return runApp(t, "--json", "marketplace", "search", "usenet", "pvr") })
	if err != nil {
		t.Fatal(err)
	}
	if seenQuery != "usenet pvr" {
		t.Errorf("multi-word query = %q, want %q", seenQuery, "usenet pvr")
	}
	var got []marketplace.MarketplaceSearchApp
	if err := json.Unmarshal([]byte(jsonOut), &got); err != nil {
		t.Fatalf("unmarshal json: %v\n%s", err, jsonOut)
	}
	if len(got) != 2 || got[0].Label != "Sonarr" || got[0].Source != "github:homelab-ngx/stack-arr" {
		t.Fatalf("got = %+v", got)
	}

	// Empty query prints compact table with app, stack and source.
	tableOut, err := captureStdout(t, func() error { return runApp(t, "marketplace", "search") })
	if err != nil {
		t.Fatal(err)
	}
	if seenQuery != "" {
		t.Errorf("empty query = %q, want empty", seenQuery)
	}
	for _, want := range []string{"APP", "STACK", "SOURCE", "Sonarr", "arr", "github:homelab-ngx/stack-arr", "installed"} {
		if !strings.Contains(tableOut, want) {
			t.Errorf("empty search output missing %q:\n%s", want, tableOut)
		}
	}
}
