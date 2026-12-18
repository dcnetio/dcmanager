package command

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/dcnetio/dc/config"
)

func TestStorageUpgradeOrder(t *testing.T) {
	for _, tc := range []struct {
		name         string
		pulls, posts int32
	}{
		{"success", 1, 1},
		{"legacy", 1, 0},
		{"unexpected-404", 0, 0},
		{"fallback", 2, 1},
		{"pull-error", 2, 0},
		{"inspect-error", 2, 0},
		{"config-changed", 1, 0},
		{"dependencies-failed", 1, 0},
		{"draining", 0, 0},
		{"ready", 0, 0},
		{"failed", 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var pulls, posts atomic.Int32
			var inspected, prepared atomic.Bool
			version := "0.1.279"
			if tc.name == "legacy" {
				version = "0.1.278"
			}
			sc, docker := shutdownFixture(t, func(w http.ResponseWriter, r *http.Request) {
				state := "running"
				switch tc.name {
				case "legacy", "unexpected-404":
					if r.URL.Path == "/version" {
						fmt.Fprint(w, "enclave@", version)
					} else {
						http.NotFound(w, r)
					}
					return
				case "draining", "ready", "failed":
					state = tc.name
				}
				if r.Method == http.MethodPost {
					posts.Add(1)
					if !prepared.Load() || !inspected.Load() || pulls.Load() != tc.pulls {
						t.Error("shutdown before image, configuration and services were ready")
					}
					state = "draining"
				}
				fmt.Fprintf(w, `{"state":%q,"boot":%q}`, state, boot)
			})
			images := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if posts.Load() != 0 {
					t.Error("image preparation after shutdown")
				}
				w.Header().Set("Content-Type", "application/json")
				switch {
				case strings.HasSuffix(r.URL.Path, "/images/create"):
					n := pulls.Add(1)
					fmt.Fprint(w, `{"status":"Pulling"}`)
					w.(http.Flusher).Flush()
					if tc.name == "pull-error" || (tc.name == "fallback" && n == 1) {
						fmt.Fprint(w, `{"error":"download failed"}`)
						return
					}
					fmt.Fprint(w, `{"status":"Downloaded"}`)
				case strings.Contains(r.URL.Path, "/images/") && strings.HasSuffix(r.URL.Path, "/json"):
					if tc.name == "inspect-error" {
						http.NotFound(w, r)
						return
					}
					inspected.Store(true)
					fmt.Fprint(w, `{"Id":"local-image"}`)
				default:
					t.Errorf("unexpected Docker request %s", r.URL)
					http.NotFound(w, r)
				}
			}))
			defer images.Close()
			t.Setenv("DOCKER_HOST", images.URL)
			t.Setenv("DOCKER_API_VERSION", testDockerAPIVersion)

			path := filepath.Join(t.TempDir(), "manage_config.yaml")
			previous := *config.RunningConfig
			previous.NodeImage, previous.Registry = "storage:old", "cn"
			writeManagerConfig(t, path, &previous)
			if tc.name == "config-changed" {
				previous.NodeImage = "stale"
			}
			target := &config.DcProgram{OriginUrl: "origin.example/storage:2", MirrorUrl: "mirror.example/storage:2"}
			err := sc.installStorageUpgrade(version, target, path, previous, func(update *stagedImage) error {
				want := target.MirrorUrl
				if tc.name == "fallback" {
					want = target.OriginUrl
				}
				if !inspected.Load() || update.next.NodeImage != want || update.validate() != nil {
					t.Fatal("services prepared without a validated image and staged configuration")
				}
				if tc.name == "dependencies-failed" {
					return errors.New("dependency unavailable")
				}
				prepared.Store(true)
				return nil
			}, func(update *stagedImage) error {
				ticket, err := sc.begin(t.Context(), docker, version)
				if err == nil && ticket.legacy {
					if !prepared.Load() {
						t.Fatal("legacy stop before preparation")
					}
					return sc.replaceStopped(t.Context(), docker, ticket)
				}
				return err
			})
			legacy := tc.name == "legacy"
			if (err == nil) != (tc.posts == 1 || legacy) || docker.stopped != legacy || posts.Load() != tc.posts || pulls.Load() != tc.pulls {
				t.Fatalf("pulls=%d posts=%d error=%v", pulls.Load(), posts.Load(), err)
			}
			cfg, err := config.ReadConfigFrom(path)
			if err != nil || cfg.NodeImage != "storage:old" {
				t.Fatalf("live config changed before replacement: %v %v", cfg, err)
			}
			if files, err := os.ReadDir(filepath.Dir(path)); err != nil || len(files) != 1 {
				t.Fatalf("temporary configuration leaked: %v %v", files, err)
			}
		})
	}
}
