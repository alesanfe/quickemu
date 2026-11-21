package main

// verify_order_test.go — VER-001: the exported verify-results row
// order is contractual (phase, then profile declaration order),
// independent of the parallel scheduler's completion order.

import (
	"slices"
	"testing"
)

func TestSortVerifyRowsDeterministic(t *testing.T) {
	checks := []VerifyCheck{
		{Name: "alpha"},
		{Name: "beta"},
		{Name: "gamma", Phase: "post-reboot"},
	}
	// Completion-order input: shuffled relative to declaration.
	rows := []verifyRuns{
		{Name: "gamma", Phase: "post-reboot", Status: "passed"},
		{Name: "beta", Status: "passed"},
		{Name: "alpha", Status: "failed"},
	}
	got := sortVerifyRows(rows, checks)
	want := []string{"alpha", "beta", "gamma"}
	var names []string
	for _, r := range got {
		names = append(names, r.Name)
	}
	if !slices.Equal(names, want) {
		t.Fatalf("order = %v, want %v", names, want)
	}
	// Input must not be mutated (export sorts a copy).
	if rows[0].Name != "gamma" {
		t.Fatal("sortVerifyRows mutated its input")
	}
}

func TestSortVerifyRowsKeepsSameNameChronology(t *testing.T) {
	checks := []VerifyCheck{{Name: "svc"}}
	rows := []verifyRuns{
		{Name: "svc", Status: "failed", Attempts: 1},
		{Name: "svc", Status: "passed", Attempts: 2, Repaired: true},
		{Name: "other", Status: "passed"}, // undeclared → sorts last
	}
	got := sortVerifyRows(rows, checks)
	if got[0].Name != "svc" || got[1].Name != "svc" || got[2].Name != "other" {
		t.Fatalf("unexpected order: %+v", got)
	}
	if got[0].Status != "failed" || got[1].Status != "passed" {
		t.Fatal("same-name rows lost chronological order")
	}
	// verifyStatusFinal still resolves the standing verdict.
	if st := verifyStatusFinal(got)["svc"]; st != "passed" {
		t.Fatalf("standing status = %q, want passed", st)
	}
	// And the positional lookup agrees.
	if row, ok := verifyRowByName(got, "svc"); !ok || row.Status != "passed" {
		t.Fatalf("verifyRowByName = %+v ok=%v", row, ok)
	}
}

func TestSortVerifyRowsPhaseThenDecl(t *testing.T) {
	checks := []VerifyCheck{
		{Name: "pre"},
		{Name: "post", Phase: "post-reboot"},
		{Name: "mid"},
	}
	rows := []verifyRuns{
		{Name: "post", Phase: "post-reboot"},
		{Name: "mid"},
		{Name: "pre"},
	}
	got := sortVerifyRows(rows, checks)
	want := []string{"pre", "mid", "post"}
	var names []string
	for _, r := range got {
		names = append(names, r.Name)
	}
	if !slices.Equal(names, want) {
		t.Fatalf("order = %v, want %v", names, want)
	}
}
