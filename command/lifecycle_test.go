package command

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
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
