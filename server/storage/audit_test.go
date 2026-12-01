package storage

import (
	"context"
	"testing"
)

func TestAuditInsertListPaging(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)

	for i := int64(1); i <= 5; i++ {
		_, err := s.InsertAudit(ctx, AuditEntry{
			TS: 100 + i, Actor: "admin", Action: "monitor.create", Target: "#1 web",
			Detail: "tcp://10.0.0.1:3306", IP: "203.0.113.7", UserAgent: "ua", SessionID: "abc", OK: i != 3,
		})
		if err != nil {
			t.Fatal(err)
		}
	}

	page1, err := s.ListAudit(ctx, 0, 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(page1) != 2 || page1[0].ID != 5 || page1[1].ID != 4 {
		t.Fatalf("page1 ids = %+v, want 5,4", page1)
	}
	if page1[0].Actor != "admin" || page1[0].IP != "203.0.113.7" || page1[0].SessionID != "abc" || !page1[0].OK {
		t.Fatalf("round trip lost fields: %+v", page1[0])
	}

	page2, err := s.ListAudit(ctx, page1[1].ID, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(page2) != 3 || page2[0].ID != 3 || page2[2].ID != 1 {
		t.Fatalf("page2 ids = %+v, want 3,2,1", page2)
	}
	if page2[0].OK {
		t.Fatalf("entry 3 was inserted as a failure but read back OK")
	}
}

func TestPruneAudit(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)

	// ts 10, 20, 30, 40, 50
	for ts := int64(10); ts <= 50; ts += 10 {
		if _, err := s.InsertAudit(ctx, AuditEntry{TS: ts, Action: "x", OK: true}); err != nil {
			t.Fatal(err)
		}
	}

	// Age: drops ts < 25 (10, 20), keeps three.
	if err := s.PruneAudit(ctx, 25, 0); err != nil {
		t.Fatal(err)
	}
	got, _ := s.ListAudit(ctx, 0, 100)
	if len(got) != 3 {
		t.Fatalf("after age prune = %d rows, want 3", len(got))
	}

	// Count: keeps only the newest 2 regardless of age.
	if err := s.PruneAudit(ctx, 0, 2); err != nil {
		t.Fatal(err)
	}
	got, _ = s.ListAudit(ctx, 0, 100)
	if len(got) != 2 || got[0].TS != 50 || got[1].TS != 40 {
		t.Fatalf("after count prune = %+v, want newest two (50, 40)", got)
	}
}

func TestListSessionsSkipsExpiredAndKeepsClient(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)

	mk := func(hash string, created, exp int64) Session {
		return Session{TokenHash: hash, Username: "admin", CSRF: "c", CreatedAt: created, ExpiresAt: exp,
			IP: "198.51.100.9", UserAgent: "Mozilla/5.0 test"}
	}
	for _, sess := range []Session{mk("old", 1, 10), mk("a", 20, 9999), mk("b", 30, 9999)} {
		if err := s.InsertSession(ctx, sess); err != nil {
			t.Fatal(err)
		}
	}

	got, err := s.ListSessions(ctx, 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].TokenHash != "b" || got[1].TokenHash != "a" {
		t.Fatalf("sessions = %+v, want b then a (newest first, expired dropped)", got)
	}
	if got[0].IP != "198.51.100.9" || got[0].UserAgent != "Mozilla/5.0 test" {
		t.Fatalf("client info lost: %+v", got[0])
	}
}
