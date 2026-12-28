package server

import "testing"

func TestDevelopmentBuild(t *testing.T) {
	for _, version := range []string{"", "dev", "unknown"} {
		if !developmentBuild(version) {
			t.Errorf("developmentBuild(%q) = false, want true", version)
		}
	}
	for _, version := range []string{"1.0.0", "v4.0.0", "3.3.1"} {
		if developmentBuild(version) {
			t.Errorf("developmentBuild(%q) = true, want false", version)
		}
	}
}
