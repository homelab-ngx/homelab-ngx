package imagecheck

import (
	"errors"
	"testing"
)

func TestDecodeStackStateAcrossReleases(t *testing.T) {
	t.Parallel()

	// 0.6.12 payload: integer manifest.version and single-string detail grants.
	legacy := []byte(`{
		"name": "site",
		"running": true,
		"generation": 1,
		"approved": {
			"rev": "abe8439bbf96f74387e1f3191af6db10ae11fc66",
			"grants": [
				{"key": "route:site.home.example", "kind": "route", "detail": "site.home.example -> :8080"}
			],
			"manifest": {
				"version": 15,
				"name": "site",
				"routes": [{"host": "site.home.example", "port": 8080}]
			}
		},
		"generations": [
			{"id": 1, "rev": "abe8439bbf96f74387e1f3191af6db10ae11fc66"}
		],
		"operation": {
			"kind": "start",
			"finished_at": "2026-12-07T18:53:27Z"
		}
	}`)

	st, err := decodeStackState(legacy)
	if err != nil {
		t.Fatalf("legacy payload failed: %v", err)
	}
	if !st.Running || st.Generation != 1 || len(st.Generations) != 1 || st.Generations[0].ID != 1 || st.Generations[0].Rev != "abe8439bbf96f74387e1f3191af6db10ae11fc66" {
		t.Fatalf("unexpected legacy state: %+v", st)
	}
	if st.Operation == nil || st.Operation.FinishedAt == nil || st.Operation.Error != "" {
		t.Fatalf("unexpected legacy operation: %+v", st.Operation)
	}

	// 1.0 payload: string manifest.version and structured subject/fields grants.
	v1 := []byte(`{
		"name": "site",
		"running": false,
		"generation": 2,
		"approved": {
			"rev": "0123456789abcdef",
			"grants": [
				{"key": "route:site.home.example", "kind": "route", "subject": "site.home.example", "fields": [{"name": "port", "value": "8080"}]}
			],
			"manifest": {
				"version": "1.0",
				"name": "site"
			}
		},
		"generations": [
			{"id": 1, "rev": "abe8439bbf96f74387e1f3191af6db10ae11fc66"},
			{"id": 2, "rev": "0123456789abcdef"}
		],
		"operation": {
			"kind": "update",
			"error": "health check failed"
		}
	}`)

	st, err = decodeStackState(v1)
	if err != nil {
		t.Fatalf("v1.0 payload failed: %v", err)
	}
	if st.Running || st.Generation != 2 || len(st.Generations) != 2 || st.Generations[1].ID != 2 || st.Generations[1].Rev != "0123456789abcdef" {
		t.Fatalf("unexpected v1.0 state: %+v", st)
	}
	if st.Operation == nil || st.Operation.FinishedAt != nil || st.Operation.Error != "health check failed" {
		t.Fatalf("unexpected v1.0 operation: %+v", st.Operation)
	}
}

func TestDecodeStackStateReturnsDecodeError(t *testing.T) {
	t.Parallel()

	_, err := decodeStackState([]byte(`{"running": "yes"}`))
	if err == nil {
		t.Fatal("expected decode error, got nil")
	}
	var decErr *stackDecodeError
	if !errors.As(err, &decErr) {
		t.Fatalf("error %T is not *stackDecodeError: %v", err, err)
	}
}
