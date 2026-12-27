package command

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/docker/docker/api/types"
	"github.com/docker/docker/api/types/container"
)

const boot = "1234567890abcdef1234567890abcdef"

type shutdownDocker struct {
	t                            *testing.T
	id, started                  string
	stopped, removed, oom        bool
	exit                         int
	restarts, starts, seconds    int
	restartBudget                int
	restartErr                   error
	stopErr, removeErr, startErr error
	replaceOnRemove              bool
}

func (d *shutdownDocker) ContainerInspect(_ context.Context, name string) (types.ContainerJSON, error) {
	if name != nodeContainerName && name != d.id {
		d.t.Fatalf("unknown inspect target %s", name)
	}
	st := &types.ContainerState{Running: !d.stopped, StartedAt: d.started, Status: "running"}
	if d.stopped {
		st.Status = "exited"
		st.ExitCode = d.exit
		st.OOMKilled = d.oom
	}
	return types.ContainerJSON{ContainerJSONBase: &types.ContainerJSONBase{ID: d.id, State: st}}, nil
}
func (d *shutdownDocker) ContainerStop(_ context.Context, id string, opts container.StopOptions) error {
	if id != d.id || d.stopped || opts.Timeout == nil || *opts.Timeout <= 0 || *opts.Timeout > 900 {
		d.t.Fatal("unsafe stop")
	}
	d.seconds = *opts.Timeout
	d.stopped = true
	return d.stopErr
}
func (d *shutdownDocker) ContainerRestart(_ context.Context, id string, opts container.StopOptions) error {
	if id != d.id || d.stopped || d.removed || opts.Timeout == nil || *opts.Timeout != d.restartBudget {
		d.t.Fatal("unsafe restart")
	}
	d.restarts++
	d.started = "fresh"
	return d.restartErr
}
func (d *shutdownDocker) ContainerStart(_ context.Context, id string, _ types.ContainerStartOptions) error {
	if id != d.id || !d.stopped || d.removed {
		d.t.Fatal("unsafe start")
	}
	d.starts++
	d.started = "fresh"
	d.stopped = false
	return d.startErr
}

func (d *shutdownDocker) ContainerRemove(_ context.Context, id string, opts types.ContainerRemoveOptions) error {
	if !d.stopped || id != d.id || opts.Force || opts.RemoveVolumes {
		d.t.Fatal("unsafe remove")
	}
	if d.removeErr != nil {
		if d.replaceOnRemove {
			d.id = "replacement"
		}
		return d.removeErr
	}
	d.removed = true
	return nil
}
func shutdownFixture(t *testing.T, h http.HandlerFunc) (shutdownClient, *shutdownDocker) {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	sc := shutdownClient{dir: t.TempDir(), http: srv.Client(), server: srv.URL, poll: time.Millisecond}
	return sc, &shutdownDocker{t: t, id: "instance", started: "epoch"}
}
func TestShutdownHandshake(t *testing.T) {
	dir := t.TempDir()
	var calls atomic.Int32
	sc, d := shutdownFixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/shutdown/v1" {
			t.Errorf("bad path %s", r.URL.Path)
		}
		state := "ready"
		switch count := calls.Add(1); count {
		case 1:
			state = "running"
		case 2:
			token := r.Header.Get("X-DC-Drain")
			proof, err := os.ReadFile(filepath.Join(dir, ".dcstorage-drain-"+token))
			if r.Method != "POST" || len(token) != 32 || err != nil || string(proof) != boot {
				t.Errorf("missing proof %v", err)
			}
			state = "draining"
		case 3:
			w.WriteHeader(503)
			return
		case 4:
			state = "draining"
		}
		fmt.Fprintf(w, `{"boot":%q,"state":%q}`, boot, state)
	})
	sc.dir = dir
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	ticket, err := sc.begin(ctx, d, "0.1.279")
	if err != nil {
		t.Fatal(err)
	}
	if files, err := os.ReadDir(dir); err != nil || len(files) > 0 {
		t.Fatal("proof leaked")
	}
	if err := sc.wait(ctx, ticket); err != nil {
		t.Fatal(err)
	}
	if d.stopped || calls.Load() != 5 {
		t.Fatal("premature stop or confirmation")
	}
	if err := sc.replaceStopped(ctx, d, ticket); err != nil || !d.removed || calls.Load() != 6 {
		t.Fatalf("replace %v", err)
	}
}

func TestShutdownWaitChecksReadyImmediately(t *testing.T) {
	checked := make(chan struct{}, 1)
	sc, _ := shutdownFixture(t, func(w http.ResponseWriter, r *http.Request) {
		select {
		case checked <- struct{}{}:
		default:
		}
		fmt.Fprintf(w, `{"boot":%q,"state":"ready","stage":"complete"}`, boot)
	})
	sc.poll = time.Hour
	ticket := shutdownTicket{boot: boot, deadline: time.Now().Add(time.Minute)}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- sc.wait(ctx, ticket) }()
	select {
	case <-checked:
	case <-ctx.Done():
		t.Fatal("wait delayed its first readiness check")
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestShutdownUnconfirmed(t *testing.T) {
	for _, scenario := range []string{"failed", "timeout", "restart", "disappeared", "invalid", "replaced", "new-start", "revoked", "exit-1", "killed", "oom", "already-ready"} {
		t.Run(scenario, func(t *testing.T) {
			var calls atomic.Int32
			sc, d := shutdownFixture(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "GET" {
					t.Error("repeated POST")
				}
				state, id := "ready", boot
				n := calls.Add(1)
				if n == 1 && scenario != "already-ready" {
					state = "draining"
				} else {
					switch scenario {
					case "failed":
						state = "failed"
					case "timeout":
						state = "draining"
					case "restart":
						id = strings.Repeat("b", 32)
					case "disappeared":
						http.NotFound(w, r)
						return
					case "invalid":
						state = "invalid"
					case "revoked":
						if n >= 3 {
							state = "failed"
						}
					}
				}
				fmt.Fprintf(w, `{"boot":%q,"state":%q}`, id, state)
			})
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			ticket, err := sc.begin(ctx, d, "0.1.279")
			if err != nil {
				t.Fatal(err)
			}
			if scenario == "failed" {
				ticket.deadline = time.Now().Add(25 * time.Millisecond)
			}
			if scenario == "timeout" {
				cancel()
			}
			err = sc.wait(ctx, ticket)
			if scenario == "failed" && !errors.Is(err, errDrainExpired) {
				t.Fatal(err)
			}
			if err == nil {
				switch scenario {
				case "replaced":
					d.id = "other"
				case "new-start":
					d.started = "restart"
				case "oom":
					d.oom = true
				case "killed":
					d.exit = 137
				case "exit-1":
					d.exit = 1
				}
				err = sc.replaceStopped(ctx, d, ticket)
			}
			if scenario == "already-ready" {
				if err != nil || !d.removed {
					t.Fatalf("cannot resume: %v", err)
				}
				return
			}
			if err == nil || d.removed {
				t.Fatal("unsafe replacement")
			}
			if d.stopped != (scenario == "oom" || scenario == "killed" || scenario == "exit-1") {
				t.Fatal("unexpected stop state")
			}
		})
	}
}

func TestShutdownLegacy(t *testing.T) {
	for _, v := range []string{"0.1.278", "0.1.279", "bogus", "0.1.277", "0.1.278@other"} {
		t.Run(v, func(t *testing.T) {
			sc, d := shutdownFixture(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/version" {
					fmt.Fprint(w, "enclave@", v)
					return
				}
				http.NotFound(w, r)
			})
			d.exit = 1
			ticket, err := sc.begin(t.Context(), d, "0.1.278")
			if v != "0.1.278" {
				if err == nil || ticket.legacy || d.stopped {
					t.Fatal("unsafe fallback")
				}
				return
			}
			if err != nil || !ticket.legacy {
				t.Fatal(err)
			}
			if err = sc.replaceStopped(t.Context(), d, ticket); err != nil || !d.removed || d.seconds != 900 {
				t.Fatal(err)
			}
		})
	}
}

func TestExpiredDrainRecovery(t *testing.T) {
	for _, scenario := range []string{"blocked", "bad-json", "forbidden", "manual", "inconsistent", "still-draining", "same", "already-restarted", "changed-boot", "replaced", "running", "early", "unconfirmed", "stopped", "legacy"} {
		t.Run(scenario, func(t *testing.T) {
			sc, d := shutdownFixture(t, func(w http.ResponseWriter, r *http.Request) {
				id, state := boot, "draining"
				switch scenario {
				case "bad-json":
					fmt.Fprint(w, "{}")
					return
				case "forbidden":
					w.WriteHeader(403)
					return
				case "manual":
					fmt.Fprintf(w, `{"boot":%q,"state":"draining","managed":false}`, id)
					return
				case "inconsistent":
					fmt.Fprintf(w, `{"boot":%q,"state":"draining","elapsed_ms":1,"remaining_ms":900000}`, id)
					return
				case "still-draining":
					fmt.Fprintf(w, `{"boot":%q,"state":"draining","elapsed_ms":776544,"remaining_ms":123456}`, boot)
					return
				case "blocked":
					w.WriteHeader(503)
					return
				case "changed-boot":
					id = strings.Repeat("1", 32)
				case "running":
					state = "running"
				}
				fmt.Fprintf(w, `{"boot":%q,"state":%q}`, id, state)
			})
			ticket := shutdownTicket{id: d.id, started: d.started, boot: boot, deadline: time.Now().Add(-restartGrace - time.Second)}
			switch scenario {
			case "already-restarted":
				d.started = "different"
			case "replaced":
				d.id = "new"
			case "early":
				ticket.deadline = time.Now().Add(time.Minute)
			case "legacy":
				ticket.legacy = true
			case "unconfirmed":
				ticket.boot = ""
			case "stopped":
				d.stopped = true
			}
			err := sc.recoverExpired(t.Context(), d, ticket)
			allowed := scenario == "blocked" || scenario == "same"
			if (err == nil) != (allowed || scenario == "already-restarted") || (d.restarts == 1) != allowed || d.removed || d.starts != 0 {
				t.Fatalf("unexpected recovery %v, %+v", err, d)
			}
			if allowed {
				if err := sc.recoverExpired(t.Context(), d, ticket); err != nil || d.restarts != 1 {
					t.Fatal("duplicate restart")
				}
			}
		})
	}
}

func TestResumeDrainDeadline(t *testing.T) {
	sc, d := shutdownFixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" {
			t.Error("duplicate POST")
		}
		fmt.Fprintf(w, `{"boot":%q,"state":"draining","elapsed_ms":899980}`, boot)
	})
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	ticket, err := sc.begin(ctx, d, "0.1.279")
	if err != nil {
		t.Fatal(err)
	}
	if err = sc.wait(ctx, ticket); !errors.Is(err, errDrainExpired) {
		t.Fatal(err)
	}
	if time.Now().Before(ticket.deadline) || d.removed || d.stopped {
		t.Fatal("deadline or state violated")
	}
}

func TestNetworkShutdownStallRecovery(t *testing.T) {
	for _, scenario := range []string{"same-network", "changed-stage", "changed-boot", "ready", "unavailable"} {
		t.Run(scenario, func(t *testing.T) {
			var recovering atomic.Bool
			sc, d := shutdownFixture(t, func(w http.ResponseWriter, r *http.Request) {
				id, state, stage := boot, "draining", "network"
				if recovering.Load() {
					switch scenario {
					case "changed-stage":
						stage = "checkpoint"
					case "changed-boot":
						id = strings.Repeat("a", 32)
					case "ready":
						state = "ready"
					case "unavailable":
						w.WriteHeader(http.StatusServiceUnavailable)
						return
					}
				}
				fmt.Fprintf(w, `{"boot":%q,"state":%q,"stage":%q}`, id, state, stage)
			})
			sc.networkStall = 10 * time.Millisecond
			sc.poll = time.Millisecond
			ticket := shutdownTicket{id: d.id, started: d.started, boot: boot, deadline: time.Now().Add(time.Minute)}
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			if err := sc.wait(ctx, ticket); !errors.Is(err, errNetworkStalled) {
				t.Fatalf("wait result %v", err)
			}
			recovering.Store(true)
			err := sc.recoverNetworkStall(ctx, d, ticket)
			allowed := scenario == "same-network"
			if (err == nil) != allowed || (d.restarts == 1) != allowed || d.removed || d.starts != 0 {
				t.Fatalf("recovery result %v, docker %+v", err, d)
			}
		})
	}
}

func TestWatchdogDuringDockerStop(t *testing.T) {
	sc, d := shutdownFixture(t, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"boot":%q,"state":"ready","elapsed_ms":110000}`, boot)
	})
	ticket, err := sc.begin(t.Context(), d, "0.1.279")
	if err != nil {
		t.Fatal(err)
	}
	d.exit = 75
	err = sc.replaceStopped(t.Context(), d, ticket)
	if !errors.Is(err, errDrainRecovered) || d.starts != 1 || d.removed || d.seconds > 120 {
		t.Fatalf("%v, %+v", err, d)
	}
}

func TestReadyShutdownUsesShortDockerStopTimeout(t *testing.T) {
	sc, d := shutdownFixture(t, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"boot":%q,"state":"ready","elapsed_ms":1000,"remaining_ms":89000}`, boot)
	})
	ticket, err := sc.begin(t.Context(), d, "0.1.279")
	if err != nil {
		t.Fatal(err)
	}
	if err := sc.replaceStopped(t.Context(), d, ticket); err != nil {
		t.Fatal(err)
	}
	if d.seconds != int(readyStopTimeout/time.Second) || !d.removed {
		t.Fatalf("ready stop timeout %ds, removed %t", d.seconds, d.removed)
	}
}

func TestShutdownRecoveryJournal(t *testing.T) {
	path := filepath.Join(t.TempDir(), "shutdown")
	now := time.Now()
	ticket := shutdownTicket{id: "instance", started: "epoch", boot: boot, deadline: now.Add(2 * time.Minute)}
	if err := rememberDrain(path, "a", ticket); err != nil {
		t.Fatal(err)
	}
	got, retry, err := loadDrain(path, "a", now)
	if err != nil || !retry.IsZero() || got.boot != ticket.boot || got.started != ticket.started || got.id != ticket.id || !got.deadline.Equal(ticket.deadline) {
		t.Fatalf("reloaded %+v %v", got, err)
	}
	if got, _, err = loadDrain(path, "b", now); err != nil || got.id != "" {
		t.Fatal("stale drain applied to new intent")
	}
	if err := rememberRecovery(path, "a", now); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		revision string
		delay    time.Duration
		active   bool
	}{
		{"a", 59 * time.Minute, true}, {"a", time.Hour, false}, {"b", 0, false},
	} {
		got, retry, err = loadDrain(path, c.revision, now.Add(c.delay))
		if err != nil || got.id != "" || c.active == retry.IsZero() || c.active && !retry.Equal(now.Add(time.Hour)) {
			t.Fatalf("bad cooldown %+v %v %v", c, retry, err)
		}
	}
	if err := os.WriteFile(path, []byte(`{"Revision":"a","ID":"instance","Boot":"short"}`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := loadDrain(path, "a", now); err == nil {
		t.Fatal("accepted incomplete record")
	}
}

func TestShutdownResumeOriginal(t *testing.T) {
	for _, scenario := range []string{"ready", "lost-response", "new-boot", "draining", "failed", "new-id", "already-running", "timeout", "signal-stop"} {
		t.Run(scenario, func(t *testing.T) {
			sc, d := shutdownFixture(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "GET" {
					t.Error("repeated drain")
				}
				id, state := boot, "ready"
				switch scenario {
				case "new-boot":
					id = strings.Repeat("a", 32)
				case "draining", "failed":
					state = scenario
				case "timeout":
					w.WriteHeader(503)
					return
				}
				fmt.Fprintf(w, `{"boot":%q,"state":%q}`, id, state)
			})
			ticket := shutdownTicket{id: d.id, started: d.started, boot: boot, deadline: time.Now().Add(10 * time.Minute)}
			switch scenario {
			case "new-id":
				d.id = "different"
			case "already-running":
				d.started = "fresh"
			case "signal-stop":
				d.stopped = true
			case "lost-response":
				d.restartErr = errors.New("reply lost")
			case "timeout":
				ticket.deadline = time.Now().Add(-time.Minute)
			}
			if scenario != "timeout" {
				d.restartBudget = 600
			}
			err := sc.resume(t.Context(), d, ticket)
			restart := scenario == "ready" || scenario == "lost-response" || scenario == "timeout"
			if (err == nil) != (restart || scenario == "already-running") || (d.restarts == 1) != restart || d.removed || d.starts != 0 {
				t.Fatalf("unsafe recovery: %+v %v", d, err)
			}
			if restart {
				if err := sc.resume(t.Context(), d, ticket); err != nil || d.restarts != 1 {
					t.Fatal("restarted twice")
				}
			}
		})
	}
}

func TestShutdownRecoveryRespectsManualIntent(t *testing.T) {
	dir := t.TempDir()
	lock, state := filepath.Join(dir, "lock"), filepath.Join(dir, "state")
	noop := func() error { return nil }
	if err := storageLifecycleWith(lock, state, "start", noop); err != nil {
		t.Fatal(err)
	}
	original, err := readStorageRevision(state)
	if err != nil {
		t.Fatal(err)
	}
	sc, d := shutdownFixture(t, func(w http.ResponseWriter, r *http.Request) { t.Error("probe after manual command") })
	ticket := shutdownTicket{id: d.id, started: d.started, boot: boot, deadline: time.Now().Add(-time.Hour)}
	for _, intent := range []string{"stop", "start"} {
		if err := storageLifecycleWith(lock, state, intent, noop); err != nil {
			t.Fatal(err)
		}
		err := upgradeTransitionWith(lock, state, original, func() error { return sc.resume(t.Context(), d, ticket) })
		if !errors.Is(err, errStorageStopped) && !errors.Is(err, errStorageIntentChanged) {
			t.Fatal(err)
		}
		if d.restarts != 0 || d.starts != 0 || d.stopped || d.removed {
			t.Fatalf("manual %s overridden", intent)
		}
	}
}

func TestShutdownLostAcknowledgement(t *testing.T) {
	for _, scenario := range []string{"ready", "running", "unreachable", "new-boot", "journal-failure"} {
		t.Run(scenario, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "shutdown")
			var posted, recovering atomic.Bool
			sc, d := shutdownFixture(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method == "POST" {
					if posted.Swap(true) {
						t.Error("POST replayed")
					}
					pending, _, err := loadDrain(path, "rev", time.Now())
					if err != nil || !pending.unconfirmed {
						t.Error("sent POST without journal")
					}
				}
				state, id := "running", boot
				if posted.Load() {
					if !recovering.Load() || scenario == "unreachable" {
						w.WriteHeader(503)
						return
					}
					state = "ready"
					if scenario == "running" {
						state = "running"
					}
					if scenario == "new-boot" {
						id = strings.Repeat("b", 32)
					}
				}
				fmt.Fprintf(w, `{"boot":%q,"state":%q,"elapsed_ms":810000}`, id, state)
			})
			sc.beforePost = func(ticket shutdownTicket) error {
				if scenario == "journal-failure" {
					return errors.New("full disk")
				}
				return rememberDrain(path, "rev", ticket)
			}
			if _, err := sc.begin(t.Context(), d, "0.1.279"); err == nil {
				t.Fatal("no acknowledgement")
			}
			if scenario == "journal-failure" {
				if posted.Load() {
					t.Fatal("drained with no journal")
				}
				return
			}
			pending, _, err := loadDrain(path, "rev", time.Now())
			if err != nil || !pending.unconfirmed || !pending.deadline.IsZero() {
				t.Fatal(err)
			}
			recovering.Store(true)
			if sc.resume(t.Context(), d, pending) == nil || sc.replaceStopped(t.Context(), d, pending) == nil || sc.recoverExpired(t.Context(), d, pending) == nil {
				t.Fatal("unconfirmed intent authorized action")
			}
			_, err = sc.confirmPending(t.Context(), path, "rev", pending)
			if (err == nil) != (scenario == "ready") {
				t.Fatalf("confirmation %v", err)
			}
			got, _, err := loadDrain(path, "rev", time.Now())
			if err != nil {
				t.Fatal(err)
			}
			switch scenario {
			case "ready":
				if got.unconfirmed || got.deadline.IsZero() {
					t.Fatal("lost existing deadline")
				}
			case "running":
				if got.id != "" {
					t.Fatal("stale intent left")
				}
			default:
				if !got.unconfirmed {
					t.Fatal("invalid confirmation")
				}
			}
			if d.restarts != 0 || d.starts != 0 || d.stopped || d.removed {
				t.Fatal("unexpected docker action")
			}
		})
	}
}

func TestShutdownDockerReplyLoss(t *testing.T) {
	for _, scenario := range []string{"stop", "start", "remove", "replacement", "oom"} {
		t.Run(scenario, func(t *testing.T) {
			sc, d := shutdownFixture(t, func(w http.ResponseWriter, r *http.Request) {
				fmt.Fprintf(w, `{"boot":%q,"state":"ready"}`, boot)
			})
			ticket, err := sc.begin(t.Context(), d, "0.1.279")
			if err != nil {
				t.Fatal(err)
			}
			lost := errors.New("docker reply lost")
			switch scenario {
			case "stop":
				d.stopErr = lost
			case "start":
				d.stopErr, d.startErr = lost, lost
			case "remove":
				d.removeErr = lost
			case "replacement":
				d.removeErr, d.replaceOnRemove = lost, true
			case "oom":
				d.stopErr, d.oom = lost, true
			}
			err = sc.replaceStopped(t.Context(), d, ticket)
			restored := scenario != "replacement" && scenario != "oom"
			if !errors.Is(err, lost) || errors.Is(err, errDrainRecovered) != restored || (d.starts == 1) != restored || d.removed || d.restarts != 0 {
				t.Fatalf("unexpected recovery %v, %+v", err, d)
			}
		})
	}
}

func TestShutdownWatchdogCompatibility(t *testing.T) {
	for _, tc := range []struct {
		name               string
		elapsed, remaining int64
		valid              bool
	}{
		{"short-watchdog", 1, 119998, true},
		{"legacy-watchdog", 1, 119998, true},
		{"expired-short-watchdog", 120000, 0, true},
		{"negative", 0, -1, false},
		{"exceeds-manager-bound", 1, 900000, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sc, _ := shutdownFixture(t, func(w http.ResponseWriter, r *http.Request) {
				fmt.Fprintf(w, `{"boot":%q,"state":"draining","managed":true,"elapsed_ms":%d,"remaining_ms":%d}`, boot, tc.elapsed, tc.remaining)
			})
			st, err := sc.status(t.Context(), "")
			if !tc.valid {
				if err == nil {
					t.Fatal("invalid timer accepted")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			before := time.Now()
			ticket, err := (shutdownTicket{boot: boot}).confirm(st)
			after := time.Now()
			if err != nil {
				t.Fatal(err)
			}
			duration := time.Duration(min(int64(drainLimit.Milliseconds()), tc.remaining)) * time.Millisecond
			if ticket.deadline.Before(before.Add(duration-time.Millisecond)) || ticket.deadline.After(after.Add(duration+100*time.Millisecond)) {
				t.Fatalf("deadline does not use reported remaining duration: %s", ticket.deadline)
			}
		})
	}
}
