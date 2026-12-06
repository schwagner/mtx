package main

import (
	"testing"

	"github.com/schwagner/mtx/internal/config"
)

// The defaults that are on unless the config turns them off must reach the
// App. run() once built its own partial uiSettings and dropped them, so a
// click on a message no longer opened its thread.
func TestUISettingsCarryDefaultOnOptions(t *testing.T) {
	s := uiSettingsFromConfig(config.Default())
	if !s.ClickOpensThread {
		t.Error("ClickOpensThread is off with the default config")
	}
	if !s.ThreadAvatars {
		t.Error("ThreadAvatars is off with the default config")
	}
	if !s.HideDeactivatedUsers {
		t.Error("HideDeactivatedUsers is off with the default config")
	}
	if s.Theme != config.Default().Appearance.Theme {
		t.Errorf("Theme = %q, want the config's", s.Theme)
	}
}
