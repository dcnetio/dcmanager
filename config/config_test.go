package config

import (
	"os"
	"path/filepath"
	"testing"

	yaml "gopkg.in/yaml.v2"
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

func TestEmptyReportServerImageSurvivesNodeUpgrade(t *testing.T) {
	for _, value := range []string{`""`, `''`, ""} {
		path := filepath.Join(t.TempDir(), "manage_config.yaml")
		data := "badgerServiceEnabled: true\nbadgerServiceMode: native\nteeReportServerImage: " + value + "\n"
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		cfg, err := ReadConfigFrom(path)
		if err != nil {
			t.Fatal(err)
		}
		if cfg.TeeReportServerImage != "" {
			t.Fatalf("explicit empty value %q resolved to %q", value, cfg.TeeReportServerImage)
		}
		cfg.NodeImage = "example/storage:new"
		saved, err := yaml.Marshal(cfg)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, saved, 0600); err != nil {
			t.Fatal(err)
		}
		got, err := ReadConfigFrom(path)
		if err != nil {
			t.Fatal(err)
		}
		if got.TeeReportServerImage != "" || !got.BadgerServiceEnabled || got.BadgerServiceMode != "native" || got.NodeImage != cfg.NodeImage {
			t.Fatal("updating node image changed report or Badger configuration")
		}
	}
}
