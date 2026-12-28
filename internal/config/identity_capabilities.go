package config

// IdentityCapabilities 描述当前有效 UID 下的 supd 运行身份能力矩阵（单一事实源）。
// 对齐规格 §8.5：非 root 启动时需记录警告并列出受限功能。
type IdentityCapabilities struct {
	EUID              int      `json:"euid"`
	IsRoot            bool     `json:"is_root"`
	Mode              string   `json:"mode"` // "root" | "non-root"
	CanSwitchUser     bool     `json:"can_switch_user"`
	CanBindLowPort    bool     `json:"can_bind_low_port"`
	CanIsolateMount   bool     `json:"can_isolate_mount"`
	CanChown          bool     `json:"can_chown"`
	RestrictedReasons []string `json:"restricted_reasons,omitempty"`
}

// CapabilitiesFor 根据有效 UID 返回运行身份能力集合与受限说明。
func CapabilitiesFor(euid int) IdentityCapabilities {
	if euid == 0 {
		return IdentityCapabilities{
			EUID:            0,
			IsRoot:          true,
			Mode:            "root",
			CanSwitchUser:   true,
			CanBindLowPort:  true,
			CanIsolateMount: true,
			CanChown:        true,
		}
	}
	return IdentityCapabilities{
		EUID:            euid,
		IsRoot:          false,
		Mode:            "non-root",
		CanSwitchUser:   false,
		CanBindLowPort:  false,
		CanIsolateMount: false,
		CanChown:        false,
		RestrictedReasons: []string{
			"不能切换服务/扩展运行用户（user/uid/run_as）",
			"不能绑定 1024 以下特权端口",
			"不能启用虚拟系统或 Mount Namespace 隔离",
			"不能修改宿主机文件属主权限",
		},
	}
}
