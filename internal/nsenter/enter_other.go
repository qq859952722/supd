//go:build !linux

package nsenter

import (
	"fmt"
	"os"
)

// CheckCapSysAdmin 非 Linux 平台不支持 Mount Namespace 隔离。
func CheckCapSysAdmin() bool {
	return false
}

// Main 非 Linux 平台占位。
func Main() {
	fmt.Fprintln(os.Stderr, "supd __enter-ns: mount namespace isolation is only supported on Linux")
	os.Exit(126)
}
