package api

import (
	"bytes"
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

// decodeJSONBodyLimit 流式限流并解码 JSON 请求体（D-06-01 单一事实源）。
// 先判断 *http.MaxBytesError 返回 413 FILE_TOO_LARGE，再判断 io.EOF（避免超限纯空白被误判为合法空请求）；
// allowEmpty=true 时允许 nil/空/纯空白体，allowEmpty=false 时返回 400 "请求体不能为空"。
func decodeJSONBodyLimit(w http.ResponseWriter, r *http.Request, dst any, maxBytes int64, allowEmpty bool) bool {
	if r.Body == nil {
		if allowEmpty {
			return true
		}
		respondError(w, svcerr.ErrInvalidRequest, "请求体不能为空")
		return false
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxBytes)
	if err := json.NewDecoder(r.Body).Decode(dst); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			respondError(w, svcerr.ErrFileTooLarge, fmt.Sprintf("request body exceeds maximum size of %d bytes", maxBytes))
			return false
		}
		if errors.Is(err, io.EOF) {
			if allowEmpty {
				return true
			}
			respondError(w, svcerr.ErrInvalidRequest, "请求体不能为空")
			return false
		}
		respondError(w, svcerr.ErrInvalidRequest, "invalid request body: "+err.Error())
		return false
	}
	return true
}

// readLimitedBody 限流读取原始请求体字节（D-06-01 单一事实源），供需保留原始 JSON 字节的端点使用。
// 超限统一返回 413 FILE_TOO_LARGE；allowEmpty=false 时对 nil/空/纯空白体返回 400 "请求体不能为空"。
func readLimitedBody(w http.ResponseWriter, r *http.Request, maxBytes int64, allowEmpty bool) ([]byte, bool) {
	if r.Body == nil {
		if allowEmpty {
			return nil, true
		}
		respondError(w, svcerr.ErrInvalidRequest, "请求体不能为空")
		return nil, false
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxBytes)
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			respondError(w, svcerr.ErrFileTooLarge, fmt.Sprintf("request body exceeds maximum size of %d bytes", maxBytes))
			return nil, false
		}
		respondError(w, svcerr.ErrInvalidRequest, "invalid request body: "+err.Error())
		return nil, false
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		if allowEmpty {
			return raw, true
		}
		respondError(w, svcerr.ErrInvalidRequest, "请求体不能为空")
		return nil, false
	}
	return raw, true
}

// decodeJSONBodyWithRawLimit 限流读取原始 JSON 字节并反序列化到 dst（D-06-01 单一事实源），
// 供需基于原始字节做字段存在性检查（如 ApplyTimeoutPresenceJSON / AST 局部合并）的配置端点复用。
func decodeJSONBodyWithRawLimit(w http.ResponseWriter, r *http.Request, dst any, maxBytes int64) ([]byte, bool) {
	raw, ok := readLimitedBody(w, r, maxBytes, false)
	if !ok {
		return nil, false
	}
	if err := json.Unmarshal(raw, dst); err != nil {
		respondError(w, svcerr.ErrInvalidRequest, "invalid request body: "+err.Error())
		return nil, false
	}
	return raw, true
}
