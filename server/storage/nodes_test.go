package storage

import (
	"context"
	"testing"
)

func TestHashToken(t *testing.T) {
	a := HashToken("secret")
	if a != HashToken("secret") {
		t.Fatal("HashToken is not deterministic")
	}
	if a == HashToken("secret2") {
		t.Fatal("different tokens must hash differently")
	}
	if len(a) != 64 {
		t.Fatalf("hash length = %d, want 64 hex chars", len(a))
	}
}

func TestUpsertAndVerifyNodeToken(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	now := int64(1000)

	if err := s.UpsertNode(ctx, Node{NodeID: "n1", TokenHash: HashToken("tok"), FirstSeen: now, LastSeen: now}); err != nil {
		t.Fatalf("upsert: %v", err)
	}

	if ok, err := s.VerifyNodeToken(ctx, "n1", "tok"); err != nil || !ok {
		t.Fatalf("verify correct token = (%v, %v), want (true, nil)", ok, err)
	}
	if ok, err := s.VerifyNodeToken(ctx, "n1", "wrong"); err != nil || ok {
		t.Fatalf("verify wrong token = (%v, %v), want (false, nil)", ok, err)
	}
	if ok, err := s.VerifyNodeToken(ctx, "unknown", "tok"); err != nil || ok {
		t.Fatalf("verify unknown node = (%v, %v), want (false, nil)", ok, err)
	}
}

func TestUpdateNodeToken(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)

	if err := s.UpsertNode(ctx, Node{
		NodeID: "n1", TokenHash: HashToken("old"), FirstSeen: 7, LastSeen: 9, Tags: []string{"prod"},
	}); err != nil {
		t.Fatalf("upsert: %v", err)
	}

	ok, err := s.UpdateNodeToken(ctx, "n1", HashToken("new"))
	if err != nil || !ok {
		t.Fatalf("update = (%v, %v), want (true, nil)", ok, err)
	}
	if ok, err := s.VerifyNodeToken(ctx, "n1", "new"); err != nil || !ok {
		t.Fatalf("verify new = (%v, %v), want (true, nil)", ok, err)
	}
	if ok, err := s.VerifyNodeToken(ctx, "n1", "old"); err != nil || ok {
		t.Fatalf("verify old = (%v, %v), want (false, nil)", ok, err)
	}

	// Rotation must not disturb the node's other fields.
	n, found, err := s.GetNode(ctx, "n1")
	if err != nil || !found {
		t.Fatalf("get = (%v, %v)", found, err)
	}
	if n.FirstSeen != 7 || n.LastSeen != 9 || len(n.Tags) != 1 || n.Tags[0] != "prod" {
		t.Fatalf("node = %+v, want first_seen, last_seen, and tags preserved", n)
	}

	if ok, err := s.UpdateNodeToken(ctx, "ghost", HashToken("x")); err != nil || ok {
		t.Fatalf("update unknown = (%v, %v), want (false, nil)", ok, err)
	}
}

func TestTouchAndListNodes(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)

	if err := s.UpsertNode(ctx, Node{NodeID: "b", TokenHash: HashToken("tb"), FirstSeen: 1, LastSeen: 1}); err != nil {
		t.Fatalf("upsert b: %v", err)
	}
	if err := s.UpsertNode(ctx, Node{NodeID: "a", TokenHash: HashToken("ta"), FirstSeen: 1, LastSeen: 1}); err != nil {
		t.Fatalf("upsert a: %v", err)
	}
	if err := s.TouchNode(ctx, "a", 42); err != nil {
		t.Fatalf("touch: %v", err)
	}

	nodes, err := s.ListNodes(ctx)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(nodes) != 2 {
		t.Fatalf("got %d nodes, want 2", len(nodes))
	}
	if nodes[0].NodeID != "a" || nodes[1].NodeID != "b" {
		t.Fatalf("order = %q, %q; want a, b", nodes[0].NodeID, nodes[1].NodeID)
	}
	if nodes[0].LastSeen != 42 {
		t.Errorf("node a last_seen = %d, want 42", nodes[0].LastSeen)
	}
}

func TestUpdateNodeCost(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	if err := s.UpsertNode(ctx, Node{NodeID: "n1", TokenHash: HashToken("tok"), FirstSeen: 1, LastSeen: 1}); err != nil {
		t.Fatalf("upsert: %v", err)
	}

	// Unset by default.
	sums, err := s.ListNodeSummaries(ctx)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(sums) != 1 || sums[0].MonthlyCost != nil {
		t.Fatalf("initial cost = %+v, want nil", sums[0].MonthlyCost)
	}

	// Set a value.
	cost := 12.5
	if ok, err := s.UpdateNodeCost(ctx, "n1", &cost); err != nil || !ok {
		t.Fatalf("set = (%v, %v), want (true, nil)", ok, err)
	}
	sums, err = s.ListNodeSummaries(ctx)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if sums[0].MonthlyCost == nil || *sums[0].MonthlyCost != 12.5 {
		t.Fatalf("cost = %+v, want 12.5", sums[0].MonthlyCost)
	}

	// Clearing restores nil.
	if ok, err := s.UpdateNodeCost(ctx, "n1", nil); err != nil || !ok {
		t.Fatalf("clear = (%v, %v), want (true, nil)", ok, err)
	}
	sums, err = s.ListNodeSummaries(ctx)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if sums[0].MonthlyCost != nil {
		t.Fatalf("cost after clear = %+v, want nil", sums[0].MonthlyCost)
	}

	// Unknown node is not created.
	if ok, err := s.UpdateNodeCost(ctx, "ghost", &cost); err != nil || ok {
		t.Fatalf("unknown = (%v, %v), want (false, nil)", ok, err)
	}
}
