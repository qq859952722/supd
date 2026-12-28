package config

import "testing"

func TestCapabilitiesFor(t *testing.T) {
	rootCaps := CapabilitiesFor(0)
	if !rootCaps.IsRoot || rootCaps.Mode != "root" {
		t.Fatalf("expected root mode, got %+v", rootCaps)
	}
	if !rootCaps.CanSwitchUser || !rootCaps.CanBindLowPort || !rootCaps.CanIsolateMount || !rootCaps.CanChown {
		t.Fatalf("root should have full capabilities: %+v", rootCaps)
	}
	if len(rootCaps.RestrictedReasons) != 0 {
		t.Fatalf("root should have no restricted reasons, got %v", rootCaps.RestrictedReasons)
	}

	nonRootCaps := CapabilitiesFor(1000)
	if nonRootCaps.IsRoot || nonRootCaps.Mode != "non-root" {
		t.Fatalf("expected non-root mode, got %+v", nonRootCaps)
	}
	if nonRootCaps.CanSwitchUser || nonRootCaps.CanBindLowPort || nonRootCaps.CanIsolateMount || nonRootCaps.CanChown {
		t.Fatalf("non-root should have restricted capabilities: %+v", nonRootCaps)
	}
	if len(nonRootCaps.RestrictedReasons) == 0 {
		t.Fatal("non-root must list restricted reasons per spec §8.5")
	}
}
