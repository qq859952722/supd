package api

import (
	"crypto/subtle"
	"sync"

	"github.com/supdorg/supd/internal/config"
)

// --- AuthProvider 适配器 ---

type ConfigAuthProvider struct {
	mu          sync.RWMutex
	AuthToken   string
	GetSettings func() *config.Settings // 动态读取最新设置（优先于静态 AuthToken）
}

// SetConfig 在热重载时同步最新 Token。
func (p *ConfigAuthProvider) SetConfig(cfg *config.Config) {
	if p == nil || cfg == nil {
		return
	}
	p.mu.Lock()
	p.AuthToken = cfg.Settings.AuthToken
	p.mu.Unlock()
}

func (p *ConfigAuthProvider) VerifyToken(token string) bool {
	if p.GetSettings != nil {
		if st := p.GetSettings(); st != nil {
			return subtle.ConstantTimeCompare([]byte(token), []byte(st.AuthToken)) == 1
		}
	}
	p.mu.RLock()
	current := p.AuthToken
	p.mu.RUnlock()
	return subtle.ConstantTimeCompare([]byte(token), []byte(current)) == 1
}
