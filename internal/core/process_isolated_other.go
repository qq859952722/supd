//go:build !linux

package core

import (
	"context"
	"os"
	"os/exec"

	supderr "github.com/supdorg/supd/internal/errors"
	"github.com/supdorg/supd/internal/nsenter"
)

// StartIsolatedProcess 非 Linux 平台返回 ErrIsolationUnsupported。
func StartIsolatedProcess(name string, spec nsenter.IsolationSpec, extraFiles ...*os.File) (*Process, error) {
	return nil, supderr.NewServiceError(supderr.ErrIsolationUnsupported,
		"mount namespace isolation is only supported on Linux")
}

// BuildIsolatedCommandContext 非 Linux 平台返回 ErrIsolationUnsupported。
func BuildIsolatedCommandContext(ctx context.Context, spec nsenter.IsolationSpec, extraFiles ...*os.File) (*exec.Cmd, func(), error) {
	return nil, func() {}, supderr.NewServiceError(supderr.ErrIsolationUnsupported,
		"mount namespace isolation is only supported on Linux")
}
