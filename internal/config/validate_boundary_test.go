package config

import (
	"strings"
	"testing"
)

// TestValidateOrphanGuard_ConfirmSecondsBoundary 验证 settings.orphan_guard.confirm_seconds 的 1..30 边界校验（L-02-P4）。
func TestValidateOrphanGuard_ConfirmSecondsBoundary(t *testing.T) {
	makeCfg := func(sec int) *Config {
		cfg := &Config{}
		SetDefaults(cfg)
		cfg.Settings.AuthMode = "none"
		cfg.Settings.OrphanGuard.ConfirmSeconds = sec
		return cfg
	}

	for _, tc := range []struct {
		name    string
		sec     int
		wantErr bool
	}{
		{"zero_invalid", 0, true},
		{"negative", -1, true},
		{"min_valid_1", 1, false},
		{"max_valid_30", 30, false},
		{"over_max_31", 31, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateConfig(makeCfg(tc.sec))
			if tc.wantErr && err == nil {
				t.Fatalf("confirm_seconds=%d expected error, got nil", tc.sec)
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("confirm_seconds=%d unexpected error: %v", tc.sec, err)
			}
			if tc.wantErr && !strings.Contains(err.Error(), "confirm_seconds") {
				t.Fatalf("expected confirm_seconds in error, got: %v", err)
			}
		})
	}
}
