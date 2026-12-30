package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"

	"go.yaml.in/yaml/v4"

	"github.com/supdorg/supd/internal/config"
)

// nestedBlockKeys 这些嵌套配置块一旦出现在 PUT JSON body 中即整块替换（null 则删除；省略则原样保留），
// 避免 http_check 切 tcp_check 等场景残留旧子字段。
var nestedBlockKeys = map[string]struct{}{
	"readiness": {},
	"restart":   {},
	"stop":      {},
	"logging":   {},
	"signals":   {},
	"package":   {},
}

func yamlMapGet(m *yaml.Node, key string) (int, *yaml.Node) {
	if m == nil || m.Kind != yaml.MappingNode {
		return -1, nil
	}
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			return i, m.Content[i+1]
		}
	}
	return -1, nil
}

func yamlMapSet(m *yaml.Node, key string, valNode *yaml.Node) {
	idx, _ := yamlMapGet(m, key)
	if idx >= 0 {
		m.Content[idx+1] = valNode
		return
	}
	keyNode := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key}
	m.Content = append(m.Content, keyNode, valNode)
}

func yamlMapDelete(m *yaml.Node, key string) {
	idx, _ := yamlMapGet(m, key)
	if idx < 0 {
		return
	}
	m.Content = append(m.Content[:idx], m.Content[idx+2:]...)
}

func marshalToYAMLNode(v any) (*yaml.Node, error) {
	b, err := yaml.Marshal(v)
	if err != nil {
		return nil, err
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(b, &doc); err != nil {
		return nil, err
	}
	if doc.Kind == yaml.DocumentNode && len(doc.Content) > 0 {
		return doc.Content[0], nil
	}
	return &doc, nil
}

func isRawNull(raw json.RawMessage) bool {
	return string(bytes.TrimSpace(raw)) == "null"
}

func isRawEmptyOrNull(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return true
	}
	s := string(trimmed)
	if s == "null" || s == `""` {
		return true
	}
	if trimmed[0] == '[' && trimmed[len(trimmed)-1] == ']' && len(bytes.TrimSpace(trimmed[1:len(trimmed)-1])) == 0 {
		return true
	}
	return false
}

func isRawEmptyObject(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	return len(trimmed) >= 2 && trimmed[0] == '{' && trimmed[len(trimmed)-1] == '}' && len(bytes.TrimSpace(trimmed[1:len(trimmed)-1])) == 0
}

// mergeServiceYAMLAST 按 JSON body 字段存在性合并现有 service.yaml 的 YAML AST（M1 / N-EX-01），
// 保留未传入顶层键与注释；嵌套块整块替换（null 删除）；执行 6 组带“且省略”守卫的互斥自动清理。
func mergeServiceYAMLAST(existingYAML []byte, req CreateServiceRequest, rawFields map[string]json.RawMessage) ([]byte, error) {
	var doc *yaml.Node
	canMerge := false
	if len(existingYAML) > 0 {
		if parsed, err := config.SafeParseNode(existingYAML, config.DefaultSafeYAMLOptions); err == nil && parsed != nil && parsed.Kind == yaml.DocumentNode && len(parsed.Content) > 0 && parsed.Content[0].Kind == yaml.MappingNode {
			doc = parsed
			canMerge = true
		}
	}
	if !canMerge {
		// 现有文件不存在或损坏时回退干净重建（serviceRequestToConfig 已确保 autostart==nil 不写 null）
		return yaml.Marshal(serviceRequestToConfig(req))
	}

	root := doc.Content[0]
	fullMap := serviceRequestToConfig(req)
	for key, raw := range rawFields {
		if key == "name" {
			yamlMapSet(root, "name", &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: req.Name})
			continue
		}
		if _, isNested := nestedBlockKeys[key]; isNested {
			if isRawNull(raw) || isRawEmptyObject(raw) {
				yamlMapDelete(root, key)
				continue
			}
			if val, ok := fullMap[key]; ok {
				n, err := marshalToYAMLNode(val)
				if err != nil {
					return nil, fmt.Errorf("encode %s: %w", key, err)
				}
				yamlMapSet(root, key, n)
			} else {
				// 显式传入仅含零值/空串的嵌套块（如 {"stop":{"grace_seconds":0}}），
				// serviceRequestToConfig 判定为空块时移除旧块，避免静默保留旧值。
				yamlMapDelete(root, key)
			}
			continue
		}
		if isRawNull(raw) {
			yamlMapDelete(root, key)
			continue
		}
		var val any
		if mapped, ok := fullMap[key]; ok {
			val = mapped
		} else {
			if err := json.Unmarshal(raw, &val); err != nil {
				return nil, fmt.Errorf("decode %s: %w", key, err)
			}
		}
		n, err := marshalToYAMLNode(val)
		if err != nil {
			return nil, fmt.Errorf("encode %s: %w", key, err)
		}
		yamlMapSet(root, key, n)
	}

	// 6 组带“且省略”守卫的互斥字段自动清理（同请求显式传入双方冲突时交 ValidateService 报 400）
	_, hasSystem := rawFields["system"]
	_, hasRuntime := rawFields["runtime"]
	_, hasROHost := rawFields["readonly_host_system"]
	_, hasMounts := rawFields["mounts"]
	_, hasUser := rawFields["user"]
	_, hasGroup := rawFields["group"]
	_, hasUID := rawFields["uid"]
	_, hasGID := rawFields["gid"]
	_, hasGroups := rawFields["groups"]

	// 1. 显式设非空 system 且省略 runtime / readonly_host_system → 删旧 runtime, readonly_host_system
	if hasSystem && req.System != "" {
		if !hasRuntime {
			yamlMapDelete(root, "runtime")
		}
		if !hasROHost {
			yamlMapDelete(root, "readonly_host_system")
		}
	}
	// 2. 显式设非空 runtime 且省略 system → 删旧 system
	if hasRuntime && req.Runtime != "" && !hasSystem {
		yamlMapDelete(root, "system")
	}
	// 3. 显式设 readonly_host_system: true 且省略 system → 删旧 system
	if hasROHost && req.ReadOnlyHostSystem && !hasSystem {
		yamlMapDelete(root, "system")
	}
	// 4. 显式设 mounts: [] / null 且省略 readonly_host_system → 删旧 readonly_host_system
	if hasMounts && isRawEmptyOrNull(rawFields["mounts"]) && !hasROHost {
		yamlMapDelete(root, "readonly_host_system")
	}
	userTrimmed := strings.TrimSpace(req.User)
	gidZeroOrOmitted := !hasGID || req.GID == nil || *req.GID == 0
	groupsEmptyOrOmitted := !hasGroups || len(req.Groups) == 0
	groupEmptyOrOmitted := !hasGroup || strings.TrimSpace(req.Group) == ""
	// 5. 显式设非空 user 且 uid/gid/groups 均省略或为零值/空值 → 删旧 uid/gid/groups；
	//    显式清空 user 且 group 省略或为空 → 删旧 group。
	//    若同请求同时显式传入非零 gid/非空 groups，保留给 ValidateService 返回 400。
	if hasUser {
		if userTrimmed != "" && (!hasUID || req.UID == nil || *req.UID == 0) && gidZeroOrOmitted && groupsEmptyOrOmitted {
			yamlMapDelete(root, "uid")
			yamlMapDelete(root, "gid")
			yamlMapDelete(root, "groups")
		} else if userTrimmed == "" && groupEmptyOrOmitted {
			yamlMapDelete(root, "group")
		}
	}
	// 6. 显式设 uid > 0 且 user/group 均省略或为空 → 删旧 user/group；
	//    显式清空 uid 且 gid/groups 省略 → 删旧 gid/groups。
	//    若同请求同时显式传入非空 group，保留给 ValidateService 返回 400。
	if hasUID {
		if req.UID != nil && *req.UID > 0 && (!hasUser || userTrimmed == "") && groupEmptyOrOmitted {
			yamlMapDelete(root, "user")
			yamlMapDelete(root, "group")
		} else if req.UID == nil || *req.UID == 0 {
			if !hasGID {
				yamlMapDelete(root, "gid")
			}
			if !hasGroups {
				yamlMapDelete(root, "groups")
			}
		}
	}

	return yaml.Marshal(doc)
}
