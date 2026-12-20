package api

import (
	"crypto/subtle"
	"encoding/json"
	"net/http"

	"github.com/supdorg/supd/internal/errors"
)

// REQ-I-002: 认证端点

// AuthVerifyRequest POST /api/auth/verify 请求体
type AuthVerifyRequest struct {
	Token string `json:"token"`
}

// AuthVerifyResponse POST /api/auth/verify 响应体
type AuthVerifyResponse struct {
	Valid bool `json:"valid"`
}

// handleAuthVerify POST /api/auth/verify
func (s *Server) handleAuthVerify(w http.ResponseWriter, r *http.Request) {
	var req AuthVerifyRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		respondError(w, errors.ErrInvalidRequest, "invalid request body")
		return
	}

	if req.Token == "" {
		respondError(w, errors.ErrAuthRequired, "token is required")
		return
	}

	valid := true

	// D-02-001 修复：优先通过 SettingsProvider 动态读取最新 auth_token，确保运行期修改/热重载 Token 后立即生效
	if csp, ok := s.settingsProvider.(*ConfigSettingsProvider); ok {
		if st := csp.GetSettings(); st != nil {
			if st.AuthMode == "" || st.AuthMode == "none" {
				valid = true
			} else {
				valid = subtle.ConstantTimeCompare([]byte(req.Token), []byte(st.AuthToken)) == 1
			}
			respondJSON(w, http.StatusOK, AuthVerifyResponse{Valid: valid})
			return
		}
	}

	// 如果有authProvider，使用它验证
	if s.authProvider != nil {
		valid = s.authProvider.VerifyToken(req.Token)
	} else if cfg := s.currentConfig(); cfg != nil && cfg.Settings.AuthMode != "none" && cfg.Settings.AuthMode != "" {
		// 如果没有provider但有认证配置，直接比较token
		valid = subtle.ConstantTimeCompare([]byte(req.Token), []byte(cfg.Settings.AuthToken)) == 1
	}

	respondJSON(w, http.StatusOK, AuthVerifyResponse{Valid: valid})
}
