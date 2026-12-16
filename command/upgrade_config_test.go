package command

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/dcnetio/dc/config"
)

func TestStageImage(t *testing.T) {
	for _, scenario := range []string{"publish", "damaged-stage", "changed-config", "start-failed", "save-failed"} {
		t.Run(scenario, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "manager.yaml")
			write := func(path, image string) {
				if err := os.WriteFile(path, []byte("nodeImage: "+image+"\nregistry: cn\n"), 0640); err != nil {
					t.Fatal(err)
				}
			}
			write(path, "old")
			prev, err := config.ReadConfigFrom(path)
			if err != nil {
				t.Fatal(err)
			}
			staged, err := stageImage(path, *prev, "new")
			if err != nil {
				t.Fatal(err)
			}
			defer staged.discard()
			if err := validateManagerConfigSnapshot(path, prev); err != nil {
				t.Fatal(err)
			}
			want, started := "new", ""
			publish := staged.publish
			switch scenario {
			case "damaged-stage":
				write(staged.temp, "invalid")
				want = "old"
			case "changed-config":
				write(path, "manual")
				want = "manual"
			case "save-failed":
				publish = func() error { return errors.New("rename failed") }
				want = "old"
			}
			err = staged.activate(publish, func(image string) error {
				if started != "" {
					t.Fatal("attempted unsafe second start")
				}
				started = image
				if scenario == "start-failed" {
					return errors.New("start failed")
				}
				return nil
			})
			if (err == nil) != (scenario == "publish") || errors.Is(err, errDrainRecovered) != (want == "old") {
				t.Fatalf("activation %v", err)
			}
			got, err := config.ReadConfigFrom(path)
			if err != nil || got.NodeImage != want || got.Registry != "cn" {
				t.Fatalf("unexpected config %+v %v", got, err)
			}
			if want == "manual" {
				want = ""
			}
			if started != want {
				t.Fatalf("started %s, want %s", started, want)
			}
			if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0640 {
				t.Fatal("config mode changed")
			}
		})
	}
}
