package main

import (
	"reflect"
	"strings"
	"testing"

	"homelab-ngx.com/core/internal/backups"
)

func TestBuildSourcesFromFlags(t *testing.T) {
	t.Parallel()
	got, err := buildSourcesFromFlags(true,
		[]string{"immich", "pgcheck", "immich"},
		[]string{"immich:UPLOAD_DIR", "immich:/var/backup"},
		[]string{"/pool/docs"},
	)
	if err != nil {
		t.Fatal(err)
	}
	want := []backups.SourceInput{
		{Kind: backups.SourceServer},
		{Kind: backups.SourceStack, Stack: "immich", SkipFolders: []string{"UPLOAD_DIR", "/var/backup"}},
		{Kind: backups.SourceStack, Stack: "pgcheck"},
		{Kind: backups.SourcePath, Path: "/pool/docs"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v\nwant %+v", got, want)
	}

	if _, err := buildSourcesFromFlags(false, []string{"immich"}, []string{"other:KEY"}, nil); err == nil || !strings.Contains(err.Error(), "not included") {
		t.Errorf("skip on unincluded stack = %v", err)
	}
	if _, err := buildSourcesFromFlags(false, []string{"immich"}, []string{"badspec"}, nil); err == nil {
		t.Errorf("malformed skip spec accepted")
	}
}

func TestApplySourceEdits(t *testing.T) {
	t.Parallel()
	cur := []backups.Source{
		{Kind: backups.SourceStack, Stack: "immich", SkipFolders: []string{"UPLOAD_DIR"}, SizeOnly: true},
		{Kind: backups.SourcePath, Path: "/pool/docs"},
	}
	on := true
	got, err := applySourceEdits(cur, sourceEdits{
		server:        &on,
		addStacks:     []string{"pgcheck"},
		skipFolders:   []string{"immich:/var/backup"},
		unskipFolders: []string{"immich:UPLOAD_DIR"},
		addPaths:      []string{"/pool/notes"},
		rmPaths:       []string{"/pool/docs"},
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []backups.SourceInput{
		{Kind: backups.SourceServer},
		{Kind: backups.SourceStack, Stack: "immich", SkipFolders: []string{"/var/backup"}, SizeOnly: true},
		{Kind: backups.SourceStack, Stack: "pgcheck"},
		{Kind: backups.SourcePath, Path: "/pool/notes"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v\nwant %+v", got, want)
	}

	off := false
	got, err = applySourceEdits([]backups.Source{
		{Kind: backups.SourceServer},
		{Kind: backups.SourceStack, Stack: "immich"},
	}, sourceEdits{server: &off, rmStacks: []string{"immich"}})
	if err != nil || len(got) != 0 {
		t.Fatalf("after removing all: got=%+v err=%v", got, err)
	}
}
