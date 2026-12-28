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
