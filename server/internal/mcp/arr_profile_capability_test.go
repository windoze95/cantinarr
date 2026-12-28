package mcp

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

func TestDurableProfileDecisionIsSingleUseUnderRace(t *testing.T) {
	server, fake, _, _ := newProfileProposalHarness(t)
	id := previewX265ProfileChange(t, server, "chat")
	start := make(chan struct{})
	var group sync.WaitGroup
	results := make(chan error, 2)
	for range 2 {
		group.Go(func() {
			<-start
			_, err := server.approveProfileProposal(context.Background(), id, initiatingDecision())
			results <- err
		})
	}
	close(start)
	group.Wait()
	close(results)
	var approvals int
	for err := range results {
		if err == nil {
			approvals++
		} else if !errors.Is(err, errProfileProposalNotPending) {
			t.Fatal(err)
		}
	}
	if approvals != 1 || fake.putCount() != 1 {
		t.Fatalf("approvals=%d writes=%d", approvals, fake.putCount())
	}
}

func TestDurableProfileDecisionRejectsSupersessionAndExpiry(t *testing.T) {
	server, fake, _, _ := newProfileProposalHarness(t)
	first := previewX265ProfileChange(t, server, "first-turn")
	second := previewProfileForTest(t, server, "radarr", "second-turn", `{"upgrade_allowed":false}`, "upgrade policy")
	if _, err := server.approveProfileProposal(context.Background(), first, initiatingDecision()); !errors.Is(err, errProfileProposalNotPending) {
		t.Fatalf("superseded proposal: %v", err)
	}
	now := time.Now().Add(aiActionProposalTTL + time.Minute)
	server.profileProposals.now = func() time.Time { return now }
	if _, err := server.approveProfileProposal(context.Background(), second, initiatingDecision()); !errors.Is(err, errProfileProposalNotPending) {
		t.Fatalf("expired proposal: %v", err)
	}
	if fake.putCount() != 0 {
		t.Fatal("superseded or expired proposal wrote")
	}
}
