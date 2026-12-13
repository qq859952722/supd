package config

import (
	"encoding/json"
	"fmt"
	"strings"
	"unicode"

	"go.yaml.in/yaml/v4"
)

// CommandArgs 表示命令参数列表，兼容 YAML/JSON 字符串形式（按 POSIX shell-word 分词）
// 以及传统的字符串数组形式。序列化为 JSON 时始终输出 []string，保证 API 与前端兼容。
type CommandArgs []string

// UnmarshalYAML 同时支持标量字符串（如 "bun run server.ts"）与字符串序列（如 ["bun", "run", "server.ts"]）。
func (c *CommandArgs) UnmarshalYAML(value *yaml.Node) error {
	switch value.Kind {
	case yaml.ScalarNode:
		var raw string
		if err := value.Decode(&raw); err != nil {
			return fmt.Errorf("command: decode string: %w", err)
		}
		args, err := ParseCommandString(raw)
		if err != nil {
			return fmt.Errorf("command: %w", err)
		}
		*c = CommandArgs(args)
		return nil
	case yaml.SequenceNode:
		var args []string
		if err := value.Decode(&args); err != nil {
			return fmt.Errorf("command: decode array: %w", err)
		}
		*c = CommandArgs(args)
		return nil
	default:
		return fmt.Errorf("command: expected string or sequence of strings, got YAML kind %d", value.Kind)
	}
}

// UnmarshalJSON 同时支持 JSON 字符串与 JSON 字符串数组。
func (c *CommandArgs) UnmarshalJSON(data []byte) error {
	trimmed := strings.TrimSpace(string(data))
	if trimmed == "" || trimmed == "null" {
		*c = nil
		return nil
	}
	if strings.HasPrefix(trimmed, "\"") {
		var raw string
		if err := json.Unmarshal(data, &raw); err != nil {
			return fmt.Errorf("command: decode json string: %w", err)
		}
		args, err := ParseCommandString(raw)
		if err != nil {
			return fmt.Errorf("command: %w", err)
		}
		*c = CommandArgs(args)
		return nil
	}
	var args []string
	if err := json.Unmarshal(data, &args); err != nil {
		return fmt.Errorf("command: decode json array: %w", err)
	}
	*c = CommandArgs(args)
	return nil
}

// MarshalJSON 始终序列化为 JSON 字符串数组，保持与既有 REST API 与前端类型兼容。
func (c CommandArgs) MarshalJSON() ([]byte, error) {
	if c == nil {
		return []byte("null"), nil
	}
	return json.Marshal([]string(c))
}

// ParseCommandString 按 POSIX shell-word 规则拆分命令行字符串。
// 支持单引号 '...'、双引号 "..."（含 \"、\\ 转义）及引号外反斜杠转义；
// 未闭合引号或悬空转义符返回语法错误。不经过 /bin/sh 执行。
func ParseCommandString(input string) ([]string, error) {
	var args []string
	var cur strings.Builder
	inToken := false
	inSingle := false
	inDouble := false
	escaped := false

	for _, r := range input {
		if escaped {
			if inDouble && r != '"' && r != '\\' && r != '$' && r != '`' {
				cur.WriteRune('\\')
			}
			cur.WriteRune(r)
			escaped = false
			inToken = true
			continue
		}

		if inSingle {
			if r == '\'' {
				inSingle = false
			} else {
				cur.WriteRune(r)
			}
			continue
		}

		if inDouble {
			switch r {
			case '"':
				inDouble = false
			case '\\':
				escaped = true
			default:
				cur.WriteRune(r)
			}
			continue
		}

		switch {
		case r == '\\':
			escaped = true
			inToken = true
		case r == '\'':
			inSingle = true
			inToken = true
		case r == '"':
			inDouble = true
			inToken = true
		case unicode.IsSpace(r):
			if inToken {
				args = append(args, cur.String())
				cur.Reset()
				inToken = false
			}
		default:
			cur.WriteRune(r)
			inToken = true
		}
	}

	if escaped {
		return nil, fmt.Errorf("unterminated escape sequence at end of command")
	}
	if inSingle {
		return nil, fmt.Errorf("unterminated single quote in command")
	}
	if inDouble {
		return nil, fmt.Errorf("unterminated double quote in command")
	}
	if inToken {
		args = append(args, cur.String())
	}
	return args, nil
}
