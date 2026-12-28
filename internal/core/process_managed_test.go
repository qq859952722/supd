package core

import (
	"sync"
	"testing"
)

// TestManagedPIDExclusion_A13_2 验证受管 PID 注册/查询/快照/注销的互斥语义，
// 确保 PID 1 ZombieReaper 判定 IsManagedPID 时能准确排除受管子进程且无数据竞态。
func TestManagedPIDExclusion_A13_2(t *testing.T) {
	const testPID = 987654
	UnregisterManagedPID(testPID)
	defer UnregisterManagedPID(testPID)

	if IsManagedPID(testPID) {
		t.Fatal("expected unregistered PID not managed")
	}
	RegisterManagedPID(testPID)
	if !IsManagedPID(testPID) {
		t.Fatal("expected registered PID to be managed")
	}
	snap := ListManagedPIDs()
	if _, ok := snap[testPID]; !ok {
		t.Fatalf("expected PID %d in ListManagedPIDs snapshot", testPID)
	}

	// 并发注册/查询/注销压力校验（-race 保障）
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		pid := testPID + 100 + i
		wg.Add(1)
		go func(p int) {
			defer wg.Done()
			for j := 0; j < 100; j++ {
				RegisterManagedPID(p)
				_ = IsManagedPID(p)
				_ = ListManagedPIDs()
				UnregisterManagedPID(p)
			}
		}(pid)
	}
	wg.Wait()

	UnregisterManagedPID(testPID)
	if IsManagedPID(testPID) {
		t.Fatal("expected PID not managed after UnregisterManagedPID")
	}
}
