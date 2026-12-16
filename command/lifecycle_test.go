package command

import (
	"context"
	"errors"
	"io"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dcnetio/dc/config"
	yaml "gopkg.in/yaml.v2"
)

func writeManagerConfig(t *testing.T, path string, cfg *config.DcManageConfig) {
	t.Helper()
	contents, err := yaml.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, contents, 0600); err != nil {
		t.Fatal(err)
	}
}

func TestWaitForPeerSecretTimeoutIncludesTransportErrors(t *testing.T) {
	calls := 0
	ok, err := waitForPeerSecret(time.Millisecond, 20*time.Millisecond, func() ([]byte, error) {
		calls++
		return nil, errors.New("unavailable")
	})
	if ok || err == nil || calls == 0 {
		t.Fatalf("ok=%t calls=%d err=%v", ok, calls, err)
	}
}

func TestWaitForPeerSecretReturnsSuccess(t *testing.T) {
	ok, err := waitForPeerSecret(time.Millisecond, time.Second, func() ([]byte, error) {
		return []byte("true"), nil
	})
	if !ok || err != nil {
		t.Fatalf("ok=%t err=%v", ok, err)
	}
}

func TestLifecycleConfigSnapshotSafety(t *testing.T) {
	tests := []struct {
		name       string
		prepare    func(t *testing.T, path string, running *config.DcManageConfig)
		wantCalled bool
	}{
		{"unchanged", func(t *testing.T, path string, running *config.DcManageConfig) { writeManagerConfig(t, path, running) }, true},
		{"changed", func(t *testing.T, path string, running *config.DcManageConfig) {
			changed := *running
			changed.NodeImage = "newer-image"
			writeManagerConfig(t, path, &changed)
		}, false},
		{"malformed", func(t *testing.T, path string, _ *config.DcManageConfig) {
			if err := os.WriteFile(path, []byte("newVersion: ["), 0600); err != nil {
				t.Fatal(err)
			}
		}, false},
		{"missing", func(t *testing.T, _ string, _ *config.DcManageConfig) {}, false},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			dir := t.TempDir()
			lockPath := filepath.Join(dir, "lock")
			statePath := filepath.Join(dir, "state")
			configPath := filepath.Join(dir, "manage_config.yaml")
			running := *config.RunningConfig
			test.prepare(t, configPath, &running)
			if err := os.WriteFile(statePath, []byte("start"), 0600); err != nil {
				t.Fatal(err)
			}
			called := false
			err := storageLifecycleValidatedWith(lockPath, statePath, "", func() error {
				return validateManagerConfigSnapshot(configPath, &running)
			}, func() error {
				called = true
				return nil
			})
			if called != test.wantCalled {
				t.Fatalf("transition called=%t want=%t err=%v", called, test.wantCalled, err)
			}
			if test.wantCalled && err != nil {
				t.Fatal(err)
			}
			if !test.wantCalled && err == nil {
				t.Fatal("unsafe transition succeeded")
			}
		})
	}
}

func TestUpgradeConfigDriftBlocksTransition(t *testing.T) {
	dir := t.TempDir()
	lockPath := filepath.Join(dir, "lock")
	statePath := filepath.Join(dir, "state")
	configPath := filepath.Join(dir, "manage_config.yaml")
	running := *config.RunningConfig
	writeManagerConfig(t, configPath, &running)
	if err := storageLifecycleWith(lockPath, statePath, "start", func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	revision, err := readStorageRevision(statePath)
	if err != nil {
		t.Fatal(err)
	}
	changed := running
	changed.NodeImage = "externally-edited"
	writeManagerConfig(t, configPath, &changed)

	called := false
	err = upgradeTransitionValidatedWith(lockPath, statePath, revision, func() error {
		return validateManagerConfigSnapshot(configPath, &running)
	}, func() error {
		called = true
		return nil
	})
	if err == nil || called {
		t.Fatalf("stale upgrade transition was not blocked: called=%t err=%v", called, err)
	}
}

func TestLifecycleStopDuringPreparation(t *testing.T) {
	dir := t.TempDir()
	lockPath, statePath := filepath.Join(dir, "lock"), filepath.Join(dir, "state")
	if err := storageLifecycleWith(lockPath, statePath, "start", func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	prepared := make(chan struct{})
	resume := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		close(prepared)
		<-resume
		done <- storageLifecycleWith(lockPath, statePath, "", func() error {
			t.Error("stopped node was automatically restarted")
			return nil
		})
	}()
	<-prepared
	if err := storageLifecycleWith(lockPath, statePath, "stop", func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	close(resume)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestUpgradePreparationStopStartInvalidatesRevision(t *testing.T) {
	dir := t.TempDir()
	lockPath, statePath := filepath.Join(dir, "lock"), filepath.Join(dir, "state")
	if err := storageLifecycleWith(lockPath, statePath, "start", func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	revision, err := readStorageRevision(statePath)
	if err != nil {
		t.Fatal(err)
	}
	for _, desired := range []string{"stop", "start"} {
		if err := storageLifecycleWith(lockPath, statePath, desired, func() error { return nil }); err != nil {
			t.Fatal(err)
		}
	}
	called := false
	err = upgradeTransitionWith(lockPath, statePath, revision, func() error { called = true; return nil })
	if !errors.Is(err, errStorageIntentChanged) || called {
		t.Fatalf("stale upgrade: called=%t err=%v", called, err)
	}
	fresh, err := readStorageRevision(statePath)
	if err != nil {
		t.Fatal(err)
	}
	if err := upgradeTransitionWith(lockPath, statePath, fresh, func() error { called = true; return nil }); err != nil || !called {
		t.Fatalf("fresh upgrade: called=%t err=%v", called, err)
	}
	after, err := readStorageRevision(statePath)
	if err != nil || after != fresh {
		t.Fatalf("automatic transition changed revision: %q err=%v", after, err)
	}
}

func TestLifecycleStateSharedWithDaemon(t *testing.T) {
	dir := t.TempDir()
	lock, state := filepath.Join(dir, "lock"), filepath.Join(dir, "state")
	if err := storageLifecycleWith(lock, state, "start", func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{lock, state, state + ".generation"} {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0660 {
			t.Fatalf("%s mode = %v, want group read/write", path, info.Mode())
		}
	}
}

func TestLifecycleRevisionWriteFailureFailsClosed(t *testing.T) {
	dir := t.TempDir()
	lockPath, statePath := filepath.Join(dir, "lock"), filepath.Join(dir, "state")
	if err := os.WriteFile(statePath, []byte("stop"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(statePath+".generation", 0700); err != nil {
		t.Fatal(err)
	}
	called := false
	err := storageLifecycleWith(lockPath, statePath, "start", func() error { called = true; return nil })
	state, readErr := os.ReadFile(statePath)
	if err == nil || called || readErr != nil || string(state) != "stop" {
		t.Fatalf("revision failure: called=%t state=%q err=%v readErr=%v", called, state, err, readErr)
	}
}

func TestUpgradeWorkerKeepsSupervisionAvailableAndSingleFlight(t *testing.T) {
	worker := newUpgradeWorker()
	entered, release := make(chan struct{}), make(chan struct{})
	defer func() {
		close(release)
		<-worker.results
	}()
	failure := errors.New("upgrade failed")
	if !worker.start(time.Now(), "revision", func() error {
		close(entered)
		<-release
		return failure
	}) {
		t.Fatal("first upgrade did not start")
	}
	<-entered
	if worker.start(time.Now(), "other", func() error { t.Error("second upgrade ran"); return nil }) {
		t.Fatal("concurrent upgrade accepted")
	}
	dependency := make(chan struct{}, 1)
	dependency <- struct{}{}
	select {
	case <-dependency:
	case <-worker.results:
		t.Fatal("blocked upgrade completed early")
	case <-time.After(time.Second):
		t.Fatal("supervision blocked by upgrade")
	}
}

func TestUpgradeWorkerBufferedResultAndCooldown(t *testing.T) {
	worker := newUpgradeWorker()
	completed := make(chan struct{})
	failure := errors.New("upgrade failed")
	worker.start(time.Now(), "revision", func() error { close(completed); return failure })
	<-completed
	select {
	case result := <-worker.results:
		if result.revision != "revision" || !errors.Is(result.err, failure) {
			t.Fatalf("unexpected result: %+v", result)
		}
	case <-time.After(time.Second):
		t.Fatal("worker did not deliver result")
	}
	if cap(worker.results) != 1 {
		t.Fatal("result channel must allow worker exit without a receiver")
	}
	worker.running = false
	now := time.Now()
	worker.cooldownRevision = "revision"
	worker.nextUpgradeAt = now.Add(time.Hour)
	if worker.start(now, "revision", func() error { return nil }) {
		t.Fatal("cooldown ignored")
	}
	if !worker.start(worker.nextUpgradeAt, "revision", func() error { return nil }) {
		t.Fatal("upgrade blocked after cooldown")
	}
	<-worker.results
}

func TestUpgradeResultCooldownRequiresCurrentIntent(t *testing.T) {
	dir := t.TempDir()
	lockPath, statePath := filepath.Join(dir, "lock"), filepath.Join(dir, "state")
	transition := func() error { return nil }
	if err := storageLifecycleWith(lockPath, statePath, "start", transition); err != nil {
		t.Fatal(err)
	}
	revision, err := readStorageRevision(statePath)
	if err != nil {
		t.Fatal(err)
	}
	worker := newUpgradeWorker()
	worker.start(time.Now(), revision, transition)
	result := <-worker.results
	for _, desired := range []string{"stop", "start"} {
		if err := storageLifecycleWith(lockPath, statePath, desired, transition); err != nil {
			t.Fatal(err)
		}
	}
	deadline := time.Now().Add(time.Hour)
	assignCooldown := func() error { worker.nextUpgradeAt = deadline; return nil }
	if err := upgradeTransitionWith(lockPath, statePath, result.revision, assignCooldown); !errors.Is(err, errStorageIntentChanged) || !worker.nextUpgradeAt.IsZero() {
		t.Fatalf("stale result assigned cooldown: %s err=%v", worker.nextUpgradeAt, err)
	}
	fresh, err := readStorageRevision(statePath)
	if err != nil {
		t.Fatal(err)
	}
	if err := upgradeTransitionWith(lockPath, statePath, fresh, assignCooldown); err != nil || worker.nextUpgradeAt != deadline {
		t.Fatalf("fresh result did not assign cooldown: %s err=%v", worker.nextUpgradeAt, err)
	}
}

func TestEnsureUpgradeDependenciesObservationErrorsDoNotStart(t *testing.T) {
	unknown := errors.New("status unavailable")
	tests := []struct {
		name      string
		checkNode func() (bool, error)
		checkPccs func() (bool, error)
	}{
		{"dcstorage", func() (bool, error) { return false, unknown }, func() (bool, error) { return true, nil }},
		{"pccs", func() (bool, error) { return true, nil }, func() (bool, error) { return false, unknown }},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			starts := 0
			err := ensureUpgradeDependencies(test.checkNode, test.checkPccs,
				func() error { starts++; return nil },
				func() error { starts++; return nil },
			)
			if !errors.Is(err, unknown) || starts != 0 {
				t.Fatalf("err=%v starts=%d", err, starts)
			}
		})
	}
}

func TestEnsureUpgradeDependenciesStartsConfirmedMissingService(t *testing.T) {
	var calls []string
	err := ensureUpgradeDependencies(
		func() (bool, error) { calls = append(calls, "check-node"); return true, nil },
		func() (bool, error) { calls = append(calls, "check-pccs"); return false, nil },
		func() error { calls = append(calls, "start-node"); return nil },
		func() error { calls = append(calls, "start-pccs"); return nil },
	)
	want := []string{"check-node", "check-pccs", "start-pccs"}
	if err != nil || !reflect.DeepEqual(calls, want) {
		t.Fatalf("err=%v calls=%v want=%v", err, calls, want)
	}
}

func TestVersionFailureStateElapsedAndReset(t *testing.T) {
	start := time.Date(2026, time.October, 14, 12, 0, 0, 0, time.UTC)
	var state versionFailureState
	if state.record(start, "revision-a", true) {
		t.Fatal("first failure triggered helper")
	}
	if state.record(start.Add(9*time.Minute), "revision-a", true) {
		t.Fatal("nine-minute failure triggered helper")
	}
	if !state.record(start.Add(10*time.Minute), "revision-a", true) {
		t.Fatal("ten-minute failure did not trigger helper")
	}
	if state.record(start.Add(11*time.Minute), "revision-a", true) {
		t.Fatal("helper attempt did not reset failure timer")
	}

	state.record(start.Add(12*time.Minute), "revision-a", false)
	if state.record(start.Add(30*time.Minute), "revision-a", true) {
		t.Fatal("success did not reset failure timer")
	}

	if state.record(start.Add(50*time.Minute), "revision-b", true) {
		t.Fatal("revision change did not reset failure timer")
	}
	if state.record(start.Add(59*time.Minute), "revision-b", true) {
		t.Fatal("new revision triggered before ten minutes")
	}
	if !state.record(start.Add(60*time.Minute), "revision-b", true) {
		t.Fatal("new revision did not trigger after ten minutes")
	}
}

func TestLifecycleSerializesSeparateFileDescriptors(t *testing.T) {
	dir := t.TempDir()
	lockPath, statePath := filepath.Join(dir, "lock"), filepath.Join(dir, "state")
	entered, release := make(chan struct{}), make(chan struct{})
	results := make(chan error, 2)
	var events []string
	go func() {
		results <- storageLifecycleWith(lockPath, statePath, "start", func() error {
			events = append(events, "start")
			close(entered)
			<-release
			return nil
		})
	}()
	<-entered
	var wait sync.WaitGroup
	wait.Add(1)
	go func() {
		defer wait.Done()
		results <- storageLifecycleWith(lockPath, statePath, "stop", func() error {
			events = append(events, "stop")
			return nil
		})
	}()
	close(release)
	wait.Wait()
	for count := 0; count < 2; count++ {
		if err := <-results; err != nil {
			t.Fatal(err)
		}
	}
	state, err := os.ReadFile(statePath)
	if err != nil || string(state) != "stop" || len(events) != 2 || events[1] != "stop" {
		t.Fatalf("state=%q events=%v err=%v", state, events, err)
	}
}

func TestLifecycleQueuedAutomaticStartRechecksState(t *testing.T) {
	dir := t.TempDir()
	lockPath, statePath := filepath.Join(dir, "lock"), filepath.Join(dir, "state")
	if err := os.WriteFile(statePath, []byte("start"), 0600); err != nil {
		t.Fatal(err)
	}
	entered, release := make(chan struct{}), make(chan struct{})
	stopped := make(chan error, 1)
	go func() {
		stopped <- storageLifecycleWith(lockPath, statePath, "stop", func() error {
			close(entered)
			<-release
			return nil
		})
	}()
	<-entered
	automatic := make(chan error, 1)
	go func() {
		automatic <- storageLifecycleWith(lockPath, statePath, "", func() error {
			return errors.New("queued automatic start ran after stop")
		})
	}()
	close(release)
	if err := <-stopped; err != nil {
		t.Fatal(err)
	}
	if err := <-automatic; err != nil {
		t.Fatal(err)
	}
}

func TestLifecycleFailedStopKeepsDesiredStateAndReleasesLock(t *testing.T) {
	dir := t.TempDir()
	lockPath, statePath := filepath.Join(dir, "lock"), filepath.Join(dir, "state")
	failure := errors.New("Docker stop failed")
	err := storageLifecycleWith(lockPath, statePath, "stop", func() error { return failure })
	if !errors.Is(err, failure) {
		t.Fatalf("expected stop failure, got %v", err)
	}
	if err := storageLifecycleWith(lockPath, statePath, "", func() error {
		return errors.New("failed stop lost desired state")
	}); err != nil {
		t.Fatal(err)
	}
	started := false
	if err := storageLifecycleWith(lockPath, statePath, "start", func() error {
		started = true
		return nil
	}); err != nil || !started {
		t.Fatalf("explicit start must recover: started=%t err=%v", started, err)
	}
}

func TestDaemonChecksImmediatelyAndKeepsSupervising(t *testing.T) {
	dir := t.TempDir()
	statePath := filepath.Join(dir, "state")
	if err := storageLifecycleWith(filepath.Join(dir, "lock"), statePath, "start", func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	revision, err := readStorageRevision(statePath)
	if err != nil {
		t.Fatal(err)
	}
	ticks, dependencies := make(chan time.Time), make(chan time.Time)
	quit := make(chan os.Signal)
	starts := make(chan string, 3)
	release := make(chan struct{})
	defer close(release)
	done := make(chan struct{})
	supervised := make(chan struct{}, 1)
	go func() {
		defer close(done)
		runDaemonChecks(statePath, ticks, dependencies, quit, func(got string, _ *versionFailureState, startup bool) error {
			if !startup {
				got = "periodic"
			}
			starts <- got
			<-release
			return errors.New("test worker finished")
		}, func() error { supervised <- struct{}{}; return nil })
	}()
	defer func() { close(quit); <-done }()
	select {
	case got := <-starts:
		if got != revision {
			t.Fatalf("startup revision %q, want %q", got, revision)
		}
	case <-time.After(time.Second):
		t.Fatal("no check before first tick")
	}
	ticks <- time.Now()
	dependencies <- time.Now()
	select {
	case <-supervised:
	case <-time.After(time.Second):
		t.Fatal("dependency supervision blocked")
	}
	select {
	case <-starts:
		t.Fatal("second upgrade during startup")
	default:
	}
}

func TestDaemonSkipsUnsafeStartupAndChecksOnNextTick(t *testing.T) {
	for _, tc := range []struct{ name, state, revision string }{
		{"missing", "", ""},
		{"stopped", "stop", ""},
		{"malformed", "start\n", ""},
		{"invalid revision", "start", "bad"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "state")
			if tc.state != "" {
				if err := os.WriteFile(path, []byte(tc.state), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if tc.revision != "" {
				if err := os.WriteFile(path+".generation", []byte(tc.revision), 0600); err != nil {
					t.Fatal(err)
				}
			}
			ticks, dependencies := make(chan time.Time), make(chan time.Time)
			quit := make(chan os.Signal)
			starts := make(chan bool, 2)
			done := make(chan struct{})
			go func() {
				defer close(done)
				runDaemonChecks(path, ticks, dependencies, quit, func(_ string, _ *versionFailureState, startup bool) error {
					starts <- startup
					return errors.New("test worker finished")
				}, func() error { return nil })
			}()
			defer func() { close(quit); <-done }()
			dependencies <- time.Now() // Startup scheduling has completed.
			if err := storageLifecycleWith(filepath.Join(dir, "lock"), path, "start", func() error { return nil }); err != nil {
				t.Fatal(err)
			}
			ticks <- time.Now()
			select {
			case startup := <-starts:
				if startup {
					t.Fatal("unsafe startup check was submitted")
				}
			case <-time.After(time.Second):
				t.Fatal("periodic check did not resume")
			}
		})
	}
}

func TestStartupVersionRetry(t *testing.T) {
	notReady := errors.New("not ready")
	calls := 0
	err := retryStartupVersion(time.Millisecond, time.Second, func() error {
		calls++
		if calls == 1 {
			return notReady
		}
		return nil
	})
	if err != nil || calls != 2 {
		t.Fatalf("calls=%d err=%v", calls, err)
	}
	err = retryStartupVersion(time.Millisecond, time.Millisecond, func() error { return notReady })
	if !errors.Is(err, notReady) {
		t.Fatalf("lost version failure: %v", err)
	}
}

func TestVerifyUpgradedStorage(t *testing.T) {
	target := &config.DcProgram{Version: "0.1.277", EnclaveId: "target"}
	stopFailure := errors.New("stop failed")
	for _, tc := range []struct {
		name, version, enclave            string
		tee, stopFails, wantStop, wantErr bool
	}{
		{"native", "0.1.277", "other", false, false, false, false},
		{"wrong version", "0.1.276", "target", false, false, false, true},
		{"tee", "0.1.277", "target", true, false, false, false},
		{"wrong enclave", "0.1.277", "other", true, false, true, true},
		{"failed stop", "0.1.277", "other", true, true, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stopped := false
			err := verifyUpgradedStorage(tc.version, tc.enclave, target, tc.tee, func() error {
				stopped = true
				if tc.stopFails {
					return stopFailure
				}
				return nil
			})
			if (err != nil) != tc.wantErr || stopped != tc.wantStop || errors.Is(err, stopFailure) != tc.stopFails {
				t.Fatalf("stopped=%t err=%v", stopped, err)
			}
		})
	}
}

func TestUpgradeConfigWithoutMirrorCIDs(t *testing.T) {
	path := filepath.Join(t.TempDir(), "manage_config.yaml")
	if err := os.WriteFile(path, []byte("newVersion:\n  version: 0.1.277\n  enclaveId: target\n"), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.ReadConfigFrom(path)
	if err != nil {
		t.Fatal(err)
	}
	cfg.NodeImage = "storage:0.1.277"
	writeManagerConfig(t, path, cfg)
	if err := validateManagerConfigSnapshot(path, cfg); err != nil {
		t.Fatal(err)
	}
}

func TestConfiguredUpgradeTarget(t *testing.T) {
	chain := &config.DcProgram{Version: "0.1.276", EnclaveId: "chain"}
	for _, tc := range []struct{ version, enclave, source string }{
		{"0.1.277", "verified", "newVersion"},
		{"0.1.277", "unverified", "blockchain"},
		{"0.1.277", "", "blockchain"},
		{"0.1.276", "verified", "blockchain"},
		{"0.1.87", "verified", "blockchain"},
		{"invalid", "verified", "blockchain"},
		{"", "", "blockchain"},
	} {
		cfg := &config.DcProgram{Version: tc.version, EnclaveId: tc.enclave}
		target, source, err := selectUpgradeTarget(chain, cfg, func(id string) (bool, error) { return id == "verified", nil })
		want := chain
		if tc.source == "newVersion" {
			want = cfg
		}
		if err != nil || source != tc.source || target != want {
			t.Fatalf("config=%+v target=%+v source=%s err=%v", cfg, target, source, err)
		}
	}
	if _, _, err := selectUpgradeTarget(&config.DcProgram{}, chain, func(string) (bool, error) { return true, nil }); err == nil {
		t.Fatal("accepted invalid chain recommendation")
	}
}

func TestUpgradeCooldownMaximumByOnlineNodes(t *testing.T) {
	tests := []struct {
		online uint32
		want   time.Duration
	}{
		{0, time.Hour},
		{20, time.Hour},
		{21, 6 * time.Hour},
		{100, 6 * time.Hour},
		{101, 24 * time.Hour},
	}
	for _, test := range tests {
		if got := upgradeCooldownMaximum(test.online); got != test.want {
			t.Fatalf("online=%d cooldown=%s, want %s", test.online, got, test.want)
		}
	}
}

func TestRandomCooldownIsWithinMaximum(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	for _, max := range []time.Duration{time.Hour, 6 * time.Hour, 24 * time.Hour} {
		for i := 0; i < 1000; i++ {
			got := randomCooldown(max, r.Int63n)
			if got < 0 || got >= max || got%time.Second != 0 {
				t.Fatalf("cooldown=%s outside [0,%s)", got, max)
			}
		}
	}
}

func TestOnlineCooldownLimit(t *testing.T) {
	for _, tc := range []struct {
		count uint32
		err   error
		want  time.Duration
	}{
		{0, nil, time.Hour},
		{21, nil, 6 * time.Hour},
		{101, nil, 24 * time.Hour},
		{0, context.DeadlineExceeded, 24 * time.Hour},
		{1, errors.New("unavailable"), 24 * time.Hour},
	} {
		got := onlineCooldownLimit(func(ctx context.Context) (uint32, error) {
			if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) > 5*time.Second {
				t.Fatal("online count lookup missing deadline")
			}
			return tc.count, tc.err
		})
		if got != tc.want {
			t.Fatalf("count=%d err=%v limit=%s want=%s", tc.count, tc.err, got, tc.want)
		}
	}
}

func TestUpgradeWorkerCooldownLookup(t *testing.T) {
	worker := newUpgradeWorker()
	entered, release := make(chan struct{}), make(chan struct{})
	worker.cooldownLimit = func() time.Duration {
		close(entered)
		<-release
		return time.Hour
	}
	for _, err := range []error{errUpgradeRestart, errStorageStopped, errors.New("failed")} {
		worker.start(time.Now(), "revision", func() error { return err })
		result := <-worker.results
		worker.running = false
		if result.err != err || result.cooldownMax != 0 {
			t.Fatalf("unexpected result: %+v", result)
		}
	}
	worker.start(time.Now(), "revision", func() error { return nil })
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("missing online count lookup")
	}
	if worker.start(time.Now(), "second", func() error { return nil }) {
		t.Fatal("concurrent check during lookup")
	}
	close(release)
	if result := <-worker.results; result.cooldownMax != time.Hour || result.revision != "revision" || result.err != nil {
		t.Fatalf("wrong result: %+v", result)
	}
}

func TestCooldownDoesNotSurviveNewStorageIntent(t *testing.T) {
	for _, prior := range []string{"", "old"} {
		worker := newUpgradeWorker()
		now := time.Now()
		worker.cooldownRevision = prior
		worker.nextUpgradeAt = now.Add(24 * time.Hour)
		if worker.start(now, prior, func() error { return nil }) {
			t.Fatal("ignored current cooldown")
		}
		if !worker.start(now, "new", func() error { return nil }) {
			t.Fatal("old cooldown blocked fresh intent")
		}
		if result := <-worker.results; result.revision != "new" || !worker.nextUpgradeAt.IsZero() {
			t.Fatal("stale cooldown after new start")
		}
	}
}

func TestUpgradeRPCErrorDoesNotSelectFallback(t *testing.T) {
	chain := &config.DcProgram{Version: "0.1.276", EnclaveId: "old"}
	request := &config.DcProgram{Version: "0.1.277", EnclaveId: "new"}
	target, _, err := selectUpgradeTarget(chain, request, func(string) (bool, error) { return false, context.DeadlineExceeded })
	if target != nil || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("target=%v err=%v", target, err)
	}
}

func TestImageStreamRejectsFailuresAfterProgress(t *testing.T) {
	for _, tc := range []struct {
		stream  string
		wantErr bool
	}{
		{`{"status":"Pulling"}{"status":"Downloaded"}`, false},
		{`{"stream":"Loaded image: storage:1"}`, false},
		{`{"status":"Pulling"}{"error":"disk full"}`, true},
		{`{"stream":"loading"}{"errorDetail":{"message":"bad archive"}}`, true},
		{`{"status":"Pulling"}{"error":`, true},
		{"", true}, {"null", true}, {"{}", true},
	} {
		if err := checkImageStream(strings.NewReader(tc.stream)); (err != nil) != tc.wantErr {
			t.Fatalf("stream=%s err=%v", tc.stream, err)
		}
	}
}

func TestUpgradeDaemonOwnPID(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pid")
	if daemonOwnsPID(path) {
		t.Fatal("missing PID file")
	}
	if err := claimDaemonPID(path); err != nil {
		t.Fatal(err)
	}
	if !daemonOwnsPID(path) {
		t.Fatal("missing PID after claim")
	}
	if err := claimDaemonPID(path); err != nil {
		t.Fatalf("re-exec refused: %v", err)
	}
	for _, pid := range []int{os.Getpid(), os.Getppid()} {
		if err := os.WriteFile(path, []byte(strconv.Itoa(pid)), 0600); err != nil {
			t.Fatal(err)
		}
		if daemonOwnsPID(path) != (pid == os.Getpid()) {
			t.Fatalf("pid=%d", pid)
		}
		if pid != os.Getpid() && claimDaemonPID(path) == nil {
			t.Fatal("claimed PID of another live process")
		}
	}
}

func TestDockerImageStreamHTTP(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.tar")
	if err := os.WriteFile(path, []byte("test"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, fail := range []bool{false, true} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch {
			case strings.HasSuffix(r.URL.Path, "/images/create"):
				io.WriteString(w, `{"status":"Downloaded"}`)
			case strings.HasSuffix(r.URL.Path, "/images/load"):
				io.Copy(io.Discard, r.Body)
				io.WriteString(w, `{"stream":"Loaded image: example/storage:1"}`)
			default:
				t.Errorf("unexpected request: %s", r.URL.Path)
				http.NotFound(w, r)
				return
			}
			if fail {
				io.WriteString(w, `{"errorDetail":{"message":"no space"}}`)
			}
		}))
		t.Setenv("DOCKER_HOST", srv.URL)
		t.Setenv("DOCKER_API_VERSION", testDockerAPIVersion)
		pullErr := pullDcStorageNodeImage("example/storage:1")
		loadErr := loadDcStorageImage(context.Background(), path)
		srv.Close()
		if (pullErr != nil) != fail || (loadErr != nil) != fail {
			t.Fatalf("fail=%t pull=%v load=%v", fail, pullErr, loadErr)
		}
	}
}

// Exercise the real exec boundary in a child test binary, never the service.
func TestDaemonReexecReleasesLifecycleLock(t *testing.T) {
	const key = "DCMANAGER_REEXEC_TEST_DIR"
	const testArg = "-test.run=^TestDaemonReexecReleasesLifecycleLock$"
	dir := os.Getenv(key)
	if dir == "" {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		exe, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.CommandContext(ctx, exe, testArg)
		cmd.Env = append(os.Environ(), key+"="+t.TempDir())
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("re-exec failed: %v %s", err, out)
		}
		return
	}
	path := filepath.Join(dir, "pid")
	err := withLifecycleLock(filepath.Join(dir, "lock"), func() error {
		if daemonOwnsPID(path) {
			return claimDaemonPID(path)
		}
		if err := claimDaemonPID(path); err != nil {
			return err
		}
		return execCurrentProcess(testArg)
	})
	if err != nil {
		t.Fatal(err)
	}
}
