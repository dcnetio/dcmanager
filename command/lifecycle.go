package command

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"syscall"
	"time"

	"github.com/dcnetio/dc/config"
)

const lifecycleLockPath = "/opt/dcnetio/data/.lifecycle.lock"

func withLifecycleLock(path string, transition func() error) error {
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return err
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0660)
	if err != nil {
		return err
	}
	defer file.Close()
	// The installer runs the daemon as dcnetio and makes the data directory
	// setgid so the daemon and regular dcnetio users can share the lock.
	info, err := file.Stat()
	if err != nil {
		return err
	}
	if info.Mode().Perm() != 0660 {
		if err := file.Chmod(0660); err != nil {
			return fmt.Errorf("set storage lifecycle lock permissions: %w", err)
		}
	}
	for {
		err = syscall.Flock(int(file.Fd()), syscall.LOCK_EX)
		if err != syscall.EINTR {
			break
		}
	}
	if err != nil {
		return fmt.Errorf("lock storage lifecycle: %w", err)
	}
	defer syscall.Flock(int(file.Fd()), syscall.LOCK_UN)
	return transition()
}

func storageLifecycleValidatedWith(lockPath, statePath, desired string, validate, transition func() error) error {
	return withLifecycleLock(lockPath, func() error {
		if validate != nil {
			if err := validate(); err != nil {
				return err
			}
		}
		if desired != "" {
			if err := writeStorageRevision(statePath + ".generation"); err != nil {
				return err
			}
			if err := writeLifecycleFile(statePath, desired); err != nil {
				return fmt.Errorf("write storage desired state: %w", err)
			}
		} else {
			state, err := os.ReadFile(statePath)
			if os.IsNotExist(err) {
				return nil
			}
			if err != nil {
				return fmt.Errorf("read storage desired state: %w", err)
			}
			if string(state) != "start" {
				return nil
			}
		}
		return transition()
	})
}

func storageLifecycleWith(lockPath, statePath, desired string, transition func() error) error {
	return storageLifecycleValidatedWith(lockPath, statePath, desired, nil, transition)
}

func storageLifecycle(desired string, transition func() error) error {
	var validate func() error
	if desired == "" || desired == "start" {
		validate = validateRunningManagerConfig
	}
	return storageLifecycleValidatedWith(lifecycleLockPath, runCmdStateFilepath, desired, validate, transition)
}

var errStorageStopped = errors.New("storage desired state is stopped; abort upgrade")
var errStorageIntentChanged = errors.New("storage intent changed; abort upgrade")
var errUpgradeRestart = errors.New("upgrade completed; restart daemon")
var managerConfigSnapshot struct {
	sync.Mutex
	config *config.DcManageConfig
}

func validateManagerConfigSnapshot(path string, running *config.DcManageConfig) error {
	persisted, err := config.ReadConfigFrom(path)
	if err != nil {
		return fmt.Errorf("manager config safety check failed; restart dcmanager after fixing the config: %w", err)
	}
	if !reflect.DeepEqual(persisted, running) {
		return errors.New("manager config changed since dcmanager started; restart dcmanager before automatic lifecycle changes")
	}
	return nil
}

func validateRunningManagerConfig() error {
	managerConfigSnapshot.Lock()
	defer managerConfigSnapshot.Unlock()
	initializeManagerConfigSnapshotLocked()
	return validateManagerConfigSnapshot(config.Config_file_path, managerConfigSnapshot.config)
}

func initializeManagerConfigSnapshotLocked() {
	if managerConfigSnapshot.config == nil {
		snapshot := *config.RunningConfig
		managerConfigSnapshot.config = &snapshot
	}
}

func runningNodeImage() string {
	managerConfigSnapshot.Lock()
	defer managerConfigSnapshot.Unlock()
	initializeManagerConfigSnapshotLocked()
	return managerConfigSnapshot.config.NodeImage
}

func saveRunningManagerConfig(updated *config.DcManageConfig) error {
	if err := validateRunningManagerConfig(); err != nil {
		return err
	}
	if err := config.SaveConfig(updated); err != nil {
		return err
	}
	managerConfigSnapshot.Lock()
	snapshot := *updated
	managerConfigSnapshot.config = &snapshot
	managerConfigSnapshot.Unlock()
	return nil
}

func writeStorageRevision(path string) error {
	token := make([]byte, 32)
	if _, err := rand.Read(token); err != nil {
		return fmt.Errorf("generate storage revision: %w", err)
	}
	return writeLifecycleFile(path, hex.EncodeToString(token))
}

func writeLifecycleFile(path, value string) error {
	file, err := os.CreateTemp(filepath.Dir(path), ".lifecycle-*")
	if err != nil {
		return fmt.Errorf("create temporary file for %s: %w", path, err)
	}
	defer os.Remove(file.Name())
	if err = file.Chmod(0660); err == nil {
		_, err = file.WriteString(value)
	}
	if err == nil {
		err = file.Sync()
	}
	closeErr := file.Close()
	if err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Rename(file.Name(), path)
	}
	if err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	return nil
}

func readStorageRevision(statePath string) (string, error) {
	revision, err := os.ReadFile(statePath + ".generation")
	if os.IsNotExist(err) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read storage revision: %w", err)
	}
	if len(revision) != 64 {
		return "", errors.New("invalid storage revision")
	}
	if _, err := hex.DecodeString(string(revision)); err != nil {
		return "", fmt.Errorf("invalid storage revision: %w", err)
	}
	return string(revision), nil
}

func upgradeTransitionValidatedWith(lockPath, statePath, revision string, validate, transition func() error) error {
	applied := false
	err := storageLifecycleValidatedWith(lockPath, statePath, "", validate, func() error {
		current, err := readStorageRevision(statePath)
		if err != nil {
			return err
		}
		if current != revision {
			return errStorageIntentChanged
		}
		applied = true
		return transition()
	})
	if err == nil && !applied {
		return errStorageStopped
	}
	return err
}

func upgradeTransitionWith(lockPath, statePath, revision string, transition func() error) error {
	return upgradeTransitionValidatedWith(lockPath, statePath, revision, nil, transition)
}

func upgradeTransition(revision string, transition func() error) error {
	return upgradeTransitionValidatedWith(lifecycleLockPath, runCmdStateFilepath, revision, validateRunningManagerConfig, transition)
}

type upgradeResult struct {
	cooldownMax time.Duration
	revision    string
	err         error
}

type upgradeWorker struct {
	cooldownLimit    func() time.Duration
	running          bool
	results          chan upgradeResult
	nextUpgradeAt    time.Time
	cooldownRevision string
	versionFailure   versionFailureState
}

func newUpgradeWorker() *upgradeWorker {
	return &upgradeWorker{results: make(chan upgradeResult, 1)}
}

func (worker *upgradeWorker) start(now time.Time, revision string, upgrade func() error) bool {
	if worker.running || (revision == worker.cooldownRevision && now.Before(worker.nextUpgradeAt)) {
		return false
	}
	// A new explicit start must not inherit the previous intent's cooldown.
	worker.nextUpgradeAt = time.Time{}
	worker.cooldownRevision = ""
	worker.running = true
	go func() {
		result := upgradeResult{revision: revision, err: upgrade()}
		// Only a successful check that keeps this daemon alive needs a cooldown.
		// Keep chain I/O off the supervision loop and outside the lifecycle lock.
		if result.err == nil && worker.cooldownLimit != nil {
			result.cooldownMax = worker.cooldownLimit()
		}
		worker.results <- result
	}()
	return true
}
