package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"

	svcerr "github.com/supdorg/supd/internal/errors"
)

// respondError 写入标准错误响应。
// REQ-I-003: 错误响应 JSON 格式 {"error": {"code": "...", "message": "...", "details": {...}}}
func respondError(w http.ResponseWriter, code svcerr.ErrorCode, message string) {
	err := svcerr.NewServiceError(code, message)
	svcerr.WriteErrorResponse(w, err)
}

// respondProviderError 将 provider 返回的错误写入响应。
// 若 err 是 *errors.ServiceError（带错误码），按其 Code 映射 HTTP 状态码；
// 否则统一为 ErrInternal（500）。
// N-03-DELETE-404 修复：避免 ServiceError 被降级为 500
func respondProviderError(w http.ResponseWriter, err error) {
	var se *svcerr.ServiceError
	if errors.As(err, &se) {
		svcerr.WriteErrorResponse(w, se)
		return
	}
	// C-02-001 / H-04-001 修复：记录内部错误到服务端日志，对外不暴露底层路径/错误细节
	slog.Error("provider internal error", "error", err)
	svcerr.WriteErrorResponse(w, svcerr.NewServiceError(svcerr.ErrInternal, "internal server error"))
}

// respondFieldErrors 写入字段校验错误响应。
// REQ-I-003: 校验错误响应支持多字段，fields 放在 details 中。
func respondFieldErrors(w http.ResponseWriter, code svcerr.ErrorCode, message string, fields ...svcerr.FieldError) {
	err := svcerr.NewServiceError(code, message).WithFieldErrors(fields...)
	svcerr.WriteErrorResponse(w, err)
}

// respondJSON 写入成功 JSON 响应。
func respondJSON(w http.ResponseWriter, status int, data any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	// C-01-001: 记录 JSON 编码/写入错误
	if err := json.NewEncoder(w).Encode(data); err != nil {
		slog.Warn("failed to write JSON response", "error", err)
	}
}

// decodeJSONBody 解析请求体 JSON（X-11 修复：默认限制单次解码上限 1MB 防大包 DoS）。
// N-01-001 修复：空 body 时返回友好错误消息（避免向用户暴露 "EOF"）。
func decodeJSONBody(r *http.Request, dst any) error {
	_, err := decodeJSONBodyWithRaw(r, dst)
	return err
}

// decodeJSONBodyWithRaw 读取受限请求体并解码为 JSON，同时返回原始字节供字段显式存在性检查。
func decodeJSONBodyWithRaw(r *http.Request, dst any) ([]byte, error) {
	raw, err := io.ReadAll(io.LimitReader(r.Body, MaxConfigSize+1))
	if err != nil {
		return nil, fmt.Errorf("invalid request body: %w", err)
	}
	if len(raw) == 0 {
		return nil, errors.New("请求体不能为空")
	}
	if err := json.Unmarshal(raw, dst); err != nil {
		return nil, fmt.Errorf("invalid request body: %w", err)
	}
	return raw, nil
}
