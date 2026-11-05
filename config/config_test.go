package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestReadConfigDefaultsMissingTeeReportServerImage(t *testing.T) {
	path := filepath.Join(t.TempDir(), "manage_config.yaml")
	if err := os.WriteFile(path, []byte("validatorFlag: disable\n"), 0600); err != nil {
		t.Fatal(err)
	}

	cfg, err := ReadConfigFrom(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.TeeReportServerImage != RunningConfig.TeeReportServerImage {
		t.Fatalf("teeReportServerImage = %q, want default %q", cfg.TeeReportServerImage, RunningConfig.TeeReportServerImage)
	}
}

func TestReadConfigPreservesConfiguredTeeReportServerImage(t *testing.T) {
	path := filepath.Join(t.TempDir(), "manage_config.yaml")
	if err := os.WriteFile(path, []byte("teeReportServerImage: example/report:custom\n"), 0600); err != nil {
		t.Fatal(err)
	}

	cfg, err := ReadConfigFrom(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.TeeReportServerImage != "example/report:custom" {
		t.Fatalf("teeReportServerImage = %q, want configured value", cfg.TeeReportServerImage)
	}
}
