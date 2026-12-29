package core

// CompleteReadiness 是服务 readiness 检查通过后唯一的终态门控与副作用执行器。
// 仅当 sm.Transition(EventReadinessPassed) 成功时才执行 RecordStart / onDependable / onPostReady，
// 防止状态已被停止/取消接管时仍发出误导性副作用（A-01-1）。
func CompleteReadiness(
	sm *StateMachine,
	engine *RestartEngine,
	onDependable func(),
	onPostReady func(),
) bool {
	if sm == nil {
		return false
	}
	if _, ok := sm.Transition(EventReadinessPassed); !ok {
		return false
	}
	if engine != nil {
		engine.RecordStart()
	}
	if onDependable != nil {
		onDependable()
	}
	if onPostReady != nil {
		onPostReady()
	}
	return true
}

// CompleteReadinessGuarded 在短持生命周期锁与归属校验保护下原子完成 EventReadinessPassed 转移
// 与 engine.RecordStart()，随后立即释放短锁，再在锁外触发 onDependable 与 onPostReady
// （严禁持 LifecycleLocks 执行下游拉起或外部扩展脚本）。
func CompleteReadinessGuarded(
	lock func() func(),
	verifyOwner func() bool,
	sm *StateMachine,
	engine *RestartEngine,
	onDependable func(),
	onPostReady func(),
) bool {
	if sm == nil {
		return false
	}
	unlock := func() {}
	if lock != nil {
		unlock = lock()
	}
	if verifyOwner != nil && !verifyOwner() {
		unlock()
		return false
	}
	if _, ok := sm.Transition(EventReadinessPassed); !ok {
		unlock()
		return false
	}
	if engine != nil {
		engine.RecordStart()
	}
	unlock()

	if onDependable != nil {
		onDependable()
	}
	if onPostReady != nil {
		onPostReady()
	}
	return true
}
