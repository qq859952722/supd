package guard

import "testing"

func BenchmarkProcessSnapshotEngine_Snapshot(b *testing.B) {
	eng := NewProcessSnapshotEngine()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if snap := eng.Snapshot(true); snap == nil {
			b.Fatal("Snapshot returned nil")
		}
	}
}
