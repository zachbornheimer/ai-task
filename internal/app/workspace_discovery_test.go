package app_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/zachbornheimer/ai-task/internal/app"
	"github.com/zachbornheimer/ai-task/internal/plan"
)

// A claim made under a symlinked spelling of a directory is found by an engine
// standing in the resolved path: the attempt workspace is the only link
// between the two spellings, so the exact-directory match misses it. This is
// the spawned worker's case, and the runtime filter still applies to it.
func TestAmbientTokenResolvesClaimByAttemptWorkspace(t *testing.T) {
	ctx := context.Background()
	state, real := t.TempDir(), t.TempDir()
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(real, link); err != nil {
		t.Skipf("symlink: %v", err)
	}
	db := filepath.Join(state, "at.db")
	claiming, err := app.Open(ctx, app.Config{Path: db, Actor: "zach", Cwd: link})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = claiming.Close() })
	p, err := claiming.AddProject(ctx, "Notes")
	if err != nil {
		t.Fatal(err)
	}
	res, err := claiming.Apply(ctx, plan.ChangeSet{ProjectID: p.ID, Operations: []plan.Change{
		plan.AddTask{Title: "note", Proof: mustParseProof(t, "run: go version"), Regression: mustParseProof(t, "run: go version")},
	}})
	if err != nil {
		t.Fatal(err)
	}
	id := res.Created["#0"]
	claim, err := claiming.Claim(ctx, app.ClaimRequest{TaskID: &id})
	if err != nil {
		t.Fatal(err)
	}
	if claim.Workspace != link {
		t.Fatalf("claim workspace %q, want the claiming directory %q", claim.Workspace, link)
	}
	worker, err := app.Open(ctx, app.Config{Path: db, Actor: "zach", Cwd: real})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = worker.Close() })
	tok, err := worker.AmbientToken(ctx)
	if err != nil || tok != claim.Token {
		t.Fatalf("worker discovery: token found=%v err=%v, want the claim made in the linked spelling", tok != "", err)
	}
	unrelated, err := app.Open(ctx, app.Config{Path: db, Actor: "zach", Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = unrelated.Close() })
	if tok, err := unrelated.AmbientToken(ctx); err != nil || tok != "" {
		t.Fatalf("unrelated directory adopted a claim: token found=%v err=%v", tok != "", err)
	}
}
