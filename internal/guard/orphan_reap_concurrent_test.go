package guard

import (
	"context"
	"testing"
	"time"
)

// TestExecuteBatchKillCtx_ConcurrentKillingCountsAsSkipped 验证当同一孤儿树根已在
// killingPIDs 互斥表中时，重复批次应计入 Skipped 而非虚假 Killed/双计内存（H-07-01）。
func TestExecuteBatchKillCtx_ConcurrentKillingCountsAsSkipped(t *testing.T) {
	g := &OrphanGuard{
		supdPID:     1,
		killingPIDs: map[int]bool{99999: true},
	}
	tree := OrphanProcessTree{
		PID:      99999,
		Command:  "sleep",
		MemoryMB: 42.5,
	}
	res := g.executeBatchKillCtx(context.Background(), []OrphanProcessTree{tree}, true, time.Second, "manual_kill", "test")
	if res.Requested != 1 || res.Skipped != 1 || res.Killed != 0 {
		t.Fatalf("expected Requested=1 Skipped=1 Killed=0, got %+v", res)
	}
	if res.ReleasedMemMB != 0 {
		t.Fatalf("expected ReleasedMemMB=0, got %v", res.ReleasedMemMB)
	}
	if len(res.Errors) != 0 {
		t.Fatalf("expected no errors for concurrent skip, got %v", res.Errors)
	}
	if len(g.auditLog) != 0 {
		t.Fatalf("expected no duplicate audit log for concurrent skip, got %d entries", len(g.auditLog))
	}
}
